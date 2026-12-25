//go:build integration

package integration

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/fault"
	"github.com/Diaszano/pgscope/internal/domain/plan"
)

// hypopgSetup has a table whose plan for a = $1 changes with an index on a. The role may read it.
const hypopgSetup = `CREATE TABLE t (id integer PRIMARY KEY, a integer, name text, v numeric, created timestamptz);
INSERT INTO t SELECT i, i % 5000, 'n' || i, i, now() FROM generate_series(1, 20000) AS i;
ANALYZE t;
GRANT SELECT, UPDATE ON t TO ` + mcpRole

// withHypoPG installs HypoPG, whose list of indexes only its owner may read by default.
const withHypoPG = "CREATE EXTENSION hypopg; GRANT SELECT ON hypopg_list_indexes TO " + mcpRole

const (
	readOnly     = "SELECT 1 FROM t WHERE a = 7"
	explainWhere = "EXPLAIN (FORMAT JSON) " + readOnly
	onA          = "CREATE INDEX ON t USING btree (a)"
)

// session runs fn in a read-only session of p.
func session(t *testing.T, p app.Pool, fn func(context.Context, app.Session) error) error {
	t.Helper()
	return p.WithSession(t.Context(), app.SessionOptions{ReadOnly: true, Timeout: time.Minute}, fn)
}

// planOf explains readOnly in s and returns the plan as text.
func planOf(ctx context.Context, s app.Session) (string, error) {
	page, err := s.Read(ctx, explainWhere, app.Bounds{Bytes: 1 << 20})
	if err != nil {
		return "", err
	}
	return string(page.Rows[0]), nil
}

// hypotheticalIndexes counts the hypothetical indexes the next session of p sees.
func hypotheticalIndexes(t *testing.T, p app.Pool, schema string) int64 {
	t.Helper()
	got, err := run(t.Context(), p, app.SessionOptions{ReadOnly: true}, "SELECT count(*) FROM "+schema+".hypopg_list_indexes")
	if err != nil {
		t.Fatal(err)
	}
	return got.Rows[0][0].(int64)
}

func TestHypotheticalIndexChangesThePlan(t *testing.T) {
	s := startPostgres(t)
	for _, c := range []struct{ name, extension, schema string }{
		{"public", withHypoPG, "public"},
		{"outside search_path", "CREATE SCHEMA ext; GRANT USAGE ON SCHEMA ext TO " + mcpRole + "; CREATE EXTENSION hypopg SCHEMA ext; " +
			"GRANT SELECT ON ext.hypopg_list_indexes TO " + mcpRole, "ext"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := openPool(t, s, newDatabase(t, s, hypopgSetup+"; "+c.extension))
			var with, without string
			err := session(t, p, func(ctx context.Context, s app.Session) (err error) {
				if without, err = planOf(ctx, s); err != nil {
					return err
				}
				return s.WithIndexes(ctx, []string{onA}, func(ctx context.Context) (err error) {
					with, err = planOf(ctx, s)
					return err
				})
			})
			if err != nil || !strings.Contains(without, "Seq Scan") || !strings.Contains(with, "btree_t_a") {
				t.Errorf("without %.200s, with %.400s, %v", without, with, err)
			}
			if n := hypotheticalIndexes(t, p, c.schema); n != 0 {
				t.Errorf("%d indexes left", n)
			}
		})
	}
}

func TestHypotheticalIndexesAreGoneAfterAFailure(t *testing.T) {
	s := startPostgres(t)
	p := openPool(t, s, newDatabase(t, s, hypopgSetup+"; "+withHypoPG))
	failure := errors.New("explain failed")
	for _, c := range []struct {
		name string
		opts app.SessionOptions
		fn   func(ctx context.Context, s app.Session, cancel context.CancelFunc) error
		want func(error) bool
	}{
		{"error", app.SessionOptions{ReadOnly: true}, func(ctx context.Context, s app.Session, _ context.CancelFunc) error {
			_, err := s.Query(ctx, "SELECT 1 / 0")
			return errors.Join(failure, err)
		}, func(err error) bool { return errors.Is(err, failure) }},
		{"cancel", app.SessionOptions{ReadOnly: true}, func(ctx context.Context, s app.Session, cancel context.CancelFunc) error {
			cancel()
			_, err := s.Query(ctx, "SELECT 1")
			return err
		}, func(err error) bool { return errors.Is(err, context.Canceled) }},
		{"deadline", app.SessionOptions{ReadOnly: true, Timeout: time.Second}, func(ctx context.Context, s app.Session, _ context.CancelFunc) error {
			_, err := s.Query(ctx, "SELECT pg_sleep(60)")
			return err
		}, func(err error) bool {
			f, ok := errors.AsType[*fault.Error](err)
			return ok && f.Code == "QUERY_TIMEOUT"
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			created, after := false, any(nil)
			err := p.WithSession(ctx, c.opts, func(ctx context.Context, s app.Session) error {
				err := s.WithIndexes(ctx, []string{onA, "CREATE INDEX ON t USING btree (name)"}, func(ctx context.Context) error {
					got, err := s.Query(ctx, "SELECT count(*) FROM hypopg_list_indexes")
					created = err == nil && got.Rows[0][0] == int64(2)
					return c.fn(ctx, s, cancel)
				})
				if ctx.Err() == nil { // the session goes on, without the indexes
					got, _ := s.Query(ctx, "SELECT count(*) FROM hypopg_list_indexes")
					after = got.Rows[0][0]
				}
				return err
			})
			if !created || !c.want(err) || (c.name == "error" && after != int64(0)) {
				t.Errorf("created %v, error %v, then %v indexes", created, err, after)
			}
			if n := hypotheticalIndexes(t, p, "public"); n != 0 {
				t.Errorf("%d indexes left", n)
			}
		})
	}
}

