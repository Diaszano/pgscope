package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/access"
	"github.com/Diaszano/pgscope/internal/domain/fault"
	"github.com/Diaszano/pgscope/internal/domain/plan"
)

const planRow = `{"QUERY PLAN":[{"Plan":{"Node Type":"Seq Scan","Relation Name":"t","Startup Cost":0.00,"Total Cost":35.50,"Plan Rows":2550,"Plan Width":4}}]}`

// explainDatabase is the Discoverer, Connector, Pool and Session of Explain, and records what reaches it.
type explainDatabase struct {
	version int32
	row     string // of every EXPLAIN; planRow when empty

	mu        sync.Mutex
	opened    int
	sessions  []app.SessionOptions
	untrusted []access.Names
	explained []string // the EXPLAIN of Read, or of Script after "script:"
	indexes   [][]string
}

type explainSession struct {
	app.Session
	d *explainDatabase
}

func (d *explainDatabase) Discover(context.Context) ([]string, error) {
	return []string{"main", "other"}, nil
}

func (d *explainDatabase) Open(context.Context, string) (app.Pool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.opened++
	return explainPool{d}, nil
}

type explainPool struct{ d *explainDatabase }

func (explainPool) Close() {}

func (p explainPool) WithSession(ctx context.Context, o app.SessionOptions, fn func(context.Context, app.Session) error) error {
	p.d.record(func() { p.d.sessions = append(p.d.sessions, o) })
	return fn(ctx, explainSession{d: p.d})
}

func (p explainPool) Script(_ context.Context, sql string, b app.Bounds) (app.Execution, error) {
	p.d.record(func() { p.d.explained = append(p.d.explained, "script:"+sql) })
	x := app.Execution{Page: app.Page{Columns: []string{"QUERY PLAN"}, Rows: []json.RawMessage{p.d.planRow()}}, Command: "EXPLAIN"}
	if app.Cost(p.d.planRow()) > b.Bytes { // as the pool does: the statement ran, the row is dropped
		x.Rows, x.Limit = nil, "max_result_bytes"
	}
	return x, nil
}

func (d *explainDatabase) record(fn func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	fn()
}

func (d *explainDatabase) planRow() json.RawMessage {
	if d.row != "" {
		return json.RawMessage(d.row)
	}
	return json.RawMessage(planRow)
}

func (s explainSession) Query(context.Context, string, ...any) (app.Result, error) {
	return app.Result{Rows: [][]any{{s.d.version}}}, nil
}

func (s explainSession) Savepoint(_ context.Context, fn func() error) error { return fn() }

func (s explainSession) Describe(context.Context, string) ([]string, error) {
	return []string{"int4"}, nil
}

func (s explainSession) ColumnStats(context.Context, string, string) (*plan.ColumnStats, error) {
	return nil, nil
}

func (s explainSession) Untrusted(_ context.Context, n access.Names, _, _ []string) (bool, error) {
	s.d.record(func() { s.d.untrusted = append(s.d.untrusted, n) })
	return false, nil
}

func (s explainSession) Read(_ context.Context, sql string, b app.Bounds) (app.Page, error) {
	s.d.record(func() { s.d.explained = append(s.d.explained, sql) })
	if app.Cost(s.d.planRow()) > b.Bytes {
		return app.Page{}, app.ErrResultTooLarge()
	}
	return app.Page{Columns: []string{"QUERY PLAN"}, Rows: []json.RawMessage{s.d.planRow()}}, nil
}

func (s explainSession) ReadSimple(ctx context.Context, sql string, b app.Bounds) (app.Page, error) {
	return s.Read(ctx, "simple:"+sql, b)
}

func (s explainSession) WithIndexes(ctx context.Context, definitions []string, fn func(context.Context) error) error {
	s.d.record(func() { s.d.indexes = append(s.d.indexes, definitions) })
	return fn(ctx)
}

// inspectStatements reads the kind of each statement from its first word, and an EXPLAIN as one statement.
func inspectStatements(sql string) (access.Facts, error) {
	var f access.Facts
	for _, statement := range strings.Split(strings.TrimSuffix(sql, ";"), ";") {
		kind := map[string]string{"SELECT": "SelectStmt", "EXPLAIN": "ExplainStmt", "DELETE": "DeleteStmt"}[strings.Fields(statement)[0]]
		f.Statements, f.Nodes = append(f.Statements, kind), append(f.Nodes, kind)
		if kind == "ExplainStmt" {
			break
		}
	}
	f.Names.Functions = []string{"from_sql"}
	return f, nil
}

