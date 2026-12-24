package query_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Diaszano/pgscope/internal/domain/fault"
	"github.com/Diaszano/pgscope/internal/domain/query"
)

var budget = query.Budget{Enabled: true, DefaultRows: 200, HardRows: 5000, DefaultTimeout: 15 * time.Second, HardTimeout: 60 * time.Second}

func ptr(v int) *int { return &v }

func TestResolveWithinCeilings(t *testing.T) {
	for _, c := range []struct {
		rows, timeout *int
		want          query.Limits
	}{
		{ptr(1000), ptr(20), query.Limits{Rows: 1000, Timeout: 20 * time.Second}},
		{nil, nil, query.Limits{Rows: 200, Timeout: 15 * time.Second}},
		{ptr(5000), ptr(60), query.Limits{Rows: 5000, Timeout: 60 * time.Second}},
	} {
		got, err := query.Resolve(budget, c.rows, c.timeout)
		if err != nil || got != c.want {
			t.Errorf("Resolve(%v, %v) = %v, %v, want %v", c.rows, c.timeout, got, err, c.want)
		}
	}
}

func wantCode(t *testing.T, err error, code, message string) {
	t.Helper()
	failure, ok := errors.AsType[*fault.Error](err)
	if !ok || failure.Code != code || !strings.Contains(failure.Message, message) || failure.Retryable {
		t.Errorf("got %v, want %s with %q", err, code, message)
	}
}

func TestResolveRejectsAboveTheHardLimits(t *testing.T) {
	_, err := query.Resolve(budget, ptr(5001), nil)
	wantCode(t, err, "LIMIT_EXCEEDED", "max_rows exceeds the configured limit.")
	_, err = query.Resolve(budget, nil, ptr(61))
	wantCode(t, err, "LIMIT_EXCEEDED", "timeout_seconds exceeds the configured limit.")
	// Would overflow a time.Duration.
	_, err = query.Resolve(budget, nil, ptr(1<<62))
	wantCode(t, err, "LIMIT_EXCEEDED", "timeout_seconds")
}

func TestResolveRejectsValuesThatAreNotPositive(t *testing.T) {
	for _, v := range []int{0, -1} {
		_, err := query.Resolve(budget, ptr(v), nil)
		wantCode(t, err, "INVALID_QUERY_OPTIONS", "max_rows must be a positive integer.")
		_, err = query.Resolve(budget, nil, ptr(v))
		wantCode(t, err, "INVALID_QUERY_OPTIONS", "timeout_seconds must be a positive integer.")
	}
}

func TestDisabledGuardrailsRejectExplicitLimits(t *testing.T) {
	off := budget
	off.Enabled = false
	if got, err := query.Resolve(off, nil, nil); err != nil || got.Rows != 200 {
		t.Errorf("got %v, %v", got, err)
	}
	for _, args := range [][2]*int{{ptr(100), nil}, {nil, ptr(10)}} {
		_, err := query.Resolve(off, args[0], args[1])
		wantCode(t, err, "INVALID_QUERY_OPTIONS", "Query guardrails must be enabled before setting query limits.")
	}
}
