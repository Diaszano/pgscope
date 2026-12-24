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
	"github.com/Diaszano/pgscope/internal/domain/database"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

const driverText = "host=h password=s3cret"

// fakePool is also the Session it lends, so that fn can tell which pool it got.
type fakePool struct {
	app.Session
	app.Pool // only WithSession and Close are used
	h        *poolsHarness
	name     string
	inUse    atomic.Int32
	closes   atomic.Int32
	closed   atomic.Bool
}

func (p *fakePool) WithSession(ctx context.Context, _ app.SessionOptions, fn func(context.Context, app.Session) error) error {
	p.inUse.Add(1)
	defer p.inUse.Add(-1)
	if p.closes.Load() > 0 {
		p.h.t.Errorf("session on a closed pool of %q", p.name)
	}
	return fn(ctx, p)
}

func (p *fakePool) Close() {
	p.closes.Add(1)
	if p.inUse.Load() > 0 && !p.h.forcedClose {
		p.h.t.Errorf("pool of %q closed in use", p.name)
	}
	if f := p.h.onClose[p.name]; f != nil {
		f()
	}
	p.closed.Store(true)
	p.h.addLive(-1)
}

// poolsHarness is a Discoverer and a Connector. The tests change its fields only
// while every other goroutine is blocked.
type poolsHarness struct {
	*app.Pools
	t           *testing.T
	found       []string
	onOpen      map[string]func(context.Context) error
	onClose     map[string]func()
	forcedClose bool

	mu            sync.Mutex
	opened        map[string][]*fakePool
	calls         map[string]int
	live, maxLive int
}

func (h *poolsHarness) Discover(context.Context) ([]string, error) { return h.found, nil }

func (h *poolsHarness) Open(ctx context.Context, name string) (app.Pool, error) {
	h.mu.Lock()
	h.calls[name]++
	h.mu.Unlock()
	h.addLive(1)
	if f := h.onOpen[name]; f != nil {
		if err := f(ctx); err != nil {
			h.addLive(-1)
			return nil, err
		}
	}
	p := &fakePool{h: h, name: name}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.opened[name] = append(h.opened[name], p)
	return p, nil
}

func (h *poolsHarness) addLive(n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.live += n
	h.maxLive = max(h.maxLive, h.live)
}

func (h *poolsHarness) last(name string) *fakePool {
	h.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.opened[name]) == 0 {
		h.t.Fatalf("no pool of %q", name)
	}
	return h.opened[name][len(h.opened[name])-1]
}

func (h *poolsHarness) wantCalls(name string, want int) {
	h.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.calls[name] != want {
		h.t.Fatalf("%q was opened %d times, want %d", name, h.calls[name], want)
	}
}

func (h *poolsHarness) wantClosed(name string, want bool) {
	h.t.Helper()
	synctest.Wait()
	if got := h.last(name).closed.Load(); got != want {
		h.t.Fatalf("pool of %q closed = %v, want %v", name, got, want)
	}
}

// call uses one session and returns the pool that served it.
func (h *poolsHarness) call(ctx context.Context, name string) (pool *fakePool, err error) {
	err = h.WithSession(ctx, name, app.SessionOptions{}, func(_ context.Context, s app.Session) error {
		pool = s.(*fakePool)
		return nil
	})
	return pool, err
}

func (h *poolsHarness) use(name string) *fakePool {
	h.t.Helper()
	p, err := h.call(h.t.Context(), name)
	if err != nil {
		h.t.Fatalf("%q: %v", name, err)
	}
	return p
}

// start runs one call in the background and returns where its error arrives.
func (h *poolsHarness) start(ctx context.Context, name string) <-chan error {
	done := make(chan error, 1)
	go func() { _, err := h.call(ctx, name); done <- err }()
	synctest.Wait()
	return done
}