func newExplainer(t *testing.T, d *explainDatabase, restricted bool, maxBytes int) *app.Executor {
	t.Helper()
	directory := app.NewDirectory(app.DirectoryConfig{AutoDiscover: true, Default: "main", TTL: time.Minute}, d, time.Now)
	pools := app.NewPools(app.PoolsConfig{MaxPools: 2, Idle: time.Minute}, directory, d, time.Now)
	t.Cleanup(func() { pools.Close(context.Background()) })
	return app.NewExecutor(pools, app.ExecutorConfig{Restricted: restricted, MaxResultBytes: maxBytes}, inspectStatements, acceptScript,
		pagePaginator{}, textBinder{}, nil)
}

var onA = []app.HypotheticalIndex{{Table: "t", Columns: []string{"a"}}}

func TestExplainPaths(t *testing.T) {
	readOnly := app.SessionOptions{ReadOnly: true, Timeout: 30 * time.Second}
	ownPath := app.SessionOptions{Timeout: 30 * time.Second}
	indexNames := access.Names{Functions: []string{"hypopg_create_index"}}
	for _, c := range []struct {
		name       string
		restricted bool
		r          app.ExplainRequest
		sessions   []app.SessionOptions
		untrusted  []access.Names
		explained  []string
		indexes    [][]string
	}{
		{
			"restricted", true,
			app.ExplainRequest{SQL: "SELECT * FROM t WHERE a = $1"},
			[]app.SessionOptions{readOnly},
			[]access.Names{{Functions: []string{"from_sql"}}},
			[]string{"EXPLAIN (FORMAT JSON) SELECT * FROM t WHERE a = 41"},
			nil,
		},
		{
			"restricted with an index", true,
			app.ExplainRequest{SQL: "SELECT * FROM t", Indexes: onA},
			[]app.SessionOptions{readOnly},
			[]access.Names{{Functions: []string{"from_sql"}}, indexNames},
			[]string{"EXPLAIN (FORMAT JSON, COSTS TRUE) SELECT * FROM t"},
			[][]string{{"CREATE INDEX ON t USING btree (a)"}},
		},
		{
			"two databases", false,
			app.ExplainRequest{SQL: "SELECT 1", Databases: []string{"main", "other"}},
			[]app.SessionOptions{readOnly, readOnly},
			[]access.Names{{Functions: []string{"from_sql"}}, {Functions: []string{"from_sql"}}},
			[]string{"EXPLAIN (FORMAT JSON) SELECT 1", "EXPLAIN (FORMAT JSON) SELECT 1"},
			nil,
		},
		{
			"one database", false,
			app.ExplainRequest{SQL: "DELETE FROM t WHERE a = $1", Indexes: onA},
			[]app.SessionOptions{ownPath},
			nil,
			[]string{"EXPLAIN (FORMAT JSON, COSTS TRUE) DELETE FROM t WHERE a = 41"},
			[][]string{{"CREATE INDEX ON t USING btree (a)"}},
		},
		{
			"analyze", false,
			app.ExplainRequest{SQL: "DELETE FROM t WHERE a = $1", Analyze: true},
			[]app.SessionOptions{ownPath},
			nil,
			[]string{"script:EXPLAIN (FORMAT JSON, ANALYZE) DELETE FROM t WHERE a = 41"},
			nil,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := &explainDatabase{version: 150000}
			got, err := newExplainer(t, d, c.restricted, 100_000).Explain(t.Context(), c.r)
			if err != nil || len(got) != len(c.explained) {
				t.Fatalf("%+v, %v", got, err)
			}
			for _, o := range got {
				if o.Err != nil || !strings.HasPrefix(string(o.Data.Plan), `{"Plan":{"Node Type":"Seq Scan"`) || o.Data.Text != "→ Seq Scan (Cost: 0.00..35.50) on t [Rows: 2550]" {
					t.Errorf("outcome %+v", o)
				}
			}
			slices.Sort(d.explained)
			if !slices.Equal(d.sessions, c.sessions) || !slices.EqualFunc(d.untrusted, c.untrusted, namesEqual) ||
				!slices.Equal(d.explained, c.explained) || !slices.EqualFunc(d.indexes, c.indexes, slices.Equal) {
				t.Errorf("sessions %+v, untrusted %+v, explained %q, indexes %q", d.sessions, d.untrusted, d.explained, d.indexes)
			}
		})
	}
}

