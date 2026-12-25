//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/app"
)

// coverageSetup ports the tables of test_index_analysis_coverage.py, with HypoPG.
const coverageSetup = withHypoPG + `;
CREATE SCHEMA sales;
CREATE SCHEMA "Odd""; Schema";
CREATE TABLE public.orders AS SELECT i AS id, i AS cust FROM generate_series(1, 20000) i;
CREATE TABLE sales.orders AS SELECT * FROM public.orders;
CREATE TABLE "Users" AS SELECT i AS "userId", i AS userid FROM generate_series(1, 20000) i;
CREATE TABLE items AS
  SELECT i AS "order", i AS email_id, i % 2 = 0 AS deleted, json_build_object('a', i) AS payload, point(i, i) AS place,
         i::text::xid AS txid
  FROM generate_series(1, 20000) i;
CREATE TABLE cities AS SELECT i AS id, i AS mayor FROM generate_series(1, 20000) i;
CREATE TABLE people AS SELECT i AS id, i AS zip, i AS city_id FROM generate_series(1, 20000) i;
CREATE TABLE tokens AS
  SELECT gen_random_uuid() AS id, 'O''Brien\' AS owner, timestamp '2024-01-01' + i * interval '1 hour' AS created_at
  FROM generate_series(1, 20000) i;
CREATE TABLE "Odd""; Schema"."it's; a\ ""table" AS SELECT i AS "x'); DROP TABLE items; --" FROM generate_series(1, 20000) i;
CREATE TABLE narrow AS SELECT i AS a, i AS b, i AS c, i AS d FROM generate_series(1, 200000) i;
CREATE MATERIALIZED VIEW mv AS SELECT i AS s FROM generate_series(1, 20000) i;
CREATE INDEX items_email_deleted ON items (email_id) WHERE deleted;
GRANT USAGE ON SCHEMA sales, "Odd""; Schema" TO ` + mcpRole + `;
GRANT SELECT ON ALL TABLES IN SCHEMA sales, "Odd""; Schema" TO ` + mcpRole + `;
GRANT SELECT ON public.orders, "Users", items, people, cities, tokens, narrow, mv TO ` + mcpRole + `;
ANALYZE`

// analyzeQueries analyzes queries in the one database of e.
func analyzeQueries(t *testing.T, e *app.Executor, budgetMB int, queries ...string) (app.IndexAnalysis, error) {
	t.Helper()
	got, err := e.Indexes(t.Context(), app.IndexRequest{Queries: queries, BudgetMB: budgetMB}, func(app.IndexAnalysis) int { return 0 })
	if err != nil {
		return app.IndexAnalysis{}, err
	}
	if len(got) != 1 {
		t.Fatalf("%d outcomes", len(got))
	}
	return got[0].Data, got[0].Err
}

// recommended writes each recommendation as table(column,...).
func recommended(a app.IndexAnalysis) []string {
	var found []string
	for _, r := range a.Recommendations {
		found = append(found, r.Table+"("+strings.Join(r.Columns, ",")+")")
	}
	return found
}

func hasRecommendation(a app.IndexAnalysis, table, column string) bool {
	return slices.ContainsFunc(a.Recommendations, func(r app.IndexRecommendation) bool {
		return r.Table == table && slices.Contains(r.Columns, column)
	})
}

// inBothModes runs fn with an analysis in restricted mode and one in unrestricted mode.
func inBothModes(t *testing.T, s *testServer, db string, fn func(t *testing.T, e *app.Executor)) {
	t.Helper()
	for _, restricted := range []bool{true, false} {
		t.Run("restricted="+strconv.FormatBool(restricted), func(t *testing.T) { fn(t, explainer(t, s, db, restricted)) })
	}
}

