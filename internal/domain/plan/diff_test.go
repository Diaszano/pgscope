package plan_test

import (
	"strings"
	"testing"

	"github.com/Diaszano/pgscope/internal/domain/plan"
)

// The expected texts come from ExplainPlanArtifact.create_plan_diff of the Python version.
func checkDiff(t *testing.T, before, after string, want ...string) {
	t.Helper()
	got, err := plan.Diff([]byte(before), []byte(after))
	if w := strings.Join(want, "\n"); err != nil || got != w {
		t.Errorf("Diff = %q, %v\nwant %q", got, err, w)
	}
}

func TestDiffOfAnIndexScan(t *testing.T) {
	checkDiff(t, `{"Plan": {"Node Type": "Aggregate", "Strategy": "Plain", "Startup Cost": 300329.67, "Total Cost": 300329.68, "Plan Rows": 1, "Plan Width": 32, "Plans": [{"Node Type": "Seq Scan", "Relation Name": "users", "Alias": "users", "Startup Cost": 0.0, "Total Cost": 286022.64, "Plan Rows": 1280, "Plan Width": 32, "Filter": "email LIKE '%example.com'"}]}}`,
		`{"Plan": {"Node Type": "Aggregate", "Strategy": "Plain", "Startup Cost": 17212.28, "Total Cost": 17212.29, "Plan Rows": 1, "Plan Width": 32, "Plans": [{"Node Type": "Index Scan", "Relation Name": "users", "Alias": "users", "Index Name": "users_email_idx", "Startup Cost": 0.43, "Total Cost": 17212.0, "Plan Rows": 1280, "Plan Width": 32, "Filter": "email LIKE '%example.com'"}]}}`,
		"PLAN CHANGES:",
		"------------",
		"Cost: 300329.68 → 17212.29 (17.4x improvement)",
		"",
		"Operation Changes:",
		"--- ",
		"+++ ",
		"@@ -1,2 +1,2 @@",
		" → Aggregate",
		"-  → Seq Scan on users",
		"+  → Index Scan on users",
		"",
		"Major Changes:",
		"- 1 sequential scans replaced with more efficient access methods",
		"- 1 new index scans used",
	)
}

func TestDiffWithoutChanges(t *testing.T) {
	checkDiff(t, `{"Plan": {"Node Type": "Seq Scan", "Relation Name": "t", "Startup Cost": 0, "Total Cost": 10, "Plan Rows": 5, "Plan Width": 4}}`,
		`{"Plan": {"Node Type": "Seq Scan", "Relation Name": "t", "Startup Cost": 0, "Total Cost": 10, "Plan Rows": 5, "Plan Width": 4}}`,
		"PLAN CHANGES:",
		"------------",
		"Cost: 10.00 → 10.00 (1.0x improvement)",
		"",
		"Operation Changes:",
		"No structural changes detected",
		"",
		"Major Changes:",
	)
}

func TestDiffOfANewRoot(t *testing.T) {
	checkDiff(t, `{"Plan": {"Node Type": "Seq Scan", "Relation Name": "t", "Startup Cost": 0, "Total Cost": 35.5, "Plan Rows": 5, "Plan Width": 4}}`,
		`{"Plan": {"Node Type": "Index Scan", "Relation Name": "t", "Startup Cost": 0.15, "Total Cost": 0, "Plan Rows": 5, "Plan Width": 4}}`,
		"PLAN CHANGES:",
		"------------",
		"Cost: 35.50 → 0.00 (1000000.0x improvement)",
		"",
		"Operation Changes:",
		"--- ",
		"+++ ",
		"@@ -1 +1 @@",
		"-→ Seq Scan on t",
		"+→ Index Scan on t",
		"",
		"Major Changes:",
		"- Root operation changed: Seq Scan → Index Scan",
		"- 1 sequential scans replaced with more efficient access methods",
		"- 1 new index scans used",
	)
}

