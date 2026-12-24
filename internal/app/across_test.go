package app_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Diaszano/pgscope/internal/app"
)

// across runs fn in each database and gives it the name of the one it got.
func (h *poolsHarness) across(ctx context.Context, databases []string, fn func(ctx context.Context, name string) (string, error)) ([]app.Outcome[string], error) {
	return app.Across(ctx, h.Pools, databases, app.SessionOptions{}, func(ctx context.Context, s app.Session) (string, error) {
		return fn(ctx, s.(*fakePool).name)
	})
}

func echo(_ context.Context, name string) (string, error) { return name, nil }

// wantData fails unless every database, in this order, answered with its own name.
func wantData(t *testing.T, got []app.Outcome[string], err error, databases ...string) {
	t.Helper()
	want := make([]app.Outcome[string], len(databases))
	for i, name := range databases {
		want[i] = app.Outcome[string]{Database: name, Data: name}
	}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %+v, %v; want %+v", got, err, want)
	}
}

func TestAcrossKeepsTheOrder(t *testing.T) {
	testPools(t, 3, func(t *testing.T, h *poolsHarness) {
		delay := map[string]time.Duration{"main": 3 * time.Second, "dev": 2 * time.Second, "bad": time.Second}
		got, err := h.across(t.Context(), []string{"main", "dev", "bad"}, func(_ context.Context, name string) (string, error) {
			time.Sleep(delay[name])
			return name, nil
		})
		wantData(t, got, err, "main", "dev", "bad")
	})
}

func TestAcrossIsolatesFailures(t *testing.T) {
	testPools(t, 4, func(t *testing.T, h *poolsHarness) {
		h.found = []string{"main", "closed", "failed", "panicked"}
		h.onOpen["closed"] = func(context.Context) error { return errors.New(driverText) }
		failure := errors.New("tool failed")
		got, err := h.across(t.Context(), []string{"closed", "failed", "panicked", "main"}, func(_ context.Context, name string) (string, error) {
			switch name {
			case "failed":
				return "partial", failure
			case "panicked":
				panic(errors.New(driverText))
			}
			time.Sleep(time.Second) // outlives the failures
			return name, nil
		})
		if err != nil || len(got) != 4 {
			t.Fatalf("got %+v, %v", got, err)
		}
		wantData(t, got[3:], nil, "main")
		wantUnavailable(t, got[0].Err)
		if got[1].Err != failure { //nolint:errorlint // the very same error must come back
			t.Fatalf("got %v", got[1].Err)
		}
		if got[2].Err == nil || got[2].Err.Error() != "panic in database call: *errors.errorString" || errors.Unwrap(got[2].Err) != nil {
			t.Fatalf("got %#v", got[2].Err)
		}
		for i, name := range []string{"closed", "failed", "panicked"} {
			if got[i].Database != name || got[i].Data != "" || strings.Contains(fmt.Sprintf("%+v", got[i]), "s3cret") {
				t.Fatalf("got %+v", got[i])
			}
		}
		if n := h.last("panicked").inUse.Load(); n != 0 {
			t.Fatalf("%d sessions left after the panic", n)
		}
	})
}

func TestAcrossRunsInParallel(t *testing.T) {
	testPools(t, 3, func(t *testing.T, h *poolsHarness) {
		start := time.Now()
		got, err := h.across(t.Context(), []string{"main", "dev", "bad"}, func(_ context.Context, name string) (string, error) {
			time.Sleep(time.Second)
			return name, nil
		})
		wantData(t, got, err, "main", "dev", "bad")
		if d := time.Since(start); d != time.Second {
			t.Fatalf("took %s", d)
		}
	})
}

func TestAcrossMoreDatabasesThanPools(t *testing.T) {
	testPools(t, 2, func(t *testing.T, h *poolsHarness) {
		h.found = []string{"main", "b", "c", "d", "e", "f", "g", "h"}
		start := time.Now()
		got, err := h.across(t.Context(), h.found, func(_ context.Context, name string) (string, error) {
			time.Sleep(40 * time.Second) // longer than the wait for a slot
			return name, nil
		})
		wantData(t, got, err, h.found...)
		if d := time.Since(start); d != 160*time.Second {
			t.Fatalf("took %s", d)
		}
		if h.maxLive != 2 {
			t.Fatalf("%d pools alive at once", h.maxLive)
		}
	})
}

func TestAcrossRunsEachDatabaseOnce(t *testing.T) {
	testPools(t, 2, func(t *testing.T, h *poolsHarness) {
		h.found = []string{"main", "app"}
		for _, c := range []struct {
			databases []string
			want      string
		}{{[]string{"app", "app"}, "app"}, {[]string{"", "main"}, "main"}, {nil, "main"}} {
			var runs atomic.Int32
			got, err := h.across(t.Context(), c.databases, func(ctx context.Context, name string) (string, error) {
				runs.Add(1)
				return echo(ctx, name)
			})
			wantData(t, got, err, c.want)
			if runs.Load() != 1 {
				t.Fatalf("%q ran %d times", c.databases, runs.Load())
			}
		}
	})
}

func TestAcrossCancelled(t *testing.T) {
	testPools(t, 2, func(t *testing.T, h *poolsHarness) {
		ctx, cancel := context.WithCancel(t.Context())
		var entered, finished atomic.Int32
		done := make(chan error, 1)
		go func() {
			got, err := h.across(ctx, []string{"main", "dev", "bad"}, func(ctx context.Context, _ string) (string, error) {
				entered.Add(1)
				<-ctx.Done()
				time.Sleep(5 * time.Second) // slow to clean up
				finished.Add(1)
				return "", ctx.Err()
			})
			if got != nil {
				t.Errorf("got %+v", got)
			}
			done <- err
		}()
		synctest.Wait()
		cancel()
		wantPending(t, done)
		time.Sleep(5 * time.Second)
		if err := wantDone(t, done); err != context.Canceled { //nolint:errorlint // must be unchanged
			t.Fatalf("got %v", err)
		}
		if entered.Load() != 2 || finished.Load() != 2 {
			t.Fatalf("%d entered, %d finished", entered.Load(), finished.Load())
		}
		h.wantCalls("bad", 0)
	})
}

func TestAcrossUnknownDatabase(t *testing.T) {
	testPools(t, 2, func(t *testing.T, h *poolsHarness) {
		got, err := h.across(t.Context(), []string{"main", "missing", "dev"}, echo)
		if err != nil || len(got) != 3 || got[1].Database != "missing" || got[1].Data != "" {
			t.Fatalf("got %+v, %v", got, err)
		}
		notAllowed(t, got[1].Err)
		wantData(t, []app.Outcome[string]{got[0], got[2]}, nil, "main", "dev")
		h.wantCalls("missing", 0)
	})
}
