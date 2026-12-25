package indexing_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Diaszano/pgscope/internal/domain/indexing"
)

// evaluator answers Cost with a function of the configuration and counts the calls.
type evaluator struct {
	cost  func(indexes []indexing.Index) (float64, error)
	calls int
}

func (e *evaluator) Cost(_ context.Context, indexes []indexing.Index) (float64, error) {
	e.calls++
	return e.cost(indexes)
}

func names(candidates []indexing.Candidate) []string {
	found := []string{}
	for _, c := range candidates {
		found = append(found, c.Table+"("+strings.Join(c.Columns, ",")+")")
	}
	return found
}

func singles(table string, columns ...string) []indexing.Candidate {
	var found []indexing.Candidate
	for _, c := range columns {
		found = append(found, candidate(table, false, c))
	}
	return found
}

func search() indexing.Search { return indexing.Search{Alpha: 0.5, MinImprovement: 0.1} }

func TestSearchStopsInsideARound(t *testing.T) {
	costs := []float64{100, 50, 40, 30}
	e := &evaluator{}
	e.cost = func([]indexing.Index) (float64, error) { return costs[e.calls-1], nil }
	s := search()
	s.Expired = func() bool { return e.calls >= 3 } // the base cost and two candidates
	tables := map[string]indexing.Table{"t": {Size: 10_000_000, Rows: 100, Columns: plain("a", "b", "c", "d")}}

	got, err := s.Run(context.Background(), singles("t", "a", "b", "c", "d"), tables, e)
	if err != nil || !reflect.DeepEqual(names(got), []string{"t(b)"}) || e.calls != 3 {
		t.Errorf("Run = %v, %v after %d costs, want the best index found before the limit", names(got), err, e.calls)
	}
}

func TestSearchAcceptsATableWithoutKnownSize(t *testing.T) {
	e := &evaluator{cost: func(indexes []indexing.Index) (float64, error) { return 100 - 60*float64(len(indexes)), nil }}
	tables := map[string]indexing.Table{"t": {Rows: -1, Columns: plain("a")}}
	got, err := search().Run(context.Background(), singles("t", "a"), tables, e)
	if err != nil || !reflect.DeepEqual(names(got), []string{"t(a)"}) {
		t.Errorf("Run = %v, %v, want t(a)", names(got), err)
	}
}

// paretoTable gives the candidate colN an index of sizes[N] MiB on a table of 50 MiB.
func paretoTable() (map[string]indexing.Table, []indexing.Candidate) {
	sizes := []int{1, 2, 2, 8, 16, 32, 32, 32, 32, 32}
	columns := map[string]indexing.Column{}
	var candidates []indexing.Candidate
	for i, mib := range sizes {
		name := fmt.Sprintf("col%d", i)
		columns[name] = indexing.Column{Width: 16*mib - 12, Measured: true}
		candidates = append(candidates, candidate("test_table", false, name))
	}
	// (width + 12) / 0.9 bytes per row, so 16 bytes of width and rows = 0.9 MiB / 16 give 1 MiB.
	return map[string]indexing.Table{"test_table": {Size: 50 << 20, Rows: 0.9 * (1 << 20) / 16, Columns: columns}}, candidates
}

func TestSearchWeighsCostAgainstSpace(t *testing.T) {
	costs := []float64{1000, 700, 560, 504, 479, 474, 469, 464, 459, 454, 449}
	e := &evaluator{cost: func(indexes []indexing.Index) (float64, error) { return costs[len(indexes)], nil }}
	tables, candidates := paretoTable()
	for _, tc := range []struct {
		minImprovement float64
		want           []string
	}{
		{0.05, []string{"test_table(col0)", "test_table(col1)", "test_table(col2)"}},
		{0.015, []string{"test_table(col0)", "test_table(col1)", "test_table(col2)"}}, // the 5% of col3 does not pay for 8 MiB
		{0.25, []string{"test_table(col0)"}},
	} {
		s := indexing.Search{Alpha: 2, MinImprovement: tc.minImprovement}
		got, err := s.Run(context.Background(), candidates, tables, e)
		if err != nil || !reflect.DeepEqual(names(got), tc.want) {
			t.Errorf("minimum %v: Run = %v, %v, want %v", tc.minImprovement, names(got), err, tc.want)
		}
	}
}

func TestSearchPrefersTheSmallerIndexWhenSpaceWeighsMore(t *testing.T) {
	// col4 (16 MiB) cuts a little more than col0 (1 MiB).
	e := &evaluator{cost: func(indexes []indexing.Index) (float64, error) {
		cost := 1000.0
		for _, index := range indexes {
			cost *= map[string]float64{"col0": 0.5, "col4": 0.45}[index.Columns[0]]
		}
		return cost, nil
	}}
	tables, all := paretoTable()
	candidates := []indexing.Candidate{all[4], all[0]}
	for _, tc := range []struct {
		alpha float64
		want  []string
	}{
		{5, []string{"test_table(col0)"}},
		{0.5, []string{"test_table(col4)", "test_table(col0)"}},
	} {
		got, err := indexing.Search{Alpha: tc.alpha, MinImprovement: 0.1}.Run(context.Background(), candidates, tables, e)
		if err != nil || !reflect.DeepEqual(names(got), tc.want) {
			t.Errorf("alpha %v: Run = %v, %v, want %v", tc.alpha, names(got), err, tc.want)
		}
	}
}

