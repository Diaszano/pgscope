package app

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Diaszano/pgscope/internal/domain/access"
	"github.com/Diaszano/pgscope/internal/domain/fault"
	"github.com/Diaszano/pgscope/internal/domain/indexing"
	"github.com/Diaszano/pgscope/internal/domain/plan"
)

const (
	indexTimeout = 60 * time.Second // the session: checks, candidates, search and report
	searchTime   = 30 * time.Second // the search, as max_runtime_seconds of the Python version
	reportTime   = 55 * time.Second // the report after the search, which leaves the session time to end
	maxSkipped   = 200              // characters of a skipped query, as the Python version
)

// The reasons of the queries that are skipped for their kind.
const (
	reasonEmpty     = "The query is empty."
	reasonSeveral   = "The query has more than one statement."
	reasonNotSelect = "Only SELECT queries can be analyzed."
)

// IndexRequest is one call of analyze_workload_indexes or analyze_query_indexes.
type IndexRequest struct {
	Databases []string
	Queries   []string // nil means the workload of pg_stat_statements
	BudgetMB  int      // <= 0 means no limit
	Trace     bool
	Progress  func(elapsed, total float64, message string) // may be nil; called from several goroutines
}

// QueryImpact is the plan of one query of the workload without and with the recommended indexes.
type QueryImpact struct {
	SQL                 string // the text that was planned, with values in place of its $n
	Base, New, Multiple float64
	Before, After, Diff string
}

// Skipped is a query left out of the analysis.
type Skipped struct{ Query, Reason string } // Query cut to 200 characters

// IndexRecommendation is a recommended index with the CREATE INDEX that makes it.
type IndexRecommendation struct {
	indexing.Recommendation
	Definition string
}

// IndexAnalysis is the result of the index analysis of one database.
type IndexAnalysis struct {
	Recommendations []IndexRecommendation
	Impact          []QueryImpact
	Skipped         []Skipped
	Trace           []string // nil without IndexRequest.Trace, or when it did not fit
	Truncated       bool
}

// workloadQuery is a query that passed the checks that need no database.
type workloadQuery struct {
	sql    string
	weight float64
	names  access.Names
}

// Indexes recommends indexes for the queries of r, or for the workload of pg_stat_statements, in each database. With
// several databases, or in restricted mode, each query must pass the restricted policy, and nothing but EXPLAIN runs.
// cost measures an analysis against the share of its database in the response.
func (e *Executor) Indexes(ctx context.Context, r IndexRequest, cost func(IndexAnalysis) int) ([]Outcome[IndexAnalysis], error) {
	trusted := e.cfg.Restricted || len(distinct(r.Databases)) > 1 // whether the restricted policy applies
	var given []workloadQuery
	var skipped []Skipped
	failure := ""
	for _, sql := range r.Queries {
		q, reason, failed := e.screen(sql, 1, trusted)
		if reason != "" {
			skipped = append(skipped, skip(sql, reason))
			if failed && failure == "" {
				failure = reason
			}
			continue
		}
		given = append(given, q)
	}
	report := monotonic(r.Progress)
	bytes := share(e.cfg.MaxResultBytes, r.Databases)
	return Across(ctx, e.pools, r.Databases, SessionOptions{ReadOnly: trusted, Timeout: indexTimeout}, func(ctx context.Context, s Session) (IndexAnalysis, error) {
		run := &indexRun{e: e, s: s, trusted: trusted, start: e.now(), report: report, costs: map[string]float64{}, failure: failure}
		run.skipped = slices.Clone(skipped)
		if r.Trace {
			run.trace = []string{}
		}
		return run.analyze(ctx, r, given, bytes, cost)
	})
}