func TestIndexAnalysisCoverage(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, coverageSetup)
	admin := adminConn(t, s, db)
	inBothModes(t, s, db, func(t *testing.T, e *app.Executor) {
		for _, c := range []struct{ query, table, column string }{
			{"SELECT * FROM sales.orders WHERE cust = 5", "sales.orders", "cust"},
			{`SELECT * FROM "Users" WHERE "userId" = 5`, `"Users"`, `"userId"`},
			{`SELECT * FROM items WHERE "order" = 5`, "items", `"order"`},
			{"SELECT * FROM cities c JOIN people p ON p.city_id = c.id WHERE zip = 5", "people", "zip"},
			{"WITH x AS (SELECT * FROM people WHERE zip = 5) SELECT * FROM x WHERE city_id = 1", "people", "zip"},
			{"SELECT * FROM items WHERE email_id = 5", "items", "email_id"},
			{"SELECT zip AS zip FROM people WHERE zip = 5", "people", "zip"},
			{"SELECT id + 1 AS id FROM people WHERE zip = 5 ORDER BY id", "people", "zip"},
			{`SELECT * FROM "Odd""; Schema"."it's; a\ ""table" WHERE "x'); DROP TABLE items; --" = 5`, `"Odd""; Schema"."it's; a\ ""table"`, `"x'); DROP TABLE items; --"`},
			{"SELECT * FROM mv WHERE s = 5", "mv", "s"},
		} {
			a, err := analyzeQueries(t, e, 10000, c.query)
			if err != nil || !hasRecommendation(a, c.table, c.column) || len(a.Skipped) != 0 {
				t.Errorf("%s: %v, %+v, %v", c.query, recommended(a), a.Skipped, err)
				continue
			}
			// Every recommendation is SQL the database accepts as it is.
			tx, err := admin.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range a.Recommendations {
				if _, err := tx.Exec(t.Context(), r.Definition); err != nil {
					t.Errorf("%s: %v", r.Definition, err)
				}
			}
			_ = tx.Rollback(t.Context())
			x := a.Impact[0]
			if x.SQL != c.query || x.New >= x.Base || !strings.Contains(x.Before, "Seq Scan") || !strings.Contains(x.Diff, "PLAN CHANGES:") ||
				strings.HasPrefix(x.Before, "```") {
				t.Errorf("%s: impact %+v", c.query, x)
			}
		}

		// Each query on a narrow table gets its index (PR #88).
		a, err := analyzeQueries(t, e, 10000, "SELECT * FROM narrow WHERE a = 5", "SELECT * FROM narrow WHERE b = 5",
			"SELECT * FROM narrow WHERE c = 5", "SELECT * FROM narrow WHERE d = 5")
		if got := recommended(a); err != nil || !slices.Equal(got, []string{"narrow(a)", "narrow(b)", "narrow(c)", "narrow(d)"}) {
			t.Errorf("narrow: %v, %v", got, err)
		}

		a, err = analyzeQueries(t, e, 10000, "SELECT * FROM cities c JOIN people p ON p.city_id = c.id WHERE zip = 5")
		if err != nil || !hasRecommendation(a, "people", "zip") || hasRecommendation(a, "cities", "zip") {
			t.Errorf("a column without prefix went to a table without it: %v, %v", recommended(a), err)
		}
		a, err = analyzeQueries(t, e, 10000, "WITH x AS (SELECT * FROM people WHERE zip = 5) SELECT * FROM x WHERE city_id = 1")
		if err != nil || slices.ContainsFunc(a.Recommendations, func(r app.IndexRecommendation) bool { return r.Table != "people" }) {
			t.Errorf("CTE: %v, %v", recommended(a), err)
		}

		// A column without btree support does not stop the analysis, nor drops the other columns.
		for _, condition := range []string{"payload->>'a' = '5'", "place <@ box '((0,0),(1,1))'", "txid = '5'"} {
			a, err := analyzeQueries(t, e, 10000, "SELECT * FROM items WHERE "+condition, "SELECT * FROM people WHERE zip = 1",
				"SELECT * FROM people WHERE zip = 2", "SELECT * FROM people WHERE zip = 3")
			if got := recommended(a); err != nil || !slices.Equal(got, []string{"people(zip)"}) {
				t.Errorf("%s: %v, %v", condition, got, err)
			}
		}
		a, err = analyzeQueries(t, e, 10000, "SELECT * FROM items WHERE txid = '5' AND email_id = 5")
		if got := recommended(a); err != nil || !slices.Equal(got, []string{"items(email_id)"}) {
			t.Errorf("unusable column: %v, %v", got, err)
		}

		// Parameters, of the client or of pg_stat_statements, are planned with values. Every row has the same owner and
		// a created_at after the sampled value, so no index helps the third query.
		for _, c := range []struct {
			query string
			index bool
		}{
			{"SELECT * FROM tokens WHERE id = $1", true},
			{"SELECT * FROM tokens WHERE created_at BETWEEN $1 AND $2 AND id = $3", true},
			{"SELECT * FROM tokens WHERE owner = $1 AND created_at > $2 AND owner BETWEEN $3 AND $4", false},
			{`SELECT * FROM "tokens" WHERE "tokens"."id" = $1`, true},
		} {
			query := c.query
			a, err := analyzeQueries(t, e, 10000, query)
			if err != nil || len(a.Skipped) != 0 || c.index != slices.ContainsFunc(a.Recommendations, func(r app.IndexRecommendation) bool { return r.Table == "tokens" }) {
				t.Errorf("%s: %v, %+v, %v", query, recommended(a), a.Skipped, err)
			}
		}
		for _, c := range []struct{ query, column string }{
			{"SELECT * FROM people WHERE zip IN ($1, $2)", "zip"},
			{"SELECT * FROM people WHERE zip = ANY($1)", "zip"},
			{"SELECT * FROM people WHERE zip = ANY($1::int[])", "zip"},
			{"SELECT * FROM people WHERE zip BETWEEN $1::int AND $2::int", "zip"},
			{"SELECT t.id FROM tokens t JOIN people p ON t.owner = p.city_id::text WHERE p.id = $1", "id"},
		} {
			a, err := analyzeQueries(t, e, 10000, c.query)
			if err != nil || len(a.Skipped) != 0 || !hasRecommendation(a, "people", c.column) {
				t.Errorf("%s: %v, %+v, %v", c.query, recommended(a), a.Skipped, err)
			}
		}
		for _, condition := range []string{"id = ANY($1)", "id IN ($1, $2)", "owner = ANY($1)", "created_at = ANY($1)", "created_at IN ($1)"} {
			if a, err := analyzeQueries(t, e, 10000, "SELECT * FROM tokens WHERE "+condition); err != nil || len(a.Skipped) != 0 {
				t.Errorf("%s: %+v, %v", condition, a.Skipped, err)
			}
		}
	})

	// An index of another schema does not hide the recommendation; an existing index is not recommended again.
	execute(t, admin, "CREATE INDEX orders_cust ON sales.orders (cust)")
	inBothModes(t, s, db, func(t *testing.T, e *app.Executor) {
		a, err := analyzeQueries(t, e, 10000, "SELECT * FROM public.orders WHERE cust = 5")
		if err != nil || !hasRecommendation(a, "public.orders", "cust") {
			t.Errorf("other schema: %v, %v", recommended(a), err)
		}
		a, err = analyzeQueries(t, e, 10000, "SELECT * FROM sales.orders WHERE cust = 5")
		if err != nil || a.Recommendations != nil {
			t.Errorf("existing index: %v, %v", recommended(a), err)
		}
	})
}

