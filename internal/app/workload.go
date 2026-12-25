package app

import (
	"context"
	"slices"

	"github.com/Diaszano/pgscope/internal/domain/fault"
)

// WorkloadReader reads the statistics of the statements that ran in a database.
type WorkloadReader interface {
	// TopQueries reads pg_stat_statements of the current database. sortBy is "resources", "mean_time" or "total_time".
	TopQueries(ctx context.Context, s Session, sortBy string, limit int, b Bounds) (Page, error)
}

// Workload reads the statistics of the statements of several databases in one call.
type Workload struct {
	pools    *Pools
	reader   WorkloadReader
	maxBytes int
}

// NewWorkload returns a Workload that borrows sessions from p. maxBytes limits the response of a call.
func NewWorkload(p *Pools, r WorkloadReader, maxBytes int) *Workload {
	return &Workload{pools: p, reader: r, maxBytes: maxBytes}
}

// TopQueries reads the slowest or most expensive statements of each database, cut to its share of the response.
// limit applies only to the orderings by time, as in the Python version.
func (w *Workload) TopQueries(ctx context.Context, databases []string, sortBy string, limit int) ([]Outcome[Page], error) {
	if !slices.Contains([]string{"resources", "mean_time", "total_time"}, sortBy) {
		return nil, fault.New("INVALID_ARGUMENT", "Invalid sort criteria. Please use 'resources' or 'mean_time' or 'total_time'.", false)
	}
	if limit < 1 {
		return nil, fault.New("INVALID_ARGUMENT", "limit must be at least 1.", false)
	}
	b := Bounds{Bytes: share(w.maxBytes, databases)}
	return Across(ctx, w.pools, databases, catalogSession, func(ctx context.Context, s Session) (Page, error) {
		return w.reader.TopQueries(ctx, s, sortBy, limit, b)
	})
}
