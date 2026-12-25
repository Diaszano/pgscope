package plan_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Diaszano/pgscope/internal/domain/plan"
)

func values(texts ...string) []*string {
	out := make([]*string, len(texts))
	for i := range texts {
		out[i] = &texts[i]
	}
	return out
}

const hostile = `x\'; DROP TABLE o; --`

var (
	timestamps = &plan.ColumnStats{
		DataType:        "timestamp without time zone",
		HistogramBounds: values("2024-01-01 00:00:00", "2024-02-01 00:00:00", "2024-03-01 00:00:00"),
	}
	integers = &plan.ColumnStats{
		DataType: "integer", CommonValues: values("7"), CommonFreqs: []float64{1}, HistogramBounds: values("5", "7", "9"),
	}
	histogramOnly = &plan.ColumnStats{DataType: "integer", HistogramBounds: values("5", "7", "9")}
)

func TestLiteralFromStatistics(t *testing.T) {
	for _, c := range []struct {
		comparison string
		stats      *plan.ColumnStats
		want       string
	}{
		{"lower", timestamps, "'2024-01-01 00:00:00'"},
		{"upper", timestamps, "'2024-03-01 00:00:00'"},
		{"lower", &plan.ColumnStats{DataType: "date"}, "'2023-01-01'"},
		{"upper", &plan.ColumnStats{DataType: "date"}, "'2023-01-31'"},
		{"lower", &plan.ColumnStats{DataType: "integer"}, "10"},
		{"upper", &plan.ColumnStats{DataType: "real"}, "20.0"},
		{"lower", &plan.ColumnStats{DataType: "boolean"}, "'true'"},
		{"upper", &plan.ColumnStats{DataType: "text"}, "'n'"},
		{"lower", &plan.ColumnStats{DataType: "text", CommonValues: values("100"), CommonFreqs: []float64{1}}, "'95'"},
		{"upper", &plan.ColumnStats{DataType: "text", CommonValues: values("100"), CommonFreqs: []float64{1}}, "'105'"},
		{"lower", integers, "6"},
		{"upper", integers, "7"},
		{"lower", histogramOnly, "5"},
		{"upper", histogramOnly, "9"},
		{"lower", &plan.ColumnStats{DataType: "double precision", CommonValues: values("1", "2.0"), CommonFreqs: []float64{0.1, 0.9}}, "1.9"},
		{"upper", &plan.ColumnStats{DataType: "double precision", CommonValues: values("2.0"), CommonFreqs: []float64{1}}, "2.1"},
		{"lower", &plan.ColumnStats{DataType: "integer", CommonValues: values("0"), CommonFreqs: []float64{1}}, "(-1)"},
		{"lower", &plan.ColumnStats{DataType: "text", CommonValues: values(hostile), CommonFreqs: []float64{1}}, `'x\''; DROP TABLE o; --'`},
		{"=", &plan.ColumnStats{DataType: "text", CommonValues: values("O'Brien")}, "'O''Brien'"},
		{"=", &plan.ColumnStats{DataType: "text", CommonValues: values("7")}, "'7'"},
		{"=", &plan.ColumnStats{DataType: "text", CommonValues: values("$3")}, "'$3'"},
		{"=", &plan.ColumnStats{DataType: "USER-DEFINED", CommonValues: values(hostile)}, `'x\''; DROP TABLE o; --'`},
		{"=", &plan.ColumnStats{DataType: "uuid", HistogramBounds: values("a0000000-0000-0000-0000-000000000000")}, "'a0000000-0000-0000-0000-000000000000'"},
		{"=", &plan.ColumnStats{DataType: "uuid"}, "'00000000-0000-0000-0000-000000000000'"},
		{"=", &plan.ColumnStats{DataType: "double precision"}, "41.5"},
		{"=", &plan.ColumnStats{DataType: "bigint"}, "41"},
		{"=", &plan.ColumnStats{DataType: "interval", CommonValues: values("1 day")}, "'1 day'"},
		{"=", &plan.ColumnStats{DataType: "date"}, "'2023-01-01'"},
		{">", &plan.ColumnStats{DataType: "timestamp with time zone"}, "'2023-01-15'"},
		{"=", &plan.ColumnStats{DataType: "boolean"}, "true"},
		{"like", &plan.ColumnStats{DataType: "text"}, "'%test%'"},
		{">", &plan.ColumnStats{DataType: "integer", CommonValues: values("1"), HistogramBounds: values("5", "6", "7")}, "6"},
		{"=", integers, "7"},
		{"=", &plan.ColumnStats{DataType: "integer", CommonValues: values("-5")}, "(-5)"},
		{"=", &plan.ColumnStats{DataType: "numeric", CommonValues: values("NaN")}, "'NaN'"},
		{"=", &plan.ColumnStats{DataType: "text", CommonValues: values("a\x00b")}, "'ab'"},
		{"=", &plan.ColumnStats{DataType: "text", CommonValues: []*string{nil}}, "''"},
		{"any", integers, `'{"7"}'`},
		{"any", &plan.ColumnStats{DataType: "text", CommonValues: values(hostile)}, `'{"x\\''; DROP TABLE o; --"}'`},
		{"any", &plan.ColumnStats{DataType: "text", CommonValues: values(`a","b"}`)}, `'{"a\",\"b\"}"}'`},
	} {
		if got := plan.Literal(plan.Parameter{Comparison: c.comparison}, "int4", c.stats, "", ""); got != c.want {
			t.Errorf("Literal(%s, %+v) = %s, want %s", c.comparison, *c.stats, got, c.want)
		}
	}
}

