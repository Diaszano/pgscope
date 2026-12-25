package app

import (
	"context"

	"github.com/Diaszano/pgscope/internal/domain/access"
	"github.com/Diaszano/pgscope/internal/domain/indexing"
	"github.com/Diaszano/pgscope/internal/domain/plan"
)

// Binder reads bind parameters, hypothetical indexes and the columns of conditions with the parser. Every error is a *fault.Error.
type Binder interface {
	Parameters(sql string) (params []plan.Parameter, like bool, err error) // only of a single statement
	// Replace puts literals[i] in place of the i-th $n; an empty one keeps it. SQL_VALIDATION_FAILED if the statements change.
	Replace(sql string, literals []string) (string, error)
	// HypotheticalIndex builds "CREATE INDEX ON t USING m (cols)" and the facts of SELECT hypopg_create_index('<it>').
	HypotheticalIndex(table string, columns []string, using string) (definition string, facts access.Facts, err error)
	// Conditions returns the columns of each table used in WHERE, JOIN ... ON, HAVING and ORDER BY of a single
	// SELECT, subqueries and CTEs included. system reports a statement that reads no table outside pg_ and aurora_.
	// SQL_VALIDATION_FAILED when the text is not one SELECT.
	Conditions(sql string) (usages []indexing.Usage, system bool, err error)
}

// genericPlanVersion is the first server_version_num whose EXPLAIN takes GENERIC_PLAN.
const genericPlanVersion = 160000

// bind returns the text to explain and whether it needs GENERIC_PLAN. The server plans a text with $n by itself
// from version 16, except with ANALYZE, which runs it, and with LIKE, whose plan needs a value. Otherwise every $n
// becomes a value of the column it is compared with, or of its type.
func (e *Executor) bind(ctx context.Context, s Session, sql string, analyze bool) (string, bool, error) {
	params, like, err := e.binder.Parameters(sql)
	if err != nil || len(params) == 0 {
		return sql, false, err
	}
	version, err := serverVersion(ctx, s)
	if err != nil {
		return "", false, err
	}
	literals := make([]string, len(params))
	if version >= genericPlanVersion && !analyze && !like {
		for i, p := range params {
			if p.Keyword == "INTERVAL" { // interval $1 is a syntax error, even in a generic plan
				literals[i] = plan.Literal(p, "", nil, "", "")
			}
		}
		sql, err = e.binder.Replace(sql, literals)
		return sql, true, err
	}
	var types []string
	err = s.Savepoint(ctx, func() (err error) {
		types, err = s.Describe(ctx, sql)
		return err
	})
	if err != nil && ctx.Err() != nil { // any other failure only leaves the types unknown
		return "", false, err
	}
	stats := map[[2]string]*plan.ColumnStats{}
	for i, p := range params {
		found, err := columnStats(ctx, s, p, stats)
		if err != nil {
			return "", false, err
		}
		serverType := "" // when the server could not describe the text, the text around $n decides
		if n := p.Number - 1; n >= 0 && n < len(types) {
			serverType = types[n]
		}
		literals[i] = plan.Literal(p, serverType, found, sql[:p.Start], sql[p.End:])
	}
	sql, err = e.binder.Replace(sql, literals)
	return sql, false, err
}

// columnStats returns the statistics of the column of p in the first of its tables that has it. cache keeps
// what each pair gave in this call.
func columnStats(ctx context.Context, s Session, p plan.Parameter, cache map[[2]string]*plan.ColumnStats) (*plan.ColumnStats, error) {
	if p.Column == "" {
		return nil, nil
	}
	for _, table := range p.Tables {
		key := [2]string{table, p.Column}
		found, ok := cache[key]
		if !ok {
			var err error
			if found, err = s.ColumnStats(ctx, table, p.Column); err != nil {
				return nil, err
			}
			cache[key] = found
		}
		if found != nil {
			return found, nil
		}
	}
	return nil, nil
}

func serverVersion(ctx context.Context, s Session) (int, error) {
	res, err := s.Query(ctx, "SELECT pg_catalog.current_setting('server_version_num')::int4")
	if err != nil {
		return 0, err
	}
	if len(res.Rows) != 1 || len(res.Rows[0]) != 1 {
		return 0, ErrDatabaseUnavailable()
	}
	version, ok := res.Rows[0][0].(int32)
	if !ok {
		return 0, ErrDatabaseUnavailable()
	}
	return int(version), nil
}
