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

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Unix(1_000_000, 0)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type discoverer struct {
	calls atomic.Int32
	fn    func(ctx context.Context) ([]string, error)
}

func (d *discoverer) Discover(ctx context.Context) ([]string, error) {
	d.calls.Add(1)
	return d.fn(ctx)
}

func fixed(names ...string) func(context.Context) ([]string, error) {
	return func(context.Context) ([]string, error) { return names, nil }
}

func names(t *testing.T, infos []app.DatabaseInfo) []string {
	t.Helper()
	out := make([]string, len(infos))
	for i, in := range infos {
		if in.Name == nil {
			t.Fatalf("item %d has nil name", i)
		}
		out[i] = *in.Name
	}
	return out
}

func newDir(cfg app.DirectoryConfig, d app.Discoverer, now func() time.Time) *app.Directory {
	cfg.AutoDiscover = true
	return app.NewDirectory(cfg, d, now)
}

func TestLegacyModeNeverDiscovers(t *testing.T) {
	d := &discoverer{fn: fixed("a")}
	dir := app.NewDirectory(app.DirectoryConfig{Default: "main"}, d, newClock().Now)
	got, err := dir.List(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name == nil || *got[0].Name != "main" || !got[0].IsDefault ||
		got[0].ConnectionState != database.NotConnected || got[0].CatalogStale {
		t.Fatalf("unexpected list %+v", got)
	}
	if d.calls.Load() != 0 {
		t.Fatalf("Discover called %d times", d.calls.Load())
	}

	got, err = app.NewDirectory(app.DirectoryConfig{}, d, newClock().Now).List(t.Context(), false)
	if err != nil || len(got) != 1 || got[0].Name != nil || !got[0].IsDefault {
		t.Fatalf("empty default: %+v, %v", got, err)
	}
}

func TestListIsCachedUntilTTL(t *testing.T) {
	clk := newClock()
	d := &discoverer{fn: fixed("b", "a")}
	dir := newDir(app.DirectoryConfig{Default: "a", TTL: time.Minute}, d, clk.Now)
	for range 2 {
		got, err := dir.List(t.Context(), false)
		if err != nil {
			t.Fatal(err)
		}
		if n := names(t, got); n[0] != "a" || n[1] != "b" || !got[0].IsDefault || got[1].IsDefault {
			t.Fatalf("unexpected list %+v", got)
		}
	}
	if d.calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", d.calls.Load())
	}
	clk.Advance(time.Minute)
	if _, err := dir.List(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if d.calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", d.calls.Load())
	}
}

func TestListReturnsACopy(t *testing.T) {
	dir := newDir(app.DirectoryConfig{TTL: time.Minute}, &discoverer{fn: fixed("a")}, newClock().Now)
	first, _ := dir.List(t.Context(), false)
	*first[0].Name = "changed"
	first[0].IsDefault = true
	second, _ := dir.List(t.Context(), false)
	if *second[0].Name != "a" || second[0].IsDefault {
		t.Fatalf("cache was changed by the caller: %+v", second[0])
	}

	legacy := app.NewDirectory(app.DirectoryConfig{Default: "main"}, nil, newClock().Now)
	l1, _ := legacy.List(t.Context(), false)
	*l1[0].Name = "changed"
	if l2, _ := legacy.List(t.Context(), false); *l2[0].Name != "main" {
		t.Fatalf("legacy default was changed by the caller: %s", *l2[0].Name)
	}
}

func TestForcedRefreshRunsAtMostEvery5Seconds(t *testing.T) {
	clk := newClock()
	d := &discoverer{fn: fixed("a")}
	dir := newDir(app.DirectoryConfig{TTL: time.Hour}, d, clk.Now)
	list := func(refresh bool) {
		t.Helper()
		if _, err := dir.List(t.Context(), refresh); err != nil {
			t.Fatal(err)
		}
	}
	list(true)
	clk.Advance(4 * time.Second)
	list(true)
	if d.calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", d.calls.Load())
	}
	clk.Advance(time.Second)
	list(true)
	if d.calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", d.calls.Load())
	}
}

func TestConcurrentCallsShareOneDiscovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		d := &discoverer{fn: func(context.Context) ([]string, error) { <-release; return []string{"a"}, nil }}
		dir := newDir(app.DirectoryConfig{TTL: time.Minute}, d, time.Now)
		var wg sync.WaitGroup
		for range 50 {
			wg.Go(func() {
				if _, err := dir.List(t.Context(), false); err != nil {
					t.Error(err)
				}
			})
		}
		synctest.Wait()
		close(release)
		wg.Wait()
		if d.calls.Load() != 1 {
			t.Fatalf("calls = %d, want 1", d.calls.Load())
		}
	})
}

func TestCancelledCallerDoesNotCancelTheOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		d := &discoverer{fn: func(ctx context.Context) ([]string, error) {
			select {
			case <-release:
				return []string{"a"}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}}
		dir := newDir(app.DirectoryConfig{TTL: time.Minute}, d, time.Now)
		ctx, cancel := context.WithCancel(t.Context())
		var cancelledErr, otherErr error
		var other []app.DatabaseInfo
		var wg sync.WaitGroup
		// The caller that will be cancelled starts the discovery, so it owns it.
		wg.Go(func() { _, cancelledErr = dir.List(ctx, false) })
		synctest.Wait()
		wg.Go(func() { other, otherErr = dir.List(t.Context(), false) })
		synctest.Wait()
		cancel()
		synctest.Wait()
		close(release)
		wg.Wait()
		if !errors.Is(cancelledErr, context.Canceled) {
			t.Fatalf("cancelled caller got %v", cancelledErr)
		}
		if otherErr != nil || len(other) != 1 {
			t.Fatalf("other caller got %+v, %v", other, otherErr)
		}
	})
}

func TestStaleListIsServedDuringGrace(t *testing.T) {
	clk := newClock()
	fail := false
	d := &discoverer{fn: func(context.Context) ([]string, error) {
		if fail {
			return nil, errors.New("boom")
		}
		return []string{"a"}, nil
	}}
	dir := newDir(app.DirectoryConfig{TTL: time.Minute}, d, clk.Now) // grace = min(300s, 2m) = 2m
	if _, err := dir.List(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	fail = true
	clk.Advance(time.Minute + 2*time.Minute)
	got, err := dir.List(t.Context(), false)
	if err != nil || len(got) != 1 || !got[0].CatalogStale {
		t.Fatalf("within grace: %+v, %v", got, err)
	}
	clk.Advance(time.Second)
	if _, err := dir.List(t.Context(), false); err == nil {
		t.Fatal("expected an error past the grace period")
	}
}

func TestStaleGraceIsCappedAt300Seconds(t *testing.T) {
	clk := newClock()
	fail := false
	d := &discoverer{fn: func(context.Context) ([]string, error) {
		if fail {
			return nil, errors.New("boom")
		}
		return []string{"a"}, nil
	}}
	dir := newDir(app.DirectoryConfig{TTL: time.Hour}, d, clk.Now)
	if _, err := dir.List(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	fail = true
	clk.Advance(time.Hour + 300*time.Second)
	if got, err := dir.List(t.Context(), false); err != nil || !got[0].CatalogStale {
		t.Fatalf("at the cap: %+v, %v", got, err)
	}
	clk.Advance(time.Second)
	if _, err := dir.List(t.Context(), false); err == nil {
		t.Fatal("expected an error past the cap")
	}
}

func TestDiscoveryTimesOutAfter10Seconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &discoverer{fn: func(ctx context.Context) ([]string, error) { <-ctx.Done(); return nil, ctx.Err() }}
		dir := newDir(app.DirectoryConfig{TTL: time.Minute}, d, time.Now)
		done := make(chan error, 1)
		go func() { _, err := dir.List(t.Context(), false); done <- err }()
		time.Sleep(10*time.Second - time.Nanosecond)
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("returned before 10s: %v", err)
		default:
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		// A blocking receive would let the fake clock run to any later deadline and still pass.
		select {
		case err := <-done:
			var fe *fault.Error
			if !errors.As(err, &fe) || fe.Code != "DATABASE_UNAVAILABLE" {
				t.Fatalf("got %v", err)
			}
		default:
			t.Fatal("still blocked at 10s")
		}
	})
}