func TestIndexAnalysisSkipsWhatCannotBePlanned(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, coverageSetup)
	inBothModes(t, s, db, func(t *testing.T, e *app.Executor) {
		bad := []string{"SELECT * FROM missing_table WHERE a = 1", "SELEC nope", "SELECT * FROM missing_table WHERE a = $1"}
		a, err := analyzeQueries(t, e, 10000, bad[0], "SELECT * FROM items WHERE email_id = 5", bad[1], bad[2])
		want := []app.Skipped{
			{Query: bad[1], Reason: "The SQL statement is not allowed."}, // refused by the parser before any database
			{Query: bad[0], Reason: "The database rejected the statement (SQLSTATE 42P01)."},
			{Query: bad[2], Reason: "The database rejected the statement (SQLSTATE 42P01)."},
		}
		if err != nil || !slices.Equal(recommended(a), []string{"items(email_id)"}) || !slices.Equal(a.Skipped, want) {
			t.Errorf("%v, %+v, %v", recommended(a), a.Skipped, err)
		}

		long := "SELECT * FROM missing_table WHERE a = '" + strings.Repeat("x", 500) + "'"
		a, err = analyzeQueries(t, e, 10000, "SELECT * FROM items WHERE email_id = 5", long)
		if err != nil || len(a.Skipped) != 1 || a.Skipped[0].Query != long[:200] {
			t.Errorf("%+v, %v", a.Skipped, err)
		}

		// 1,665 columns exceed the limit of a target list (54011): only that query is skipped.
		wide := "SELECT " + strings.Repeat("zip,", 1664) + "zip FROM people"
		a, err = analyzeQueries(t, e, 10000, wide, "SELECT * FROM people WHERE city_id = 5")
		if err != nil || !slices.Equal(recommended(a), []string{"people(city_id)"}) ||
			!slices.Equal(a.Skipped, []app.Skipped{{Query: wide[:200], Reason: "The database rejected the statement (SQLSTATE 54011)."}}) {
			t.Errorf("%v, %+v, %v", recommended(a), a.Skipped, err)
		}

		_, err = analyzeQueries(t, e, 10000, "SELECT * FROM missing_table WHERE a = 1")
		wantCode(t, err, "NO_ANALYZABLE_QUERIES")
		if err == nil || !strings.Contains(err.Error(), "42P01") || strings.Contains(err.Error(), "missing_table") {
			t.Errorf("error %v", err)
		}

		// The second statement never reaches the database.
		a, err = analyzeQueries(t, e, 10000, "SELECT * FROM items WHERE email_id = 5; DROP TABLE items", "SELECT * FROM items WHERE email_id = 5")
		if err != nil || len(a.Skipped) != 1 || a.Skipped[0].Reason != "The query has more than one statement." || countRows(t, s, db, "SELECT count(*) FROM items") != 20000 {
			t.Errorf("%+v, %v", a.Skipped, err)
		}
	})
	locking := "SELECT * FROM items WHERE email_id = 5 FOR UPDATE"
	a, err := analyzeQueries(t, explainer(t, s, db, true), 10000, "SELECT * FROM items WHERE email_id = 5", locking)
	if err != nil || len(a.Recommendations) != 1 || !slices.Equal(a.Skipped, []app.Skipped{{Query: locking, Reason: "The SQL statement is not allowed."}}) {
		t.Errorf("FOR UPDATE: %+v, %v", a.Skipped, err)
	}
}

