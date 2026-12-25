package indexing

import "context"

// Benefit is the cost of the workload before and after an index.
type Benefit struct{ Base, New, Multiple float64 }

// Recommendation is an index chosen by the search, with its size and benefits.
type Recommendation struct {
	Candidate
	Size                 int64
	Alone, AfterPrevious Benefit
}

// Recommend ports _format_recommendations: costs alone and after the previous ones, within the budget
// (bytes of all the indexes; <= 0 means no limit). On an error it also returns the ones measured before it.
func Recommend(ctx context.Context, chosen []Candidate, tables map[string]Table, budget int64, e Evaluator) ([]Recommendation, error) {
	base, err := e.Cost(ctx, nil)
	if err != nil {
		return nil, err
	}
	if base == 0 {
		base = 1 // as Python's "or 1.0"
	}
	previous, total := base, int64(0)
	var kept []Candidate
	var found []Recommendation
	for _, c := range chosen {
		size := Size(tables[c.Table], c.Columns)
		if budget > 0 && total+size > budget {
			continue
		}
		after, err := e.Cost(ctx, append(indexes(kept), c.Index))
		if err != nil {
			return found, err
		}
		alone, err := e.Cost(ctx, []Index{c.Index})
		if err != nil {
			return found, err
		}
		found = append(found, Recommendation{
			Candidate:     c,
			Size:          size,
			Alone:         Benefit{base, alone, Multiple(base, alone)},
			AfterPrevious: Benefit{previous, after, Multiple(previous, after)},
		})
		kept = append(kept, c)
		previous, total = after, total+size
	}
	return found, nil
}

// Multiple ports calculate_improvement_multiple: 1 when base <= 0, 1e6 when improved <= 0.
func Multiple(base, improved float64) float64 {
	switch {
	case base <= 0:
		return 1
	case improved <= 0:
		return 1e6
	}
	return base / improved
}
