package app_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/access"
	"github.com/Diaszano/pgscope/internal/domain/fault"
	"github.com/Diaszano/pgscope/internal/domain/indexing"
	"github.com/Diaszano/pgscope/internal/domain/plan"
)

// indexDatabase is the Discoverer, Connector, Pool, Session, Binder and IndexReader of Indexes. The condition columns
// of a query are the words after its WHERE, joined by AND, as in "SELECT * FROM t WHERE a AND b"; its table is t.
// Its cost is 100, or 10 with an index whose first column is one of them.
type indexDatabase struct {
	noHypoPG, notAnalyzed bool
	statements            []app.Statement
	explainErr            map[string]error // of an EXPLAIN that holds the key
	createErr             map[string]error // of a hypopg_create_index whose definition holds the key
	cancel                func()           // called by the first EXPLAIN when set
	rows                  float64          // of every table; 1000 when 0

	mu        sync.Mutex
	calls     []string // checks and readings, in order
	sessions  []app.SessionOptions
	explained []string
	untrusted int
}

type indexSession struct {
	app.Session
	d      *indexDatabase
	active []string
}

func (d *indexDatabase) record(fn func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	fn()
}

func (d *indexDatabase) call(name string) { d.record(func() { d.calls = append(d.calls, name) }) }

func (d *indexDatabase) Discover(context.Context) ([]string, error) {
	return []string{"main", "other"}, nil
}

func (d *indexDatabase) Open(context.Context, string) (app.Pool, error) { return indexPool{d}, nil }

type indexPool struct{ d *indexDatabase }

func (indexPool) Close() {}

func (p indexPool) Script(context.Context, string, app.Bounds) (app.Execution, error) {
	return app.Execution{}, errors.New("no script runs in an index analysis")
}

func (p indexPool) WithSession(ctx context.Context, o app.SessionOptions, fn func(context.Context, app.Session) error) error {
	p.d.record(func() { p.d.sessions = append(p.d.sessions, o) })
	return fn(ctx, &indexSession{d: p.d})
}

func (s *indexSession) Savepoint(_ context.Context, fn func() error) error { return fn() }

func (s *indexSession) Untrusted(context.Context, access.Names, []string, []string) (bool, error) {
	s.d.record(func() { s.d.untrusted++ })
	return false, nil
}

func (s *indexSession) WithIndexes(ctx context.Context, definitions []string, fn func(context.Context) error) error {
	if s.d.noHypoPG {
		return app.ErrExtensionNotInstalled("hypopg")
	}
	if definitions == nil {
		s.d.call("hypopg")
	}
	for _, definition := range definitions {
		for key, err := range s.d.createErr {
			if strings.Contains(definition, key) {
				return err
			}
		}
	}
	s.active = definitions
	defer func() { s.active = nil }()
	return fn(ctx)
}

func (s *indexSession) Read(_ context.Context, sql string, _ app.Bounds) (app.Page, error) {
	s.d.record(func() { s.d.explained = append(s.d.explained, sql) })
	if s.d.cancel != nil {
		s.d.cancel()
		return app.Page{}, context.Canceled
	}
	for key, err := range s.d.explainErr {
		if strings.Contains(sql, key) {
			return app.Page{}, err
		}
	}
	table, columns := conditionsOf(strings.TrimPrefix(sql, "EXPLAIN (FORMAT JSON, COSTS TRUE) "))
	cost, node := 100.0, "Seq Scan"
	for _, definition := range s.active {
		for _, c := range columns {
			if strings.HasPrefix(definition, "CREATE INDEX ON "+table+" USING btree ("+c) {
				cost, node = 10, "Index Scan"
			}
		}
	}
	row := fmt.Sprintf(`{"QUERY PLAN":[{"Plan":{"Node Type":%q,"Relation Name":%q,"Startup Cost":0,"Total Cost":%g,"Plan Rows":1,"Plan Width":4}}]}`, node, table, cost)
	return app.Page{Columns: []string{"QUERY PLAN"}, Rows: []json.RawMessage{json.RawMessage(row)}}, nil
}