func TestFailureHidesTheCause(t *testing.T) {
	d := &discoverer{fn: func(context.Context) ([]string, error) {
		return nil, errors.New("connect postgres://u:s3cret@h/db password=s3cret")
	}}
	_, err := newDir(app.DirectoryConfig{TTL: time.Minute}, d, newClock().Now).List(t.Context(), false)
	var fe *fault.Error
	if !errors.As(err, &fe) || fe.Code != "DATABASE_UNAVAILABLE" || !fe.Retryable || fe.Message != "Database discovery is unavailable" {
		t.Fatalf("got %#v", err)
	}
	for e := err; e != nil; e = errors.Unwrap(e) {
		if strings.Contains(e.Error(), "s3cret") || strings.Contains(fmt.Sprintf("%+v", e), "s3cret") {
			t.Fatalf("leak in %v", e)
		}
	}
}

func TestIneligibleDefaultIsAConfigurationError(t *testing.T) {
	clk := newClock()
	found := []string{"a"}
	d := &discoverer{fn: func(context.Context) ([]string, error) { return found, nil }}
	dir := newDir(app.DirectoryConfig{Default: "x", TTL: time.Minute}, d, clk.Now)
	found = []string{"a", "x"}
	if _, err := dir.List(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	found = []string{"a"}
	clk.Advance(time.Minute)
	_, err := dir.List(t.Context(), false)
	var fe *fault.Error
	if !errors.As(err, &fe) || fe.Code != "DATABASE_NOT_ALLOWED" || fe.Retryable || fe.Message != "The default database is not eligible" {
		t.Fatalf("got %#v", err)
	}
	// The old list stays in place: with the default back, a cached read must not rediscover.
	found = []string{"a", "x"}
	calls := d.calls.Load()
	clk.Advance(-time.Minute)
	got, err := dir.List(t.Context(), false)
	if err != nil || len(got) != 2 || d.calls.Load() != calls {
		t.Fatalf("old list replaced: %+v, %v", got, err)
	}
}

// blocking returns a Discoverer that ignores its context until release is closed.
func blocking(release chan struct{}, names ...string) *discoverer {
	return &discoverer{fn: func(context.Context) ([]string, error) { <-release; return names, nil }}
}

func TestDiscovererIgnoringItsContextIsStillBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		d := blocking(release, "a")
		dir := newDir(app.DirectoryConfig{TTL: time.Minute}, d, time.Now)
		start := time.Now()
		_, err := dir.List(t.Context(), false)
		var fe *fault.Error
		if !errors.As(err, &fe) || fe.Code != "DATABASE_UNAVAILABLE" || time.Since(start) != 10*time.Second {
			t.Fatalf("got %v after %v", err, time.Since(start))
		}
	})
}

func TestDiscovererIgnoringItsContextServesStaleList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		var calls atomic.Int32
		d := &discoverer{fn: func(context.Context) ([]string, error) {
			if calls.Add(1) > 1 {
				<-release
			}
			return []string{"a"}, nil
		}}
		dir := newDir(app.DirectoryConfig{TTL: time.Minute}, d, time.Now)
		if _, err := dir.List(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		got, err := dir.List(t.Context(), false)
		if err != nil || len(got) != 1 || !got[0].CatalogStale {
			t.Fatalf("got %+v, %v", got, err)
		}
	})
}

func TestRefreshDuringARunningRefreshJoinsIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		release := make(chan struct{})
		d := &discoverer{fn: func(context.Context) ([]string, error) {
			if calls.Add(1) == 1 {
				return []string{"a"}, nil
			}
			<-release
			return []string{"a", "b"}, nil
		}}
		dir := newDir(app.DirectoryConfig{TTL: time.Hour}, d, time.Now)
		if _, err := dir.List(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		results := make([][]app.DatabaseInfo, 2)
		for i := range results {
			wg.Go(func() { results[i], _ = dir.List(t.Context(), true) })
			synctest.Wait()
		}
		close(release)
		wg.Wait()
		for i, r := range results {
			if len(r) != 2 {
				t.Fatalf("caller %d got %d databases, want the refreshed 2", i, len(r))
			}
		}
		if calls.Load() != 2 {
			t.Fatalf("calls = %d, want 2", calls.Load())
		}
	})
}

func TestRefreshJoinsAColdStartDiscovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		d := blocking(release, "a")
		dir := newDir(app.DirectoryConfig{TTL: time.Minute}, d, time.Now)
		var wg sync.WaitGroup
		for _, refresh := range []bool{false, true} {
			wg.Go(func() {
				if _, err := dir.List(t.Context(), refresh); err != nil {
					t.Error(err)
				}
			})
			synctest.Wait()
		}
		close(release)
		wg.Wait()
		if d.calls.Load() != 1 {
			t.Fatalf("calls = %d, want 1", d.calls.Load())
		}
	})
}

func TestPanicInDiscovererIsHidden(t *testing.T) {
	d := &discoverer{fn: func(context.Context) ([]string, error) { panic("password=s3cret") }}
	_, err := newDir(app.DirectoryConfig{TTL: time.Minute}, d, newClock().Now).List(t.Context(), false)
	var fe *fault.Error
	if !errors.As(err, &fe) || fe.Code != "DATABASE_UNAVAILABLE" || strings.Contains(fmt.Sprintf("%+v", err), "s3cret") {
		t.Fatalf("got %#v", err)
	}
}

func TestCancelledRefreshLeavesTheWindowOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &discoverer{fn: fixed("a")}
		dir := newDir(app.DirectoryConfig{TTL: time.Hour}, d, time.Now)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := dir.List(ctx, true)
		synctest.Wait() // lets any wrongly started discovery finish before counting
		if !errors.Is(err, context.Canceled) || d.calls.Load() != 0 {
			t.Fatalf("err = %v, calls = %d", err, d.calls.Load())
		}
		if _, err := dir.List(t.Context(), true); err != nil || d.calls.Load() != 1 {
			t.Fatalf("err = %v, calls = %d", err, d.calls.Load())
		}
	})
}

func notAllowed(t *testing.T, err error) {
	t.Helper()
	var fe *fault.Error
	if !errors.As(err, &fe) || fe.Code != "DATABASE_NOT_ALLOWED" || fe.Retryable ||
		fe.Message != "The requested database is not available." {
		t.Fatalf("got %#v", err)
	}
}

func TestAuthorizeWithoutDiscovery(t *testing.T) {
	d := &discoverer{fn: fixed("other")}
	dir := app.NewDirectory(app.DirectoryConfig{Default: "main"}, d, newClock().Now)
	for _, req := range []string{"", "main"} {
		name, eligible, err := dir.Authorize(t.Context(), req)
		if err != nil || name != "main" || len(eligible) != 1 || eligible[0] != "main" {
			t.Fatalf("%q: %q, %v, %v", req, name, eligible, err)
		}
	}
	_, _, err := dir.Authorize(t.Context(), "secret_db")
	notAllowed(t, err)
	if strings.Contains(err.Error(), "secret_db") {
		t.Fatalf("leak in %v", err)
	}
	if d.calls.Load() != 0 {
		t.Fatalf("Discover called %d times", d.calls.Load())
	}

	name, _, err := app.NewDirectory(app.DirectoryConfig{}, d, newClock().Now).Authorize(t.Context(), "")
	if err != nil || name != "" {
		t.Fatalf("empty default: %q, %v", name, err)
	}
}

func TestAuthorizeWithDiscovery(t *testing.T) {
	d := &discoverer{fn: fixed("app", "main")}
	dir := newDir(app.DirectoryConfig{Default: "main", TTL: time.Minute}, d, newClock().Now)
	for req, want := range map[string]string{"": "main", "app": "app"} {
		name, eligible, err := dir.Authorize(t.Context(), req)
		if err != nil || name != want || len(eligible) != 2 {
			t.Fatalf("%q: %q, %v, %v", req, name, eligible, err)
		}
	}
	if d.calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", d.calls.Load())
	}
	_, _, err := dir.Authorize(t.Context(), "App")
	notAllowed(t, err)
}

