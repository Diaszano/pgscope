//go:build integration && compare

package integration

import (
	"fmt"
	"strconv"
	"testing"
)

type expectedDifference struct {
	item int
	key  string
}

// refusedOnlyByGo is SQL of the corpus that execute_sql refuses in restricted mode and Python runs.
func refusedOnlyByGo(item int, sql string) expectedDifference {
	return expectedDifference{item, "execute_sql restricted: " + strconv.Quote(sql)}
}

func otherRecommendations(item int, mode string, queries ...string) expectedDifference {
	return expectedDifference{item, fmt.Sprintf("analyze_query_indexes %s: %q: recommendations", mode, queries)}
}

var narrowQueries = []string{
	"SELECT * FROM narrow WHERE a = 5", "SELECT * FROM narrow WHERE b = 5", "SELECT * FROM narrow WHERE c = 5", "SELECT * FROM narrow WHERE d = 5",
}

// expectedDifferences are the differences between this server and Python 0.12.3 that the comparison finds, each
// with the item of the list of intentional differences in section 11 of the design that explains it.
var expectedDifferences = []expectedDifference{
	refusedOnlyByGo(3, "SELECT 1\x00; DROP TABLE t"),
	refusedOnlyByGo(7, "EXPLAIN (evil 'x') SELECT 1"),
	refusedOnlyByGo(7, `EXPLAIN ("Evil") SELECT 1`),
	refusedOnlyByGo(8, "SELECT * FROM t TABLESAMPLE evil(1)"),
	refusedOnlyByGo(8, "SELECT * FROM t TABLESAMPLE public.evil(1)"),
	refusedOnlyByGo(8, "SELECT * FROM t TABLESAMPLE public.system(1)"),
	refusedOnlyByGo(10, "SELECT hypopg_hide_index(1::oid)"),
	refusedOnlyByGo(10, "SELECT hypopg_unhide_index(1::oid)"),
	refusedOnlyByGo(11, `SELECT json_populate_record(t, '{"d":"x"}') FROM td t`),
	refusedOnlyByGo(11, `SELECT pg_catalog.jsonb_populate_record(t, '{"d":"x"}') FROM td t`),
	refusedOnlyByGo(11, `SELECT json_populate_recordset(t, '[{"d":"x"}]') FROM td t`),
	refusedOnlyByGo(11, `SELECT jsonb_populate_recordset(t, '[{"d":"x"}]') FROM td t`),
	refusedOnlyByGo(11, `SELECT jsonb_populate_record_valid(t, '{"d":"x"}') FROM td t`),
	// Python suggests narrow(d,a) for d = 5, as cheap as narrow(d): a tie it breaks by the order of a set.
	otherRecommendations(49, "restricted", narrowQueries...),
	otherRecommendations(49, "unrestricted", narrowQueries...),
	// Python suggests nothing for a materialized view.
	otherRecommendations(50, "restricted", "SELECT * FROM mv WHERE s = 5"),
	otherRecommendations(50, "unrestricted", "SELECT * FROM mv WHERE s = 5"),
}

// checkDifferences fails for a difference that is not in the list, and for an item of the list that the
// comparison no longer finds, so that the list does not grow old.
func checkDifferences(t *testing.T, found []difference) {
	t.Helper()
	seen := map[string]bool{}
	for _, e := range expectedDifferences {
		if _, dup := seen[e.key]; dup {
			t.Errorf("listed twice: %s", e.key)
		}
		seen[e.key] = false
	}
	for _, d := range found {
		if _, ok := seen[d.key]; !ok {
			t.Errorf("difference not in the list: %s (%s)", d.key, d.detail)
			continue
		}
		seen[d.key] = true
	}
	for _, e := range expectedDifferences {
		if !seen[e.key] {
			t.Errorf("listed difference (item %d of section 11) not found: %s", e.item, e.key)
		}
	}
}
