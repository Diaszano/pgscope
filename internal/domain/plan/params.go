package plan

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Parameter is one $n of a statement, as the parser saw it.
type Parameter struct {
	Number, Start, End int      // bytes in the text, from the scanner
	Keyword            string   // "LIMIT", "OFFSET", "INTERVAL" or "": the token before it
	Tables             []string // SQL names the compared column may belong to
	Column             string   // SQL name of the column compared directly with it, or ""
	Comparison         string   // "=", "<>", "<", ">", "<=", ">=", "lower", "upper", "like", "any" or ""
}

// ColumnStats are the type of a column, from information_schema, and its pg_stats.
type ColumnStats struct {
	DataType                      string
	CommonValues, HistogramBounds []*string
	CommonFreqs                   []float64
}

// keywordValues are the parameters whose value depends only on the keyword before them.
var keywordValues = map[string]string{"LIMIT": "100", "OFFSET": "0", "INTERVAL": "'2 days'"}

var numericTypes = map[string]bool{
	"smallint": true, "integer": true, "bigint": true, "numeric": true, "decimal": true, "real": true, "double precision": true,
}

// Literal chooses the SQL constant for p: keyword value, then statistics, then the server type, then the text around it.
// serverType is the pg_type name PostgreSQL gave the parameter, or "" when it could not describe it.
func Literal(p Parameter, serverType string, stats *ColumnStats, before, after string) string {
	if v, ok := keywordValues[p.Keyword]; ok {
		return v
	}
	if stats != nil {
		return fromStats(stats, p.Comparison)
	}
	if v, ok := byType(serverType, p.Comparison == "like"); ok {
		return v
	}
	return guess(before, after)
}

// value is a sample before it is written as SQL. A raw one is a number or a boolean, written without quotes.
type value struct {
	text string
	raw  bool
}