// hold keeps a session open until the returned function is called.
func (h *poolsHarness) hold(name string) (release func()) {
	h.t.Helper()
	gate, entered, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- h.WithSession(h.t.Context(), name, app.SessionOptions{}, func(context.Context, app.Session) error {
			close(entered)
			<-gate
			return nil
		})
	}()
	select {
	case <-entered:
	case err := <-done:
		h.t.Fatalf("%q: %v", name, err)
	}
	return func() {
		close(gate)
		if err := <-done; err != nil {
			h.t.Errorf("%q: %v", name, err)
		}
	}
}

func (h *poolsHarness) list(refresh bool) map[string]database.State {
	h.t.Helper()
	infos, err := h.List(h.t.Context(), refresh)
	if err != nil {
		h.t.Fatal(err)
	}
	out := map[string]database.State{}
	for _, in := range infos {
		out[*in.Name] = in.ConnectionState
	}
	return out
}

func newPoolsHarness(t *testing.T, c app.PoolsConfig, dir app.DirectoryConfig) *poolsHarness {
	h := &poolsHarness{
		t:       t,
		found:   []string{"main", "dev", "bad"},
		onOpen:  map[string]func(context.Context) error{},
		onClose: map[string]func(){},
		opened:  map[string][]*fakePool{},
		calls:   map[string]int{},
	}
	h.Pools = app.NewPools(c, app.NewDirectory(dir, h, time.Now), h, time.Now)
	return h
}

// testPools runs f in a bubble, which fails if any goroutine is left over.
func testPools(t *testing.T, maxPools int, f func(t *testing.T, h *poolsHarness)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		f(t, newPoolsHarness(t, app.PoolsConfig{MaxPools: maxPools, Idle: 10 * time.Minute},
			app.DirectoryConfig{AutoDiscover: true, Default: "main", TTL: time.Minute}))
	})
}

