//go:build integration

package integration

import (
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/Diaszano/pgscope/internal/adapters/postgres"
	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/indexing"
	"github.com/Diaszano/pgscope/internal/domain/plan"
)

// indexCatalogSetup has every kind of relation and index the analysis meets. other."Orders" is never analyzed,
// hidden is a schema without USAGE, and the role reads only the column a of cp.
const indexCatalogSetup = `CREATE DOMAIN longtext AS text;
CREATE TABLE "Orders" (id integer PRIMARY KEY, "userId" integer, code varchar(50), title varchar(200), body text,
  note longtext, total numeric);
INSERT INTO "Orders" SELECT i, i % 50, 'c' || i % 7, 't' || i, 'b' || i, 'n' || i, i FROM generate_series(1, 1000) AS i;
CREATE INDEX ON "Orders" ("userId", code) INCLUDE (total);
CREATE INDEX ON "Orders" USING hash (code);
CREATE INDEX ON "Orders" (total) WHERE total > 0;
CREATE INDEX ON "Orders" (lower(body));
CREATE SCHEMA other;
CREATE TABLE other."Orders" (id integer, "userId" integer);
CREATE INDEX ON other."Orders" ("userId", id);
CREATE SCHEMA hidden;
CREATE TABLE hidden.t (a integer);
CREATE TABLE cp (a integer, secret integer);
CREATE INDEX ON cp (a);
CREATE INDEX ON cp (secret);
CREATE INDEX ON cp (a, secret);
CREATE VIEW v AS SELECT * FROM "Orders";
CREATE MATERIALIZED VIEW mv AS SELECT id, code FROM "Orders";
CREATE TABLE pt (k integer, v text) PARTITION BY RANGE (k);
CREATE TABLE pt1 PARTITION OF pt FOR VALUES FROM (0) TO (1000);
INSERT INTO pt SELECT i, 'v' FROM generate_series(0, 999) AS i;
ANALYZE "Orders"; ANALYZE mv; ANALYZE pt;
GRANT USAGE ON SCHEMA other TO ` + mcpRole + `;
GRANT SELECT ON ALL TABLES IN SCHEMA public, other TO ` + mcpRole + `;
REVOKE SELECT ON cp FROM ` + mcpRole + `;
GRANT SELECT (a) ON cp TO ` + mcpRole