func namesEqual(a, b access.Names) bool { return slices.Equal(a.Functions, b.Functions) }

func TestExplainUsesTheGenericPlanFrom16WithoutAnalyze(t *testing.T) {
	for _, c := range []struct {
		version int32
		analyze bool
		want    string
	}{
		{150000, false, "EXPLAIN (FORMAT JSON) SELECT * FROM t WHERE a = 41 AND d > now() - interval '2 days'"},
		{160000, false, "simple:EXPLAIN (FORMAT JSON, GENERIC_PLAN) SELECT * FROM t WHERE a = $1 AND d > now() - interval '2 days'"},
		{180000, true, "script:EXPLAIN (FORMAT JSON, ANALYZE) SELECT * FROM t WHERE a = 41 AND d > now() - interval '2 days'"},
	} {
		d := &explainDatabase{version: c.version}
		r := app.ExplainRequest{SQL: "SELECT * FROM t WHERE a = $1 AND d > now() - interval $2", Analyze: c.analyze}
		if _, err := newExplainer(t, d, false, 100_000).Explain(t.Context(), r); err != nil || !slices.Equal(d.explained, []string{c.want}) {
			t.Errorf("%d, analyze %v: %q, %v", c.version, c.analyze, d.explained, err)
		}
	}
}

func TestExplainRefusesBeforeAnyDatabase(t *testing.T) {
	publicIndex := []app.HypotheticalIndex{{Table: "t", Columns: []string{"public.f(a)"}}}
	for _, c := range []struct {
		name       string
		restricted bool
		r          app.ExplainRequest
		code, msg  string
	}{
		{
			"two statements", true,
			app.ExplainRequest{SQL: "SELECT 1; DELETE FROM t", Analyze: true, Indexes: onA},
			"SQL_VALIDATION_FAILED", "explain_query takes a single SQL statement.",
		},
		{
			"analyze with an index", true,
			app.ExplainRequest{SQL: "SELECT 1", Analyze: true, Indexes: onA},
			"INVALID_ARGUMENT", "Cannot use analyze and hypothetical indexes together.",
		},
		{
			"analyze in two databases", false,
			app.ExplainRequest{SQL: "SELECT 1", Analyze: true, Databases: []string{"main", "other"}},
			"INVALID_ARGUMENT", "analyze runs the statement, so it takes a single database.",
		},
		{"analyze in restricted mode", true, app.ExplainRequest{SQL: "SELECT 1", Analyze: true}, "SQL_VALIDATION_FAILED", "The SQL statement is not allowed."},
		{"restricted delete", true, app.ExplainRequest{SQL: "DELETE FROM t"}, "SQL_VALIDATION_FAILED", "The SQL statement is not allowed."},
		{
			"delete in two databases", false,
			app.ExplainRequest{SQL: "DELETE FROM t", Databases: []string{"main", "other"}},
			"SQL_VALIDATION_FAILED", "The SQL statement is not allowed.",
		},
		{
			"function of public in an index", true,
			app.ExplainRequest{SQL: "SELECT 1", Indexes: publicIndex},
			"SQL_VALIDATION_FAILED", "The SQL statement is not allowed.",
		},
		{
			"invalid index", false,
			app.ExplainRequest{SQL: "SELECT 1", Indexes: []app.HypotheticalIndex{{Table: "t"}}},
			"INVALID_ARGUMENT", "Each hypothetical index must be a single CREATE INDEX definition.",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := &explainDatabase{}
			_, err := newExplainer(t, d, c.restricted, 100_000).Explain(t.Context(), c.r)
			wantRefusal(t, err, c.code, c.msg)
			if d.opened != 0 {
				t.Errorf("a database was opened")
			}
		})
	}
	// Only the trusted paths check the index: in one database, unrestricted, the client may call anything.
	if _, err := newExplainer(t, &explainDatabase{}, false, 100_000).Explain(t.Context(), app.ExplainRequest{SQL: "SELECT 1", Indexes: publicIndex}); err != nil {
		t.Errorf("unrestricted: %v", err)
	}
}