// until blocks an Open on gate and obeys its context.
func until(gate <-chan struct{}) func(context.Context) error {
	return func(ctx context.Context) error {
		select {
		case <-gate:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func wantFault(t *testing.T, err error, code, message string) {
	t.Helper()
	var fe *fault.Error
	if !errors.As(err, &fe) || fe.Code != code || fe.Message != message || !fe.Retryable || errors.Unwrap(err) != nil {
		t.Fatalf("got %#v, want %s", err, code)
	}
}

func wantUnavailable(t *testing.T, err error) {
	t.Helper()
	wantFault(t, err, "DATABASE_UNAVAILABLE", "The database is temporarily unavailable.")
}

func wantCapacity(t *testing.T, err error) {
	t.Helper()
	wantFault(t, err, "POOL_CAPACITY_EXCEEDED", "The database connection pool is at capacity.")
}

// wantPending fails if the call has already returned.
func wantPending(t *testing.T, done <-chan error) {
	t.Helper()
	synctest.Wait()
	select {
	case err := <-done:
		t.Fatalf("returned too early: %v", err)
	default:
	}
}

// wantDone returns the error of a call that must have returned by now: a
// blocking receive would let the fake clock run on and still pass.
func wantDone(t *testing.T, done <-chan error) error {
	t.Helper()
	synctest.Wait()
	select {
	case err := <-done:
		return err
	default:
		t.Fatal("still blocked")
		return nil
	}
}

func TestPoolsFirstUseOpensOnlyTheRequestedPool(t *testing.T) {
	testPools(t, 8, func(t *testing.T, h *poolsHarness) {
		first := h.use("main")
		h.wantCalls("dev", 0)
		if h.use("main") != first {
			t.Fatal("the pool was not reused")
		}
		if h.use("dev") == first {
			t.Fatal("two databases share a pool")
		}
		h.wantCalls("main", 1)
	})
}

func TestPoolsParallelFirstUseCreatesOnePool(t *testing.T) {
	testPools(t, 8, func(t *testing.T, h *poolsHarness) {
		gate := make(chan struct{})
		h.onOpen["main"] = until(gate)
		var wg sync.WaitGroup
		got := make([]*fakePool, 20)
		for i := range got {
			wg.Go(func() { got[i] = h.use("main") })
		}
		synctest.Wait()
		close(gate)
		wg.Wait()
		h.wantCalls("main", 1)
		for _, p := range got {
			if p != h.last("main") {
				t.Fatal("callers got different pools")
			}
		}
	})
}

func TestPoolsParallelDatabasesDoNotCross(t *testing.T) {
	testPools(t, 8, func(t *testing.T, h *poolsHarness) {
		var wg sync.WaitGroup
		for i := range 20 {
			name := []string{"main", "dev"}[i%2]
			wg.Go(func() {
				if p := h.use(name); p.name != name {
					t.Errorf("asked for %q, got %q", name, p.name)
				}
			})
		}
		wg.Wait()
		h.wantCalls("main", 1)
		h.wantCalls("dev", 1)
	})
}

func TestPoolsLeaseSpansTheWholeCall(t *testing.T) {
	testPools(t, 1, func(t *testing.T, h *poolsHarness) {
		first, second := h.hold("main"), h.hold("main")
		other := h.start(t.Context(), "dev")
		first()
		wantPending(t, other)
		h.wantClosed("main", false)
		second()
		if err := wantDone(t, other); err != nil {
			t.Fatal(err)
		}
		h.wantClosed("main", true)

		failure := errors.New("tool failed")
		err := h.WithSession(t.Context(), "dev", app.SessionOptions{}, func(context.Context, app.Session) error { return failure })
		if err != failure { //nolint:errorlint // the very same error must come back
			t.Fatalf("got %v", err)
		}
		if err := wantDone(t, h.start(t.Context(), "main")); err != nil {
			t.Fatalf("the failed call kept its lease: %v", err)
		}
	})
}

func TestPoolsDefaultIsNotTheLastRequest(t *testing.T) {
	testPools(t, 8, func(t *testing.T, h *poolsHarness) {
		release := h.hold("dev")
		for range 2 {
			if p := h.use(""); p.name != "main" {
				t.Fatalf("got %q", p.name)
			}
		}
		release()
	})
}

func TestPoolsOpenFailureIsIsolated(t *testing.T) {
	testPools(t, 8, func(t *testing.T, h *poolsHarness) {
		gate := make(chan struct{})
		h.onOpen["bad"] = func(context.Context) error { <-gate; return errors.New("cannot connect to " + driverText) }
		calls := make([]<-chan error, 3)
		for i := range calls {
			calls[i] = h.start(t.Context(), "bad")
		}
		h.use("main") // is not blocked by the other database
		close(gate)
		for _, c := range calls {
			err := wantDone(t, c)
			wantUnavailable(t, err)
			if strings.Contains(fmt.Sprintf("%+v", err), "s3cret") {
				t.Fatalf("leak in %v", err)
			}
		}
		h.wantCalls("bad", 1)
		if s := h.list(false)["bad"]; s != database.Unavailable {
			t.Fatalf("state = %s", s)
		}

		delete(h.onOpen, "bad")
		h.use("bad")
		h.wantCalls("bad", 2)
		if s := h.list(false)["bad"]; s != database.Connected {
			t.Fatalf("state = %s", s)
		}
	})
}

func TestPoolsUnauthorizedNameNeverReachesTheConnector(t *testing.T) {
	testPools(t, 8, func(t *testing.T, h *poolsHarness) {
		for _, name := range []string{"postgres", "nope", driverText} {
			_, err := h.call(t.Context(), name)
			notAllowed(t, err)
			h.wantCalls(name, 0)
		}
	})
}

func TestPoolsCancelledWaiterReturnsItsLease(t *testing.T) {
	testPools(t, 1, func(t *testing.T, h *poolsHarness) {
		gate := make(chan struct{})
		h.onOpen["main"] = until(gate)
		opener := h.start(t.Context(), "main")
		ctx, cancel := context.WithCancel(t.Context())
		waiter := h.start(ctx, "main")
		cancel()
		if err := wantDone(t, waiter); err != context.Canceled { //nolint:errorlint // must be unchanged
			t.Fatalf("got %v", err)
		}
		wantPending(t, opener)
		close(gate)
		if err := wantDone(t, opener); err != nil {
			t.Fatal(err)
		}
		h.wantCalls("main", 1)
		// Only a pool without leases can give its slot away.
		if err := wantDone(t, h.start(t.Context(), "dev")); err != nil {
			t.Fatal(err)
		}
	})
}

func TestCancelledOpenerDoesNotFailTheOthers(t *testing.T) {
	testPools(t, 8, func(t *testing.T, h *poolsHarness) {
		type key struct{}
		gate := make(chan struct{})
		var value any
		h.onOpen["main"] = func(ctx context.Context) error { value = ctx.Value(key{}); return until(gate)(ctx) }
		ctx, cancel := context.WithCancel(context.WithValue(t.Context(), key{}, "kept"))
		opener := h.start(ctx, "main")
		others := []<-chan error{h.start(t.Context(), "main"), h.start(t.Context(), "main")}
		cancel()
		if err := wantDone(t, opener); err != context.Canceled { //nolint:errorlint // must be unchanged
			t.Fatalf("got %v", err)
		}
		close(gate)
		for _, o := range others {
			if err := wantDone(t, o); err != nil {
				t.Fatal(err)
			}
		}
		h.wantCalls("main", 1)
		if value != "kept" {
			t.Fatalf("context value = %v", value)
		}
	})
}

func TestPoolsCancelledOpenFreesItsSlotWhenItEnds(t *testing.T) {
	testPools(t, 1, func(t *testing.T, h *poolsHarness) {
		gate := make(chan struct{})
		h.onOpen["main"] = until(gate)
		ctx, cancel := context.WithCancel(t.Context())
		opener := h.start(ctx, "main")
		other := h.start(t.Context(), "dev")
		cancel()
		if err := wantDone(t, opener); !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v", err)
		}
		wantPending(t, other) // the pool being opened holds the only slot
		h.wantCalls("dev", 0)
		close(gate)
		if err := wantDone(t, other); err != nil {
			t.Fatal(err)
		}
		h.wantClosed("main", true)
	})
}

func TestListReportsState(t *testing.T) {
	testPools(t, 8, func(t *testing.T, h *poolsHarness) {
		want := func(main, bad database.State) {
			t.Helper()
			got := h.list(false)
			if len(got) != 3 || got["main"] != main || got["bad"] != bad || got["dev"] != database.NotConnected {
				t.Fatalf("got %v", got)
			}
		}
		want(database.NotConnected, database.NotConnected)
		h.wantCalls("main", 0)
		h.use("main")
		h.onOpen["bad"] = func(context.Context) error { return errors.New("down") }
		_, err := h.call(t.Context(), "bad")
		wantUnavailable(t, err)
		want(database.Connected, database.Unavailable)
		h.wantCalls("main", 1)
		h.wantCalls("bad", 1)
		h.wantCalls("dev", 0)
	})
}

func TestListReportsStateWithoutDiscovery(t *testing.T) {
	for _, def := range []string{"", "main"} {
		t.Run("default="+def, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newPoolsHarness(t, app.PoolsConfig{MaxPools: 1, Idle: time.Minute}, app.DirectoryConfig{Default: def})
				want := func(state database.State) {
					t.Helper()
					infos, err := h.List(t.Context(), false)
					if err != nil || len(infos) != 1 || infos[0].ConnectionState != state || !infos[0].IsDefault ||
						(infos[0].Name == nil) != (def == "") {
						t.Fatalf("got %+v, %v; want %s", infos, err, state)
					}
				}
				want(database.NotConnected)
				h.wantCalls(def, 0)
				h.onOpen[def] = func(context.Context) error { return errors.New("down") }
				_, err := h.call(t.Context(), "")
				wantUnavailable(t, err)
				want(database.Unavailable)
				delete(h.onOpen, def)
				h.use("")
				want(database.Connected)
				h.wantCalls(def, 2)
				time.Sleep(time.Minute + 1)
				want(database.NotConnected) // List also closes the idle pool
				h.wantClosed(def, true)
			})
		})
	}
}

