package indexing

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
)

// ErrTooWide reports an index whose rows do not fit in an index page.
var ErrTooWide = errors.New("index row exceeds the page limit")

// Evaluator gives the cost of the workload.
type Evaluator interface {
	// Cost is the weighted average cost of the workload with these indexes; ErrTooWide when one cannot exist.
	Cost(ctx context.Context, indexes []Index) (float64, error)
}

// Search is the greedy search of the Python version.
type Search struct {
	Alpha, MinImprovement float64 // 0.5 and 0.1
	Budget                int64   // bytes of all the indexes; <= 0 means no limit
	Expired               func() bool
	Progress              func(message string) // the steps a client may show; may be nil
	Trace                 func(message string) // why each candidate was chosen or skipped; may be nil
}

// Run ports _enumerate_greedy and returns the indexes in the order chosen. Each round adds the candidate that cuts
// the cost most, if it cuts it by MinImprovement and lowers log(cost) + Alpha * log(space).
func (s Search) Run(ctx context.Context, candidates []Candidate, tables map[string]Table, e Evaluator) ([]Candidate, error) {
	s.progress("Evaluating %d candidates", len(candidates))
	if s.expired() {
		return nil, nil
	}
	cost, err := e.Cost(ctx, nil)
	if err != nil {
		return nil, err
	}
	if cost <= 0 || math.IsInf(cost, 1) || math.IsNaN(cost) {
		s.trace("Stopped: the base cost %.2f cannot improve", cost)
		return nil, nil
	}

	var base int64
	var seen []string
	for _, c := range candidates {
		if !slices.Contains(seen, c.Table) {
			seen = append(seen, c.Table)
			base += tables[c.Table].Size
		}
	}
	space, objective := base, math.Inf(1)
	if space > 0 {
		objective = math.Log(cost) + s.Alpha*math.Log(float64(space))
	}
	s.trace("Base: cost %.2f, space %d bytes, objective %.4f", cost, space, objective)

	var chosen []Candidate
	remaining := slices.Clone(candidates)
	for round := 1; ; round++ {
		s.progress("Round %d: %d indexes selected", round, len(chosen))
		best, bestCost, bestSpace, bestObjective, bestImprovement := -1, cost, space, objective, 0.0
		for i, c := range remaining {
			// A cached cost does not reach the database, so the context is checked here too.
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if s.expired() {
				s.trace("Time limit reached: keeping the best index found so far")
				break
			}
			name := c.name()
			testSpace := space + Size(tables[c.Table], c.Columns)
			if s.Budget > 0 && testSpace-base > s.Budget {
				s.trace("Skipped %s: the indexes would take %d bytes, over the budget of %d", name, testSpace-base, s.Budget)
				continue
			}
			testCost, err := e.Cost(ctx, append(indexes(chosen), c.Index))
			if errors.Is(err, ErrTooWide) {
				s.trace("Skipped %s: its rows do not fit in an index page", name)
				continue
			}
			if err != nil {
				return nil, err
			}
			improvement := (cost - testCost) / cost
			if improvement < s.MinImprovement {
				s.trace("Skipped %s: cost %.2f improves less than %.0f%%", name, testCost, s.MinImprovement*100)
				continue
			}
			// An empty table without statistics has size 0.
			testObjective := math.Log(testCost) + s.Alpha*math.Log(float64(max(testSpace, 1)))
			if testObjective < bestObjective && improvement > bestImprovement {
				best, bestCost, bestSpace, bestObjective, bestImprovement = i, testCost, testSpace, testObjective, improvement
				s.trace("Best so far %s: cost %.2f, space %d bytes, objective %.4f", name, testCost, testSpace, testObjective)
			} else {
				s.trace("Skipped %s: cost %.2f, objective %.4f, not better than the best", name, testCost, testObjective)
			}
		}
		if best < 0 {
			s.trace("Stopped: no index improves the cost by %.0f%% and pays for its space", s.MinImprovement*100)
			break
		}
		s.trace("Selected %s: cost %.2f → %.2f, space %d → %d bytes", remaining[best].name(), cost, bestCost, space, bestSpace)
		chosen = append(chosen, remaining[best])
		remaining = slices.Delete(remaining, best, best+1)
		cost, space, objective = bestCost, bestSpace, bestObjective
		if s.expired() {
			s.trace("Stopped: time limit reached")
			break
		}
	}
	return chosen, nil
}

func (s Search) expired() bool { return s.Expired != nil && s.Expired() }

func (s Search) progress(format string, args ...any) {
	if s.Progress != nil {
		s.Progress(fmt.Sprintf(format, args...))
	}
}

func (s Search) trace(format string, args ...any) {
	if s.Trace != nil {
		s.Trace(fmt.Sprintf(format, args...))
	}
}

// name writes the index as candidate_str does: table(a,b).
func (i Index) name() string { return i.Table + "(" + strings.Join(i.Columns, ",") + ")" }

// indexes returns a new slice, so the caller may append to it and the evaluator may keep it.
func indexes(candidates []Candidate) []Index {
	found := make([]Index, 0, len(candidates)+1)
	for _, c := range candidates {
		found = append(found, c.Index)
	}
	return found
}
