package sqlparse_test

import (
	"errors"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Diaszano/pgscope/internal/adapters/sqlparse"
	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/fault"
	"github.com/Diaszano/pgscope/internal/domain/plan"
)

var _ app.Binder = sqlparse.Binder{}

func values(texts ...string) []*string {
	out := make([]*string, len(texts))
	for i := range texts {
		out[i] = &texts[i]
	}
	return out
}

// bind does what the session does with a Binder: statistics of the first table that has them, then Literal.
func bind(t *testing.T, sql, serverType string, stats func(table, column string) *plan.ColumnStats) string {
	t.Helper()
	params, _, err := sqlparse.Binder{}.Parameters(sql)
	if err != nil {
		t.Fatalf("Parameters(%q): %v", sql, err)
	}
	literals := make([]string, len(params))
	for i, p := range params {
		var s *plan.ColumnStats
		for _, table := range p.Tables {
			if s = stats(table, p.Column); s != nil {
				break
			}
		}
		literals[i] = plan.Literal(p, serverType, s, sql[:p.Start], sql[p.End:])
	}
	out, err := sqlparse.Binder{}.Replace(sql, literals)
	if err != nil {
		t.Fatalf("Replace(%q): %v", sql, err)
	}
	return out
}

func always(s *plan.ColumnStats) func(string, string) *plan.ColumnStats {
	return func(string, string) *plan.ColumnStats { return s }
}

func wantCode(t *testing.T, err error, code, message string) {
	t.Helper()
	failure, ok := errors.AsType[*fault.Error](err)
	if !ok || failure.Code != code || failure.Message != message || failure.Retryable {
		t.Errorf("got %v, want %s: %s", err, code, message)
	}
}

const hostile = `x\'; DROP TABLE o; --`

func TestParametersBecomeValidValues(t *testing.T) {
	timestamps := &plan.ColumnStats{
		DataType:        "timestamp without time zone",
		HistogramBounds: values("2024-01-01 00:00:00", "2024-02-01 00:00:00", "2024-03-01 00:00:00"),
	}
	integers := &plan.ColumnStats{DataType: "integer", CommonValues: values("7"), CommonFreqs: []float64{1}, HistogramBounds: values("5", "7", "9")}
	histogramOnly := &plan.ColumnStats{DataType: "integer", HistogramBounds: values("5", "7", "9")}
	for _, c := range []struct {
		sql   string
		stats *plan.ColumnStats
		want  string
	}{
		{"select * from o where created_at between $1 and $2", timestamps, "select * from o where created_at between '2024-01-01 00:00:00' and '2024-03-01 00:00:00'"},
		{"SELECT * FROM o WHERE Created_At BETWEEN $1 AND $2", timestamps, "SELECT * FROM o WHERE Created_At BETWEEN '2024-01-01 00:00:00' AND '2024-03-01 00:00:00'"},
		{"select * from o where d between $1 and $2", &plan.ColumnStats{DataType: "date"}, "select * from o where d between '2023-01-01' and '2023-01-31'"},
		{"select * from o where name = $1", &plan.ColumnStats{DataType: "text", CommonValues: values("O'Brien")}, "select * from o where name = 'O''Brien'"},
		{"SELECT * FROM o WHERE Name LIKE $1", &plan.ColumnStats{DataType: "text"}, "SELECT * FROM o WHERE Name LIKE '%test%'"},
		{"SELECT * FROM o WHERE a > 1 AND n > $1", &plan.ColumnStats{DataType: "integer", CommonValues: values("1"), HistogramBounds: values("5", "6", "7")}, "SELECT * FROM o WHERE a > 1 AND n > 6"},
		{"select * from people where zip in ($1, $2)", integers, "select * from people where zip in (7, 7)"},
		{"select * from people where zip in ($1::int, $2)", integers, "select * from people where zip in (7::int, 7)"},
		{"select * from people where zip not in ($1)", integers, "select * from people where zip not in (7)"},
		{"select * from people where zip = any($1)", integers, `select * from people where zip = any('{"7"}')`},
		{"select * from people where zip = any($1::int[])", integers, `select * from people where zip = any('{"7"}'::int[])`},
		{"select * from people where zip <> all($1)", integers, `select * from people where zip <> all('{"7"}')`},
		{"select * from people where zip between $1::int and $2::int", histogramOnly, "select * from people where zip between 5::int and 9::int"},
		{"select * from people where zip between 1 and $1", histogramOnly, "select * from people where zip between 1 and 9"},
		{"select * from people where $1 = zip", integers, "select * from people where 7 = zip"},
		{"select * from people where zip in (1, $1) and other = $2", integers, "select * from people where zip in (1, 7) and other = 7"},
		{"select * from people where zip - $1 > 0", &plan.ColumnStats{DataType: "integer", CommonValues: values("-5")}, "select * from people where zip - 41 > 0"},
		{"select * from people where zip > $1 - 1", &plan.ColumnStats{DataType: "integer", CommonValues: values("-5")}, "select * from people where zip > 41 - 1"},
		{"select * from people where zip = -$1", &plan.ColumnStats{DataType: "integer", CommonValues: values("-5")}, "select * from people where zip = -41"},
		{"select * from people where zip=$1", &plan.ColumnStats{DataType: "integer", CommonValues: values("-5")}, "select * from people where zip=(-5)"},
		{"select * from people where name = any($1)", &plan.ColumnStats{DataType: "text", CommonValues: values(hostile)}, `select * from people where name = any('{"x\\''; DROP TABLE o; --"}')`},
		{"select * from people where name in ($1, $2)", &plan.ColumnStats{DataType: "text", CommonValues: values(hostile)}, `select * from people where name in ('x\''; DROP TABLE o; --', 'x\''; DROP TABLE o; --')`},
		{"select * from people where $1 = any(tags)", integers, "select * from people where 41 = any(tags)"},
	} {
		if got := bind(t, c.sql, "int4", always(c.stats)); got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.sql, got, c.want)
		}
	}
}