func TestPoolsEvictTheLeastRecentlyUsedIdlePool(t *testing.T) {
	testPools(t, 2, func(t *testing.T, h *poolsHarness) {
		for _, name := range []string{"main", "dev", "main", "bad"} {
			h.use(name)
			time.Sleep(time.Second)
		}
		h.wantClosed("dev", true)
		h.wantClosed("main", false)
		h.wantClosed("bad", false)

		h.use("bad")
		release := h.hold("main") // the least recently used, but leased
		h.use("dev")
		h.wantClosed("bad", true)
		h.wantClosed("main", false)
		release()
	})
}

func TestPoolsManyCallersEvictOnlyOnePool(t *testing.T) {
	testPools(t, 3, func(t *testing.T, h *poolsHarness) {
		h.found = []string{"main", "dev", "bad", "new"}
		gate := make(chan struct{})
		h.onClose["main"] = func() { <-gate }
		for _, name := range []string{"main", "dev", "bad"} {
			h.use(name)
			time.Sleep(time.Second)
		}
		var calls []<-chan error
		for range 10 {
			calls = append(calls, h.start(t.Context(), "new"))
			h.use("bad") // each release wakes every caller that waits for the slot
		}
		h.wantClosed("dev", false)
		close(gate)
		for _, c := range calls {
			if err := wantDone(t, c); err != nil {
				t.Fatal(err)
			}
		}
		h.wantClosed("dev", false)
		h.wantCalls("new", 1)
	})
}

