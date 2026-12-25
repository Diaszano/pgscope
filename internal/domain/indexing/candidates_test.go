package indexing_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Diaszano/pgscope/internal/domain/indexing"
)

func candidate(table string, longText bool, columns ...string) indexing.Candidate {
	return indexing.Candidate{Index: indexing.Index{Table: table, Columns: columns, Using: "btree"}, LongText: longText}
}

func plain(columns ...string) map[string]indexing.Column {
	found := map[string]indexing.Column{}
	for _, c := range columns {
		found[c] = indexing.Column{Width: 4, Measured: true}
	}
	return found
}

func TestCandidatesOfAShortTextColumn(t *testing.T) {
	tables := map[string]indexing.Table{"users": {Columns: map[string]indexing.Column{
		"name": {Width: 30, Measured: true, Text: true}, // varchar(150)
	}}}
	got := indexing.Candidates([]indexing.Usage{{Table: "users", Columns: []string{"name"}}}, tables)
	if want := []indexing.Candidate{candidate("users", true, "name")}; !reflect.DeepEqual(got, want) {
		t.Errorf("Candidates = %v, want %v", got, want)
	}
}

func TestCandidatesWithoutLongTextColumns(t *testing.T) {
	tables := map[string]indexing.Table{"users": {Columns: map[string]indexing.Column{
		"name":        {Width: 4, Measured: true},               // varchar(50)
		"bio":         {Width: 105, Measured: true, Text: true}, // text
		"description": {Width: 70, Measured: true, Text: true},  // varchar(200)
		"status":      {Width: 10, Measured: true, Text: true},  // varchar without limit
		"edge":        {Width: 40, Measured: true, Text: true},
		"never":       {Text: true}, // without statistics
	}}}
	usages := []indexing.Usage{{Table: "users", Columns: []string{"name", "bio", "description", "status", "never"}}}
	want := []indexing.Candidate{
		candidate("users", false, "name"), candidate("users", true, "status"), candidate("users", true, "name", "status"),
	}
	if got := indexing.Candidates(usages, tables); !reflect.DeepEqual(got, want) {
		t.Errorf("Candidates = %v\nwant %v", got, want)
	}
	usages = []indexing.Usage{{Table: "users", Columns: []string{"edge"}}}
	if got := indexing.Candidates(usages, tables); len(got) != 1 {
		t.Errorf("a text column 40 bytes wide gave %v", got)
	}
}

func TestCandidatesUseOnlyConditionColumnsInOrderOfAppearance(t *testing.T) {
	tables := map[string]indexing.Table{
		"users":  {Columns: plain("name", "email", "age")},
		"orders": {Columns: plain("status", "total", "order_date")},
	}
	usages := []indexing.Usage{
		{Table: "users", Columns: []string{"name", "age"}},
		{Table: "orders", Columns: []string{"status", "total"}},
		{Table: "users", Columns: []string{"age", "name"}},
	}
	want := []indexing.Candidate{
		candidate("users", false, "name"), candidate("users", false, "age"), candidate("users", false, "name", "age"),
		candidate("orders", false, "status"), candidate("orders", false, "total"), candidate("orders", false, "status", "total"),
	}
	if got := indexing.Candidates(usages, tables); !reflect.DeepEqual(got, want) {
		t.Errorf("Candidates = %v\nwant %v", got, want)
	}
}

func TestCandidatesHaveAtMostThreeColumns(t *testing.T) {
	tables := map[string]indexing.Table{"t": {Columns: plain("a", "b", "c", "d")}}
	got := indexing.Candidates([]indexing.Usage{{Table: "t", Columns: []string{"a", "b", "c", "d"}}}, tables)
	var names []string
	for _, c := range got {
		names = append(names, c.Table+"("+strings.Join(c.Columns, ",")+")")
	}
	want := []string{
		"t(a)", "t(b)", "t(c)", "t(d)",
		"t(a,b)", "t(a,c)", "t(a,d)", "t(b,c)", "t(b,d)", "t(c,d)",
		"t(a,b,c)", "t(a,b,d)", "t(a,c,d)", "t(b,c,d)",
	}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("Candidates = %v\nwant %v", names, want)
	}
}