func TestReplaceIsLinear(t *testing.T) {
	sql := "select 1 where " + strings.Repeat("x = $1 and ", 20000) + "true"
	literals := slices.Repeat([]string{"(-12345)"}, 20000)
	out, err := sqlparse.Binder{}.Replace(sql, literals)
	if err != nil || !strings.HasPrefix(out, "select 1 where x = (-12345) and") {
		t.Fatalf("Replace: %v", err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, _ = sqlparse.Binder{}.Replace(sql, literals)
	runtime.ReadMemStats(&after)
	// The parser's own trees take some; a copy of the text per parameter would take gigabytes.
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 200<<20 {
		t.Errorf("Replace allocated %d MiB", allocated>>20)
	}
}

func TestHostileSampleValuesStayInsideTheLiteral(t *testing.T) {
	for _, value := range []string{hostile, "'; DROP TABLE o; --", `\`, "$1", "*/ DROP TABLE o; /*", "$$ x $$", "a\x00b"} {
		stats := &plan.ColumnStats{DataType: "text", CommonValues: values(value), CommonFreqs: []float64{1}}
		for _, condition := range []string{"name = $1", "name between $1 and $2", "name = any($1)"} {
			got := bind(t, "select * from o where "+condition, "", always(stats))
			if strings.Count(got, "'") < 2 || strings.Contains(got, "$1") && !strings.Contains(value, "$1") {
				t.Errorf("%q in %s gave %s", value, condition, got)
			}
		}
	}
}

func TestOnlyRealParametersAreReplaced(t *testing.T) {
	fakes := []string{
		"'limit $1 offset $1 interval $1 x = $1'",
		`E'it\'s (name = $1) between $1 and $1'`,
		"$q$ name = $1 between $1 and $1 $q$",
		"$$ $1 $$",
		`"name = $1"`,
		"7 -- limit $1 name = $1\n",
		"7 /* interval $1 /* name between $1 and $1 */ */",
	}
	stats := &plan.ColumnStats{DataType: "text", CommonValues: values("; DROP TABLE o; --"), CommonFreqs: []float64{1}}
	for _, fake := range fakes {
		for clause, want := range map[string]string{
			"name = $1":               "name = '; DROP TABLE o; --'",
			"name between $1 and $2":  "name between '; DROP TABLE o; --' and '; DROP TABLE o; --'",
			"name like $1":            "name like '%test%'",
			"lower(name) = $1":        "lower(name) = 'sample_value'",
			"d > now() - interval $1": "d > now() - interval '2 days'",
			"true limit $1 offset $2": "true limit 100 offset 0",
			"true limit /* c */ $1":   "true limit /* c */ 100",
		} {
			// The text before the parameter is not ASCII, so byte and character offsets differ.
			query := "select 'ação 😀', %s from o where %s"
			got := bind(t, sprintf(query, fake, clause), "text", always(stats))
			if want := sprintf(query, fake, want); got != want {
				t.Errorf("\n got %s\nwant %s", got, want)
			}
		}
		if got := bind(t, "select "+fake, "", always(stats)); got != "select "+fake {
			t.Errorf("select %s became %s", fake, got)
		}
	}
}

func sprintf(format string, args ...string) string {
	for _, a := range args {
		format = strings.Replace(format, "%s", a, 1)
	}
	return format
}

func TestTextHeuristicOutsideSelect(t *testing.T) {
	got := bind(t, "update o set a = '$1' where n between $1 and $2 and id = $3 and name like $4 and v > $5", "", always(nil))
	if want := "update o set a = '$1' where n between 10 and 100 and id = 46 and name like '%' and v > 'sample_value'"; got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
	got = bind(t, "SELECT 1 FROM o WHERE Status = $1 AND Name LIKE $2 AND n BETWEEN 5 AND $3", "", always(nil))
	if want := "SELECT 1 FROM o WHERE Status = 'active' AND Name LIKE '%' AND n BETWEEN 5 AND 100"; got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
}

func TestComparisonsAreOnlyReadInSelect(t *testing.T) {
	params, _, err := sqlparse.Binder{}.Parameters("update o set a = 1 where id = $1")
	if err != nil || len(params) != 1 || params[0].Column != "" || params[0].Tables != nil {
		t.Errorf("Parameters = %+v, %v", params, err)
	}
}

func TestTheQualifierChoosesTheTable(t *testing.T) {
	for sql, want := range map[string][2]string{
		"SELECT a.id FROM a_uuid a JOIN b_int b ON a.b_id = b.id WHERE b.id = $1":                  {"b_int", "id"},
		"SELECT a.id FROM a_uuid a JOIN b_int b ON a.b_id = b.id WHERE a.id = $1":                  {"a_uuid", "id"},
		"SELECT a.id FROM a_uuid a JOIN b_int b ON a.b_id = b.id WHERE b.id BETWEEN $1 AND $2":     {"b_int", "id"},
		"SELECT id FROM a_uuid WHERE EXISTS (SELECT 1 FROM b_int a_uuid WHERE a_uuid.id = $1)":     {"b_int", "id"},
		"SELECT a.id FROM s.t a WHERE a.id IN ($1)":                                                {"s.t", "id"},
		"SELECT id FROM s.t WHERE s.t.id > $1":                                                     {"s.t", "id"},
		`SELECT * FROM "Users" u WHERE u."userId" BETWEEN $1 AND $2`:                               {`"Users"`, `"userId"`},
		`SELECT * FROM "a""b" WHERE "c""d" = $1`:                                                   {`"a""b"`, `"c""d"`},
		"WITH c AS (SELECT * FROM o WHERE x = $1) SELECT * FROM c":                                 {"o", "x"},
		"WITH o AS (SELECT 1 AS x) SELECT * FROM public.o WHERE x = $1":                            {"public.o", "x"},
		"WITH RECURSIVE r AS (SELECT 1 AS x UNION SELECT x FROM r) SELECT * FROM t WHERE x = $1":   {"t", "x"},
		"SELECT * FROM orders o JOIN (SELECT * FROM users o) s ON s.id = o.uid WHERE o.total > $1": {"orders", "total"},
		`SELECT * FROM "select" WHERE "between" = $1`:                                              {`"select"`, `"between"`},
	} {
		params, _, err := sqlparse.Binder{}.Parameters(sql)
		if err != nil || len(params) == 0 {
			t.Fatalf("Parameters(%s) = %v, %v", sql, params, err)
		}
		for _, p := range params {
			if !slices.Equal(p.Tables, []string{want[0]}) || p.Column != want[1] {
				t.Errorf("%s: $%d is %v.%s, want %v", sql, p.Number, p.Tables, p.Column, want)
			}
		}
	}
}

func TestColumnsWithoutQualifierGoToEveryTable(t *testing.T) {
	for sql, want := range map[string][]string{
		`SELECT * FROM other JOIN "Users" ON true WHERE "userId" BETWEEN $1 AND $2`:             {`"Users"`, "other"},
		"WITH o AS (SELECT 1 AS x) SELECT * FROM o WHERE x = $1":                                nil,
		"WITH a AS (SELECT * FROM b), b AS (SELECT 1 AS x) SELECT * FROM b WHERE x = $1":        nil,
		"SELECT * FROM (SELECT * FROM t) s WHERE s.x = $1":                                      nil,
		"SELECT * FROM (SELECT * FROM t) s WHERE x = $1":                                        nil,
		"SELECT * FROM t s WHERE EXISTS (SELECT 1 FROM generate_series(1, 2) s WHERE s.x = $1)": nil,
		"SELECT * FROM t WHERE lower(x) = $1":                                                   nil,
	} {
		params, _, err := sqlparse.Binder{}.Parameters(sql)
		if err != nil || len(params) == 0 {
			t.Fatalf("Parameters(%s) = %v, %v", sql, params, err)
		}
		if !slices.Equal(params[0].Tables, want) {
			t.Errorf("%s: tables %v, want %v", sql, params[0].Tables, want)
		}
	}
}

func TestParameterPositionsAndKeywords(t *testing.T) {
	sql := "SELECT 'ç' FROM t WHERE d > now() - INTERVAL $3 AND x < $1 LIMIT /* n */ $2 OFFSET $1"
	params, _, err := sqlparse.Binder{}.Parameters(sql)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range params {
		got = append(got, sql[p.Start:p.End]+" "+p.Keyword+" "+p.Comparison)
	}
	if want := []string{"$3 INTERVAL ", "$1  <", "$2 LIMIT ", "$1 OFFSET <"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if params[0].Number != 3 || params[3].Number != 1 {
		t.Errorf("numbers %d and %d", params[0].Number, params[3].Number)
	}
}

func TestLike(t *testing.T) {
	for sql, want := range map[string]bool{
		"SELECT * FROM users WHERE name LIKE '%John%'":       true,
		"SELECT * FROM users WHERE name like 'John%'":        true,
		"SELECT * FROM users WHERE UPPER(name) LIKE 'JOHN%'": true,
		"SELECT * FROM users WHERE name NOT ILIKE $1":        true,
		"UPDATE users SET a = 1 WHERE name LIKE $1":          true,
		"SELECT * FROM users WHERE name = 'John'":            false,
		"SELECT * FROM users WHERE id > 100":                 false,
		"SELECT 'LIKE', \"like\" FROM users -- like":         false,
	} {
		if _, like, err := (sqlparse.Binder{}).Parameters(sql); err != nil || like != want {
			t.Errorf("%s: like = %v, %v", sql, like, err)
		}
	}
}

func TestParametersRefuse(t *testing.T) {
	for _, sql := range []string{
		"selec * from o where name = $1",
		"SELECT 'not closed WHERE id = $1",
		"SELECT $1; DELETE FROM o",
		"",
		"SELECT $1\x00; DELETE FROM o",
	} {
		_, _, err := sqlparse.Binder{}.Parameters(sql)
		wantCode(t, err, "SQL_VALIDATION_FAILED", "The SQL statement could not be parsed.")
	}
}

func TestReplaceKeepsTheParametersWithoutLiteral(t *testing.T) {
	out, err := sqlparse.Binder{}.Replace("select * from o where a = $1 and d > now() - interval $2 limit $3", []string{"", "'2 days'", ""})
	if want := "select * from o where a = $1 and d > now() - interval '2 days' limit $3"; err != nil || out != want {
		t.Errorf("Replace = %q, %v", out, err)
	}
}

func TestReplaceRefusesAChangedStatement(t *testing.T) {
	changed := "The SQL statement changed when its parameters were replaced."
	for _, c := range []struct {
		sql      string
		literals []string
		message  string
	}{
		{"select * from o where name = $1", []string{"'x'; DROP TABLE o; --"}, changed},
		{"select * from o where name = $1", []string{"1; SELECT 1"}, changed},
		{"select * from o where name = $1", []string{"'x"}, "The SQL statement could not be parsed."},
		{"select * from o where name = $1", []string{"'a\x00'; DROP TABLE o; --"}, "The SQL statement could not be parsed."},
		{"select * from o where name = $1", nil, changed},
		{"select * from o where name = $1", []string{"1", "2"}, changed},
		{"selec $1", []string{"1"}, "The SQL statement could not be parsed."},
		{"SELECT U&$1", []string{"'\\0041'"}, changed},
		{"SELECT U&$1", []string{"'x'"}, changed},
		{"select * from o where a = $1", []string{"1 + 1"}, changed},
		{"select * from o where a = $1", []string{"-1"}, changed},
		{"select * from o where a = $1 and b = $2", []string{"'x' and c = 'y'", "1"}, changed},
		{"select $1", []string{"'" + strings.Repeat("x", 4<<20) + "'"}, "The SQL statement could not be parsed."},
	} {
		_, err := sqlparse.Binder{}.Replace(c.sql, c.literals)
		wantCode(t, err, "SQL_VALIDATION_FAILED", c.message)
	}
}