// longPlan costs about 4400 bytes, its row about 4550, and the plan with its text about 8500.
var longPlan = `{"Plan":{"Node Type":"Seq Scan","Relation Name":"` + longName + `","Startup Cost":0.00,"Total Cost":35.50,"Plan Rows":2550,"Plan Width":4}}`

var longName = strings.Repeat("t", 2000)

func TestExplainTooLarge(t *testing.T) {
	d := &explainDatabase{row: `{"QUERY PLAN":[` + longPlan + `]}`}
	for _, share := range []int{4000, 6000} { // Read refuses the row in the first; the plan and its text do not fit in the second
		got, err := newExplainer(t, d, false, 1024+share).Explain(t.Context(), app.ExplainRequest{SQL: "SELECT 1"})
		if err != nil || len(got) != 1 {
			t.Fatalf("%v, %v", got, err)
		}
		wantRefusal(t, got[0].Err, "RESULT_TOO_LARGE", "The query result exceeds the response size limit.")
	}
}

// After EXPLAIN ANALYZE ran, and maybe committed, an error would make the client run the statement again.
func TestExplainAnalyzeAnswersWhatFits(t *testing.T) {
	d := &explainDatabase{row: `{"QUERY PLAN":[` + longPlan + `]}`}
	for _, c := range []struct {
		share int
		plan  string
	}{{6000, longPlan}, {3000, "{}"}} {
		got, err := newExplainer(t, d, false, 1024+c.share).Explain(t.Context(), app.ExplainRequest{SQL: "DELETE FROM t", Analyze: true})
		if err != nil || len(got) != 1 {
			t.Fatalf("%v, %v", got, err)
		}
		if x := got[0]; x.Err != nil || !x.Data.Truncated || x.Data.Text != "" || string(x.Data.Plan) != c.plan {
			t.Errorf("share %d: %v, truncated %v, text %q, plan %.80s", c.share, x.Err, x.Data.Truncated, x.Data.Text, x.Data.Plan)
		}
	}
	d.row = `{"QUERY PLAN":[{"no plan":1}]}`
	if got, err := newExplainer(t, d, false, 100_000).Explain(t.Context(), app.ExplainRequest{SQL: "DELETE FROM t", Analyze: true}); err != nil ||
		got[0].Err != nil || !got[0].Data.Truncated || string(got[0].Data.Plan) != `{"no plan":1}` {
		t.Errorf("malformed plan: %+v, %v", got, err)
	}
}

func TestConfirms(t *testing.T) {
	for _, c := range []struct {
		restricted    bool
		r             app.ExplainRequest
		want, sampled bool
	}{
		{false, app.ExplainRequest{SQL: "DELETE FROM t", Analyze: true}, true, false},
		{false, app.ExplainRequest{SQL: "DELETE FROM t WHERE id = $1", Analyze: true}, true, true},
		{false, app.ExplainRequest{SQL: "DELETE FROM t", Analyze: true, Databases: []string{"main", "main"}}, true, false},
		{false, app.ExplainRequest{SQL: "DELETE FROM t"}, false, false},
		{true, app.ExplainRequest{SQL: "DELETE FROM t", Analyze: true}, false, false},
		{false, app.ExplainRequest{SQL: "DELETE FROM t", Analyze: true, Databases: []string{"main", "other"}}, false, false},
		{false, app.ExplainRequest{SQL: "DELETE FROM t", Analyze: true, Indexes: onA}, false, false},
		{false, app.ExplainRequest{SQL: "SELECT 1; DELETE FROM t", Analyze: true}, false, false},
	} {
		got, sampled := newExplainer(t, &explainDatabase{}, c.restricted, 100_000).Confirms(c.r)
		if got != c.want || sampled != c.sampled {
			t.Errorf("restricted %v, %+v: %v, %v", c.restricted, c.r, got, sampled)
		}
	}
}

// wantRefusal checks a public error that a retry cannot fix.
func wantRefusal(t *testing.T, err error, code, message string) {
	t.Helper()
	if f, ok := errors.AsType[*fault.Error](err); !ok || f.Code != code || f.Message != message || f.Retryable {
		t.Errorf("got %v, want %s: %s", err, code, message)
	}
}
