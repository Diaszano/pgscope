package app

import (
	"context"
	"slices"
	"time"

	"github.com/Diaszano/pgscope/internal/domain/access"
	"github.com/Diaszano/pgscope/internal/domain/query"
)

const (
	readTimeout = 30 * time.Second
	// envelopeBytes is the share of the response limit kept for what surrounds the rows of one database.
	envelopeBytes = 1024
)

// Inspector parses SQL into the facts that the policy checks.
type Inspector func(sql string) (access.Facts, error)

// ExecutorConfig configures an Executor.
type ExecutorConfig struct {
	Restricted     bool
	Budget         query.Budget // its Enabled is the switch of the query guardrails
	MaxResultBytes int
	MaxConcurrency int // bounded queries at the same time in each database
	Pagination     PaginationConfig
}

// ExecuteRequest is one call of execute_sql. Nil limits were omitted by the client.
type ExecuteRequest struct {
	SQL                     string
	Databases               []string // none means the default database
	MaxRows, TimeoutSeconds *int
	Pagination              string // "", "none", "offset" or "keyset"
	PageSize                *int
	Principal               string // who may read the next pages: the user of the HTTP token, or empty
}

// Execution is the result of execute_sql in one database.
type Execution struct {
	Page
	Command string // the command tag of a script, as in UPDATE 3
	Elapsed time.Duration
	Paging  *Paging // of a paginated query
}

// Executor is the only way to run SQL written by the client. It is safe for concurrent use.
type Executor struct {
	pools       *Pools
	cfg         ExecutorConfig
	inspect     Inspector
	checkScript func(sql string) error
	paginator   Paginator
	binder      Binder
	indexReader IndexReader
	admission   *admission
	cursors     *cursors
	now         func() time.Time
}

// NewExecutor returns an Executor that borrows from p. checkScript refuses what a script must not run.
func NewExecutor(p *Pools, c ExecutorConfig, inspect Inspector, checkScript func(sql string) error, paginator Paginator, binder Binder,
	indexReader IndexReader,
) *Executor {
	return &Executor{
		pools: p, cfg: c, inspect: inspect, checkScript: checkScript, paginator: paginator, binder: binder, indexReader: indexReader,
		admission: newAdmission(c.MaxConcurrency), cursors: newCursors(c.Pagination.CursorTTL, c.Pagination.MaxCursors, time.Now), now: time.Now,
	}
}

// Scripts reports whether Execute runs r as a script: the only path where the SQL can change data.
func (e *Executor) Scripts(r ExecuteRequest) bool {
	return (r.Pagination == "" || r.Pagination == "none") && r.PageSize == nil && r.MaxRows == nil && r.TimeoutSeconds == nil &&
		!e.cfg.Restricted && !e.cfg.Budget.Enabled && len(distinct(r.Databases)) <= 1
}

// Execute checks the SQL once for the whole call, then runs it in each database. With several databases, or
// with the guardrails, it runs one read-only SELECT within the limits. Otherwise, in restricted mode it runs
// what the restricted policy accepts; in unrestricted mode, a script.
func (e *Executor) Execute(ctx context.Context, r ExecuteRequest) ([]Outcome[Execution], error) {
	switch r.Pagination {
	case "", "none":
		if r.PageSize != nil {
			return nil, invalidOptions("Query pagination requires a mode when page_size is provided.")
		}
	case "offset", "keyset":
		return e.firstPage(ctx, r)
	default:
		return nil, invalidOptions("Query pagination must be 'none', 'offset', or 'keyset'.")
	}
	n := max(len(distinct(r.Databases)), 1)
	bytes := share(e.cfg.MaxResultBytes, r.Databases)
	budget := e.cfg.Budget
	budget.Enabled = budget.Enabled || n > 1
	limits, err := query.Resolve(budget, r.MaxRows, r.TimeoutSeconds)
	if err != nil {
		return nil, err
	}
	trusted := e.cfg.Restricted || n > 1 // whether the restricted policy applies
	if !budget.Enabled && !trusted {
		if err := e.checkScript(r.SQL); err != nil {
			return nil, err
		}
		return across(ctx, e.pools, r.Databases, func(ctx context.Context, c *call, name string) (x Execution, err error) {
			err = e.pools.withPool(ctx, c, name, func(p Pool) (err error) {
				x, err = p.Script(ctx, r.SQL, Bounds{Bytes: bytes})
				return err
			})
			return x, err
		})
	}

	facts, err := e.inspect(r.SQL)
	if budget.Enabled {
		if err != nil {
			facts = access.Facts{} // the error is the one of the guardrails, as in the Python version
		}
		err = access.CheckSingleSelect(facts)
	}
	if err == nil && trusted {
		err = access.CheckRestricted(facts)
	}
	if err != nil {
		return nil, err
	}
	o, b := SessionOptions{ReadOnly: true, Timeout: readTimeout}, Bounds{Bytes: bytes}
	if budget.Enabled {
		o.Timeout, b.Rows = limits.Timeout, limits.Rows
	}
	run := func(ctx context.Context, c *call, name string) (x Execution, err error) {
		err = e.pools.withSession(ctx, c, name, o, func(ctx context.Context, s Session) error {
			if trusted {
				untrusted, err := s.Untrusted(ctx, facts.Names, access.AllowedFunctions(), access.AllowedExtensions())
				if err != nil {
					return err
				}
				if untrusted {
					return access.NotAllowed()
				}
			}
			start := time.Now()
			if facts.Statements[0] == "SelectStmt" {
				x.Page, err = s.Select(ctx, r.SQL, nil, b)
			} else { // EXPLAIN or SHOW, which only the restricted mode without guardrails accepts
				x.Page, err = s.Read(ctx, r.SQL, b)
			}
			x.Elapsed = time.Since(start)
			return err
		})
		return x, err
	}
	if !budget.Enabled {
		return across(ctx, e.pools, r.Databases, run)
	}
	return across(ctx, e.pools, r.Databases, e.bounded(limits.Timeout, run))
}

// bounded runs run once the admission lets it, before it takes a connection. One deadline covers the wait
// and the query, as in the Python version.
func (e *Executor) bounded(timeout time.Duration, run func(context.Context, *call, string) (Execution, error)) func(context.Context, *call, string) (Execution, error) {
	return func(ctx context.Context, c *call, name string) (Execution, error) {
		limited, cancel := context.WithTimeoutCause(ctx, timeout, ErrQueryTimeout())
		defer cancel()
		x, err := e.enter(limited, c, name, run)
		if err != nil && ctx.Err() == nil && limited.Err() != nil {
			return Execution{}, context.Cause(limited)
		}
		return x, err
	}
}

func (e *Executor) enter(ctx context.Context, c *call, name string, run func(context.Context, *call, string) (Execution, error)) (Execution, error) {
	leave, err := e.admission.enter(ctx, name)
	if err != nil {
		return Execution{}, err
	}
	defer leave()
	return run(ctx, c, name)
}

// share is the part of the response limit for the data of each database of a call. A limit below the
// envelope gives 0, which refuses any data that costs something, rather than a negative number.
func share(maxBytes int, databases []string) int {
	return max(maxBytes/max(len(distinct(databases)), 1)-envelopeBytes, 0)
}

func distinct(names []string) []string {
	names = slices.Clone(names)
	slices.Sort(names)
	return slices.Compact(names)
}