// A narrow table gives indexes large next to the table; each of the three queries gains only from its own index (PR #88).
func TestSearchGivesEachQueryOnANarrowTableAnIndex(t *testing.T) {
	e := &evaluator{cost: func(indexes []indexing.Index) (float64, error) {
		cost := 0.0
		for _, column := range []string{"a", "b", "c"} {
			if slices.ContainsFunc(indexes, func(i indexing.Index) bool { return i.Columns[0] == column }) {
				cost++
			} else {
				cost += 100
			}
		}
		return cost / 3, nil
	}}
	// 1,000 rows of 4 bytes give indexes of 17,777 bytes, 59% of the table.
	tables := map[string]indexing.Table{"narrow": {Size: 30_000, Rows: 1000, Columns: plain("a", "b", "c")}}
	got, err := search().Run(context.Background(), singles("narrow", "a", "b", "c"), tables, e)
	if want := []string{"narrow(a)", "narrow(b)", "narrow(c)"}; err != nil || !reflect.DeepEqual(names(got), want) {
		t.Errorf("Run = %v, %v, want %v", names(got), err, want)
	}
	got, _ = indexing.Search{Alpha: 1, MinImprovement: 0.1}.Run(context.Background(), singles("narrow", "a", "b", "c"), tables, e)
	if len(got) != 0 {
		t.Errorf("with the old weight of 1, Run = %v, want nothing", names(got))
	}
}

func TestSearchKeepsTheBudget(t *testing.T) {
	e := &evaluator{cost: func(indexes []indexing.Index) (float64, error) { return 1000 / float64(1+len(indexes)), nil }}
	tables := map[string]indexing.Table{"t": {Size: 1 << 30, Rows: 900, Columns: plain("a", "b", "c")}} // indexes of 16,000 bytes
	s := search()
	s.Budget = 40_000
	got, err := s.Run(context.Background(), singles("t", "a", "b", "c"), tables, e)
	if want := []string{"t(a)", "t(b)"}; err != nil || !reflect.DeepEqual(names(got), want) {
		t.Errorf("Run = %v, %v, want %v", names(got), err, want)
	}
}

func TestSearchSkipsACandidateTooWide(t *testing.T) {
	e := &evaluator{cost: func(indexes []indexing.Index) (float64, error) {
		if len(indexes) == 0 {
			return 100, nil
		}
		if slices.ContainsFunc(indexes, func(i indexing.Index) bool { return slices.Contains(i.Columns, "wide") }) {
			return 0, fmt.Errorf("explain: %w", indexing.ErrTooWide)
		}
		return 40, nil
	}}
	tables := map[string]indexing.Table{"t": {Size: 10_000_000, Rows: 100, Columns: plain("wide", "a")}}
	candidates := []indexing.Candidate{candidate("t", false, "wide", "a"), candidate("t", false, "a")}
	got, err := search().Run(context.Background(), candidates, tables, e)
	if err != nil || !reflect.DeepEqual(names(got), []string{"t(a)"}) {
		t.Errorf("Run = %v, %v, want t(a)", names(got), err)
	}
}

func TestSearchReturnsOtherErrors(t *testing.T) {
	failure := errors.New("connection lost")
	e := &evaluator{cost: func(indexes []indexing.Index) (float64, error) {
		if len(indexes) > 0 {
			return 0, failure
		}
		return 100, nil
	}}
	tables := map[string]indexing.Table{"t": {Size: 10_000_000, Rows: 100, Columns: plain("a")}}
	if got, err := search().Run(context.Background(), singles("t", "a"), tables, e); !errors.Is(err, failure) {
		t.Errorf("Run = %v, %v, want %v", names(got), err, failure)
	}
}

func TestSearchStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	e := &evaluator{}
	e.cost = func([]indexing.Index) (float64, error) { // a cached cost does not see the context
		if e.calls == 2 {
			cancel()
		}
		return 100 / float64(e.calls), nil
	}
	tables := map[string]indexing.Table{"t": {Size: 10_000_000, Rows: 100, Columns: plain("a", "b", "c")}}
	if got, err := search().Run(ctx, singles("t", "a", "b", "c"), tables, e); !errors.Is(err, context.Canceled) || e.calls != 2 {
		t.Errorf("Run = %v, %v after %d costs, want context.Canceled after 2", names(got), err, e.calls)
	}
}

func TestSearchWithoutABaseCost(t *testing.T) {
	e := &evaluator{cost: func([]indexing.Index) (float64, error) { return 0, nil }}
	tables := map[string]indexing.Table{"t": {Size: 10_000_000, Rows: 100, Columns: plain("a")}}
	if got, err := search().Run(context.Background(), singles("t", "a"), tables, e); err != nil || len(got) != 0 || e.calls != 1 {
		t.Errorf("Run = %v, %v after %d costs, want nothing after the base cost", names(got), err, e.calls)
	}
}

func TestSearchProgressAndTrace(t *testing.T) {
	e := &evaluator{cost: func(indexes []indexing.Index) (float64, error) { return 100 - 50*float64(len(indexes)), nil }}
	tables := map[string]indexing.Table{"t": {Size: 10_000_000, Rows: 100, Columns: plain("a")}}
	var progress, trace []string
	s := search()
	s.Progress = func(message string) { progress = append(progress, message) }
	s.Trace = func(message string) { trace = append(trace, message) }
	if _, err := s.Run(context.Background(), singles("t", "a"), tables, e); err != nil {
		t.Fatal(err)
	}
	if want := []string{"Evaluating 1 candidates", "Round 1: 0 indexes selected", "Round 2: 1 indexes selected"}; !slices.Equal(progress, want) {
		t.Errorf("progress %q, want %q", progress, want)
	}
	if !slices.ContainsFunc(trace, func(n string) bool { return strings.Contains(n, "Selected t(a)") }) ||
		slices.ContainsFunc(trace, func(n string) bool { return slices.Contains(progress, n) }) {
		t.Errorf("trace %q", trace)
	}
}
