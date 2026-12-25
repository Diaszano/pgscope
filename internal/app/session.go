package app

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Diaszano/pgscope/internal/domain/access"
	"github.com/Diaszano/pgscope/internal/domain/indexing"
	"github.com/Diaszano/pgscope/internal/domain/plan"
)

// Result holds the rows of one query.
type Result struct {
	Columns []string
	Rows    [][]any
}

// Bounds limit what Select reads.
type Bounds struct {
	Rows  int // 0 means no row limit
	Bytes int // sum of the Cost of the rows
}

// Page holds the rows that Select kept.
type Page struct {
	Columns []string          // repeated names get a suffix, as in id, id_2
	Rows    []json.RawMessage // one object per row, with its keys in column order
	Last    []*string         // PostgreSQL text of the last row kept, nil for NULL
	Limit   string            // "", "max_rows" or "max_result_bytes": the one that cut the result
}

// Cost is the size of a row in a response that carries it twice: as JSON and inside a JSON string.
func Cost(raw []byte) int {
	quoted, _ := json.Marshal(string(raw)) // a string always encodes
	return len(raw) + len(quoted)
}

// Session is one transaction on one connection. It is not safe for concurrent use.
type Session interface {
	Query(ctx context.Context, sql string, args ...any) (Result, error)
	// Select reads the rows of one SELECT through a cursor and stops at the bounds.
	Select(ctx context.Context, sql string, args []any, b Bounds) (Page, error)
	// Read reads the rows of one statement that a cursor cannot run, such as EXPLAIN or SHOW.
	Read(ctx context.Context, sql string, b Bounds) (Page, error)
	// ReadSimple is Read by the simple protocol, which leaves the $n of EXPLAIN (GENERIC_PLAN) to the server. It
	// runs every statement of sql.
	ReadSimple(ctx context.Context, sql string, b Bounds) (Page, error)
	// Untrusted reports whether a name could reach code that is neither built in nor from an allowed extension.
	Untrusted(ctx context.Context, n access.Names, functions, extensions []string) (bool, error)
	// UniqueKey reports whether column is the only key of a valid unique B-tree index of an ordinary table, and
	// NOT NULL: then ordering by it alone is total. An empty schema means the table that search_path finds.
	UniqueKey(ctx context.Context, schema, table, column string) (bool, error)
	// Savepoint runs fn after SAVEPOINT; an error of fn rolls back to it, so the transaction goes on.
	Savepoint(ctx context.Context, fn func() error) error
	// Describe returns the type name of each $n of one statement, without running it; "" for a type without a name.
	Describe(ctx context.Context, sql string) ([]string, error)
	// ColumnStats returns the type and the statistics of a column, both SQL names, or nil when it is not found.
	ColumnStats(ctx context.Context, table, column string) (*plan.ColumnStats, error)
	// WithIndexes creates hypothetical indexes, runs fn, and removes them whatever happens. EXTENSION_NOT_INSTALLED
	// without hypopg.
	WithIndexes(ctx context.Context, definitions []string, fn func(context.Context) error) error
}

// Statement is one statement of a workload.
type Statement struct {
	SQL    string
	Weight float64 // calls * mean time; 1 for the client's queries
}

// IndexReader reads what the index analysis needs of a database.
type IndexReader interface {
	// Statements reads pg_stat_statements of the current database, as _get_query_stats_direct.
	Statements(ctx context.Context, s Session) ([]Statement, error)
	// Analyzed reports whether any user table was ever analyzed, by hand or by autovacuum.
	Analyzed(ctx context.Context, s Session) (bool, error)
	// Table reads what the search needs of a table; nil when the name is not a table, partitioned table or
	// materialized view the role can see.
	Table(ctx context.Context, s Session, table string, columns []string) (*indexing.Table, error)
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
	// Script runs sql, which may hold several statements, outside a transaction of pgscope and without a time
	// limit. It returns the rows of the last statement that fit in b.Bytes, its command tag, and the time the
	// statements took, without the wait for a connection.
	Script(ctx context.Context, sql string, b Bounds) (Execution, error)
	Close()
}

// Connector opens the pool of one database; an empty name means the one in the URI.
type Connector interface {
	// Open must not tie the pool to ctx, which ends as soon as Open returns.
	Open(ctx context.Context, database string) (Pool, error)
}
