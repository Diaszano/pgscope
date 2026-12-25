package indexing_test

import (
	"context"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/Diaszano/pgscope/internal/domain/indexing"
)

// costs answers the cost of each configuration by its columns, as "a,b", and counts the calls.
func costs(byColumns map[string]float64) *evaluator {
	return &evaluator{cost: func(indexes []indexing.Index) (float64, error) {
		var columns []string
		for _, i := range indexes {
			columns = append(columns, i.Columns...)
		}
		cost, ok := byColumns[strings.Join(columns, ",")]
		if !ok {
			return 0, errors.New("unexpected configuration " + strings.Join(columns, ","))
		}
		return cost, nil
	}}
}

func TestRecommend(t *testing.T) {
	e := costs(map[string]float64{"": 100, "a": 60, "b": 70, "a,b": 30})
	tables := map[string]indexing.Table{"t": {Rows: 900, Columns: plain("a", "b")}} // indexes of 16,000 bytes
	chosen := []indexing.Candidate{candidate("t", false, "a"), candidate("t", true, "b")}
	got, err := indexing.Recommend(context.Background(), chosen, tables, 0, e)
	want := []indexing.Recommendation{
		{Candidate: chosen[0], Size: 16_000, Alone: indexing.Benefit{Base: 100, New: 60, Multiple: 100.0 / 60}, AfterPrevious: indexing.Benefit{Base: 100, New: 60, Multiple: 100.0 / 60}},
		{Candidate: chosen[1], Size: 16_000, Alone: indexing.Benefit{Base: 100, New: 70, Multiple: 100.0 / 70}, AfterPrevious: indexing.Benefit{Base: 60, New: 30, Multiple: 2}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Recommend = %+v, %v\nwant %+v", got, err, want)
	}
}

func TestRecommendKeepsTheBudget(t *testing.T) {
	e := costs(map[string]float64{"": 100, "a": 60, "b": 70, "c": 80, "a,c": 50})
	tables := map[string]indexing.Table{"t": {Rows: 900, Columns: map[string]indexing.Column{
		"a": {Width: 4, Measured: true}, "b": {Width: 40, Measured: true}, "c": {Width: 4, Measured: true},
	}}}
	chosen := []indexing.Candidate{candidate("t", false, "a"), candidate("t", false, "b"), candidate("t", false, "c")}
	got, err := indexing.Recommend(context.Background(), chosen, tables, 40_000, e)
	if err != nil || len(got) != 2 || got[1].Columns[0] != "c" || got[1].AfterPrevious != (indexing.Benefit{Base: 60, New: 50, Multiple: 1.2}) {
		t.Errorf("Recommend = %+v, %v, want a and c, with b left out of every cost", got, err)
	}
}

func TestRecommendWithAFreeBaseCost(t *testing.T) {
	e := costs(map[string]float64{"": 0, "a": 0})
	tables := map[string]indexing.Table{"t": {Columns: plain("a")}}
	got, err := indexing.Recommend(context.Background(), []indexing.Candidate{candidate("t", false, "a")}, tables, 0, e)
	if want := (indexing.Benefit{Base: 1, New: 0, Multiple: 1e6}); err != nil || len(got) != 1 || got[0].Alone != want || got[0].AfterPrevious != want {
		t.Errorf("Recommend = %+v, %v, want the base cost of 1 that Python used", got, err)
	}
}

func TestRecommendReturnsErrors(t *testing.T) {
	e := costs(map[string]float64{"": 100})
	tables := map[string]indexing.Table{"t": {Columns: plain("a")}}
	if got, err := indexing.Recommend(context.Background(), []indexing.Candidate{candidate("t", false, "a")}, tables, 0, e); err == nil {
		t.Errorf("Recommend = %+v, want an error", got)
	}
}

func TestMultiple(t *testing.T) {
	for _, tc := range []struct{ base, improved, want float64 }{
		{100, 50, 2}, {0, 5, 1}, {math.Copysign(0, -1), 5, 1}, {-3, 5, 1}, {10, 0, 1e6}, {10, -1, 1e6}, {10, 20, 0.5},
	} {
		if got := indexing.Multiple(tc.base, tc.improved); got != tc.want {
			t.Errorf("Multiple(%v, %v) = %v, want %v", tc.base, tc.improved, got, tc.want)
		}
	}
}

func TestRecommendReturnsWhatItMeasuredBeforeAnError(t *testing.T) {
	e := costs(map[string]float64{"": 100, "a": 60, "b": 70}) // "a,b" fails
	tables := map[string]indexing.Table{"t": {Rows: 900, Columns: plain("a", "b")}}
	chosen := []indexing.Candidate{candidate("t", false, "a"), candidate("t", false, "b")}
	got, err := indexing.Recommend(context.Background(), chosen, tables, 0, e)
	if err == nil || len(got) != 1 || got[0].Columns[0] != "a" {
		t.Errorf("Recommend = %+v, %v, want a and the error", got, err)
	}
}
