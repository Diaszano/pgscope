package app

import (
	"context"

	"github.com/Diaszano/pgscope/internal/domain/health"
)

// HealthReader reads the health statistics of a database in a session.
type HealthReader interface {
	// Database returns the name of the current database.
	Database(ctx context.Context, s Session) (string, error)
	// Check runs the checks of one health type, in the order of the Python version.
	Check(ctx context.Context, s Session, healthType string) ([]health.Finding, error)
}

// Health checks the health of several databases in one call.
type Health struct {
	pools    *Pools
	reader   HealthReader
	maxBytes int
}

// NewHealth returns a Health that borrows sessions from p. maxBytes limits the response of a call.
func NewHealth(p *Pools, r HealthReader, maxBytes int) *Health {
	return &Health{pools: p, reader: r, maxBytes: maxBytes}
}

// Analyze runs the checks of spec, such as "index, buffer" or "all", in each database. An invalid spec fails the
// whole call; a report that does not fit in the share of its database, measured with cost, is RESULT_TOO_LARGE.
func (h *Health) Analyze(ctx context.Context, databases []string, spec string, cost func(health.Report) int) ([]Outcome[health.Report], error) {
	types, err := health.Types(spec)
	if err != nil {
		return nil, err
	}
	bytes := share(h.maxBytes, databases)
	return Across(ctx, h.pools, databases, catalogSession, func(ctx context.Context, s Session) (health.Report, error) {
		name, err := h.reader.Database(ctx, s)
		if err != nil {
			return health.Report{}, err
		}
		var findings []health.Finding
		for _, t := range types {
			found, err := h.reader.Check(ctx, s, t)
			if err != nil {
				return health.Report{}, err
			}
			findings = append(findings, found...)
		}
		report := health.NewReport(name, findings)
		if cost(report) > bytes {
			return health.Report{}, ErrResultTooLarge()
		}
		return report, nil
	})
}