func TestCandidatesNeedARealTableAndColumn(t *testing.T) {
	tables := map[string]indexing.Table{"people": {Columns: plain("zip")}}
	usages := []indexing.Usage{
		{Table: "missing", Columns: []string{"zip", "ghost"}},
		{Table: "people", Columns: []string{"zip", "ghost"}},
	}
	if got, want := indexing.Candidates(usages, tables), []indexing.Candidate{candidate("people", false, "zip")}; !reflect.DeepEqual(got, want) {
		t.Errorf("Candidates = %v, want %v", got, want)
	}
}

func TestCandidatesSkipExistingIndexes(t *testing.T) {
	for _, tc := range []struct {
		name     string
		existing indexing.Existing
		columns  []string
		want     []indexing.Candidate
	}{
		{"exact match", indexing.Existing{Method: "btree", Columns: []string{"name"}}, []string{"name"}, nil},
		{
			"partial coverage",
			indexing.Existing{Method: "btree", Columns: []string{"category"}},
			[]string{"category", "price"},
			[]indexing.Candidate{candidate("t", false, "price"), candidate("t", false, "category", "price")},
		},
		{
			"other order",
			indexing.Existing{Method: "btree", Columns: []string{"b", "a"}},
			[]string{"a", "b"},
			[]indexing.Candidate{candidate("t", false, "a"), candidate("t", false, "b"), candidate("t", false, "a", "b")},
		},
		{
			"other method",
			indexing.Existing{Method: "hash", Columns: []string{"method"}},
			[]string{"method"},
			[]indexing.Candidate{candidate("t", false, "method")},
		},
		{"quoted names", indexing.Existing{Method: "btree", Columns: []string{`"userId"`}}, []string{`"userId"`}, nil},
		{
			"names that differ only in case",
			indexing.Existing{Method: "btree", Columns: []string{"userid"}},
			[]string{`"userId"`},
			[]indexing.Candidate{candidate("t", false, `"userId"`)},
		},
	} {
		tables := map[string]indexing.Table{"t": {Columns: plain(tc.columns...), Existing: []indexing.Existing{tc.existing}}}
		got := indexing.Candidates([]indexing.Usage{{Table: "t", Columns: tc.columns}}, tables)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: Candidates = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSize(t *testing.T) {
	for _, tc := range []struct {
		rows float64
		want int64
	}{{1_000_000, 22_222_222}, {0, 0}, {-1, 0}} {
		table := indexing.Table{Rows: tc.rows, Columns: map[string]indexing.Column{"a": {Width: 8, Measured: true}}}
		if got := indexing.Size(table, []string{"a"}); got != tc.want {
			t.Errorf("Size with %v rows = %d, want %d", tc.rows, got, tc.want)
		}
	}
	table := indexing.Table{Rows: 9, Columns: map[string]indexing.Column{"a": {Width: 4, Measured: true}, "b": {Width: 2, Measured: true}, "c": {}}}
	if got := indexing.Size(table, []string{"a", "b", "c"}); got != 180 {
		t.Errorf("Size of three columns = %d, want 180", got)
	}
}

func TestCandidatesAreBounded(t *testing.T) {
	var columns []string
	for i := range 300 {
		columns = append(columns, fmt.Sprintf("c%d", i))
	}
	tables := map[string]indexing.Table{"t": {Columns: plain(columns...)}}
	// Only the first 20 columns: 20 + 190 + 1140 combinations, not 4.5 million.
	got := indexing.Candidates([]indexing.Usage{{Table: "t", Columns: columns}}, tables)
	if len(got) != 1350 || slices.ContainsFunc(got, func(c indexing.Candidate) bool { return slices.Contains(c.Columns, "c20") }) {
		t.Errorf("%d candidates from 300 columns", len(got))
	}
	var usages []indexing.Usage
	for i := range 100 {
		table := fmt.Sprintf("t%d", i)
		tables[table] = indexing.Table{Columns: plain(columns[:20]...)}
		usages = append(usages, indexing.Usage{Table: table, Columns: columns[:20]})
	}
	if got := indexing.Candidates(usages, tables); len(got) != 10_000 || got[0].Table != "t0" {
		t.Errorf("%d candidates from 100 tables", len(got))
	}
}
