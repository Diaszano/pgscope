package sqlparse_test

import (
	"reflect"
	"testing"

	pg "github.com/pganalyze/pg_query_go/v18"

	"github.com/Diaszano/pgscope/internal/adapters/sqlparse"
	"github.com/Diaszano/pgscope/internal/app"
)

func TestPageableAcceptsOneTableOrderedByOneColumn(t *testing.T) {
	for sql, want := range map[string]app.Pageable{
		"SELECT id FROM users ORDER BY id": {SQL: "SELECT id FROM users ORDER BY id", Table: "users", Key: "id"},
		"SELECT u.id, u.name FROM public.users AS u WHERE u.id > 1 ORDER BY u.id ASC": {
			SQL: "SELECT u.id, u.name FROM public.users u WHERE u.id > 1 ORDER BY u.id ASC", Schema: "public", Table: "users", Key: "id",
		},
		`SELECT "ID" FROM "odd schema"."Users" ORDER BY "ID"`: {
			SQL: `SELECT "ID" FROM "odd schema"."Users" ORDER BY "ID"`, Schema: "odd schema", Table: "Users", Key: "ID",
		},
		"SELECT id FROM users ORDER BY id DESC": {SQL: "SELECT id FROM users ORDER BY id DESC", Table: "users", Key: "id", Desc: true},
		"SELECT * FROM s.t ORDER BY s.t.k":      {SQL: "SELECT * FROM s.t ORDER BY s.t.k", Schema: "s", Table: "t", Key: "k"},
		"SELECT *, id FROM t ORDER BY t.id":     {SQL: "SELECT *, id FROM t ORDER BY t.id", Table: "t", Key: "id"},
		"SELECT id FROM t WHERE label = '; -- $1 %s 50%' AND id IN (1, 2) AND v IS NOT NULL AND b IS TRUE ORDER BY id -- ; SELECT 1": {
			SQL:   "SELECT id FROM t WHERE label = '; -- $1 %s 50%' AND id IN (1, 2) AND v IS NOT NULL AND b IS TRUE ORDER BY id",
			Table: "t", Key: "id",
		},
	} {
		got, err := sqlparse.Paginator{}.Pageable(sql)
		if err != nil || got != want {
			t.Errorf("%q: got %+v, %v", sql, got, err)
		}
	}
}

func TestPageableRefusesAnythingElse(t *testing.T) {
	for _, sql := range []string{
		"SELECT id FROM users",
		"WITH gone AS (DELETE FROM users RETURNING *) SELECT id FROM users ORDER BY id",
		"SELECT id FROM users ORDER BY id; SELECT 1",
		"SELECT id FROM users ORDER BY id FOR UPDATE",
		"SELECT id FROM users ORDER BY id LIMIT 10",
		"SELECT id FROM users ORDER BY id OFFSET 2",
		"SELECT id FROM users ORDER BY id FETCH FIRST 2 ROWS ONLY",
		"SELECT DISTINCT id FROM users ORDER BY id",
		"SELECT id FROM users UNION SELECT id FROM admins ORDER BY id",
		"SELECT u.id FROM users u JOIN admins a ON a.id = u.id ORDER BY u.id",
		"SELECT id FROM users, admins ORDER BY id",
		"SELECT id FROM users ORDER BY id, name",
		"SELECT id FROM users ORDER BY lower(name)",
		"SELECT count(*) FROM users ORDER BY id",
		"SELECT id FROM users WHERE EXISTS (SELECT 1) ORDER BY id",
		"SELECT id FROM users WHERE random() > 0 ORDER BY id",
		"SELECT id FROM users WHERE id > '1'::int ORDER BY id",
		"SELECT id AS other FROM users ORDER BY id",
		"SELECT name FROM users ORDER BY id",
		"SELECT * FROM users ORDER BY 1",
		"SELECT u.* FROM users u ORDER BY u.id",
		"SELECT id FROM users ORDER BY id NULLS FIRST",
		"SELECT id FROM users ORDER BY id USING <",
		`SELECT id FROM users ORDER BY id COLLATE "C"`,
		"SELECT id FROM users AS u (k) ORDER BY id",
		"SELECT id FROM db.public.users ORDER BY id",
		"SELECT id FROM users u ORDER BY users.id",
		"SELECT id FROM public.users ORDER BY other.users.id",
		"SELECT id FROM users GROUP BY id ORDER BY id",
		"SELECT id FROM users ORDER BY id WINDOW w AS ()",
		"SELECT id FROM users WHERE id = $1 ORDER BY id",
		"SELECT id INTO x FROM users ORDER BY id",
		"SELECT id FROM (SELECT id FROM users) s ORDER BY id",
		"SELECT id FROM generate_series(1, 3) id ORDER BY id",
		"SELECT id FROM users TABLESAMPLE system (1) ORDER BY id",
		"SELECT id FROM users\x00 ORDER BY id",
		"VALUES (1) ORDER BY 1",
		"DELETE FROM users",
		"not sql",
		"",
	} {
		if p, err := (sqlparse.Paginator{}).Pageable(sql); err == nil {
			t.Errorf("%q was accepted: %+v", sql, p)
		}
	}
}