func TestPoolsStuckCloseDoesNotBlockTheOtherSlots(t *testing.T) {
	testPools(t, 2, func(t *testing.T, h *poolsHarness) {
		gate := make(chan struct{})
		defer close(gate)
		h.onClose["main"] = func() { <-gate }
		h.use("main")
		time.Sleep(time.Second)
		h.use("dev")
		_, err := h.call(t.Context(), "bad")
		wantCapacity(t, err)
		if err := wantDone(t, h.start(t.Context(), "bad")); err != nil {
			t.Fatal(err)
		}
		h.wantClosed("dev", true)
	})
}

func TestPoolsUseTheSlotOfAnExpiredPoolBeforeEvicting(t *testing.T) {
	testPools(t, 2, func(t *testing.T, h *poolsHarness) {
		h.use("main")
		time.Sleep(6 * time.Minute)
		h.use("dev")
		time.Sleep(5 * time.Minute)
		h.use("bad")
		h.wantClosed("main", true)
		h.wantClosed("dev", false)
	})
}

func TestWaitsForASlot(t *testing.T) {
	testPools(t, 1, func(t *testing.T, h *poolsHarness) {
		release := h.hold("main")
		other := h.start(t.Context(), "dev")
		time.Sleep(29 * time.Second)
		wantPending(t, other)
		h.wantCalls("dev", 0)
		// The open has its own limit: the time spent waiting for the slot does not count.
		h.onOpen["dev"] = func(context.Context) error { time.Sleep(9 * time.Second); return nil }
		release()
		time.Sleep(9 * time.Second)
		if err := wantDone(t, other); err != nil {
			t.Fatal(err)
		}
		h.wantClosed("main", true)
	})
}

func TestSlotWaitHasALimit(t *testing.T) {
	testPools(t, 2, func(t *testing.T, h *poolsHarness) {
		releases := []func(){h.hold("main"), h.hold("dev")}
		start := time.Now()
		_, err := h.call(t.Context(), "bad")
		wantCapacity(t, err)
		if d := time.Since(start); d != 30*time.Second {
			t.Fatalf("took %v", d)
		}

		ctx, cancel := context.WithCancel(t.Context())
		waiter := h.start(ctx, "bad")
		cancel()
		if err := wantDone(t, waiter); err != context.Canceled { //nolint:errorlint // must be unchanged
			t.Fatalf("got %v", err)
		}
		h.wantCalls("bad", 0)
		h.wantClosed("main", false)
		h.wantClosed("dev", false)
		for _, release := range releases {
			release()
		}
		h.use("bad")
	})
}