func TestKeywordsComeFirst(t *testing.T) {
	for keyword, want := range map[string]string{"LIMIT": "100", "OFFSET": "0", "INTERVAL": "'2 days'"} {
		if got := plan.Literal(plan.Parameter{Keyword: keyword, Comparison: "="}, "int8", integers, "", ""); got != want {
			t.Errorf("%s: Literal = %s, want %s", keyword, got, want)
		}
	}
}

func TestLiteralFromTheServerType(t *testing.T) {
	for _, c := range []struct{ serverType, comparison, want string }{
		{"int2", "", "41"},
		{"int4", "=", "41"},
		{"int8", "", "41"},
		{"numeric", "", "41.5"},
		{"float4", "", "41.5"},
		{"float8", "", "41.5"},
		{"date", "", "'2023-01-01'"},
		{"timestamp", "", "'2023-01-01'"},
		{"timestamptz", "<", "'2023-01-01'"},
		{"bool", "", "true"},
		{"uuid", "", "'00000000-0000-0000-0000-000000000000'"},
		{"text", "", "'sample_value'"},
		{"varchar", "=", "'sample_value'"},
		{"bpchar", "", "'sample_value'"},
		{"text", "like", "'%test%'"},
		{"_int4", "any", "'{}'"},
		{"_text", "", "'{}'"},
	} {
		if got := plan.Literal(plan.Parameter{Comparison: c.comparison}, c.serverType, nil, "where x = ", ""); got != c.want {
			t.Errorf("Literal(%s, %s) = %s, want %s", c.serverType, c.comparison, got, c.want)
		}
	}
}

func TestLiteralFromTheText(t *testing.T) {
	for _, c := range []struct{ serverType, before, after, want string }{
		{"", "SELECT 1 FROM o WHERE Status = ", " AND x", "'active'"},
		{"", "where Name LIKE ", "", "'%'"},
		{"", "where n BETWEEN 5 AND ", "", "100"},
		{"", "where n between ", " and $2", "10"},
		{"", "where n between $1 and ", "", "100"},
		{"", "where id = ", "", "46"},
		{"", "where created_at > ", "", "'2023-01-01'"},
		{"", "where total_amount < ", "", "46.5"},
		{"", "where v > ", "", "'sample_value'"},
		{"", "where lower(name) = ", "", "45"},
		{"", "where (x) < ", "", "100"},
		{"", "where (x) > ", "", "1"},
		{"", "where f(", " and 7)", "1"},
		{"", "select ", "", "'sample_value'"},
		{"interval", "where v = ", "", "'sample_value'"}, // a type without a rule of its own
	} {
		if got := plan.Literal(plan.Parameter{}, c.serverType, nil, c.before, c.after); got != c.want {
			t.Errorf("Literal(%q, %q) = %s, want %s", c.before, c.after, got, c.want)
		}
	}
}

func TestGuessReadsOnlyTheTextNearTheParameter(t *testing.T) {
	sql := strings.Repeat("x = $1 and ", 20000)
	start := time.Now()
	for i := len(sql) - 2000; i < len(sql); i++ { // each before is about 220 KB long
		plan.Literal(plan.Parameter{}, "", nil, sql[:i], sql[i:])
	}
	// Reading the whole prefix takes minutes; the limit is loose for slow runners with -race.
	if elapsed := time.Since(start); elapsed > 30*time.Second {
		t.Errorf("2000 guesses took %v", elapsed)
	}
	long := strings.Repeat("y", 10000)
	if got := plan.Literal(plan.Parameter{}, "", nil, long+" where status_id = ", " and 7"+long); got != "46" {
		t.Errorf("Literal = %s, want 46", got)
	}
}