func TestIndexAnalysisSizes(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, withHypoPG+`;
CREATE TABLE big AS SELECT i AS id, i AS code, repeat('x', 100) AS filler FROM generate_series(1, 200000) i;
CREATE TABLE fresh (a int);
CREATE TABLE wide (id int, p bytea, q bytea);
ALTER TABLE wide ALTER COLUMN p SET STORAGE PLAIN, ALTER COLUMN q SET STORAGE PLAIN;
INSERT INTO wide SELECT i, decode(repeat(lpad(to_hex(i), 4, '0'), 1600), 'hex'), NULL FROM generate_series(1, 50) i;
CREATE TABLE wide2 (LIKE wide);
ALTER TABLE wide2 ALTER COLUMN p SET STORAGE PLAIN, ALTER COLUMN q SET STORAGE PLAIN;
INSERT INTO wide2 SELECT i, decode(repeat(lpad(to_hex(i), 4, '0'), 750), 'hex'), NULL FROM generate_series(1, 50) i;
UPDATE wide2 SET q = p;
CREATE TABLE people AS SELECT i AS id, i AS city_id FROM generate_series(1, 20000) i;
GRANT SELECT ON big, fresh, wide, wide2, people TO `+mcpRole+`;
ANALYZE big; ANALYZE wide; ANALYZE wide2; ANALYZE people`)
	admin := adminConn(t, s, db)
	inBothModes(t, s, db, func(t *testing.T, e *app.Executor) {
		query := "SELECT * FROM big WHERE code = 5"
		if a, err := analyzeQueries(t, e, 1, query); err != nil || a.Recommendations != nil {
			t.Errorf("budget of 1 MB: %v, %v", recommended(a), err)
		}
		a, err := analyzeQueries(t, e, 100, query)
		if err != nil || len(a.Recommendations) != 1 {
			t.Fatalf("budget of 100 MB: %v, %v", recommended(a), err)
		}
		tx, err := admin.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		var real int64
		if _, err := tx.Exec(t.Context(), a.Recommendations[0].Definition); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(t.Context(), "SELECT pg_relation_size(indexrelid) FROM pg_index WHERE indrelid = 'big'::regclass").Scan(&real); err != nil {
			t.Fatal(err)
		}
		if size := a.Recommendations[0].Size; size < real/2 || size > real*2 {
			t.Errorf("estimated %d bytes, real %d", size, real)
		}
		_ = tx.Rollback(t.Context())

		// A table never analyzed has -1 rows, and its index no size.
		a, err = analyzeQueries(t, e, 10000, "SELECT * FROM fresh WHERE a = 5")
		if err != nil || !slices.Equal(recommended(a), []string{"fresh(a)"}) || a.Recommendations[0].Size != 0 {
			t.Errorf("fresh: %+v, %v", a.Recommendations, err)
		}

		// An index whose rows exceed the page limit is dropped, alone or as a combination.
		for _, condition := range []string{"wide WHERE p = '\\x00'", "wide2 WHERE p = '\\x00' AND q = '\\x00'"} {
			a, err := analyzeQueries(t, e, 10000, "SELECT id FROM "+condition, "SELECT * FROM people WHERE city_id = 5")
			if err != nil || !hasRecommendation(a, "people", "city_id") ||
				slices.ContainsFunc(a.Recommendations, func(r app.IndexRecommendation) bool { return r.Table == "wide" || len(r.Columns) > 1 }) {
				t.Errorf("%s: %v, %v", condition, recommended(a), err)
			}
		}
	})
}

