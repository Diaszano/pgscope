package app_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/access"
	"github.com/Diaszano/pgscope/internal/domain/fault"
	"github.com/Diaszano/pgscope/internal/domain/query"
)

// fakeDatabase is the Discoverer, Connector, Pool and Session of an Executor, and records what reaches it.
type fakeDatabase struct {
	untrusted bool
	failure   error         // of Select and Script
	hold      chan struct{} // when set, Select waits for it or for the end of its context

	mu       sync.Mutex
	opened   int
	sessions []app.SessionOptions
	checked  int
	selects  []app.Bounds
	scripts  []app.Bounds
	reads    []app.Bounds
	running  chan string // receives the database of each Select, when set
}

type executorSession struct {
	app.Session // only Untrusted and Select are used
	d           *fakeDatabase
	name        string
}

type executorPool struct {
	d    *fakeDatabase
	name string
}

func (d *fakeDatabase) Discover(context.Context) ([]string, error) {
	return []string{"main", "other"}, nil
}

func (d *fakeDatabase) Open(_ context.Context, name string) (app.Pool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.opened++
	return executorPool{d, name}, nil
}

func (executorPool) Close() {}

func (p executorPool) WithSession(ctx context.Context, o app.SessionOptions, fn func(context.Context, app.Session) error) error {
	p.d.mu.Lock()
	p.d.sessions = append(p.d.sessions, o)
	p.d.mu.Unlock()
	return fn(ctx, executorSession{d: p.d, name: p.name})
}

func (p executorPool) Script(_ context.Context, _ string, b app.Bounds) (app.Execution, error) {
	p.d.mu.Lock()
	defer p.d.mu.Unlock()
	p.d.scripts = append(p.d.scripts, b)
	if p.d.failure != nil {
		return app.Execution{}, p.d.failure
	}
	return app.Execution{Page: app.Page{Columns: []string{}}, Command: "UPDATE 3", Elapsed: scriptTime}, nil
}

// scriptTime is what Script says it took: the Executor must not add the wait for a connection to it.
const scriptTime = 7 * time.Millisecond

func (s executorSession) Untrusted(_ context.Context, n access.Names, functions, extensions []string) (bool, error) {
	if !slices.Equal(functions, access.AllowedFunctions()) || !slices.Equal(extensions, access.AllowedExtensions()) || !reflect.DeepEqual(n, selectOne().Names) {
		return false, errors.New("the facts or the lists of the policy did not arrive")
	}
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	s.d.checked++
	return s.d.untrusted, nil
}

func (s executorSession) Select(ctx context.Context, _ string, args []any, b app.Bounds) (app.Page, error) {
	if args != nil {
		return app.Page{}, errors.New("unexpected arguments")
	}
	s.d.mu.Lock()
	s.d.selects = append(s.d.selects, b)
	s.d.mu.Unlock()
	if s.d.running != nil {
		s.d.running <- s.name
	}
	if s.d.hold != nil {
		select {
		case <-s.d.hold:
		case <-ctx.Done():
			return app.Page{}, context.Cause(ctx)
		}
	}
	return app.Page{Columns: []string{"a"}}, s.d.failure
}

func (s executorSession) Read(_ context.Context, _ string, b app.Bounds) (app.Page, error) {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	s.d.reads = append(s.d.reads, b)
	return app.Page{Columns: []string{"QUERY PLAN"}}, nil
}

func selectOne() access.Facts {
	return access.Facts{Statements: []string{"SelectStmt"}, Nodes: []string{"SelectStmt"}, Names: access.Names{RowFields: []string{"f"}}}
}

func accept(string) (access.Facts, error) { return selectOne(), nil }

func acceptScript(string) error { return nil }

var budget = query.Budget{DefaultRows: 200, HardRows: 1000, DefaultTimeout: 15 * time.Second, HardTimeout: 60 * time.Second}