// screen keeps sql when it is one SELECT, which the restricted policy accepts when trusted. Otherwise reason is the
// public reason, and failed tells an error from a statement of another kind.
func (e *Executor) screen(sql string, weight float64, trusted bool) (q workloadQuery, reason string, failed bool) {
	facts, err := e.inspect(sql)
	switch {
	case err != nil:
		return q, message(err), true
	case len(facts.Statements) == 0:
		return q, reasonEmpty, false
	case len(facts.Statements) > 1:
		return q, reasonSeveral, false
	case facts.Statements[0] != "SelectStmt":
		return q, reasonNotSelect, false
	}
	if trusted {
		if err := access.CheckRestricted(facts); err != nil {
			return q, message(err), true
		}
	}
	return workloadQuery{sql: sql, weight: weight, names: facts.Names}, "", false
}

// message is the public message of an error of the parser or the policy, which are all *fault.Error.
func message(err error) string {
	if f, ok := errors.AsType[*fault.Error](err); ok {
		return f.Message
	}
	return access.NotAllowed().Error()
}

func skip(sql, reason string) Skipped {
	text := []rune(strings.TrimSpace(sql))
	return Skipped{Query: string(text[:min(len(text), maxSkipped)]), Reason: reason}
}

// alone returns the public error of a query that fails by itself: any but the ones that say the database cannot go on.
func alone(ctx context.Context, err error) (*fault.Error, bool) {
	f, ok := errors.AsType[*fault.Error](err)
	if !ok || ctx.Err() != nil || f.Code == ErrDatabaseUnavailable().Code || f.Code == ErrQueryTimeout().Code {
		return nil, false
	}
	return f, true
}

// monotonic wraps report so that the databases of a call, which run at the same time, only send values above the
// ones already sent. Elapsed time stays below the total: only the tool knows when the work is really done.
func monotonic(report func(elapsed, total float64, message string)) func(elapsed float64, message string) {
	if report == nil {
		return func(float64, string) {}
	}
	var mu sync.Mutex
	last, total := -1.0, searchTime.Seconds()
	return func(elapsed float64, message string) {
		mu.Lock()
		defer mu.Unlock()
		if elapsed = min(elapsed, 0.99*total); elapsed > last { // MCP wants each progress above the one before
			last = elapsed
			report(last, total, message)
		}
	}
}

// indexQuery is a query of the workload that the database could plan.
type indexQuery struct {
	sql, explain string // the text with values in place of its $n, and its EXPLAIN
	weight       float64
}

// indexRun is the analysis of one database. It is the evaluator of the search.
type indexRun struct {
	e       *Executor
	s       Session
	trusted bool
	start   time.Time
	report  func(elapsed float64, message string)
	queries []indexQuery
	costs   map[string]float64 // by the sorted definitions of a configuration
	skipped []Skipped
	failure string   // the reason of the first query that failed to be planned
	trace   []string // nil when not asked for
}

func (r *indexRun) progress(message string) { r.report(r.e.now().Sub(r.start).Seconds(), message) }

func (r *indexRun) traced(message string) { r.trace = append(r.trace, message) }