func TestPoolsClosingPoolKeepsItsSlot(t *testing.T) {
	testPools(t, 1, func(t *testing.T, h *poolsHarness) {
		gate := make(chan struct{})
		h.onClose["main"] = func() { <-gate }
		h.use("main")
		other := h.start(t.Context(), "dev")
		wantPending(t, other)
		if n := h.last("main").closes.Load(); n != 1 {
			t.Fatalf("closes = %d", n)
		}
		h.wantCalls("dev", 0)
		close(gate)
		if err := wantDone(t, other); err != nil {
			t.Fatal(err)
		}
	})
}

func TestPoolsIdleCleanupIsOpportunistic(t *testing.T) {
	testPools(t, 8, func(t *testing.T, h *poolsHarness) {
		h.use("dev")
		time.Sleep(5 * time.Minute)
		h.use("main")
		h.wantClosed("dev", false)
		time.Sleep(6 * time.Minute)
		h.wantClosed("dev", false) // no timer: nothing closes by itself
		h.use("main")
		h.wantClosed("dev", true)
		time.Sleep(time.Hour)
		h.use("main") // the requested pool itself is not closed
		h.wantCalls("main", 1)
	})
}

func TestPoolsIdleTimeCountsFromTheEndOfTheSession(t *testing.T) {
	testPools(t, 8, func(t *testing.T, h *poolsHarness) {
		release := h.hold("dev")
		time.Sleep(11 * time.Minute) // longer than Idle
		release()
		h.use("main")
		h.wantClosed("dev", false)
	})
}

func TestPoolsRemovedDatabaseDrainsItsLease(t *testing.T) {
	testPools(t, 8, func(t *testing.T, h *poolsHarness) {
		release := h.hold("dev")
		h.found = []string{"main", "bad"}
		if _, ok := h.list(true)["dev"]; ok {
			t.Fatal("dev is still listed")
		}
		_, err := h.call(t.Context(), "dev")
		notAllowed(t, err)
		h.wantClosed("dev", false)
		release()
		h.wantClosed("dev", true)
		h.wantCalls("dev", 1)
	})
}

func TestPoolsRevocationFoundByTheCallItself(t *testing.T) {
	for _, leased := range []bool{false, true} {
		t.Run(fmt.Sprintf("leased=%v", leased), func(t *testing.T) {
			testPools(t, 8, func(t *testing.T, h *poolsHarness) {
				release := h.hold("dev")
				if !leased {
					release()
				}
				h.found = []string{"main", "bad"}
				time.Sleep(time.Minute) // the TTL of the list, below Idle
				_, err := h.call(t.Context(), "dev")
				notAllowed(t, err)
				h.wantClosed("dev", !leased)
				h.wantCalls("dev", 1)
				if leased {
					release()
					h.wantClosed("dev", true)
				}
			})
		})
	}
}

func TestPoolsClosingPoolIsAwaitedThenReopened(t *testing.T) {
	testPools(t, 8, func(t *testing.T, h *poolsHarness) {
		gate := make(chan struct{})
		h.onClose["dev"] = func() { <-gate }
		first := h.use("dev")
		h.found = []string{"main"}
		h.list(true)
		h.found = []string{"main", "dev"}
		time.Sleep(6 * time.Second) // opens the forced refresh window again
		again := h.start(t.Context(), "dev")
		wantPending(t, again)
		h.wantCalls("dev", 1)
		close(gate)
		if err := wantDone(t, again); err != nil {
			t.Fatal(err)
		}
		h.wantCalls("dev", 2)
		if first.closes.Load() != 1 {
			t.Fatalf("closes = %d", first.closes.Load())
		}
	})
}

func TestPoolsReaddedDatabaseKeepsItsPool(t *testing.T) {
	testPools(t, 8, func(t *testing.T, h *poolsHarness) {
		release := h.hold("dev")
		h.found = []string{"main"}
		h.list(true)
		h.found = []string{"main", "dev"}
		time.Sleep(6 * time.Second)
		h.list(true)
		release()
		h.wantClosed("dev", false)
		h.use("dev")
		h.wantCalls("dev", 1)
	})
}