func newExecutor(t *testing.T, d *fakeDatabase, c app.ExecutorConfig, inspect app.Inspector, checkScript func(string) error) *app.Executor {
	t.Helper()
	directory := app.NewDirectory(app.DirectoryConfig{AutoDiscover: true, Default: "main", TTL: time.Minute}, d, time.Now)
	pools := app.NewPools(app.PoolsConfig{MaxPools: 2, Idle: time.Minute}, directory, d, time.Now)
	t.Cleanup(func() { pools.Close(context.Background()) })
	if c.MaxResultBytes == 0 {
		c.MaxResultBytes = 10_000
	}
	if c.MaxConcurrency == 0 {
		c.MaxConcurrency = 4
	}
	return app.NewExecutor(pools, c, inspect, checkScript, pagePaginator{}, textBinder{}, nil)
}

func ptr(n int) *int { return &n }

func TestExecutorPaths(t *testing.T) {
	guarded := budget
	guarded.Enabled = true
	bounded := app.SessionOptions{ReadOnly: true, Timeout: 15 * time.Second}
	restricted := app.SessionOptions{ReadOnly: true, Timeout: 30 * time.Second}
	for _, c := range []struct {
		name      string
		cfg       app.ExecutorConfig
		databases []string
		maxRows   *int
		sessions  []app.SessionOptions
		selects   []app.Bounds
		scripts   []app.Bounds
		checked   int
		command   string
	}{
		{
			"several databases",
			app.ExecutorConfig{Budget: budget},
			[]string{"main", "other", "main"},
			nil,
			[]app.SessionOptions{bounded, bounded},
			[]app.Bounds{{Rows: 200, Bytes: 3976}, {Rows: 200, Bytes: 3976}},
			nil, 2, "",
		},
		{
			"several databases, max_rows",
			app.ExecutorConfig{Budget: budget},
			[]string{"main", "other"},
			ptr(5),
			[]app.SessionOptions{bounded, bounded},
			[]app.Bounds{{Rows: 5, Bytes: 3976}, {Rows: 5, Bytes: 3976}},
			nil, 2, "",
		},
		{
			"guardrails",
			app.ExecutorConfig{Budget: guarded},
			nil,
			nil,
			[]app.SessionOptions{bounded},
			[]app.Bounds{{Rows: 200, Bytes: 8976}},
			nil, 0, "",
		},
		{
			"guardrails, restricted",
			app.ExecutorConfig{Budget: guarded, Restricted: true},
			[]string{"other"},
			ptr(7),
			[]app.SessionOptions{bounded},
			[]app.Bounds{{Rows: 7, Bytes: 8976}},
			nil, 1, "",
		},
		{
			"restricted",
			app.ExecutorConfig{Budget: budget, Restricted: true},
			nil,
			nil,
			[]app.SessionOptions{restricted},
			[]app.Bounds{{Bytes: 8976}},
			nil, 1, "",
		},
		{
			"unrestricted",
			app.ExecutorConfig{Budget: budget},
			[]string{"main"},
			nil, nil, nil,
			[]app.Bounds{{Bytes: 8976}},
			0, "UPDATE 3",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := &fakeDatabase{}
			e := newExecutor(t, d, c.cfg, accept, acceptScript)
			r := app.ExecuteRequest{SQL: "SELECT 1", Databases: c.databases, MaxRows: c.maxRows}
			if e.Scripts(r) != (c.scripts != nil) {
				t.Errorf("Scripts = %v", e.Scripts(r))
			}
			got, err := e.Execute(t.Context(), r)
			if err != nil || len(got) != max(len(c.sessions), len(c.scripts)) {
				t.Fatalf("got %+v, %v", got, err)
			}
			for _, o := range got {
				if o.Err != nil || o.Data.Command != c.command || c.command != "" && o.Data.Elapsed != scriptTime {
					t.Errorf("outcome %+v", o)
				}
			}
			if !slices.Equal(d.sessions, c.sessions) || !slices.Equal(d.selects, c.selects) || !slices.Equal(d.scripts, c.scripts) || d.checked != c.checked {
				t.Errorf("sessions %+v, selects %+v, scripts %+v, checked %d", d.sessions, d.selects, d.scripts, d.checked)
			}
		})
	}
}