func TestIndexAnalysisNeedsStatisticsAndHypoPG(t *testing.T) {
	s := startPostgres(t)
	never := newDatabase(t, s, withHypoPG+"; CREATE TABLE t (a int); GRANT SELECT ON t TO "+mcpRole)
	_, err := analyzeQueries(t, explainer(t, s, never, true), 10000, "SELECT * FROM t WHERE a = 1")
	wantCode(t, err, "STATISTICS_MISSING")
	without := newDatabase(t, s, hypopgSetup)
	_, err = analyzeQueries(t, explainer(t, s, without, true), 10000, "SELECT * FROM t WHERE a = 1")
	wantCode(t, err, "EXTENSION_NOT_INSTALLED")
}

// A value of pg_stats goes into the text that is planned only as a literal.
func TestIndexAnalysisStoredValueNeverRunsAsSQL(t *testing.T) {
	s := startPostgres(t)
	conditions := []string{
		"note LIKE '%(name = $1)%'",
		"note LIKE '%(name = $1)%' AND name = $1",
		"note LIKE '%(name = $2)%' AND name BETWEEN $1 AND $2",
		`note LIKE E'\'(name = $1)' AND name LIKE $1`,
		"note LIKE $q$(name = $1)$q$ AND lower(name) = $1 LIMIT $2",
		"note LIKE '%' /* (name = $1) */ AND name = $1 -- (name = $1)",
	}
	for _, stored := range []string{"; DROP TABLE victim; --", "'; DROP TABLE victim; --", `\'; DROP TABLE victim; --`, "*/ DROP TABLE victim; /*", "$1"} {
		db := newDatabase(t, s, withHypoPG+"; CREATE TABLE victim (id int); CREATE TABLE evil (id int, name text, note text); "+
			"INSERT INTO evil SELECT i, '"+strings.ReplaceAll(stored, "'", "''")+"', 'x' FROM generate_series(1, 100) i; ANALYZE evil; "+
			"ALTER TABLE victim OWNER TO "+mcpRole+"; ALTER TABLE evil OWNER TO "+mcpRole)
		inBothModes(t, s, db, func(t *testing.T, e *app.Executor) {
			for _, condition := range conditions {
				_, err := analyzeQueries(t, e, 10000, "SELECT id, name FROM evil WHERE "+condition)
				if err != nil && !strings.Contains(err.Error(), "NO_ANALYZABLE_QUERIES") {
					t.Errorf("%s: %v", condition, err)
				}
				if countRows(t, s, db, "SELECT count(*) FROM pg_class WHERE relname = 'victim'") != 1 {
					t.Fatalf("%q, %s: victim was dropped", stored, condition)
				}
			}
		})
	}
}