// conditionsOf reads the table and the condition columns of a query of indexDatabase.
func conditionsOf(sql string) (string, []string) {
	before, after, _ := strings.Cut(sql, " WHERE ")
	fields := strings.Fields(before)
	table := fields[len(fields)-1]
	var columns []string
	for c := range strings.SplitSeq(after, " AND ") {
		if c = strings.TrimSpace(c); c != "" {
			columns = append(columns, c)
		}
	}
	return table, columns
}

func (d *indexDatabase) Parameters(string) ([]plan.Parameter, bool, error) { return nil, false, nil }

func (d *indexDatabase) Replace(sql string, _ []string) (string, error) { return sql, nil }

func (d *indexDatabase) HypotheticalIndex(table string, columns []string, using string) (string, access.Facts, error) {
	return textBinder{}.HypotheticalIndex(table, columns, using)
}

func (d *indexDatabase) Conditions(sql string) ([]indexing.Usage, bool, error) {
	table, columns := conditionsOf(sql)
	if strings.HasPrefix(table, "pg_") {
		return nil, true, nil
	}
	return []indexing.Usage{{Table: table, Columns: columns}}, false, nil
}

func (d *indexDatabase) Statements(context.Context, app.Session) ([]app.Statement, error) {
	d.call("statements")
	return d.statements, nil
}

func (d *indexDatabase) Analyzed(context.Context, app.Session) (bool, error) {
	d.call("analyzed")
	return !d.notAnalyzed, nil
}

func (d *indexDatabase) Table(_ context.Context, _ app.Session, table string, columns []string) (*indexing.Table, error) {
	d.call("table " + table)
	t := &indexing.Table{Size: 1 << 20, Rows: cmp.Or(d.rows, 1000), Columns: map[string]indexing.Column{}}
	for _, c := range columns {
		t.Columns[c] = indexing.Column{Width: 4, Measured: true}
	}
	return t, nil
}

// inspectIndexQuery reads the kind of each statement from its first word; FOR UPDATE is a node the policy refuses.
func inspectIndexQuery(sql string) (access.Facts, error) {
	if strings.Contains(sql, "unparsable") {
		return access.Facts{}, access.NotAllowed()
	}
	var f access.Facts
	for statement := range strings.SplitSeq(sql, ";") {
		fields := strings.Fields(statement)
		if len(fields) == 0 {
			continue
		}
		kind := map[string]string{"SELECT": "SelectStmt", "EXPLAIN": "ExplainStmt", "UPDATE": "UpdateStmt"}[fields[0]]
		f.Statements, f.Nodes = append(f.Statements, kind), append(f.Nodes, kind)
		if strings.Contains(statement, "FOR UPDATE") {
			f.Nodes = append(f.Nodes, "LockingClause")
		}
		if kind == "ExplainStmt" {
			break
		}
	}
	return f, nil
}

func newIndexer(t *testing.T, d *indexDatabase, restricted bool, maxBytes int) *app.Executor {
	t.Helper()
	directory := app.NewDirectory(app.DirectoryConfig{AutoDiscover: true, Default: "main", TTL: time.Minute}, d, time.Now)
	pools := app.NewPools(app.PoolsConfig{MaxPools: 2, Idle: time.Minute}, directory, d, time.Now)
	t.Cleanup(func() { pools.Close(context.Background()) })
	return app.NewExecutor(pools, app.ExecutorConfig{Restricted: restricted, MaxResultBytes: maxBytes}, inspectIndexQuery, acceptScript,
		pagePaginator{}, d, d)
}

// jsonCost measures a as the tool does: the mark of the cut goes outside the data.
func jsonCost(a app.IndexAnalysis) int {
	a.Truncated = false
	raw, _ := json.Marshal(a)
	return len(raw)
}

