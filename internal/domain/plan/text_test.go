package plan_test

import (
	"strings"
	"testing"

	"github.com/Diaszano/pgscope/internal/domain/plan"
)

func TestTextOfAPlainPlan(t *testing.T) {
	got, err := plan.Text([]byte(`{"Plan": {"Node Type": "Seq Scan", "Relation Name": "users", "Startup Cost": 0.00,
		"Total Cost": 10.00, "Plan Rows": 100, "Plan Width": 20}}`))
	if want := "→ Seq Scan (Cost: 0.00..10.00) on users [Rows: 100]"; err != nil || got != want {
		t.Errorf("Text = %q, %v, want %q", got, err, want)
	}
}

func TestTextOfAnAnalyzedPlan(t *testing.T) {
	got, err := plan.Text([]byte(`{"Plan": {"Node Type": "Hash Join", "Startup Cost": 1.5, "Total Cost": 20.125,
		"Plan Rows": 10, "Plan Width": 8, "Actual Startup Time": 0.01, "Actual Total Time": 1.23, "Actual Rows": 95,
		"Actual Loops": 1, "Shared Hit Blocks": 3, "Shared Read Blocks": 0, "Shared Written Blocks": 1,
		"Filter": "(a = 1)", "Plans": [
			{"Node Type": "Seq Scan", "Relation Name": "a", "Startup Cost": 0, "Total Cost": 1, "Plan Rows": 1, "Plan Width": 4,
			 "Plans": [{"Node Type": "Result", "Relation Name": "", "Startup Cost": 0, "Total Cost": 0, "Plan Rows": 1, "Plan Width": 0}]},
			{"Node Type": "Hash", "Startup Cost": 0, "Total Cost": 1, "Plan Rows": 1, "Plan Width": 4,
			 "Actual Startup Time": 0, "Actual Total Time": 0.5, "Actual Rows": 1.00, "Actual Loops": 2}
		]}, "Planning Time": 0.05, "Execution Time": 1.3}`))
	want := strings.Join([]string{
		"Planning Time: 0.050 ms",
		"Execution Time: 1.300 ms",
		"→ Hash Join (Cost: 1.50..20.12) [Rows: 10] [Actual: 0.01..1.23 ms, Rows: 95, Loops: 1]",
		"  Filter: (a = 1)",
		"  Buffers - hit: 3, read: 0, written: 1",
		"  → Seq Scan (Cost: 0.00..1.00) on a [Rows: 1]",
		"    → Result (Cost: 0.00..0.00) [Rows: 1]",
		"  → Hash (Cost: 0.00..1.00) [Rows: 1] [Actual: 0.00..0.50 ms, Rows: 1.0, Loops: 2]",
	}, "\n")
	if err != nil || got != want {
		t.Errorf("Text = %q, %v\nwant %q", got, err, want)
	}
}

func TestLongFiltersAreCut(t *testing.T) {
	filter := strings.Repeat("é", 101) // counted in characters, as in Python
	got, err := plan.Text([]byte(`{"Plan": {"Node Type": "Seq Scan", "Startup Cost": 0, "Total Cost": 1, "Plan Rows": 1,
		"Plan Width": 4, "Filter": "` + filter + `"}}`))
	if want := "\n  Filter: " + strings.Repeat("é", 97) + "..."; err != nil || !strings.HasSuffix(got, want) {
		t.Errorf("Text = %q, %v, want suffix %q", got, err, want)
	}
	got, _ = plan.Text([]byte(`{"Plan": {"Node Type": "Seq Scan", "Startup Cost": 0, "Total Cost": 1, "Plan Rows": 1,
		"Plan Width": 4, "Filter": "` + filter[:200] + `"}}`))
	if !strings.HasSuffix(got, "Filter: "+filter[:200]) {
		t.Errorf("a filter of 100 characters was cut: %q", got)
	}
}

func TestMalformedPlans(t *testing.T) {
	for _, data := range []string{
		`{}`,
		`[]`,
		`{"Plan": null}`,
		`{"Plan": {"Node Type": "Seq Scan"}}`,
		`{"Plan": {"Node Type": "Seq Scan", "Startup Cost": 0, "Total Cost": 1, "Plan Rows": 1, "Plan Width": 4, "Actual Total Time": 1}}`,
		`{"Plan": {"Node Type": "Seq Scan", "Startup Cost": 0, "Total Cost": 1, "Plan Rows": 1, "Plan Width": 4, "Shared Hit Blocks": 1}}`,
		`{"Plan": {"Node Type": "Seq Scan", "Startup Cost": 0, "Total Cost": 1, "Plan Rows": 1, "Plan Width": 4, "Plans": [{}]}}`,
		`{"Plan": {"Node Type": "Seq Scan", "Startup Cost": "0", "Total Cost": 1, "Plan Rows": 1, "Plan Width": 4}}`,
		`not json`,
	} {
		if got, err := plan.Text([]byte(data)); err == nil {
			t.Errorf("Text(%s) = %q, want an error", data, got)
		}
	}
}