// indexesResult is the envelope of the index tools.
type indexesResult struct {
	Database  string
	OK        bool
	Truncated bool
	Error     struct{ Code, Message string }
	Data      struct {
		Summary *struct {
			TotalRecommendations int     `json:"total_recommendations"`
			ImprovementMultiple  float64 `json:"improvement_multiple"`
		}
		Recommendations []recommendationResult
		QueryImpact     []struct {
			Query string `json:"query"`
		} `json:"query_impact"`
		SkippedQueries []struct{ Query, Reason string } `json:"skipped_queries"`
		Trace          []string                         `json:"_trace"`
	}
}

type recommendationResult struct {
	Table      string   `json:"index_target_table"`
	Columns    []string `json:"index_target_columns"`
	Definition string   `json:"index_definition"`
}

func indexesOf(t *testing.T, session *mcp.ClientSession, params *mcp.CallToolParams) (string, []indexesResult) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	res, err := session.CallTool(ctx, params)
	if err != nil {
		t.Fatal(err)
	}
	raw := structured(t, res)
	var got struct{ Results []indexesResult }
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	return raw, got.Results
}

const statsSetupIndexes = withHypoPG + `; CREATE EXTENSION pg_stat_statements;
CREATE TABLE big AS SELECT i AS id, i % 100000 AS code, repeat('x', 100) AS filler FROM generate_series(1, 500000) i;
GRANT SELECT ON big TO ` + mcpRole + `; ANALYZE big`

// The workload of pg_stat_statements, with its parameters as each version writes them; in PostgreSQL 18, IN ($1 /*, ... */).
func TestWorkloadIndexesOfARealLoad(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, statsSetupIndexes)
	other := newDatabase(t, s, "CREATE TABLE t (a int); ANALYZE t")
	admin := adminConn(t, s, db)
	// Slow enough for the filter of the workload, at least 5 ms on average.
	execute(t, admin, "SET max_parallel_workers_per_gather = 0")
	execute(t, admin, "SELECT pg_stat_statements_reset()")
	// The third text is over the 1 MiB a client may send, and is left out.
	huge := "SELECT * /* " + strings.Repeat("x", 1<<20) + " */ FROM big WHERE filler = "
	for i := range 50 {
		execute(t, admin, "SELECT * FROM big WHERE code = "+strconv.Itoa(i))
		execute(t, admin, "SELECT * FROM big WHERE id IN (1, 2, 3, "+strconv.Itoa(i+10)+", 5)")
		execute(t, admin, huge+"'"+strconv.Itoa(i)+"'")
	}
	if n := countRows(t, s, db, "SELECT count(*) FROM pg_stat_statements WHERE octet_length(query) > 1048576 AND calls = 50"); n != 1 {
		t.Fatalf("%d huge statements", n)
	}
	for _, mode := range []string{"--access-mode=restricted", "--access-mode=unrestricted"} {
		session := startServer(t, discoverAll(s), mode).connect(t)
		raw, got := indexesOf(t, session, &mcp.CallToolParams{Name: "analyze_workload_indexes", Arguments: map[string]any{"databases": []string{db, other}}})
		if len(got) != 2 || !got[0].OK || got[0].Data.Summary == nil || len(got[0].Data.SkippedQueries) != 0 ||
			!slices.ContainsFunc(got[0].Data.Recommendations, func(r recommendationResult) bool {
				return r.Table == "big" && slices.Equal(r.Columns, []string{"code"})
			}) || len(got[0].Data.QueryImpact) != 2 || got[0].Truncated || got[1].OK || got[1].Error.Code != "EXTENSION_NOT_INSTALLED" {
			t.Errorf("%s: %.2000s", mode, raw)
		}
	}
	// Without pg_stat_statements, only the workload needs it.
	plain := newDatabase(t, s, hypopgSetup+"; "+withHypoPG)
	session := startServer(t, []string{"DATABASE_URI=" + s.mcpURI(plain, "sslmode=disable")}).connect(t)
	raw, got := indexesOf(t, session, &mcp.CallToolParams{Name: "analyze_workload_indexes"})
	if len(got) != 1 || got[0].Error.Code != "EXTENSION_NOT_INSTALLED" || !strings.Contains(got[0].Error.Message, "pg_stat_statements") {
		t.Errorf("%.600s", raw)
	}
}