func TestPageAddsBoundsAsArguments(t *testing.T) {
	marker := "'; DROP TABLE items; -- $1 %s"
	for _, c := range []struct {
		pageable      app.Pageable
		limit, offset int
		after         *string
		sql           string
		args          []any
	}{
		{app.Pageable{SQL: "SELECT id FROM items ORDER BY id"}, 101, 0, nil, "SELECT id FROM items ORDER BY id LIMIT $1", []any{101}},
		{app.Pageable{SQL: "SELECT id FROM items ORDER BY id"}, 101, 200, nil, "SELECT id FROM items ORDER BY id LIMIT $1 OFFSET $2", []any{101, 200}},
		{
			app.Pageable{SQL: "SELECT id FROM items ORDER BY id"},
			10, 0, &marker,
			"SELECT id FROM items WHERE id OPERATOR(pg_catalog.>) $1 ORDER BY id LIMIT $2",
			[]any{marker, 10},
		},
		{
			app.Pageable{SQL: "SELECT id FROM items ORDER BY id DESC", Desc: true},
			2, 0, new("4"),
			"SELECT id FROM items WHERE id OPERATOR(pg_catalog.<) $1 ORDER BY id DESC LIMIT $2",
			[]any{"4", 2},
		},
		{
			app.Pageable{SQL: "SELECT id FROM items WHERE active = true OR id = 2 ORDER BY items.id"},
			10, 0, new("100"),
			"SELECT id FROM items WHERE (active = true OR id = 2) AND items.id OPERATOR(pg_catalog.>) $1 ORDER BY items.id LIMIT $2",
			[]any{"100", 10},
		},
		{
			app.Pageable{SQL: `SELECT "id; DROP TABLE items; --" FROM items WHERE label = '; -- $1 %s 50%' ORDER BY "id; DROP TABLE items; --"`},
			10, 0, new("bound"),
			`SELECT "id; DROP TABLE items; --" FROM items WHERE label = '; -- $1 %s 50%' AND "id; DROP TABLE items; --" OPERATOR(pg_catalog.>) $1 ` +
				`ORDER BY "id; DROP TABLE items; --" LIMIT $2`,
			[]any{"bound", 10},
		},
	} {
		sql, args, err := sqlparse.Paginator{}.Page(c.pageable, c.limit, c.offset, c.after)
		if err != nil || sql != c.sql || !reflect.DeepEqual(args, c.args) {
			t.Errorf("%q: got %q %v, %v", c.pageable.SQL, sql, args, err)
		}
		if tree, err := pg.Parse(sql, pg.ParseDefault); err != nil || len(tree.GetStmts()) != 1 {
			t.Errorf("%q does not parse as one statement: %v", sql, err)
		}
	}
}