// A request that Execute refuses for its options, or runs as a read, is no script.
func TestExecutorScriptsOnlyWithoutOptions(t *testing.T) {
	e := newExecutor(t, &fakeDatabase{}, app.ExecutorConfig{Budget: budget}, accept, acceptScript)
	for _, r := range []app.ExecuteRequest{
		{Databases: []string{"main", "main"}},
		{Pagination: "none"},
	} {
		if !e.Scripts(r) {
			t.Errorf("%+v is no script", r)
		}
	}
	for _, r := range []app.ExecuteRequest{
		{MaxRows: ptr(1)},
		{TimeoutSeconds: ptr(1)},
		{PageSize: ptr(1)},
		{Pagination: "offset"},
		{Pagination: "other"},
		{Databases: []string{"main", "other"}},
	} {
		if e.Scripts(r) {
			t.Errorf("%+v is a script", r)
		}
	}
}

func TestExecutorRefusesBeforeOpeningAPool(t *testing.T) {
	guarded := budget
	guarded.Enabled = true
	refused := fault.New("SQL_VALIDATION_FAILED", "The SQL statement is not allowed.", false)
	single := fault.New("SQL_VALIDATION_FAILED", "Query guardrails require a single read-only SELECT statement.", false)
	options := fault.New("INVALID_QUERY_OPTIONS", "Query guardrails must be enabled before setting query limits.", false)
	exceeded := fault.New("LIMIT_EXCEEDED", "max_rows exceeds the configured limit.", false)
	explain := func(string) (access.Facts, error) {
		return access.Facts{Statements: []string{"ExplainStmt"}, Nodes: []string{"ExplainStmt", "SelectStmt"}}, nil
	}
	unlisted := func(string) (access.Facts, error) {
		f := selectOne()
		f.Functions = [][]string{{"public", "f"}}
		return f, nil
	}
	unparsable := func(string) (access.Facts, error) { return access.Facts{}, access.NotAllowed() }
	for _, c := range []struct {
		name        string
		cfg         app.ExecutorConfig
		databases   []string
		inspect     app.Inspector
		checkScript func(string) error
		maxRows     *int
		timeout     *int
		want        error
	}{
		{"several databases, not a select", app.ExecutorConfig{Budget: budget}, []string{"main", "other"}, explain, acceptScript, nil, nil, single},
		{"several databases, unlisted function", app.ExecutorConfig{Budget: budget}, []string{"main", "other"}, unlisted, acceptScript, nil, nil, refused},
		{"several databases, unparsable", app.ExecutorConfig{Budget: budget}, []string{"main", "other"}, unparsable, acceptScript, nil, nil, single},
		{"several databases, too many rows", app.ExecutorConfig{Budget: budget}, []string{"main", "other"}, accept, acceptScript, ptr(1001), nil, exceeded},
		{"guardrails, not a select", app.ExecutorConfig{Budget: guarded}, nil, explain, acceptScript, nil, nil, single},
		{"guardrails, unparsable", app.ExecutorConfig{Budget: guarded, Restricted: true}, nil, unparsable, acceptScript, nil, nil, single},
		{"guardrails, restricted, unlisted function", app.ExecutorConfig{Budget: guarded, Restricted: true}, nil, unlisted, acceptScript, nil, nil, refused},
		{"restricted, unlisted function", app.ExecutorConfig{Budget: budget, Restricted: true}, nil, unlisted, acceptScript, nil, nil, refused},
		{"restricted, unparsable", app.ExecutorConfig{Budget: budget, Restricted: true}, nil, unparsable, acceptScript, nil, nil, refused},
		{"restricted, max_rows", app.ExecutorConfig{Budget: budget, Restricted: true}, nil, accept, acceptScript, ptr(1), nil, options},
		{"unrestricted, timeout_seconds", app.ExecutorConfig{Budget: budget}, nil, accept, acceptScript, nil, ptr(1), options},
		{"unrestricted, script refused", app.ExecutorConfig{Budget: budget}, nil, accept, func(string) error { return refused }, nil, nil, refused},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := &fakeDatabase{}
			got, err := newExecutor(t, d, c.cfg, c.inspect, c.checkScript).Execute(t.Context(),
				app.ExecuteRequest{SQL: "x", Databases: c.databases, MaxRows: c.maxRows, TimeoutSeconds: c.timeout})
			if !reflect.DeepEqual(err, c.want) || got != nil {
				t.Errorf("got %+v, %v, want %v", got, err, c.want)
			}
			if d.opened != 0 {
				t.Error("a pool was opened")
			}
		})
	}
}

