package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Diaszano/pgscope/internal/domain/access"
	"github.com/Diaszano/pgscope/internal/domain/fault"
	"github.com/Diaszano/pgscope/internal/domain/plan"
)

// HypotheticalIndex is an index that explain_query simulates with HypoPG.
type HypotheticalIndex struct {
	Table   string
	Columns []string
	Using   string // "" means btree
}

// ExplainRequest is one call of explain_query.
type ExplainRequest struct {
	SQL       string
	Databases []string // none means the default database
	Analyze   bool
	Indexes   []HypotheticalIndex
}

// Explanation is the plan of a statement in one database.
type Explanation struct {
	Plan      json.RawMessage // first item of EXPLAIN (FORMAT JSON)
	Text      string
	Truncated bool // only after analyze: what did not fit was left out, {} and "" when nothing did
}

func explainArgument(message string) error { return fault.New("INVALID_ARGUMENT", message, false) }

// Confirms reports whether Explain runs the statement for real: analyze in one database, unrestricted mode.
// sampled reports whether it runs with sampled values in place of its $n.
func (e *Executor) Confirms(r ExplainRequest) (confirm, sampled bool) {
	if !r.Analyze || len(r.Indexes) > 0 || e.cfg.Restricted || len(distinct(r.Databases)) > 1 {
		return false, false
	}
	facts, err := e.inspect(r.SQL)
	if err != nil || len(facts.Statements) != 1 { // Explain refuses any other text before it runs
		return false, false
	}
	params, _, err := e.binder.Parameters(r.SQL)
	return true, err != nil || len(params) > 0 // when in doubt, the question says so
}

// Explain checks the statement and the indexes once for the whole call, then explains it in each database. With
// several databases, or in restricted mode, the restricted policy applies and nothing runs; in one database in
// unrestricted mode, analyze runs the statement and commits it, as the Python version did.
func (e *Executor) Explain(ctx context.Context, r ExplainRequest) ([]Outcome[Explanation], error) {
	facts, err := e.inspect(r.SQL)
	if err != nil {
		return nil, err
	}
	if len(facts.Statements) != 1 {
		return nil, fault.New("SQL_VALIDATION_FAILED", "explain_query takes a single SQL statement.", false)
	}
	several := len(distinct(r.Databases)) > 1
	switch {
	case r.Analyze && len(r.Indexes) > 0:
		return nil, explainArgument("Cannot use analyze and hypothetical indexes together.")
	case r.Analyze && several:
		return nil, explainArgument("analyze runs the statement, so it takes a single database.")
	case r.Analyze && e.cfg.Restricted:
		return nil, access.NotAllowed()
	}
	trusted := e.cfg.Restricted || several // whether the restricted policy applies
	if trusted {
		if err := access.CheckRestricted(facts); err != nil {
			return nil, err
		}
	}
	names := []access.Names{facts.Names}
	definitions := make([]string, len(r.Indexes))
	for i, x := range r.Indexes {
		definition, facts, err := e.binder.HypotheticalIndex(x.Table, x.Columns, x.Using)
		if err == nil && trusted {
			err = access.CheckRestricted(facts)
		}
		if err != nil {
			return nil, err
		}
		definitions[i], names = definition, append(names, facts.Names)
	}
	bytes := share(e.cfg.MaxResultBytes, r.Databases)
	if r.Analyze {
		return across(ctx, e.pools, r.Databases, func(ctx context.Context, c *call, name string) (Explanation, error) {
			return e.analyze(ctx, c, name, r.SQL, bytes)
		})
	}
	return Across(ctx, e.pools, r.Databases, SessionOptions{ReadOnly: trusted, Timeout: readTimeout}, func(ctx context.Context, s Session) (Explanation, error) {
		if trusted {
			for _, n := range names {
				untrusted, err := s.Untrusted(ctx, n, access.AllowedFunctions(), access.AllowedExtensions())
				if err != nil {
					return Explanation{}, err
				}
				if untrusted {
					return Explanation{}, access.NotAllowed()
				}
			}
		}
		sql, generic, err := e.bind(ctx, s, r.SQL, false)
		if err != nil {
			return Explanation{}, err
		}
		sql, err = e.explainText(sql, generic, len(definitions) > 0, false, trusted)
		if err != nil {
			return Explanation{}, err
		}
		var p Page
		read := func(ctx context.Context) (err error) {
			if generic { // the extended protocol would need a value for each $n; explainText checked the one statement
				p, err = s.ReadSimple(ctx, sql, Bounds{Bytes: bytes})
			} else {
				p, err = s.Read(ctx, sql, Bounds{Bytes: bytes})
			}
			return err
		}
		if len(definitions) > 0 {
			err = s.WithIndexes(ctx, definitions, read)
		} else {
			err = read(ctx)
		}
		if err != nil {
			return Explanation{}, err
		}
		return explanation(p, bytes)
	})
}

