package app

import (
	"context"
	"time"

	"github.com/Diaszano/pgscope/internal/domain/access"
)

const readTimeout = 30 * time.Second

// Inspector parses SQL into the facts that the policy checks.
type Inspector func(sql string) (access.Facts, error)

// Reader is the only way to run SQL written by the client in a read-only transaction.
type Reader struct {
	pools   *Pools
	inspect Inspector
}

// NewReader returns a Reader that borrows sessions from p.
func NewReader(p *Pools, inspect Inspector) *Reader { return &Reader{pools: p, inspect: inspect} }

// Query runs sql in the requested database (empty means the default) if the restricted policy accepts it.
// shortcut: the result has no row limit, add one in stage 4, with execute_sql.
func (r *Reader) Query(ctx context.Context, database, sql string) (Result, error) {
	facts, err := r.inspect(sql)
	if err != nil {
		return Result{}, err
	}
	if err := access.CheckRestricted(facts); err != nil {
		return Result{}, err
	}
	var result Result
	err = r.pools.WithSession(ctx, database, SessionOptions{ReadOnly: true, Timeout: readTimeout}, func(ctx context.Context, s Session) error {
		untrusted, err := s.Untrusted(ctx, facts.Names, access.AllowedFunctions(), access.AllowedExtensions())
		if err != nil {
			return err
		}
		if untrusted {
			return access.NotAllowed()
		}
		result, err = s.Query(ctx, sql)
		return err
	})
	if err != nil {
		return Result{}, err
	}
	return result, nil
}