func TestPanicReleasesTheLease(t *testing.T) {
	testPools(t, 1, func(t *testing.T, h *poolsHarness) {
		func() {
			defer func() {
				if r := recover(); r != "boom" {
					t.Fatalf("recovered %v", r)
				}
			}()
			_ = h.WithSession(t.Context(), "main", app.SessionOptions{}, func(context.Context, app.Session) error { panic("boom") })
		}()
		if err := wantDone(t, h.start(t.Context(), "dev")); err != nil {
			t.Fatal(err)
		}
	})
}

func TestPoolsSurviveAPanicInOpenAndClose(t *testing.T) {
	testPools(t, 1, func(t *testing.T, h *poolsHarness) {
		h.onOpen["main"] = func(context.Context) error { h.addLive(-1); panic(driverText) }
		_, err := h.call(t.Context(), "main")
		wantUnavailable(t, err)
		h.onClose["dev"] = func() { panic(driverText) }
		h.use("dev")
		if err := wantDone(t, h.start(t.Context(), "bad")); err != nil {
			t.Fatalf("the slot was lost: %v", err)
		}
	})
}

func TestOpenThatIgnoresItsContext(t *testing.T) {
	testPools(t, 1, func(t *testing.T, h *poolsHarness) {
		gate := make(chan struct{})
		h.onOpen["main"] = func(context.Context) error { <-gate; return nil }
		start := time.Now()
		_, err := h.call(t.Context(), "main")
		wantUnavailable(t, err)
		if d := time.Since(start); d != 10*time.Second {
			t.Fatalf("took %v", d)
		}

		// The pool may still appear, so its slot is taken and a second open must wait.
		_, err = h.call(t.Context(), "dev")
		wantCapacity(t, err)
		_, err = h.call(t.Context(), "main")
		wantUnavailable(t, err)
		h.wantCalls("main", 1)

		retry := h.start(t.Context(), "main")
		close(gate)
		if err := wantDone(t, retry); err != nil {
			t.Fatal(err)
		}
		h.wantCalls("main", 2)
		if late := h.opened["main"][0]; late.closes.Load() != 1 || h.maxLive != 1 {
			t.Fatalf("late pool closed %d times, %d live at once", late.closes.Load(), h.maxLive)
		}
	})
}

func TestPoolsCallerDeadlineWinsOverTheOpen(t *testing.T) {
	testPools(t, 8, func(t *testing.T, h *poolsHarness) {
		h.onOpen["main"] = until(nil)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		start := time.Now()
		_, err := h.call(ctx, "main")
		if err != context.DeadlineExceeded || time.Since(start) != 3*time.Second { //nolint:errorlint // must be unchanged
			t.Fatalf("got %v after %v", err, time.Since(start))
		}
		time.Sleep(7 * time.Second) // the detached open ends on its own limit
	})
}

func TestPoolsCloseDrainsAndRefusesNewCalls(t *testing.T) {
	testPools(t, 2, func(t *testing.T, h *poolsHarness) {
		h.use("main")
		release := h.hold("dev")
		closed := make(chan error, 1)
		go func() { h.Close(t.Context()); closed <- nil }()
		h.wantClosed("main", true)
		h.wantClosed("dev", false)
		for _, name := range []string{"main", "dev", "bad"} {
			_, err := h.call(t.Context(), name)
			wantUnavailable(t, err)
		}
		wantPending(t, closed)
		release()
		_ = wantDone(t, closed)
		h.wantClosed("dev", true)
		h.wantCalls("bad", 0)
	})
}

func TestPoolsCloseWakesTheCallersThatWait(t *testing.T) {
	testPools(t, 2, func(t *testing.T, h *poolsHarness) {
		release := h.hold("main")
		h.onOpen["dev"] = until(nil)
		opening := h.start(t.Context(), "dev")
		waiting := h.start(t.Context(), "bad")
		closed := make(chan error, 1)
		go func() { h.Close(t.Context()); closed <- nil }()
		wantUnavailable(t, wantDone(t, opening))
		wantUnavailable(t, wantDone(t, waiting))
		wantPending(t, closed)
		release()
		_ = wantDone(t, closed)
	})
}