// analyze binds the statement in a session of its own, then runs EXPLAIN ANALYZE as a script, without a time limit.
func (e *Executor) analyze(ctx context.Context, c *call, name, sql string, bytes int) (x Explanation, err error) {
	err = e.pools.withSession(ctx, c, name, SessionOptions{Timeout: readTimeout}, func(ctx context.Context, s Session) (err error) {
		sql, _, err = e.bind(ctx, s, sql, true)
		return err
	})
	if err == nil {
		sql, err = e.explainText(sql, false, false, true, false)
	}
	if err != nil {
		return Explanation{}, err
	}
	err = e.pools.withPool(ctx, c, name, func(p Pool) error {
		run, err := p.Script(ctx, sql, Bounds{Bytes: bytes})
		if err == nil {
			x = analyzed(run.Page, bytes)
		}
		return err
	})
	return x, err
}

// explainText builds the EXPLAIN of sql, and checks that the text is still one EXPLAIN, which the restricted policy
// accepts when trusted.
func (e *Executor) explainText(sql string, generic, costs, analyze, trusted bool) (string, error) {
	options := []string{"FORMAT JSON"}
	if generic {
		options = append(options, "GENERIC_PLAN")
	}
	if costs {
		options = append(options, "COSTS TRUE")
	}
	if analyze {
		options = append(options, "ANALYZE")
	}
	sql = "EXPLAIN (" + strings.Join(options, ", ") + ") " + sql
	facts, err := e.inspect(sql)
	if err == nil && (len(facts.Statements) != 1 || facts.Statements[0] != "ExplainStmt") {
		err = access.NotAllowed()
	}
	if err == nil && trusted {
		err = access.CheckRestricted(facts)
	}
	return sql, err
}

var errNoPlan = errors.New("EXPLAIN gave no plan")

// explanation reads the plan from the one row of EXPLAIN (FORMAT JSON), whose column is an array of plans.
func explanation(p Page, bytes int) (Explanation, error) {
	if len(p.Rows) == 0 && p.Limit != "" {
		return Explanation{}, ErrResultTooLarge()
	}
	first, err := firstPlan(p)
	if err != nil {
		return Explanation{}, err
	}
	text, err := plan.Text(first)
	if err != nil {
		return Explanation{}, err
	}
	if Cost(first)+Cost([]byte(text)) > bytes {
		return Explanation{}, ErrResultTooLarge()
	}
	return Explanation{Plan: first, Text: text}, nil
}

// analyzed is explanation after the statement ran, and maybe committed: an error would make the client run it
// again, so what does not fit is left out and marked instead.
func analyzed(p Page, bytes int) Explanation {
	if x, err := explanation(p, bytes); err == nil {
		return x
	}
	x := Explanation{Plan: json.RawMessage(`{}`), Truncated: true}
	if first, err := firstPlan(p); err == nil && Cost(first) <= bytes {
		x.Plan = first
	}
	return x
}

func firstPlan(p Page) (json.RawMessage, error) {
	if len(p.Rows) != 1 {
		return nil, errNoPlan
	}
	var row struct {
		Plans []json.RawMessage `json:"QUERY PLAN"`
	}
	if err := json.Unmarshal(p.Rows[0], &row); err != nil || len(row.Plans) == 0 {
		return nil, errNoPlan
	}
	return row.Plans[0], nil
}