func TestAuthorizeForcesARefreshForAnUnknownName(t *testing.T) {
	found := []string{"main"}
	d := &discoverer{fn: func(context.Context) ([]string, error) { return found, nil }}
	dir := newDir(app.DirectoryConfig{Default: "main", TTL: time.Minute}, d, newClock().Now)
	if _, _, err := dir.Authorize(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	found = []string{"main", "new"}
	name, _, err := dir.Authorize(t.Context(), "new")
	if err != nil || name != "new" || d.calls.Load() != 2 {
		t.Fatalf("%q, %v, calls %d", name, err, d.calls.Load())
	}
}

func TestAuthorizeRepeatedMissesDiscoverAtMostTwice(t *testing.T) {
	d := &discoverer{fn: fixed("main")}
	dir := newDir(app.DirectoryConfig{Default: "main", TTL: time.Minute}, d, newClock().Now)
	for range 10 {
		_, _, err := dir.Authorize(t.Context(), "missing")
		notAllowed(t, err)
	}
	if d.calls.Load() > 2 {
		t.Fatalf("calls = %d, want at most 2", d.calls.Load())
	}
}

func TestAuthorizeAllWithDiscovery(t *testing.T) {
	d := &discoverer{fn: fixed("app", "main")}
	dir := newDir(app.DirectoryConfig{Default: "main", TTL: time.Minute}, d, newClock().Now)
	got, eligible, errs := dir.AuthorizeAll(t.Context(), []string{"", "app", "missing"})
	if !slices.Equal(got, []string{"main", "app", "missing"}) || !slices.Equal(eligible, []string{"app", "main"}) {
		t.Fatalf("names = %q, eligible = %q", got, eligible)
	}
	if len(errs) != 3 || errs[0] != nil || errs[1] != nil {
		t.Fatalf("errs = %v", errs)
	}
	notAllowed(t, errs[2])
	if d.calls.Load() > 2 {
		t.Fatalf("calls = %d, want at most 2", d.calls.Load())
	}
}

func TestAuthorizeAllDiscoversAtMostTwice(t *testing.T) {
	d := &discoverer{fn: fixed("main")}
	dir := newDir(app.DirectoryConfig{Default: "main", TTL: time.Minute}, d, newClock().Now)
	requested := make([]string, 100)
	for i := range requested {
		requested[i] = fmt.Sprintf("missing%d", i)
	}
	_, _, errs := dir.AuthorizeAll(t.Context(), requested)
	if len(errs) != len(requested) {
		t.Fatalf("got %d errors", len(errs))
	}
	for _, err := range errs {
		notAllowed(t, err)
	}
	if d.calls.Load() > 2 {
		t.Fatalf("calls = %d, want at most 2", d.calls.Load())
	}
}

func TestAuthorizeAllWhenDiscoveryFails(t *testing.T) {
	d := &discoverer{fn: func(context.Context) ([]string, error) { return nil, errors.New("password=s3cret") }}
	dir := newDir(app.DirectoryConfig{Default: "main", TTL: time.Minute}, d, newClock().Now)
	_, eligible, errs := dir.AuthorizeAll(t.Context(), []string{"", "app"})
	if len(errs) != 2 || eligible != nil {
		t.Fatalf("eligible = %q, errs = %v", eligible, errs)
	}
	for _, err := range errs {
		wantFault(t, err, "DATABASE_UNAVAILABLE", "Database discovery is unavailable")
	}
	if d.calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", d.calls.Load())
	}
}

func TestAuthorizeAllKeepsTheFoundNamesWhenTheRefreshFails(t *testing.T) {
	found := []string{"app", "main"}
	d := &discoverer{fn: func(context.Context) ([]string, error) { return found, nil }}
	dir := newDir(app.DirectoryConfig{Default: "main", TTL: time.Minute}, d, newClock().Now)
	if _, err := dir.List(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	found = []string{"app"} // without the default, the refresh is an error
	_, _, errs := dir.AuthorizeAll(t.Context(), []string{"app", "missing"})
	if errs[0] != nil || errs[1] == nil {
		t.Fatalf("errs = %v", errs)
	}
}

func TestAuthorizeAllWithoutDiscovery(t *testing.T) {
	d := &discoverer{fn: fixed("other")}
	dir := app.NewDirectory(app.DirectoryConfig{Default: "main"}, d, newClock().Now)
	got, eligible, errs := dir.AuthorizeAll(t.Context(), []string{"", "other", "main"})
	if !slices.Equal(got, []string{"main", "other", "main"}) || !slices.Equal(eligible, []string{"main"}) {
		t.Fatalf("names = %q, eligible = %q", got, eligible)
	}
	if errs[0] != nil || errs[2] != nil {
		t.Fatalf("errs = %v", errs)
	}
	notAllowed(t, errs[1])
	if d.calls.Load() != 0 {
		t.Fatalf("Discover called %d times", d.calls.Load())
	}
}
