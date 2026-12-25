package app_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

// fakeWorkload records the arguments of each call, with the database of its session.
type fakeWorkload struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeWorkload) TopQueries(_ context.Context, s app.Session, sortBy string, limit int, b app.Bounds) (app.Page, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprint(s.(namedSession).name, " ", sortBy, " ", limit, " ", b))
	return app.Page{Columns: []string{"query"}}, nil
}

func newWorkload(t *testing.T, maxBytes int) (*app.Workload, *fakeWorkload, *recorder) {
	t.Helper()
	r := &recorder{}
	dir := app.NewDirectory(app.DirectoryConfig{AutoDiscover: true, Default: "main", TTL: time.Minute}, r, time.Now)
	pools := app.NewPools(app.PoolsConfig{MaxPools: 2, Idle: time.Minute}, dir, r, time.Now)
	t.Cleanup(func() { pools.Close(context.Background()) })
	f := &fakeWorkload{}
	return app.NewWorkload(pools, f, maxBytes), f, r
}

func TestTopQueriesRefusesBadArgumentsBeforeAnySession(t *testing.T) {
	w, f, r := newWorkload(t, 1<<20)
	for _, c := range []struct {
		sortBy  string
		limit   int
		message string
	}{
		{"calls", 10, "Invalid sort criteria. Please use 'resources' or 'mean_time' or 'total_time'."},
		{"", 10, "Invalid sort criteria. Please use 'resources' or 'mean_time' or 'total_time'."},
		{"total_time", 0, "limit must be at least 1."},
		{"resources", -1, "limit must be at least 1."},
	} {
		_, err := w.TopQueries(t.Context(), []string{"main"}, c.sortBy, c.limit)
		if fe, ok := err.(*fault.Error); !ok || fe.Code != "INVALID_ARGUMENT" || fe.Retryable || fe.Message != c.message { //nolint:errorlint // public errors wrap nothing
			t.Errorf("%q %d: %#v", c.sortBy, c.limit, err)
		}
	}
	if len(f.calls) != 0 || len(r.opts) != 0 {
		t.Errorf("calls %v, sessions %v", f.calls, r.opts)
	}
}

func TestTopQueriesReadsEachDatabaseWithItsShare(t *testing.T) {
	w, f, r := newWorkload(t, 2*(1024+500))
	got, err := w.TopQueries(t.Context(), []string{"main", "other"}, "mean_time", 3)
	if err != nil || len(got) != 2 || got[0].Database != "main" || got[1].Database != "other" || got[0].Err != nil || got[1].Err != nil {
		t.Fatalf("got %+v, %v", got, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) != 2 || !slices.Contains(f.calls, "main mean_time 3 {0 500}") || !slices.Contains(f.calls, "other mean_time 3 {0 500}") {
		t.Errorf("calls = %v", f.calls)
	}
	for _, o := range r.opts {
		if o != (app.SessionOptions{ReadOnly: true, Timeout: 30 * time.Second}) {
			t.Errorf("session %+v", o)
		}
	}
}