func TestQueryIndexesOverMCP(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, hypopgSetup+"; "+withHypoPG)
	query := map[string]any{"queries": []string{"SELECT * FROM t WHERE a = 7", "UPDATE t SET a = 1"}}
	for _, trace := range []bool{false, true} {
		env := []string{"DATABASE_URI=" + s.mcpURI(db, "sslmode=disable"), "PGSCOPE_INCLUDE_TRACE=" + strconv.FormatBool(trace)}
		onBothTransports(t, env, func(t *testing.T, _ *process, session *mcp.ClientSession) {
			raw, got := indexesOf(t, session, &mcp.CallToolParams{Name: "analyze_query_indexes", Arguments: query})
			if len(got) != 1 || !got[0].OK || len(got[0].Data.Recommendations) != 1 || got[0].Data.Recommendations[0].Definition != "CREATE INDEX ON t USING btree (a)" ||
				len(got[0].Data.SkippedQueries) != 1 || (len(got[0].Data.Trace) > 0) != trace {
				t.Errorf("trace %v: %.1500s", trace, raw)
			}
		})
	}
}

// Over HTTP the answers are plain JSON, which leaves no stream for a notification: the call works all the same.
func TestQueryIndexesReportProgress(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, hypopgSetup+"; "+withHypoPG)
	var mu sync.Mutex
	var seen []mcp.ProgressNotificationParams
	opts := &mcp.ClientOptions{ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, *req.Params)
	}}
	env := []string{"DATABASE_URI=" + s.mcpURI(db, "sslmode=disable")}
	params := &mcp.CallToolParams{Name: "analyze_query_indexes", Arguments: map[string]any{"queries": []string{"SELECT * FROM t WHERE a = 7"}}}
	params.SetProgressToken("p1")

	addr := freeAddr(t)
	p := startServer(t, env, httpArgs(addr)...)
	p.waitStderr(t, "address="+addr)
	if raw, got := indexesOf(t, connectClientWith(t, &mcp.StreamableClientTransport{Endpoint: "http://" + addr + "/mcp"}, opts), params); len(got) != 1 || !got[0].OK {
		t.Fatalf("http: %.600s", raw)
	}

	p = startServer(t, env)
	if raw, got := indexesOf(t, connectClientWith(t, &mcp.IOTransport{Reader: p.stdout, Writer: p.stdin}, opts), params); len(got) != 1 || !got[0].OK {
		t.Fatalf("stdio: %.600s", raw)
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		mu.Lock()
		done := len(seen) > 0 && seen[len(seen)-1].Message == "Analysis complete"
		mu.Unlock()
		if done {
			break
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) < 3 || seen[0].Message != "Generating index candidates" || seen[len(seen)-1].Progress != 30 || seen[len(seen)-1].Total != 30 {
		t.Errorf("notifications %+v", seen)
	}
	for i := 1; i < len(seen); i++ {
		if seen[i].Progress < seen[i-1].Progress || seen[i].ProgressToken != "p1" {
			t.Errorf("notifications %+v", seen)
		}
	}
}