func (r *indexRun) analyze(ctx context.Context, req IndexRequest, given []workloadQuery, bytes int, cost func(IndexAnalysis) int) (IndexAnalysis, error) {
	// Only for its EXTENSION_NOT_INSTALLED: no index is created.
	if err := r.s.WithIndexes(ctx, nil, func(context.Context) error { return nil }); err != nil {
		return IndexAnalysis{}, err
	}
	analyzed, err := r.e.indexReader.Analyzed(ctx, r.s)
	if err != nil {
		return IndexAnalysis{}, err
	}
	if !analyzed {
		return IndexAnalysis{}, ErrStatisticsMissing()
	}
	if req.Queries == nil {
		statements, err := r.e.indexReader.Statements(ctx, r.s)
		if err != nil {
			return IndexAnalysis{}, err
		}
		for _, st := range statements {
			q, reason, failed := r.e.screen(st.SQL, st.Weight, r.trusted)
			if reason != "" {
				r.skip(st.SQL, reason, failed)
				continue
			}
			given = append(given, q)
		}
	}

	var usages []indexing.Usage
	for _, q := range given {
		found, err := r.prepare(ctx, q)
		if f, ok := alone(ctx, err); ok {
			r.skip(q.sql, f.Message, true)
			continue
		}
		if err != nil {
			return IndexAnalysis{}, err
		}
		usages = append(usages, found...)
	}
	if len(r.queries) == 0 {
		if r.failure != "" {
			return IndexAnalysis{}, ErrNoAnalyzableQueries(r.failure)
		}
		return r.fit(IndexAnalysis{Skipped: r.skipped}, bytes, cost)
	}
	r.costs[""] /= float64(len(r.queries))

	tables, err := r.tables(ctx, usages)
	if err != nil {
		return IndexAnalysis{}, err
	}
	r.progress("Generating index candidates")
	candidates, err := r.indexable(ctx, indexing.Candidates(usages, tables))
	if err != nil {
		return IndexAnalysis{}, err
	}
	budget := int64(0)
	if req.BudgetMB > 0 {
		budget = min(int64(req.BudgetMB), math.MaxInt64>>20) << 20
	}
	search := indexing.Search{
		Alpha: 0.5, MinImprovement: 0.1, Budget: budget,
		Expired:  func() bool { return r.e.now().Sub(r.start) > searchTime },
		Progress: r.progress,
	}
	if r.trace != nil {
		search.Trace = r.traced
	}
	chosen, err := search.Run(ctx, candidates, tables, r)
	if err != nil {
		return IndexAnalysis{}, err
	}
	// The report ends before the session does: running late costs what it has not measured, never what was found.
	report, cancel := context.WithTimeout(ctx, reportTime-r.e.now().Sub(r.start))
	defer cancel()
	late := func(err error) bool { return err != nil && report.Err() != nil && ctx.Err() == nil }
	found, err := indexing.Recommend(report, chosen, tables, budget, r)
	a := IndexAnalysis{Skipped: r.skipped, Truncated: late(err)}
	if err != nil && !a.Truncated {
		return IndexAnalysis{}, err
	}
	for _, rec := range found {
		definition, err := r.definition(rec.Index)
		if err != nil {
			return IndexAnalysis{}, err
		}
		a.Recommendations = append(a.Recommendations, IndexRecommendation{rec, definition})
	}
	if !a.Truncated {
		if a, err = r.impact(report, a, bytes, cost); late(err) {
			a.Truncated = true
		} else if err != nil {
			return IndexAnalysis{}, err
		}
	}
	return r.fit(a, bytes, cost)
}

func (r *indexRun) skip(sql, reason string, failed bool) {
	r.skipped = append(r.skipped, skip(sql, reason))
	if failed && r.failure == "" {
		r.failure = reason
	}
}

// prepare plans q once without indexes and keeps it in the workload, unless it reads only system tables.
func (r *indexRun) prepare(ctx context.Context, q workloadQuery) ([]indexing.Usage, error) {
	if r.trusted {
		untrusted, err := r.s.Untrusted(ctx, q.names, access.AllowedFunctions(), access.AllowedExtensions())
		if err != nil {
			return nil, err
		}
		if untrusted {
			return nil, access.NotAllowed()
		}
	}
	usages, system, err := r.e.binder.Conditions(q.sql)
	if err != nil || system {
		return nil, err
	}
	sql, _, err := r.e.bind(ctx, r.s, q.sql, true) // a generic plan cannot tell what an index is worth for a value
	if err != nil {
		return nil, err
	}
	explain, err := r.e.explainText(sql, false, true, false, r.trusted)
	if err != nil {
		return nil, err
	}
	var p json.RawMessage
	err = r.s.Savepoint(ctx, func() (err error) {
		p, err = r.read(ctx, explain)
		return err
	})
	if err != nil {
		return nil, err
	}
	r.queries = append(r.queries, indexQuery{sql: sql, explain: explain, weight: q.weight})
	r.costs[""] += totalCost(p) * q.weight // the average is taken once all are in
	return usages, nil
}