func TestDiffOfANewChild(t *testing.T) {
	checkDiff(t, `{"Plan": {"Node Type": "Hash Join", "Startup Cost": 0, "Total Cost": 200, "Plan Rows": 5, "Plan Width": 4, "Plans": [{"Node Type": "Seq Scan", "Relation Name": "a", "Startup Cost": 0, "Total Cost": 100, "Plan Rows": 5, "Plan Width": 4}, {"Node Type": "Hash", "Startup Cost": 0, "Total Cost": 50, "Plan Rows": 5, "Plan Width": 4, "Plans": [{"Node Type": "Seq Scan", "Relation Name": "b", "Startup Cost": 0, "Total Cost": 50, "Plan Rows": 5, "Plan Width": 4}]}]}}`,
		`{"Plan": {"Node Type": "Hash Join", "Startup Cost": 0, "Total Cost": 120, "Plan Rows": 5, "Plan Width": 4, "Plans": [{"Node Type": "Seq Scan", "Relation Name": "a", "Startup Cost": 0, "Total Cost": 100, "Plan Rows": 5, "Plan Width": 4}, {"Node Type": "Hash", "Startup Cost": 0, "Total Cost": 50, "Plan Rows": 5, "Plan Width": 4, "Plans": [{"Node Type": "Bitmap Heap Scan", "Relation Name": "b", "Startup Cost": 0, "Total Cost": 20, "Plan Rows": 5, "Plan Width": 4, "Plans": [{"Node Type": "Bitmap Index Scan", "Startup Cost": 0, "Total Cost": 4, "Plan Rows": 5, "Plan Width": 0}]}]}]}}`,
		"PLAN CHANGES:",
		"------------",
		"Cost: 200.00 → 120.00 (1.7x improvement)",
		"",
		"Operation Changes:",
		"--- ",
		"+++ ",
		"@@ -3,2 +3,3 @@",
		"   → Hash",
		"-    → Seq Scan on b",
		"+    → Bitmap Heap Scan on b",
		"+      → Bitmap Index Scan",
		"",
		"Major Changes:",
		"- 1 sequential scans replaced with more efficient access methods",
		"- 1 new index scans used",
	)
}

func TestDiffInTwoHunks(t *testing.T) {
	checkDiff(t, `{"Plan": {"Node Type": "Append", "Startup Cost": 0, "Total Cost": 600, "Plan Rows": 5, "Plan Width": 4, "Plans": [{"Node Type": "Seq Scan", "Relation Name": "p1", "Startup Cost": 0, "Total Cost": 100, "Plan Rows": 5, "Plan Width": 4}, {"Node Type": "Seq Scan", "Relation Name": "p2", "Startup Cost": 0, "Total Cost": 100, "Plan Rows": 5, "Plan Width": 4}, {"Node Type": "Seq Scan", "Relation Name": "p3", "Startup Cost": 0, "Total Cost": 100, "Plan Rows": 5, "Plan Width": 4}, {"Node Type": "Seq Scan", "Relation Name": "p4", "Startup Cost": 0, "Total Cost": 100, "Plan Rows": 5, "Plan Width": 4}, {"Node Type": "Seq Scan", "Relation Name": "p5", "Startup Cost": 0, "Total Cost": 100, "Plan Rows": 5, "Plan Width": 4}, {"Node Type": "Seq Scan", "Relation Name": "p6", "Startup Cost": 0, "Total Cost": 100, "Plan Rows": 5, "Plan Width": 4}]}}`,
		`{"Plan": {"Node Type": "Append", "Startup Cost": 0, "Total Cost": 410, "Plan Rows": 5, "Plan Width": 4, "Plans": [{"Node Type": "Index Scan", "Relation Name": "p1", "Startup Cost": 0, "Total Cost": 5, "Plan Rows": 5, "Plan Width": 4}, {"Node Type": "Seq Scan", "Relation Name": "p2", "Startup Cost": 0, "Total Cost": 100, "Plan Rows": 5, "Plan Width": 4}, {"Node Type": "Seq Scan", "Relation Name": "p3", "Startup Cost": 0, "Total Cost": 100, "Plan Rows": 5, "Plan Width": 4}, {"Node Type": "Seq Scan", "Relation Name": "p4", "Startup Cost": 0, "Total Cost": 100, "Plan Rows": 5, "Plan Width": 4}, {"Node Type": "Seq Scan", "Relation Name": "p5", "Startup Cost": 0, "Total Cost": 100, "Plan Rows": 5, "Plan Width": 4}]}}`,
		"PLAN CHANGES:",
		"------------",
		"Cost: 600.00 → 410.00 (1.5x improvement)",
		"",
		"Operation Changes:",
		"--- ",
		"+++ ",
		"@@ -1,3 +1,3 @@",
		" → Append",
		"-  → Seq Scan on p1",
		"+  → Index Scan on p1",
		"   → Seq Scan on p2",
		"@@ -6,2 +6 @@",
		"   → Seq Scan on p5",
		"-  → Seq Scan on p6",
		"",
		"Major Changes:",
		"- 2 sequential scans replaced with more efficient access methods",
		"- 1 new index scans used",
	)
}

func TestDiffOfMalformedPlans(t *testing.T) {
	good := `{"Plan": {"Node Type": "Seq Scan", "Startup Cost": 0, "Total Cost": 1, "Plan Rows": 1, "Plan Width": 4}}`
	for _, bad := range []string{`{}`, `{"NotAPlan": {}}`, `{"Plan": {"Node Type": "Seq Scan"}}`, `not json`} {
		if got, err := plan.Diff([]byte(bad), []byte(good)); err == nil {
			t.Errorf("Diff(%s, good) = %q, want an error", bad, got)
		}
		if got, err := plan.Diff([]byte(good), []byte(bad)); err == nil {
			t.Errorf("Diff(good, %s) = %q, want an error", bad, got)
		}
	}
}