func (v value) sql() string {
	text := strings.ReplaceAll(v.text, "\x00", "")
	switch {
	case !v.raw:
		return "'" + strings.ReplaceAll(text, "'", "''") + "'" // the sessions keep standard_conforming_strings on
	case strings.HasPrefix(text, "-"):
		return "(" + text + ")" // a-$1 must not become the comment a--1
	}
	return text
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// typed reads a value of pg_stats the way the Python version did: a number when it looks like one, else text.
func typed(p *string) value {
	s := deref(p)
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return value{strconv.FormatInt(n, 10), true}
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && strings.Contains(s, ".") && !math.IsInf(f, 0) && !math.IsNaN(f) {
		return value{pyFloat(f), true}
	}
	return value{text: s}
}

// fromStats ports _get_literal.
func fromStats(s *ColumnStats, comparison string) string {
	switch comparison {
	case "lower", "upper":
		b := bound(s, comparison == "lower")
		b.raw = b.raw && numericTypes[strings.ToLower(s.DataType)]
		return b.sql()
	case "any":
		element := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(sample(s, "=").text)
		return value{text: `{"` + element + `"}`}.sql()
	}
	return sample(s, comparison).sql()
}

// bound ports _get_bound_values: a value close to the most common one, or to the median.
func bound(s *ColumnStats, lower bool) value {
	if common := s.CommonValues; len(common) > 0 && len(common) == len(s.CommonFreqs) {
		v := typed(common[slices.Index(s.CommonFreqs, slices.Max(s.CommonFreqs))])
		if !v.raw {
			return v
		}
		adjust := func(x float64) float64 {
			step := math.Abs(x) * 0.05
			if x == 0 {
				step = 1
			}
			if lower {
				return x - step
			}
			return x + step
		}
		if n, err := strconv.ParseInt(v.text, 10, 64); err == nil {
			return value{strconv.FormatInt(int64(adjust(float64(n))), 10), true}
		}
		f, _ := strconv.ParseFloat(v.text, 64) // typed wrote it
		return value{pyFloat(adjust(f)), true}
	}
	if h := s.HistogramBounds; len(h) >= 3 {
		i, offset := len(h)/2, max(1, len(h)/10)
		if lower {
			return typed(h[max(0, i-offset)])
		}
		return typed(h[min(len(h)-1, i+offset)])
	}
	pick := func(low, high string, raw bool) value {
		if lower {
			return value{low, raw}
		}
		return value{high, raw}
	}
	switch dataType := strings.ToLower(s.DataType); {
	case dataType == "smallint" || dataType == "integer" || dataType == "bigint":
		return pick("10", "20", true)
	case numericTypes[dataType] || dataType == "float":
		return pick("10.0", "20.0", true)
	case strings.Contains(dataType, "date") || strings.Contains(dataType, "time"):
		return pick("2023-01-01", "2023-01-31", false)
	case dataType == "boolean":
		return value{text: "true"}
	}
	return pick("m", "n", false)
}

// sample ports _get_sample_value: a value the column accepts for the comparison.
func sample(s *ColumnStats, comparison string) value {
	dataType, common, histogram := strings.ToLower(s.DataType), s.CommonValues, s.HistogramBounds
	equality := strings.Contains(comparison, "=") && !strings.Contains(comparison, "!=") && !strings.Contains(comparison, "<>")
	inRange := strings.ContainsAny(comparison, "<>") || strings.Contains(comparison, "between")
	switch {
	case strings.Contains(dataType, "char") || dataType == "text":
		switch {
		case strings.Contains(comparison, "like"):
			return value{text: "%test%"}
		case len(common) > 0:
			return value{text: deref(common[0])}
		}
		return value{text: "sample_value"}
	case numericTypes[dataType]:
		switch {
		case len(histogram) > 0 && inRange:
			if len(histogram) > 1 {
				return typed(histogram[len(histogram)/2])
			}
		case len(common) > 0 && equality:
			return typed(common[0])
		case len(histogram) > 0:
			return typed(histogram[0])
		}
		if strings.Contains(dataType, "int") {
			return value{"41", true}
		}
		return value{"41.5", true}
	case dataType == "date" || strings.HasPrefix(dataType, "timestamp"):
		if inRange {
			return value{text: "2023-01-15"}
		}
		return value{text: "2023-01-01"}
	case dataType == "boolean":
		return value{"true", true}
	}
	// Any other type: a value the column really holds is valid whatever the type is.
	switch {
	case len(common) > 0:
		return value{text: deref(common[0])}
	case len(histogram) > 0:
		return value{text: deref(histogram[len(histogram)/2])}
	case dataType == "uuid":
		return value{text: "00000000-0000-0000-0000-000000000000"}
	}
	return value{text: "sample_value"}
}

// byType chooses a value from the pg_type name of the parameter.
func byType(serverType string, like bool) (string, bool) {
	switch serverType {
	case "int2", "int4", "int8":
		return "41", true
	case "numeric", "float4", "float8":
		return "41.5", true
	case "date", "timestamp", "timestamptz":
		return "'2023-01-01'", true
	case "bool":
		return "true", true
	case "uuid":
		return "'00000000-0000-0000-0000-000000000000'", true
	case "text", "varchar", "bpchar", "name":
		if like {
			return "'%test%'", true
		}
		return "'sample_value'", true
	}
	if strings.HasPrefix(serverType, "_") { // an array: the empty one is valid for any element type
		return "'{}'", true
	}
	return "", false
}

var (
	likeBefore     = regexp.MustCompile(`(?i)like\s+$`)
	comparedBefore = regexp.MustCompile(`(\w+)\s*[=<>]\s*$`)
	betweenBefore  = regexp.MustCompile(`(?i)between\s+$`)
	lowerBefore    = regexp.MustCompile(`(?i)\d+ and $`)
	upperAfter     = regexp.MustCompile(`(?i)^ and \d+`)
	operatorBefore = regexp.MustCompile(`[=<>]\s*$`)
)

// guess ports _guess_literal: a value from the text around the parameter. It only reads the text.
func guess(before, after string) string {
	// The patterns only look at the end of before and the start of after; reading more is quadratic in a long text.
	const near = 256
	before, after = before[max(0, len(before)-near):], after[:min(len(after), near)]
	switch {
	case likeBefore.MatchString(before):
		return "'%'"
	case comparedBefore.MatchString(before):
		return byName(strings.ToLower(comparedBefore.FindStringSubmatch(before)[1]))
	case betweenBefore.MatchString(before):
		return "10"
	case lowerBefore.MatchString(before):
		return "100"
	case upperAfter.MatchString(after):
		return "1"
	case operatorBefore.MatchString(before):
		return map[string]string{"=": "45", "<": "100", ">": "1"}[strings.TrimSpace(operatorBefore.FindString(before))]
	}
	return "'sample_value'"
}

// byName ports _guess_literal_by_name.
func byName(column string) string {
	has := func(words ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(column, w) })
	}
	switch {
	case strings.HasSuffix(column, "id"):
		return "46"
	case has("date", "time", "created", "updated"):
		return "'2023-01-01'"
	case has("amount", "price", "cost", "count", "num", "qty"):
		return "46.5"
	case has("status", "type", "state"):
		return "'active'"
	}
	return "'sample_value'"
}
