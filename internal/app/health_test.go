package app_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/fault"
	"github.com/Diaszano/pgscope/internal/domain/health"
)

// fakeHealth gives one finding per health type, with the status in status; the database down fails.
type fakeHealth struct {
	mu     sync.Mutex
	types  []string
	status health.Status
	down   string
}

func (f *fakeHealth) Database(_ context.Context, s app.Session) (string, error) {
	return "current_" + s.(namedSession).name, nil
}

func (f *fakeHealth) Check(_ context.Context, s app.Session, healthType string) ([]health.Finding, error) {
	if s.(namedSession).name == f.down {
		return nil, app.ErrDatabaseUnavailable()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.types = append(f.types, healthType)
	return []health.Finding{{Check: healthType + ".check", Status: f.status}}, nil
}

func newHealth(t *testing.T, maxBytes int, f *fakeHealth) (*app.Health, *recorder) {
	t.Helper()
	r := &recorder{}
	dir := app.NewDirectory(app.DirectoryConfig{AutoDiscover: true, Default: "main", TTL: time.Minute}, r, time.Now)
	pools := app.NewPools(app.PoolsConfig{MaxPools: 2, Idle: time.Minute}, dir, r, time.Now)
	t.Cleanup(func() { pools.Close(context.Background()) })
	return app.NewHealth(pools, f, maxBytes), r
}

func reportCost(r health.Report) int { return 10 * len(r.Findings) }

func TestHealthRunsTheTypesInOrderInAReadOnlySession(t *testing.T) {
	f := &fakeHealth{status: health.Warning}
	h, r := newHealth(t, 1<<20, f)
	got, err := h.Analyze(t.Context(), nil, "buffer, index, buffer", reportCost)
	if err != nil || len(got) != 1 || got[0].Err != nil {
		t.Fatalf("got %+v, %v", got, err)
	}
	report := got[0].Data
	if report.Database != "current_main" || report.Status != health.Warning || len(report.Findings) != 2 || report.Findings[0].Check != "index.check" {
		t.Errorf("%+v", report)
	}
	if !slices.Equal(f.types, []string{"index", "buffer"}) {
		t.Errorf("types %v", f.types)
	}
	if len(r.opts) != 1 || r.opts[0] != (app.SessionOptions{ReadOnly: true, Timeout: 30 * time.Second}) {
		t.Errorf("sessions %+v", r.opts)
	}
}

func TestHealthRefusesAnInvalidTypeBeforeAnySession(t *testing.T) {
	f := &fakeHealth{}
	h, r := newHealth(t, 1<<20, f)
	got, err := h.Analyze(t.Context(), []string{"main", "other"}, "index, nope", reportCost)
	if fe, ok := err.(*fault.Error); !ok || fe.Code != "INVALID_HEALTH_TYPE" || got != nil { //nolint:errorlint // public errors wrap nothing
		t.Errorf("got %+v, %v", got, err)
	}
	if len(r.opts) != 0 {
		t.Errorf("sessions %+v", r.opts)
	}
}

func TestHealthOfTwoDatabasesWithOneDown(t *testing.T) {
	h, _ := newHealth(t, 1<<20, &fakeHealth{status: health.OK, down: "other"})
	got, err := h.Analyze(t.Context(), []string{"other", "main"}, "all", reportCost)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if fe, ok := got[0].Err.(*fault.Error); got[0].Database != "other" || !ok || fe.Code != "DATABASE_UNAVAILABLE" { //nolint:errorlint // see above
		t.Errorf("other: %+v", got[0])
	}
	if got[1].Database != "main" || got[1].Err != nil || len(got[1].Data.Findings) != 12 || got[1].Data.Status != health.OK {
		t.Errorf("main: %+v", got[1])
	}
}

func TestHealthReportLargerThanItsShareIsTooLarge(t *testing.T) {
	// Each database keeps 1024 bytes of its share for the envelope: 1024+20 fits two findings, not three.
	h, _ := newHealth(t, 1024+20, &fakeHealth{})
	if got, err := h.Analyze(t.Context(), nil, "index, vacuum", reportCost); err != nil || got[0].Err != nil {
		t.Errorf("got %+v, %v", got, err)
	}
	got, err := h.Analyze(t.Context(), nil, "index, vacuum, bloat", reportCost)
	if fe, ok := got[0].Err.(*fault.Error); err != nil || !ok || fe.Code != "RESULT_TOO_LARGE" { //nolint:errorlint // see above
		t.Errorf("got %+v, %v", got, err)
	}
}