func TestWithIndexesWithoutHypoPG(t *testing.T) {
	s := startPostgres(t)
	p := openPool(t, s, newDatabase(t, s, hypopgSetup))
	ran := false
	err := session(t, p, func(ctx context.Context, s app.Session) error {
		return s.WithIndexes(ctx, []string{onA}, func(context.Context) error { ran = true; return nil })
	})
	wantCode(t, err, "EXTENSION_NOT_INSTALLED")
	if ran {
		t.Error("fn ran")
	}
}

func TestDescribeNamesTheTypesWithoutRunning(t *testing.T) {
	s := startPostgres(t)
	p := openPool(t, s, newDatabase(t, s, hypopgSetup))
	for _, c := range []struct {
		sql  string
		want []string
	}{
		{"SELECT * FROM t WHERE lower(name) = $1 AND id > $2 AND a IN ($3, $5) LIMIT $4", []string{"text", "int4", "int4", "int8", "int4"}},
		{"SELECT * FROM t WHERE a BETWEEN $1 AND $2", []string{"int4", "int4"}},
		{"SELECT $1", []string{"text"}},
		{"UPDATE t SET v = $1 WHERE id = 1", []string{"numeric"}},
	} {
		var got []string
		err := session(t, p, func(ctx context.Context, s app.Session) (err error) {
			got, err = s.Describe(ctx, c.sql)
			return err
		})
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, %v", c.sql, got, err)
		}
	}
	err := session(t, p, func(ctx context.Context, s app.Session) error {
		_, err := s.Describe(ctx, "SELECT * FROM t WHERE created > now() - $1")
		return err
	})
	wantCode(t, err, "SQL_ERROR")
}

func TestColumnStatsKeepCommasAndQuotes(t *testing.T) {
	s := startPostgres(t)
	p := openPool(t, s, newDatabase(t, s, `CREATE TABLE "Odd" ("Name" text, n numeric);
INSERT INTO "Odd" SELECT (ARRAY['a,b', 'x"y', 'it''s', '{c}'])[1 + i % 4], i % 3 FROM generate_series(1, 400) AS i;
ANALYZE "Odd"; GRANT SELECT ON "Odd" TO `+mcpRole))
	var got, numeric, missing *plan.ColumnStats
	err := session(t, p, func(ctx context.Context, s app.Session) (err error) {
		if got, err = s.ColumnStats(ctx, `"Odd"`, `"Name"`); err != nil {
			return err
		}
		if numeric, err = s.ColumnStats(ctx, `"public"."Odd"`, `"n"`); err != nil {
			return err
		}
		missing, err = s.ColumnStats(ctx, `"Odd"`, `"none"`)
		return err
	})
	if err != nil || got == nil || numeric == nil || missing != nil {
		t.Fatalf("%v, %v, %v, %v", got, numeric, missing, err)
	}
	var common []string
	for _, v := range got.CommonValues {
		common = append(common, *v)
	}
	slices.Sort(common)
	if want := []string{"a,b", "it's", `x"y`, "{c}"}; got.DataType != "text" || !slices.Equal(common, want) || len(got.CommonFreqs) != 4 {
		t.Errorf("stats = %s %q %v", got.DataType, common, got.CommonFreqs)
	}
	if numeric.DataType != "numeric" || len(numeric.CommonValues) != 3 {
		t.Errorf("numeric stats = %+v", numeric)
	}
}