// read reads the plan of one EXPLAIN, at most as large as the whole response.
func (r *indexRun) read(ctx context.Context, explain string) (json.RawMessage, error) {
	p, err := r.s.Read(ctx, explain, Bounds{Bytes: r.e.cfg.MaxResultBytes})
	if err != nil {
		return nil, err
	}
	if len(p.Rows) == 0 && p.Limit != "" {
		return nil, ErrResultTooLarge()
	}
	return firstPlan(p)
}

// totalCost ports extract_cost_from_json_plan: infinite without a cost.
func totalCost(p json.RawMessage) float64 {
	var top struct {
		Plan *struct {
			TotalCost *float64 `json:"Total Cost"`
		} `json:"Plan"`
	}
	if json.Unmarshal(p, &top) != nil || top.Plan == nil || top.Plan.TotalCost == nil {
		return math.Inf(1)
	}
	return *top.Plan.TotalCost
}

// tables reads the catalog of each table the conditions use, with the columns they use, in order of appearance.
func (r *indexRun) tables(ctx context.Context, usages []indexing.Usage) (map[string]indexing.Table, error) {
	var order []string
	columns := map[string][]string{}
	for _, u := range usages {
		if _, seen := columns[u.Table]; !seen {
			order = append(order, u.Table)
		}
		for _, c := range u.Columns {
			if !slices.Contains(columns[u.Table], c) {
				columns[u.Table] = append(columns[u.Table], c)
			}
		}
		if columns[u.Table] == nil {
			columns[u.Table] = []string{}
		}
	}
	tables := map[string]indexing.Table{}
	for _, name := range order {
		t, err := r.e.indexReader.Table(ctx, r.s, name, columns[name])
		if err != nil {
			return nil, err
		}
		if t != nil {
			tables[name] = *t
		}
	}
	return tables, nil
}

// indexable ports _filter_unindexable_columns: it drops the candidates with a column whose index PostgreSQL
// refuses, such as a type without a btree operator class or a value wider than an index page.
func (r *indexRun) indexable(ctx context.Context, candidates []indexing.Candidate) ([]indexing.Candidate, error) {
	refused, checked := map[[2]string]bool{}, map[[2]string]bool{}
	for _, c := range candidates {
		for _, column := range c.Columns {
			key := [2]string{c.Table, column}
			if checked[key] {
				continue
			}
			checked[key] = true
			definition, err := r.definition(indexing.Index{Table: c.Table, Columns: []string{column}, Using: "btree"})
			if err == nil {
				err = r.s.WithIndexes(ctx, []string{definition}, func(context.Context) error { return nil })
				if err != nil && !refusedIndex(err) { // any other error says nothing about the column
					return nil, err
				}
			}
			if err != nil {
				refused[key] = true
				if r.trace != nil {
					r.traced("Skipped column " + c.Table + "." + column + ": PostgreSQL cannot index it")
				}
			}
		}
	}
	return slices.DeleteFunc(candidates, func(c indexing.Candidate) bool {
		return slices.ContainsFunc(c.Columns, func(column string) bool { return refused[[2]string{c.Table, column}] })
	}), nil
}

// refusedIndex reports whether PostgreSQL refused an index for what it is: a name, a type or a size.
func refusedIndex(err error) bool {
	f, ok := errors.AsType[*fault.Error](err)
	return ok && slices.ContainsFunc([]string{"42", "0A", "54"}, func(class string) bool { return strings.HasPrefix(f.SQLState, class) })
}

// definition is the CREATE INDEX of x, which the restricted policy accepts when trusted.
func (r *indexRun) definition(x indexing.Index) (string, error) {
	definition, facts, err := r.e.binder.HypotheticalIndex(x.Table, x.Columns, x.Using)
	if err == nil && r.trusted {
		err = access.CheckRestricted(facts)
	}
	return definition, err
}

