package app

import (
	"context"
	"time"

	"github.com/Diaszano/pgscope/internal/domain/access"
)

// Result holds the rows of one query.
type Result struct {
	Columns []string
	Rows    [][]any
}

// Session is one transaction on one connection. It is not safe for concurrent use.
type Session interface {
	Query(ctx context.Context, sql string, args ...any) (Result, error)
	// Untrusted reports whether a name could reach code that is neither built in nor from an allowed extension.
	Untrusted(ctx context.Context, n access.Names, functions, extensions []string) (bool, error)
}

// SessionOptions configures one session.
type SessionOptions struct {
	ReadOnly bool
	Timeout  time.Duration // for the whole session; 0 means none
}

// Pool lends sessions of one database. It is safe for concurrent use.
type Pool interface {
	// WithSession runs fn in a transaction that always ends in rollback.
	WithSession(ctx context.Context, o SessionOptions, fn func(context.Context, Session) error) error
	Close()
}

// Connector opens the pool of one database; an empty name means the one in the URI.
type Connector interface {
	// Open must not tie the pool to ctx, which ends as soon as Open returns.
	Open(ctx context.Context, database string) (Pool, error)
}