// analyzeOne runs r in its one database.
func analyzeOne(t *testing.T, e *app.Executor, r app.IndexRequest) (app.IndexAnalysis, error) {
	t.Helper()
	got, err := e.Indexes(t.Context(), r, jsonCost)
	if err != nil {
		return app.IndexAnalysis{}, err
	}
	if len(got) != 1 {
		t.Fatalf("%d outcomes", len(got))
	}
	return got[0].Data, got[0].Err
}

func definitionsOf(a app.IndexAnalysis) []string {
	var found []string
	for _, r := range a.Recommendations {
		found = append(found, r.Definition)
	}
	return found
}

func TestIndexesRecommendsAndShowsTheImpact(t *testing.T) {
	d := &indexDatabase{}
	a, err := analyzeOne(t, newIndexer(t, d, false, 1<<20), app.IndexRequest{Queries: []string{"SELECT * FROM t WHERE a", "SELECT * FROM t WHERE a"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := definitionsOf(a); !slices.Equal(got, []string{"CREATE INDEX ON t USING btree (a)"}) {
		t.Fatalf("recommendations %q", got)
	}
	r := a.Recommendations[0]
	if r.Alone != (indexing.Benefit{Base: 100, New: 10, Multiple: 10}) || r.AfterPrevious != r.Alone || r.Size != 17777 {
		t.Errorf("recommendation %+v", r)
	}
	if len(a.Impact) != 1 { // a repeated query is shown once
		t.Fatalf("impact %+v", a.Impact)
	}
	x := a.Impact[0]
	if x.SQL != "SELECT * FROM t WHERE a" || x.Base != 100 || x.New != 10 || x.Multiple != 10 ||
		!strings.Contains(x.Before, "Seq Scan") || !strings.Contains(x.After, "Index Scan") || !strings.HasPrefix(x.Diff, "PLAN CHANGES:") {
		t.Errorf("impact %+v", x)
	}
	if a.Trace != nil || a.Truncated || a.Skipped != nil {
		t.Errorf("analysis %+v", a)
	}
	if want := []string{"hypopg", "analyzed", "table t"}; !slices.Equal(d.calls, want) {
		t.Errorf("calls %q, want %q", d.calls, want)
	}
	if want := []app.SessionOptions{{Timeout: time.Minute}}; !reflect.DeepEqual(d.sessions, want) || d.untrusted != 0 {
		t.Errorf("sessions %+v, %d untrusted checks", d.sessions, d.untrusted)
	}
}

func TestIndexesChecksHypoPGThenStatisticsThenTheWorkload(t *testing.T) {
	d := &indexDatabase{statements: []app.Statement{{SQL: "SELECT * FROM t WHERE a", Weight: 3}}}
	a, err := analyzeOne(t, newIndexer(t, d, false, 1<<20), app.IndexRequest{})
	if err != nil || len(a.Recommendations) != 1 {
		t.Fatalf("%+v, %v", a, err)
	}
	if want := []string{"hypopg", "analyzed", "statements", "table t"}; !slices.Equal(d.calls, want) {
		t.Errorf("calls %q, want %q", d.calls, want)
	}
	// The weight multiplies the cost: 3 * 100 for one query.
	if r := a.Recommendations[0]; r.Alone.Base != 300 || r.Alone.New != 30 {
		t.Errorf("recommendation %+v", r)
	}

	d = &indexDatabase{noHypoPG: true}
	_, err = analyzeOne(t, newIndexer(t, d, false, 1<<20), app.IndexRequest{})
	wantCode(t, err, "EXTENSION_NOT_INSTALLED")
	if d.calls != nil {
		t.Errorf("calls %q", d.calls)
	}

	d = &indexDatabase{notAnalyzed: true}
	_, err = analyzeOne(t, newIndexer(t, d, false, 1<<20), app.IndexRequest{})
	wantCode(t, err, "STATISTICS_MISSING")
	if want := []string{"hypopg", "analyzed"}; !slices.Equal(d.calls, want) {
		t.Errorf("calls %q", d.calls)
	}
}

func TestIndexesSkipsWhatIsNotOneSelect(t *testing.T) {
	queries := []string{"", "  ", "SELECT * FROM t WHERE a; DROP TABLE t", "UPDATE t SET a = 1", "unparsable", "SELECT * FROM pg_class WHERE oid", "SELECT * FROM t WHERE a"}
	d := &indexDatabase{}
	a, err := analyzeOne(t, newIndexer(t, d, false, 1<<20), app.IndexRequest{Queries: queries})
	if err != nil {
		t.Fatal(err)
	}
	want := []app.Skipped{
		{Query: "", Reason: "The query is empty."},
		{Query: "", Reason: "The query is empty."},
		{Query: "SELECT * FROM t WHERE a; DROP TABLE t", Reason: "The query has more than one statement."},
		{Query: "UPDATE t SET a = 1", Reason: "Only SELECT queries can be analyzed."},
		{Query: "unparsable", Reason: "The SQL statement is not allowed."},
	}
	if !reflect.DeepEqual(a.Skipped, want) {
		t.Errorf("skipped %+v", a.Skipped)
	}
	// Neither the second statement nor the system table reaches the database.
	for _, sql := range d.explained {
		if strings.Contains(sql, "DROP") || strings.Contains(sql, "UPDATE") || strings.Contains(sql, "pg_class") {
			t.Errorf("explained %q", sql)
		}
	}
	if len(a.Recommendations) != 1 {
		t.Errorf("recommendations %+v", a.Recommendations)
	}
}

func TestIndexesCutsASkippedQuery(t *testing.T) {
	long := "UPDATE t SET a = 'é" + strings.Repeat("é", 300) + "'"
	a, err := analyzeOne(t, newIndexer(t, &indexDatabase{}, false, 1<<20), app.IndexRequest{Queries: []string{long}})
	if err != nil || len(a.Skipped) != 1 || a.Skipped[0].Query != string([]rune(long)[:200]) {
		t.Errorf("%+v, %v", a, err)
	}
}

func TestIndexesAppliesThePolicyWhenTrusted(t *testing.T) {
	queries := []string{"SELECT * FROM t WHERE a FOR UPDATE", "SELECT * FROM t WHERE b"}
	for _, c := range []struct {
		restricted bool
		databases  []string
		skipped    int
	}{
		{true, nil, 1},
		{false, []string{"main", "other"}, 1},
		{false, nil, 0},
	} {
		d := &indexDatabase{}
		got, err := newIndexer(t, d, c.restricted, 1<<20).Indexes(t.Context(), app.IndexRequest{Databases: c.databases, Queries: queries}, jsonCost)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range got {
			if o.Err != nil || len(o.Data.Skipped) != c.skipped || c.skipped == 1 && o.Data.Skipped[0].Reason != "The SQL statement is not allowed." {
				t.Errorf("%+v: %+v", c, o)
			}
		}
		trusted := c.skipped == 1
		if d.sessions[0].ReadOnly != trusted || (d.untrusted > 0) != trusted {
			t.Errorf("%+v: sessions %+v, %d untrusted checks", c, d.sessions, d.untrusted)
		}
	}
}

func TestIndexesAppliesThePolicyToTheWorkload(t *testing.T) {
	d := &indexDatabase{statements: []app.Statement{{SQL: "SELECT * FROM t WHERE a FOR UPDATE", Weight: 1}, {SQL: "UPDATE t SET a = $1", Weight: 1}}}
	_, err := analyzeOne(t, newIndexer(t, d, true, 1<<20), app.IndexRequest{})
	wantCode(t, err, "NO_ANALYZABLE_QUERIES") // a refusal is a failure, as the Python version's
	d.statements = append(d.statements, app.Statement{SQL: "SELECT * FROM t WHERE b", Weight: 1})
	a, err := analyzeOne(t, newIndexer(t, d, true, 1<<20), app.IndexRequest{})
	if err != nil || len(a.Skipped) != 2 || len(a.Recommendations) != 1 || slices.ContainsFunc(d.explained, func(sql string) bool { return strings.Contains(sql, "UPDATE") }) {
		t.Errorf("%+v, %v, explained %q", a, err, d.explained)
	}
}

func TestIndexesFailsWhenNoQueryCanBePlanned(t *testing.T) {
	d := &indexDatabase{explainErr: map[string]error{"WHERE": fault.New("SQL_ERROR", "The database rejected the statement (SQLSTATE 42P01).", false)}}
	_, err := analyzeOne(t, newIndexer(t, d, false, 1<<20), app.IndexRequest{Queries: []string{"UPDATE t SET a = 1", "SELECT * FROM t WHERE a", "SELECT * FROM t WHERE b"}})
	wantCode(t, err, "NO_ANALYZABLE_QUERIES")
	if want := "NO_ANALYZABLE_QUERIES: None of the queries could be planned. First reason: The database rejected the statement (SQLSTATE 42P01)."; err.Error() != want {
		t.Errorf("error %q", err)
	}
	// Queries of another kind are not failures: the answer is empty.
	a, err := analyzeOne(t, newIndexer(t, &indexDatabase{}, false, 1<<20), app.IndexRequest{Queries: []string{"UPDATE t SET a = 1"}})
	if err != nil || a.Recommendations != nil || len(a.Skipped) != 1 {
		t.Errorf("%+v, %v", a, err)
	}
}

func TestIndexesSkipsOnlyTheQueryThatFails(t *testing.T) {
	d := &indexDatabase{explainErr: map[string]error{"WHERE a": fault.New("SQL_ERROR", "rejected", false)}}
	a, err := analyzeOne(t, newIndexer(t, d, false, 1<<20), app.IndexRequest{Queries: []string{"SELECT * FROM t WHERE a", "SELECT * FROM t WHERE b"}})
	if err != nil || !reflect.DeepEqual(a.Skipped, []app.Skipped{{Query: "SELECT * FROM t WHERE a", Reason: "rejected"}}) ||
		!slices.Equal(definitionsOf(a), []string{"CREATE INDEX ON t USING btree (b)"}) {
		t.Errorf("%+v, %v", a, err)
	}
}

func TestIndexesStopsTheDatabaseThatCannotGoOn(t *testing.T) {
	for _, failure := range []error{app.ErrDatabaseUnavailable(), app.ErrQueryTimeout(), errors.New("not public")} {
		d := &indexDatabase{explainErr: map[string]error{"WHERE a": failure}}
		_, err := analyzeOne(t, newIndexer(t, d, false, 1<<20), app.IndexRequest{Queries: []string{"SELECT * FROM t WHERE a", "SELECT * FROM t WHERE b"}})
		if !errors.Is(err, failure) {
			t.Errorf("%v: %v", failure, err)
		}
	}
}

func TestIndexesCancellationIsNotASkippedQuery(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	d := &indexDatabase{cancel: cancel}
	_, err := newIndexer(t, d, false, 1<<20).Indexes(ctx, app.IndexRequest{Queries: []string{"SELECT * FROM t WHERE a"}}, jsonCost)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error %v", err)
	}
}

func TestIndexesDropsOnlyTheColumnPostgreSQLRefuses(t *testing.T) {
	refused := &fault.Error{Code: "SQL_ERROR", Message: "rejected", SQLState: "42704"}
	d := &indexDatabase{createErr: map[string]error{"(b)": refused}}
	a, err := analyzeOne(t, newIndexer(t, d, false, 1<<20), app.IndexRequest{Queries: []string{"SELECT * FROM t WHERE b AND a"}, Trace: true})
	if err != nil || !slices.Equal(definitionsOf(a), []string{"CREATE INDEX ON t USING btree (a)"}) ||
		!slices.Contains(a.Trace, "Skipped column t.b: PostgreSQL cannot index it") {
		t.Errorf("%+v, %v", a, err)
	}
	for _, failure := range []error{app.ErrDatabaseUnavailable(), &fault.Error{Code: "SQL_ERROR", Message: "rejected", SQLState: "22012"}} {
		d := &indexDatabase{createErr: map[string]error{"(b)": failure}}
		_, err := analyzeOne(t, newIndexer(t, d, false, 1<<20), app.IndexRequest{Queries: []string{"SELECT * FROM t WHERE b AND a"}})
		if !errors.Is(err, failure) {
			t.Errorf("%v: %v", failure, err)
		}
	}
}

func TestIndexesSkipsOnlyTheCandidateTooWide(t *testing.T) {
	// Only the pair is too wide, as a long text column with another one.
	wide := &fault.Error{Code: "SQL_ERROR", Message: "rejected", SQLState: "54000"}
	d := &indexDatabase{createErr: map[string]error{"(a, b)": wide, "(b, a)": wide}}
	a, err := analyzeOne(t, newIndexer(t, d, false, 1<<20), app.IndexRequest{Queries: []string{"SELECT * FROM t WHERE a AND b"}, Trace: true})
	if err != nil || !slices.Equal(definitionsOf(a), []string{"CREATE INDEX ON t USING btree (a)"}) {
		t.Fatalf("%+v, %v", a, err)
	}
	if !slices.ContainsFunc(a.Trace, func(line string) bool { return strings.Contains(line, "t(a,b): its rows do not fit") }) {
		t.Errorf("trace %q", a.Trace)
	}
}

func TestIndexesCutsTheAnswerToItsShare(t *testing.T) {
	queries := []string{"SELECT * FROM t WHERE a", "SELECT * FROM t WHERE a AND a", "SELECT * FROM t WHERE a AND a AND a"}
	full, err := analyzeOne(t, newIndexer(t, &indexDatabase{}, false, 1<<20), app.IndexRequest{Queries: queries, Trace: true})
	if err != nil || len(full.Impact) != 3 || len(full.Trace) == 0 || full.Truncated {
		t.Fatalf("%+v, %v", full, err)
	}
	withoutTrace := full
	withoutTrace.Trace = nil
	oneImpact := withoutTrace
	oneImpact.Impact = full.Impact[:1]
	noImpact := withoutTrace
	noImpact.Impact = nil
	for _, c := range []struct {
		share  int
		impact int
		trace  bool
	}{
		{jsonCost(full), 3, true},
		{jsonCost(full) - 1, 3, false},
		{jsonCost(withoutTrace) - 1, 2, false},
		{jsonCost(oneImpact), 1, false},
		{jsonCost(noImpact), 0, false},
	} {
		// share is the limit of one database less the 1024 bytes of the envelope.
		a, err := analyzeOne(t, newIndexer(t, &indexDatabase{}, false, c.share+1024), app.IndexRequest{Queries: queries, Trace: true})
		if err != nil || len(a.Impact) != c.impact || (a.Trace != nil) != c.trace || a.Truncated == c.trace || jsonCost(a) > c.share {
			t.Errorf("share %d: %d impact, trace %v, truncated %v, %v", c.share, len(a.Impact), a.Trace != nil, a.Truncated, err)
		}
	}
	_, err = analyzeOne(t, newIndexer(t, &indexDatabase{}, false, jsonCost(noImpact)-1+1024), app.IndexRequest{Queries: queries})
	wantCode(t, err, "RESULT_TOO_LARGE")
}

// stepClock advances by step at each reading.
type stepClock struct {
	mu   sync.Mutex
	now  time.Time
	step time.Duration
}

func (c *stepClock) read() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(c.step)
	return c.now
}

func TestIndexesProgressNeverGoesBack(t *testing.T) {
	e := newIndexer(t, &indexDatabase{}, false, 1<<20)
	e.SetNow((&stepClock{now: time.Unix(0, 0), step: 4 * time.Second}).read)
	var mu sync.Mutex
	var seen []float64
	var messages []string
	progress := func(elapsed, total float64, message string) {
		mu.Lock()
		defer mu.Unlock()
		if total != 30 {
			t.Errorf("total %v", total)
		}
		seen, messages = append(seen, elapsed), append(messages, message)
	}
	queries := []string{"SELECT * FROM t WHERE a AND b AND c", "SELECT * FROM u WHERE a AND b"}
	got, err := e.Indexes(t.Context(), app.IndexRequest{Databases: []string{"main", "other"}, Queries: queries, Progress: progress}, jsonCost)
	if err != nil || got[0].Err != nil || got[1].Err != nil {
		t.Fatalf("%+v, %v", got, err)
	}
	strictly := true
	for i := 1; i < len(seen); i++ {
		strictly = strictly && seen[i] > seen[i-1]
	}
	if !strictly || seen[len(seen)-1] > 0.99*30 ||
		!slices.ContainsFunc(messages, func(m string) bool { return strings.HasPrefix(m, "Round ") }) {
		t.Errorf("progress %v %q", seen, messages)
	}
}

func TestIndexesProgressOnlyAdvances(t *testing.T) {
	// The clock never moves: only the first message is sent.
	e := newIndexer(t, &indexDatabase{}, false, 1<<20)
	e.SetNow(func() time.Time { return time.Unix(0, 0) })
	var messages []string
	progress := func(_, _ float64, message string) { messages = append(messages, message) }
	if _, err := analyzeOne(t, e, app.IndexRequest{Queries: []string{"SELECT * FROM t WHERE a"}, Progress: progress}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(messages, []string{"Generating index candidates"}) {
		t.Errorf("messages %q", messages)
	}
}

func TestIndexesKeepWhatTheSearchFoundWhenTheReportRunsLate(t *testing.T) {
	// The clock jumps past the time of the report once the search has chosen an index.
	clock := &stepClock{now: time.Unix(0, 0), step: time.Millisecond}
	e := newIndexer(t, &indexDatabase{}, false, 1<<20)
	e.SetNow(clock.read)
	progress := func(_, _ float64, message string) {
		if strings.HasPrefix(message, "Round 2") {
			clock.mu.Lock()
			clock.now = clock.now.Add(time.Hour)
			clock.mu.Unlock()
		}
	}
	a, err := analyzeOne(t, e, app.IndexRequest{Queries: []string{"SELECT * FROM t WHERE a"}, Progress: progress, Trace: true})
	if err != nil || !slices.Equal(definitionsOf(a), []string{"CREATE INDEX ON t USING btree (a)"}) || a.Impact != nil || !a.Truncated || a.Trace != nil {
		t.Errorf("%+v, %v", a, err)
	}
}

func TestIndexesSearchStopsAtItsTimeLimit(t *testing.T) {
	// Every reading of the clock takes a minute: the search is over before it starts.
	e := newIndexer(t, &indexDatabase{}, false, 1<<20)
	e.SetNow((&stepClock{now: time.Unix(0, 0), step: time.Minute}).read)
	a, err := analyzeOne(t, e, app.IndexRequest{Queries: []string{"SELECT * FROM t WHERE a"}})
	if err != nil || a.Recommendations != nil {
		t.Errorf("%+v, %v", a, err)
	}
}

func TestIndexesKeepsTheBudget(t *testing.T) {
	// Each index takes 888,888 bytes: one fits in a MiB.
	queries := []string{"SELECT * FROM t WHERE a", "SELECT * FROM u WHERE b"}
	a, err := analyzeOne(t, newIndexer(t, &indexDatabase{rows: 50_000}, false, 1<<20), app.IndexRequest{Queries: queries, BudgetMB: 1})
	if err != nil || len(a.Recommendations) != 1 {
		t.Errorf("%+v, %v", a, err)
	}
	a, err = analyzeOne(t, newIndexer(t, &indexDatabase{rows: 50_000}, false, 1<<20), app.IndexRequest{Queries: queries, BudgetMB: 0})
	if err != nil || len(a.Recommendations) != 2 {
		t.Errorf("%+v, %v", a, err)
	}
}