func TestIndexCatalogOfEachRelation(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, indexCatalogSetup)
	// A unique index that fails to build CONCURRENTLY stays behind, invalid.
	if _, err := adminConn(t, s, db).Exec(t.Context(), `CREATE UNIQUE INDEX CONCURRENTLY ON "Orders" (code)`); err == nil {
		t.Fatal("the invalid index was built")
	}
	p := openPool(t, s, db)
	r := postgres.Indexes{}
	got := map[string]*indexing.Table{}
	var stats, hiddenStats *plan.ColumnStats
	var analyzed bool
	err := session(t, p, func(ctx context.Context, s app.Session) (err error) {
		// First, so that the rest runs in the same transaction after the refusal.
		if got["hidden.t"], err = r.Table(ctx, s, "hidden.t", []string{"a"}); err != nil {
			return err
		}
		if hiddenStats, err = s.ColumnStats(ctx, "hidden.t", "a"); err != nil {
			return err
		}
		for name, columns := range map[string][]string{
			"cp":                {"a", "secret"},
			`"Orders"`:          {`"userId"`, "code", "title", "body", "note", "total", "missing"},
			`other."Orders"`:    {`"userId"`},
			`"public"."Orders"`: {"id"},
			"v":                 {"id"},
			"mv":                {"code"},
			"pt":                {"k"},
			"none":              {"a"},
		} {
			if got[name], err = r.Table(ctx, s, name, columns); err != nil {
				return err
			}
		}
		if stats, err = s.ColumnStats(ctx, "mv", "code"); err != nil {
			return err
		}
		analyzed, err = r.Analyzed(ctx, s)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	orders := got[`"Orders"`]
	if orders == nil || orders.Size <= 0 || orders.Rows != 1000 {
		t.Fatalf("Orders: %+v", orders)
	}
	wantColumns := map[string]indexing.Column{
		`"userId"`: {Width: 4, Measured: true}, "code": {Width: 3, Measured: true}, "title": {Width: 5, Measured: true, Text: true},
		"body": {Width: 5, Measured: true, Text: true}, "note": {Width: 5, Measured: true, Text: true}, "total": {Width: 4, Measured: true},
	}
	for name, c := range orders.Columns { // widths vary with the data; only their presence counts
		if c.Width <= 0 {
			t.Errorf("%s: width %d", name, c.Width)
		}
		c.Width = wantColumns[name].Width
		orders.Columns[name] = c
	}
	if !reflect.DeepEqual(orders.Columns, wantColumns) {
		t.Errorf("columns %+v", orders.Columns)
	}
	// Without the partial, the expression and the invalid indexes, and without the INCLUDE column; by index name.
	wantExisting := []indexing.Existing{
		{Method: "hash", Columns: []string{"code"}},
		{Method: "btree", Columns: []string{"id"}},
		{Method: "btree", Columns: []string{`"userId"`, "code"}},
	}
	if !reflect.DeepEqual(orders.Existing, wantExisting) {
		t.Errorf("existing %+v", orders.Existing)
	}
	if o := got[`"public"."Orders"`]; o == nil || len(o.Existing) != 3 || o.Columns["id"] != (indexing.Column{Width: 4, Measured: true}) {
		t.Errorf("public.Orders: %+v", o)
	}
	// Another schema, never analyzed, with its own index on a column of the same name.
	other := got[`other."Orders"`]
	if other == nil || other.Rows != -1 || other.Columns[`"userId"`] != (indexing.Column{}) || len(other.Columns) != 1 ||
		!reflect.DeepEqual(other.Existing, []indexing.Existing{{Method: "btree", Columns: []string{`"userId"`, "id"}}}) {
		t.Errorf("other.Orders: %+v", other)
	}
	if got["v"] != nil || got["none"] != nil || got["hidden.t"] != nil || hiddenStats != nil {
		t.Errorf("view %+v, missing %+v, without USAGE %+v %+v", got["v"], got["none"], got["hidden.t"], hiddenStats)
	}
	// An index with a column the role cannot read is not shown, nor is the column.
	if cp := got["cp"]; cp == nil || len(cp.Columns) != 1 || !reflect.DeepEqual(cp.Existing, []indexing.Existing{{Method: "btree", Columns: []string{"a"}}}) {
		t.Errorf("cp: %+v", cp)
	}
	if mv := got["mv"]; mv == nil || mv.Rows != 1000 || !mv.Columns["code"].Measured {
		t.Errorf("materialized view: %+v", mv)
	}
	// The parent of partitions has no size of its own, and the statistics of them all.
	if pt := got["pt"]; pt == nil || pt.Size != 0 || pt.Rows != 1000 || !pt.Columns["k"].Measured {
		t.Errorf("partitioned: %+v", pt)
	}
	if stats == nil || stats.DataType != "character varying" || len(stats.CommonValues) != 7 {
		t.Errorf("stats of mv: %+v", stats)
	}
	if !analyzed {
		t.Error("not analyzed")
	}
}

func TestIndexCatalogOfANeverAnalyzedDatabase(t *testing.T) {
	s := startPostgres(t)
	p := openPool(t, s, newDatabase(t, s, "CREATE TABLE never (a integer); GRANT SELECT ON never TO "+mcpRole))
	var analyzed bool
	err := session(t, p, func(ctx context.Context, s app.Session) (err error) {
		analyzed, err = postgres.Indexes{}.Analyzed(ctx, s)
		return err
	})
	if err != nil || analyzed {
		t.Errorf("%v, %v", analyzed, err)
	}
}

func TestIndexStatementsOfTheCurrentDatabase(t *testing.T) {
	s := startPostgres(t)
	// Outside the search_path of the role, which needs only USAGE on the schema.
	setup := "CREATE SCHEMA stats; CREATE EXTENSION pg_stat_statements SCHEMA stats; GRANT USAGE ON SCHEMA stats TO " + mcpRole
	db, otherDB := newDatabase(t, s, setup), newDatabase(t, s, setup)
	for _, name := range []string{db, otherDB} {
		conn := adminConn(t, s, name)
		for range 50 {
			execute(t, conn, "SELECT pg_sleep(0.006)")
			execute(t, conn, "SELECT 1") // too fast
		}
	}
	execute(t, adminConn(t, s, db), "SELECT pg_sleep(0.006) AS rare") // too few calls
	var got []app.Statement
	err := session(t, openPool(t, s, db), func(ctx context.Context, s app.Session) (err error) {
		got, err = postgres.Indexes{}.Statements(ctx, s)
		return err
	})
	if err != nil || len(got) != 1 || !strings.Contains(got[0].SQL, "pg_sleep") || strings.Contains(got[0].SQL, "rare") || got[0].Weight < 250 {
		t.Errorf("%+v, %v", got, err)
	}
	err = session(t, openPool(t, s, newDatabase(t, s, "")), func(ctx context.Context, s app.Session) error {
		_, err := postgres.Indexes{}.Statements(ctx, s)
		return err
	})
	wantCode(t, err, "EXTENSION_NOT_INSTALLED")
}

func TestIndexStatementsWithoutThePreloadedLibrary(t *testing.T) {
	s := startPlainPostgres(t)
	execute(t, adminConn(t, s, "postgres"), "CREATE EXTENSION pg_stat_statements")
	p, err := newConnector(t, s.uri("postgres", s.adminPassword, "postgres", "sslmode=disable"), 1, slog.New(slog.DiscardHandler)).Open(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	err = session(t, p, func(ctx context.Context, s app.Session) error {
		_, err := postgres.Indexes{}.Statements(ctx, s)
		return err
	})
	wantCode(t, err, "EXTENSION_NOT_INSTALLED")
}

// A role without pg_read_all_stats sees the statements of the others as <insufficient privilege>, which are no workload.
func TestIndexStatementsOfOtherRolesAreLeftOut(t *testing.T) {
	s := startPostgres(t)
	role, password := "it_nostats_"+randomHex()[:8], randomHex()
	admin := adminConn(t, s, "postgres")
	execute(t, admin, "CREATE ROLE "+role+" LOGIN PASSWORD '"+password+"'")
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP ROLE "+role) }) // after the database is gone
	db := newDatabase(t, s, "CREATE EXTENSION pg_stat_statements")
	for range 50 {
		execute(t, adminConn(t, s, db), "SELECT pg_sleep(0.006), 'admin'")
	}
	p, err := newConnector(t, s.uri(role, password, db, "sslmode=disable"), 1, slog.New(slog.DiscardHandler)).Open(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	var got []app.Statement
	err = session(t, p, func(ctx context.Context, s app.Session) (err error) {
		for range 50 {
			if _, err = s.Query(ctx, "SELECT pg_sleep(0.006)"); err != nil {
				return err
			}
		}
		got, err = postgres.Indexes{}.Statements(ctx, s)
		return err
	})
	if err != nil || len(got) != 1 || !strings.Contains(got[0].SQL, "pg_sleep") || strings.Contains(got[0].SQL, "admin") {
		t.Errorf("%+v, %v", got, err)
	}
}
