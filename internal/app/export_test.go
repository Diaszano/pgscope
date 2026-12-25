package app

import (
	"context"
	"time"
)

// Bind exposes bind to the tests.
func (e *Executor) Bind(ctx context.Context, s Session, sql string, analyze bool) (string, bool, error) {
	return e.bind(ctx, s, sql, analyze)
}

// SetNow replaces the clock of the index analysis.
func (e *Executor) SetNow(now func() time.Time) { e.now = now }
