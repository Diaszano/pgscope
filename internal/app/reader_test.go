package app_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/access"
)

// fakeDatabase is the Connector, the Pool and the Session of a Reader, and records what reaches it.
type fakeDatabase struct {
	app.Session

	untrusted    bool
	untrustedErr error
	queryErr     error

	opened   int
	sessions []app.SessionOptions
	checked  []access.Names
	queries  []string
}

func (d *fakeDatabase) Open(context.Context, string) (app.Pool, error) { d.opened++; return d, nil }
func (d *fakeDatabase) Close()                                         {}

func (d *fakeDatabase) WithSession(ctx context.Context, o app.SessionOptions, fn func(context.Context, app.Session) error) error {
	d.sessions = append(d.sessions, o)
	return fn(ctx, d)
}

func (d *fakeDatabase) Untrusted(_ context.Context, n access.Names, functions, extensions []string) (bool, error) {
	if !slices.Equal(functions, access.AllowedFunctions()) || !slices.Equal(extensions, access.AllowedExtensions()) {
		return false, errors.New("the lists of the policy did not arrive")
	}
	if len(d.queries) > 0 {
		return false, errors.New("the query ran before the check")
	}
	d.checked = append(d.checked, n)
	return d.untrusted, d.untrustedErr
}

func (d *fakeDatabase) Query(_ context.Context, sql string, _ ...any) (app.Result, error) {
	d.queries = append(d.queries, sql)
	return app.Result{Columns: []string{"a"}, Rows: [][]any{{1}}}, d.queryErr
}

func selectOne() access.Facts {
	return access.Facts{Statements: []string{"SelectStmt"}, Nodes: []string{"SelectStmt"}, Names: access.Names{RowFields: []string{"f"}}}
}

func read(t *testing.T, d *fakeDatabase, inspect app.Inspector) (app.Result, error) {
	t.Helper()
	directory := app.NewDirectory(app.DirectoryConfig{Default: "main"}, nil, time.Now)
	pools := app.NewPools(app.PoolsConfig{MaxPools: 1, Idle: time.Minute}, directory, d, time.Now)
	defer pools.Close(t.Context())
	return app.NewReader(pools, inspect).Query(t.Context(), "", "SELECT 1")
}

func accept(string) (access.Facts, error) { return selectOne(), nil }

func wantNotAllowed(t *testing.T, got app.Result, err error) {
	t.Helper()
	if !reflect.DeepEqual(err, access.NotAllowed()) || got.Rows != nil {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestReaderRefusesBeforeOpeningASession(t *testing.T) {
	refused := selectOne()
	refused.Statements = []string{"DeleteStmt"}
	for name, inspect := range map[string]app.Inspector{
		"parser": func(string) (access.Facts, error) { return access.Facts{}, access.NotAllowed() },
		"policy": func(string) (access.Facts, error) { return refused, nil },
	} {
		t.Run(name, func(t *testing.T) {
			d := &fakeDatabase{}
			got, err := read(t, d, inspect)
			wantNotAllowed(t, got, err)
			if d.opened != 0 {
				t.Error("a pool was opened for refused SQL")
			}
		})
	}
}

func TestReaderNeverRunsUntrustedSQL(t *testing.T) {
	d := &fakeDatabase{untrusted: true}
	got, err := read(t, d, accept)
	wantNotAllowed(t, got, err)
	if len(d.checked) != 1 || len(d.queries) != 0 {
		t.Errorf("checked %d times, ran %d queries", len(d.checked), len(d.queries))
	}
}

func TestReaderStopsWhenTheCheckFails(t *testing.T) {
	failure := errors.New("the catalog cannot be read")
	d := &fakeDatabase{untrustedErr: failure}
	if _, err := read(t, d, accept); err != failure { //nolint:errorlint // must be unchanged
		t.Errorf("got %v", err)
	}
	if len(d.queries) != 0 {
		t.Error("the query ran without the check")
	}
}

func TestReaderRunsAcceptedSQLOnce(t *testing.T) {
	d := &fakeDatabase{}
	got, err := read(t, d, accept)
	if err != nil || !reflect.DeepEqual(got, app.Result{Columns: []string{"a"}, Rows: [][]any{{1}}}) {
		t.Fatalf("got %+v, %v", got, err)
	}
	if !slices.Equal(d.queries, []string{"SELECT 1"}) || !reflect.DeepEqual(d.checked, []access.Names{selectOne().Names}) {
		t.Errorf("ran %q after checking %+v", d.queries, d.checked)
	}
	if want := (app.SessionOptions{ReadOnly: true, Timeout: 30 * time.Second}); !slices.Equal(d.sessions, []app.SessionOptions{want}) {
		t.Errorf("sessions = %+v, want one with %+v", d.sessions, want)
	}
}

func TestReaderReturnsTheErrorOfTheQuery(t *testing.T) {
	failure := errors.New("rejected")
	if got, err := read(t, &fakeDatabase{queryErr: failure}, accept); err != failure || got.Rows != nil { //nolint:errorlint // must be unchanged
		t.Errorf("got %+v, %v", got, err)
	}
}
