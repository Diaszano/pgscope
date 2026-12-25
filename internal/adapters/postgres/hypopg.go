package postgres

import (
	"context"

	"github.com/Diaszano/pgscope/internal/app"
)

// WithIndexes implements app.Session. The indexes of HypoPG belong to the backend and outlive ROLLBACK, so they
// are removed even when ctx has ended; if that fails too, the DISCARD ALL of the release removes them.
func (s session) WithIndexes(ctx context.Context, definitions []string, fn func(context.Context) error) error {
	schema, err := extensionSchema(ctx, s, "hypopg")
	if err != nil {
		return err
	}
	reset := "SELECT " + schema + ".hypopg_reset()"
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		_ = s.run(cleanup, reset)
	}()
	// A failed EXPLAIN aborts the transaction, and the reset would fail with it.
	return s.Savepoint(ctx, func() error {
		if err := s.run(ctx, reset); err != nil {
			return err
		}
		for _, definition := range definitions {
			created, err := s.Query(ctx, "SELECT 1 FROM "+schema+".hypopg_create_index($1::text)", definition)
			if err != nil {
				return err
			}
			if len(created.Rows) != 1 {
				return app.ErrHypotheticalIndex()
			}
		}
		return fn(ctx)
	})
}