func (r *indexRun) definitions(indexes []indexing.Index) ([]string, error) {
	definitions := make([]string, len(indexes))
	for i, x := range indexes {
		var err error
		if definitions[i], err = r.definition(x); err != nil {
			return nil, err
		}
	}
	return definitions, nil
}

// Cost implements indexing.Evaluator: the average of the weighted costs of the workload with indexes, each
// configuration planned once.
func (r *indexRun) Cost(ctx context.Context, indexes []indexing.Index) (float64, error) {
	definitions, err := r.definitions(indexes)
	if err != nil {
		return 0, err
	}
	key := strings.Join(slices.Sorted(slices.Values(definitions)), "\x00") // a name cannot hold a zero byte
	if cost, ok := r.costs[key]; ok {
		return cost, nil
	}
	total := 0.0
	err = r.s.WithIndexes(ctx, definitions, func(ctx context.Context) error {
		for _, q := range r.queries {
			p, err := r.read(ctx, q.explain)
			if err != nil {
				return err
			}
			total += totalCost(p) * q.weight
		}
		return nil
	})
	if f, ok := errors.AsType[*fault.Error](err); ok && f.SQLState == "54000" { // estimated index row size exceeds maximum
		return 0, indexing.ErrTooWide
	}
	if err != nil {
		return 0, err
	}
	r.costs[key] = total / float64(len(r.queries))
	return r.costs[key], nil
}

// impact ports _generate_query_impact: the plans of each query, once, without indexes and with all the recommended
// ones. It stops at the first item that does not fit with what came before, without the trace.
func (r *indexRun) impact(ctx context.Context, a IndexAnalysis, bytes int, cost func(IndexAnalysis) int) (IndexAnalysis, error) {
	if len(a.Recommendations) == 0 {
		return a, nil
	}
	definitions := make([]string, len(a.Recommendations))
	for i, rec := range a.Recommendations {
		definitions[i] = rec.Definition
	}
	seen := map[string]bool{}
	for _, q := range r.queries {
		if seen[q.sql] {
			continue
		}
		seen[q.sql] = true
		if err := ctx.Err(); err != nil { // the reads of a slow database may all end in time, one by one
			return a, err
		}
		var before, after json.RawMessage
		err := r.s.Savepoint(ctx, func() (err error) {
			before, err = r.read(ctx, q.explain)
			return err
		})
		if err == nil {
			err = r.s.WithIndexes(ctx, definitions, func(ctx context.Context) (err error) {
				after, err = r.read(ctx, q.explain)
				return err
			})
		}
		if err != nil {
			return a, err
		}
		x := QueryImpact{SQL: q.sql, Base: totalCost(before), New: totalCost(after)}
		x.Multiple = indexing.Multiple(x.Base, x.New)
		if x.Before, err = plan.Text(before); err == nil {
			if x.After, err = plan.Text(after); err == nil {
				x.Diff, err = plan.Diff(before, after)
			}
		}
		if err != nil {
			return a, err
		}
		a.Impact = append(a.Impact, x)
		if cost(IndexAnalysis{Recommendations: a.Recommendations, Impact: a.Impact, Skipped: a.Skipped}) > bytes {
			a.Impact, a.Truncated = a.Impact[:len(a.Impact)-1], true
			if len(a.Impact) == 0 {
				a.Impact = nil
			}
			break
		}
	}
	return a, nil
}

// fit adds the trace when nothing was cut and it fits in the share of the database; RESULT_TOO_LARGE when not even
// the rest does.
func (r *indexRun) fit(a IndexAnalysis, bytes int, cost func(IndexAnalysis) int) (IndexAnalysis, error) {
	if r.trace != nil && a.Truncated { // the trace goes before any item of the impact
		a.Trace = nil
	} else if r.trace != nil {
		a.Trace = r.trace
		if cost(a) <= bytes {
			return a, nil
		}
		a.Trace, a.Truncated = nil, true
	}
	if cost(a) > bytes {
		return IndexAnalysis{}, ErrResultTooLarge()
	}
	return a, nil
}
