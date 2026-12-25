package app

import "context"

// Bind exposes bind to the tests.
func (e *Executor) Bind(ctx context.Context, s Session, sql string, analyze bool) (string, bool, error) {
	return e.bind(ctx, s, sql, analyze)
}