func TestExecutorReadsWhatACursorCannotRun(t *testing.T) {
	d := &fakeDatabase{}
	explain := func(string) (access.Facts, error) {
		f := selectOne()
		f.Statements = []string{"ExplainStmt"}
		return f, nil
	}
	got, err := newExecutor(t, d, app.ExecutorConfig{Budget: budget, Restricted: true}, explain, acceptScript).Execute(t.Context(), app.ExecuteRequest{SQL: "x"})
	if err != nil || len(got) != 1 || got[0].Err != nil || got[0].Data.Columns[0] != "QUERY PLAN" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if !slices.Equal(d.reads, []app.Bounds{{Bytes: 8976}}) || len(d.selects) != 0 || d.checked != 1 {
		t.Errorf("reads %+v, selects %+v, checked %d", d.reads, d.selects, d.checked)
	}
}

func TestExecutorAcceptsAnyFunctionWithGuardrailsInUnrestrictedMode(t *testing.T) {
	guarded := budget
	guarded.Enabled = true
	d := &fakeDatabase{untrusted: true}
	unlisted := func(string) (access.Facts, error) {
		f := selectOne()
		f.Functions = [][]string{{"public", "f"}}
		return f, nil
	}
	got, err := newExecutor(t, d, app.ExecutorConfig{Budget: guarded}, unlisted, acceptScript).Execute(t.Context(), app.ExecuteRequest{SQL: "x"})
	if err != nil || len(got) != 1 || got[0].Err != nil || d.checked != 0 {
		t.Errorf("got %+v, %v, checked %d", got, err, d.checked)
	}
}

func TestExecutorNeverRunsUntrustedSQL(t *testing.T) {
	for name, databases := range map[string][]string{"one": nil, "several": {"main", "other"}} {
		t.Run(name, func(t *testing.T) {
			d := &fakeDatabase{untrusted: true}
			got, err := newExecutor(t, d, app.ExecutorConfig{Budget: budget, Restricted: true}, accept, acceptScript).Execute(t.Context(), app.ExecuteRequest{SQL: "x", Databases: databases})
			if err != nil || len(got) != max(len(databases), 1) {
				t.Fatalf("got %+v, %v", got, err)
			}
			for _, o := range got {
				if !reflect.DeepEqual(o.Err, access.NotAllowed()) {
					t.Errorf("outcome %+v", o)
				}
			}
			if len(d.selects) != 0 {
				t.Error("the query ran")
			}
		})
	}
}

func TestExecutorReturnsTheErrorOfEachDatabase(t *testing.T) {
	failure := errors.New("rejected")
	for name, cfg := range map[string]app.ExecutorConfig{"select": {Budget: budget, Restricted: true}, "script": {Budget: budget}} {
		t.Run(name, func(t *testing.T) {
			got, err := newExecutor(t, &fakeDatabase{failure: failure}, cfg, accept, acceptScript).Execute(t.Context(), app.ExecuteRequest{SQL: "x"})
			if err != nil || len(got) != 1 || got[0].Err != failure || got[0].Data.Columns != nil { //nolint:errorlint // must be unchanged
				t.Errorf("got %+v, %v", got, err)
			}
		})
	}
}

