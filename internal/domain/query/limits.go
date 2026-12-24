// Package query resolves the limits of one client query.
package query

import (
	"time"

	"github.com/Diaszano/pgscope/internal/domain/fault"
)

// Budget holds the configured row and time limits of client queries.
type Budget struct {
	Enabled                     bool
	DefaultRows, HardRows       int
	DefaultTimeout, HardTimeout time.Duration
}

// Limits are the ones that apply to one query.
type Limits struct {
	Rows    int
	Timeout time.Duration
}

// Resolve applies the arguments of the client, nil when omitted, to the budget.
func Resolve(b Budget, maxRows, timeoutSeconds *int) (Limits, error) {
	if !b.Enabled && (maxRows != nil || timeoutSeconds != nil) {
		return Limits{}, fault.New("INVALID_QUERY_OPTIONS", "Query guardrails must be enabled before setting query limits.", false)
	}
	rows, err := resolve("max_rows", maxRows, b.DefaultRows, b.HardRows)
	if err != nil {
		return Limits{}, err
	}
	seconds, err := resolve("timeout_seconds", timeoutSeconds, int(b.DefaultTimeout/time.Second), int(b.HardTimeout/time.Second))
	if err != nil {
		return Limits{}, err
	}
	return Limits{Rows: rows, Timeout: time.Duration(seconds) * time.Second}, nil
}

func resolve(name string, value *int, def, hard int) (int, error) {
	switch {
	case value == nil:
		return def, nil
	case *value <= 0:
		return 0, fault.New("INVALID_QUERY_OPTIONS", name+" must be a positive integer.", false)
	case *value > hard:
		return 0, fault.New("LIMIT_EXCEEDED", name+" exceeds the configured limit.", false)
	}
	return *value, nil
}
