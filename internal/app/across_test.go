package app_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/fault"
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
		want[i] = app.Outcome[string]{Database: name, Authorized: true, Data: name}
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
		cause := errors.New(driverText)
		h.found = []string{"main", "closed", "failed", "panicked"}
		h.onOpen["closed"] = func(context.Context) error { return errors.New(driverText) }
		failure := errors.New("tool failed")
		got, err := h.across(t.Context(), []string{"closed", "failed", "panicked", "main"}, func(_ context.Context, name string) (string, error) {
			switch name {
			case "failed":
				return "partial", failure
			case "panicked":
				panic(cause)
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
		if got[2].Err == nil || got[2].Err.Error() != "panic in database call: *errors.errorString" || errors.Unwrap(got[2].Err) != cause { //nolint:errorlint // the very same error must come back
			t.Fatalf("got %#v", got[2].Err)
		}
		for i, name := range []string{"closed", "failed", "panicked"} {
			if got[i].Database != name || !got[i].Authorized || got[i].Data != "" || strings.Contains(fmt.Sprintf("%+v", got[i]), "s3cret") {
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

func TestAcrossPanicWithAFaultStaysAPanic(t *testing.T) {
	testPools(t, 1, func(t *testing.T, h *poolsHarness) {
		f := fault.New("OBJECT_NOT_FOUND", "m", false)
		for _, value := range []error{f, errors.Join(errors.New("other"), f)} {
			got, err := h.across(t.Context(), nil, func(context.Context, string) (string, error) { panic(value) })
			if err != nil || len(got) != 1 || got[0].Err == nil {
				t.Fatalf("got %+v, %v", got, err)
			}
			if _, ok := errors.AsType[*fault.Error](got[0].Err); ok {
				t.Errorf("a panic with %T is a public error", value)
			}
		}
	})
}

func TestAcrossUnknownDatabase(t *testing.T) {
	testPools(t, 2, func(t *testing.T, h *poolsHarness) {
		got, err := h.across(t.Context(), []string{"main", "missing", "dev"}, echo)
		if err != nil || len(got) != 3 || got[1].Database != "missing" || got[1].Data != "" {
			t.Fatalf("got %+v, %v", got, err)
		}
		notAllowed(t, got[1].Err)
		if got[1].Authorized {
			t.Error("the refused name is authorized")
		}
		wantData(t, []app.Outcome[string]{got[0], got[2]}, nil, "main", "dev")
		h.wantCalls("missing", 0)
	})
}

func TestAcrossDoesNotCountTheWaitForItsOwnDatabases(t *testing.T) {
	testPools(t, 2, func(t *testing.T, h *poolsHarness) {
		databases := []string{"a", "b", "c", "d", "e", "f", "g", "h"}
		h.found = append([]string{"main"}, databases...)
		defer h.hold("main")()
		start := time.Now()
		got, err := h.across(t.Context(), databases, func(_ context.Context, name string) (string, error) {
			time.Sleep(40 * time.Second) // longer than the wait for a slot
			return name, nil
		})
		wantData(t, got, err, databases...)
		if d := time.Since(start); d != 320*time.Second { // one at a time
			t.Fatalf("took %s", d)
		}
	})
}

func TestAcrossSlotsHeldByOtherCalls(t *testing.T) {
	testPools(t, 2, func(t *testing.T, h *poolsHarness) {
		h.found = []string{"main", "dev", "a", "b", "c"}
		defer h.hold("main")()
		defer h.hold("dev")()
		start := time.Now()
		got, err := h.across(t.Context(), []string{"a", "b", "c"}, echo)
		if err != nil || len(got) != 3 {
			t.Fatalf("got %+v, %v", got, err)
		}
		for _, out := range got {
			wantCapacity(t, out.Err)
		}
		// Two wait 30 s together. The third starts its own 30 s when they give up.
		if d := time.Since(start); d != time.Minute {
			t.Fatalf("took %s", d)
		}
	})
}

func TestAcrossCountsTheWaitAfterItsLastDatabase(t *testing.T) {
	testPools(t, 2, func(t *testing.T, h *poolsHarness) {
		h.found = []string{"main", "dev", "a", "b"}
		defer h.hold("main")()
		gate := make(chan struct{})
		defer close(gate)
		start := time.Now()
		got, err := h.across(t.Context(), []string{"a", "b"}, func(ctx context.Context, name string) (string, error) {
			time.Sleep(20 * time.Second)
			// Another call shares this pool, and keeps the slot after this session ends.
			go func() {
				_ = h.WithSession(context.WithoutCancel(ctx), name, app.SessionOptions{}, func(context.Context, app.Session) error {
					<-gate
					return nil
				})
			}()
			synctest.Wait()
			return name, nil
		})
		if err != nil || len(got) != 2 || (got[0].Err == nil) == (got[1].Err == nil) {
			t.Fatalf("got %+v, %v", got, err)
		}
		if got[0].Err != nil {
			wantCapacity(t, got[0].Err)
		} else {
			wantCapacity(t, got[1].Err)
		}
		if d := time.Since(start); d != 50*time.Second {
			t.Fatalf("took %s", d)
		}
	})
}

func TestAcrossStuckPoolKeepsItsLimit(t *testing.T) {
	testPools(t, 2, func(t *testing.T, h *poolsHarness) {
		gate := make(chan struct{})
		defer close(gate)
		h.onClose["dev"] = func() { <-gate }
		h.use("dev")
		time.Sleep(time.Second)
		h.use("main")
		ctx, cancel := context.WithCancel(t.Context())
		evictor := h.start(ctx, "bad") // closes the pool of dev, which gets stuck
		cancel()
		if err := wantDone(t, evictor); !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v", err)
		}
		start := time.Now()
		got, err := h.across(t.Context(), []string{"main", "dev"}, func(_ context.Context, name string) (string, error) {
			time.Sleep(100 * time.Second)
			return name, nil
		})
		if err != nil || len(got) != 2 {
			t.Fatalf("got %+v, %v", got, err)
		}
		wantData(t, got[:1], nil, "main")
		wantUnavailable(t, got[1].Err)
		if d := time.Since(start); d != 100*time.Second { // dev gave up while main was running
			t.Fatalf("took %s", d)
		}
	})
}

func TestAcrossConcurrentCalls(t *testing.T) {
	for _, each := range []time.Duration{time.Second, 40 * time.Second} {
		t.Run(each.String(), func(t *testing.T) {
			testPools(t, 2, func(t *testing.T, h *poolsHarness) {
				calls := [][]string{{"a", "b", "c", "d"}, {"e", "f", "g", "h"}}
				h.found = append([]string{"main"}, slices.Concat(calls...)...)
				var wg sync.WaitGroup
				for _, databases := range calls {
					wg.Go(func() {
						got, err := h.across(t.Context(), databases, func(_ context.Context, name string) (string, error) {
							time.Sleep(each)
							return name, nil
						})
						if err != nil || len(got) != len(databases) {
							t.Errorf("got %+v, %v", got, err)
						}
						for _, out := range got {
							// The other call may hold both slots for longer than the limit.
							if out.Err != nil && (each == time.Second || !strings.HasPrefix(out.Err.Error(), "POOL_CAPACITY_EXCEEDED")) {
								t.Errorf("%q: %v", out.Database, out.Err)
							}
						}
					})
				}
				wg.Wait()
			})
		})
	}
}