func TestAdmissionWaitsWithinTheQueryDeadline(t *testing.T) {
	d := &fakeDatabase{hold: make(chan struct{}), running: make(chan string, 4)}
	e := newExecutor(t, d, app.ExecutorConfig{Budget: budget, MaxConcurrency: 1}, accept, acceptScript)
	both := []string{"main", "other"}
	held := make(chan error, 1)
	go func() {
		_, err := e.Execute(context.Background(), app.ExecuteRequest{SQL: "x", Databases: both, TimeoutSeconds: ptr(10)})
		held <- err
	}()
	<-d.running
	<-d.running // each database has its own slot

	start := time.Now()
	got, err := e.Execute(t.Context(), app.ExecuteRequest{SQL: "x", Databases: both, TimeoutSeconds: ptr(1)})
	if err != nil || len(got) != 2 || !reflect.DeepEqual(got[0].Err, app.ErrQueryTimeout()) || !reflect.DeepEqual(got[1].Err, app.ErrQueryTimeout()) {
		t.Errorf("got %+v, %v", got, err)
	}
	if elapsed := time.Since(start); elapsed < time.Second || elapsed > 3*time.Second {
		t.Errorf("waited %v", elapsed)
	}
	if len(d.sessions) != 2 {
		t.Errorf("the waiting call opened a session: %d", len(d.sessions))
	}

	close(d.hold)
	if err := <-held; err != nil {
		t.Fatal(err)
	}
	got, err = e.Execute(t.Context(), app.ExecuteRequest{SQL: "x", Databases: both})
	if err != nil || got[0].Err != nil || got[1].Err != nil {
		t.Errorf("the slots were not given back: %+v, %v", got, err)
	}
}

func TestQueryDeadlineCoversTheRun(t *testing.T) {
	d := &fakeDatabase{hold: make(chan struct{})}
	defer close(d.hold)
	got, err := newExecutor(t, d, app.ExecutorConfig{Budget: budget}, accept, acceptScript).Execute(t.Context(),
		app.ExecuteRequest{SQL: "x", Databases: []string{"main", "other"}, TimeoutSeconds: ptr(1)})
	if err != nil || !reflect.DeepEqual(got[0].Err, app.ErrQueryTimeout()) || !reflect.DeepEqual(got[1].Err, app.ErrQueryTimeout()) {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestCancelledWaiterGivesTheSlotBack(t *testing.T) {
	d := &fakeDatabase{hold: make(chan struct{}), running: make(chan string, 4)}
	e := newExecutor(t, d, app.ExecutorConfig{Budget: budget, MaxConcurrency: 1}, accept, acceptScript)
	held := make(chan struct{})
	go func() {
		defer close(held)
		_, _ = e.Execute(context.Background(), app.ExecuteRequest{SQL: "x", Databases: []string{"main", "other"}})
	}()
	<-d.running
	<-d.running
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := e.Execute(ctx, app.ExecuteRequest{SQL: "x", Databases: []string{"main", "other"}}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v", err)
	}
	close(d.hold)
	<-held
	got, err := e.Execute(t.Context(), app.ExecuteRequest{SQL: "x", Databases: []string{"main", "other"}})
	if err != nil || got[0].Err != nil || got[1].Err != nil {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestAdmissionHasOneSlotForTheDefaultDatabaseByAnyName(t *testing.T) {
	guarded := budget
	guarded.Enabled = true
	d := &fakeDatabase{hold: make(chan struct{}), running: make(chan string, 4)}
	e := newExecutor(t, d, app.ExecutorConfig{Budget: guarded, MaxConcurrency: 1}, accept, acceptScript)
	held := make(chan struct{})
	go func() {
		defer close(held)
		_, _ = e.Execute(context.Background(), app.ExecuteRequest{SQL: "x"}) // the default database, "main"
	}()
	<-d.running
	got, err := e.Execute(t.Context(), app.ExecuteRequest{SQL: "x", Databases: []string{"main"}, TimeoutSeconds: ptr(1)})
	if err != nil || !reflect.DeepEqual(got[0].Err, app.ErrQueryTimeout()) {
		t.Errorf("the default database got a second slot: %+v, %v", got, err)
	}
	close(d.hold)
	<-held
}