func TestPoolsCloseItselfWakesTheCallerThatWaitsForASlot(t *testing.T) {
	testPools(t, 1, func(t *testing.T, h *poolsHarness) {
		release := h.hold("main")
		waiting := h.start(t.Context(), "dev")
		closed := make(chan error, 1)
		go func() { h.Close(t.Context()); closed <- nil }()
		wantUnavailable(t, wantDone(t, waiting))
		wantPending(t, closed)
		release()
		_ = wantDone(t, closed)
	})
}

func TestPoolsCloseTwiceIsSafe(t *testing.T) {
	testPools(t, 8, func(t *testing.T, h *poolsHarness) {
		h.use("main")
		h.use("dev")
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() { h.Close(t.Context()) })
		}
		wg.Wait()
		h.Close(t.Context())
		for _, name := range []string{"main", "dev"} {
			if n := h.last(name).closes.Load(); n != 1 {
				t.Fatalf("%q closed %d times", name, n)
			}
		}
	})
}

func TestPoolsCloseStopsWaitingWhenItsContextEnds(t *testing.T) {
	testPools(t, 8, func(t *testing.T, h *poolsHarness) {
		h.forcedClose = true
		openGate, closeGate := make(chan struct{}), make(chan struct{})
		h.onClose["main"] = func() { <-closeGate } // idle, and slow to close
		h.use("main")
		release := h.hold("dev")                                                 // still in use
		h.onOpen["bad"] = func(context.Context) error { <-openGate; return nil } // arrives after Close
		late := h.start(t.Context(), "bad")

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		start := time.Now()
		h.Close(ctx)
		if d := time.Since(start); d != 5*time.Second {
			t.Fatalf("took %v", d)
		}
		wantUnavailable(t, wantDone(t, late))
		h.wantClosed("dev", true)
		release()
		close(closeGate)
		close(openGate)
		synctest.Wait()
		for _, name := range []string{"main", "dev", "bad"} {
			if p := h.last(name); p.closes.Load() != 1 || !p.closed.Load() {
				t.Fatalf("%q closed %d times", name, p.closes.Load())
			}
		}
	})
}

func TestManyCallersManyDatabases(t *testing.T) {
	testPools(t, 3, func(t *testing.T, h *poolsHarness) {
		h.found = []string{"main", "d1", "d2", "d3", "d4", "d5", "d6", "d7"}
		for _, name := range h.found {
			h.onOpen[name] = func(context.Context) error { time.Sleep(time.Millisecond); return nil }
			h.onClose[name] = func() { time.Sleep(time.Millisecond) }
		}
		var served atomic.Int32
		var wg sync.WaitGroup
		for i := range 64 {
			wg.Go(func() {
				for j := range 5 {
					name := h.found[(i+j)%len(h.found)]
					ctx, cancel := context.WithCancel(t.Context())
					if (i+j)%7 == 0 {
						ctx, cancel = context.WithTimeout(t.Context(), time.Duration(i)*time.Millisecond/4)
					}
					err := h.WithSession(ctx, name, app.SessionOptions{}, func(_ context.Context, s app.Session) error {
						if got := s.(*fakePool).name; got != name {
							t.Errorf("asked for %q, got %q", name, got)
						}
						time.Sleep(time.Millisecond)
						served.Add(1)
						return nil
					})
					cancel()
					if err != nil && !errors.Is(err, context.DeadlineExceeded) {
						t.Error(err)
					}
				}
			})
		}
		wg.Wait()
		h.Close(t.Context())
		if h.maxLive > 3 || h.live != 0 || served.Load() < 64 {
			t.Fatalf("max live %d, live %d, served %d", h.maxLive, h.live, served.Load())
		}
		for name, pools := range h.opened {
			if slices.ContainsFunc(pools, func(p *fakePool) bool { return p.closes.Load() != 1 }) {
				t.Fatalf("a pool of %q was not closed exactly once", name)
			}
		}
	})
}
