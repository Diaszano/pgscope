package postgres

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

func TestValuesFromText(t *testing.T) {
	types := pgtype.NewMap()
	for _, c := range []struct {
		oid  uint32
		text string
		want string
	}{
		{pgtype.Int2OID, "-7", `-7`},
		{pgtype.Int4OID, "2147483647", `2147483647`},
		{pgtype.Int8OID, "9223372036854775807", `9223372036854775807`},
		{pgtype.OIDOID, "4294967295", `4294967295`},
		{pgtype.BoolOID, "t", `true`},
		{pgtype.BoolOID, "f", `false`},
		{pgtype.Float8OID, "1.5", `1.5`},
		{pgtype.Float8OID, "1e+300", `1e+300`},
		{pgtype.Float8OID, "0.30000000000000004", `0.30000000000000004`},
		{pgtype.Float4OID, "0.1", `0.1`},
		{pgtype.Float8OID, "NaN", `null`},
		{pgtype.Float8OID, "Infinity", `null`},
		{pgtype.Float4OID, "-Infinity", `null`},
		{pgtype.NumericOID, "1.25", `"1.25"`},
		{pgtype.NumericOID, "NaN", `"NaN"`},
		{pgtype.DateOID, "2026-12-24", `"2026-12-24"`},
		{pgtype.DateOID, "infinity", `"infinity"`},
		{pgtype.TimestampOID, "2026-12-24 20:28:45.500501", `"2026-12-24T20:28:45.500501"`},
		{pgtype.TimestampOID, "-infinity", `"-infinity"`},
		{pgtype.TimestamptzOID, "2026-12-24 20:28:45.500501+00", `"2026-12-24T20:28:45.500501+00:00"`},
		{pgtype.TimestamptzOID, "2026-12-24 20:28:45-03", `"2026-12-24T20:28:45-03:00"`},
		{pgtype.TimestamptzOID, "2026-12-24 20:28:45+05:30", `"2026-12-24T20:28:45+05:30"`},
		{pgtype.TimestamptzOID, "0044-03-15 12:00:00+00 BC", `"0044-03-15 12:00:00+00 BC"`},
		{pgtype.ByteaOID, `\x01ff`, `"01ff"`},
		{pgtype.ByteaOID, `\x`, `""`},
		// Formats that SQL of the client can set with set_config keep the text of PostgreSQL.
		{pgtype.ByteaOID, `\001`, `"\\001"`},
		{pgtype.TimestampOID, "12/24/2026 20:28:45", `"12/24/2026 20:28:45"`},
		{pgtype.TimestamptzOID, "Thu Dec 24 20:28:45 2026 UTC", `"Thu Dec 24 20:28:45 2026 UTC"`},
		{pgtype.TimestampOID, "12026-12-24 20:28:45", `"12026-12-24 20:28:45"`},
		// Beyond the nesting that encoding/json accepts, or not JSON at all.
		{pgtype.JSONOID, strings.Repeat("[", 10001) + strings.Repeat("]", 10001), `"` + strings.Repeat("[", 10001) + strings.Repeat("]", 10001) + `"`},
		{pgtype.JSONOID, `{"a":`, `"{\"a\":"`},
		{pgtype.JSONOID, `{"n": 12345678901234567890.10, "s": "<a>"}`, `{"n":12345678901234567890.10,"s":"\u003ca\u003e"}`},
		{pgtype.JSONBOID, `[1, null]`, `[1,null]`},
		{pgtype.TextOID, `say "hi" <b>`, `"say \"hi\" \u003cb\u003e"`},
		{pgtype.UUIDOID, "12345678-1234-5678-1234-567812345678", `"12345678-1234-5678-1234-567812345678"`},
		{pgtype.IntervalOID, "1 day 02:00:00", `"1 day 02:00:00"`},
		{pgtype.Int4ArrayOID, "{{1,NULL},{3,4}}", `[[1,null],[3,4]]`},
		{pgtype.Int4ArrayOID, "{}", `[]`},
		{pgtype.Int4ArrayOID, "[0:1]={5,6}", `[5,6]`},
		{pgtype.Float8ArrayOID, "{1.5,Infinity,NaN}", `[1.5,null,null]`},
		{pgtype.BoolArrayOID, "{t,f}", `[true,false]`},
		{pgtype.NumericArrayOID, "{1.10,NaN}", `["1.10","NaN"]`},
		{pgtype.TimestamptzArrayOID, `{"2026-12-24 20:28:45+00",infinity}`, `["2026-12-24T20:28:45+00:00","infinity"]`},
		{pgtype.ByteaArrayOID, `{"\\x01ff"}`, `["01ff"]`},
		{pgtype.JSONBArrayOID, `{"{\"a\": 1}",NULL}`, `[{"a":1},null]`},
		{pgtype.TextArrayOID, `{a,"b,c","d\"e",NULL,"NULL"}`, `["a","b,c","d\"e",null,"NULL"]`},
		{pgtype.VarcharArrayOID, `{x}`, `["x"]`},
		// Arrays of other types keep the text of PostgreSQL.
		{pgtype.UUIDArrayOID, `{12345678-1234-5678-1234-567812345678}`, `"{12345678-1234-5678-1234-567812345678}"`},
	} {
		got, err := appendValue(nil, types, c.oid, []byte(c.text))
		if err != nil || string(got) != c.want {
			t.Errorf("oid %d %q = %s, %v, want %s", c.oid, c.text, got, err, c.want)
		}
	}
	if got, err := appendValue(nil, types, pgtype.Int4OID, nil); err != nil || string(got) != "null" {
		t.Errorf("NULL = %s, %v", got, err)
	}
}

func TestValuesThatCannotBeRead(t *testing.T) {
	types := pgtype.NewMap()
	for _, c := range []struct {
		oid  uint32
		text string
	}{
		{pgtype.Float8OID, "abc"},
		{pgtype.Int4ArrayOID, "{1,"},
	} {
		if got, err := appendValue(nil, types, c.oid, []byte(c.text)); err == nil {
			t.Errorf("oid %d %q = %s, want an error", c.oid, c.text, got)
		}
	}
}

func TestRepeatedColumnsGetAFreeSuffix(t *testing.T) {
	for _, c := range []struct{ in, want []string }{
		{[]string{"id", "name"}, []string{"id", "name"}},
		{[]string{"id", "id", "id"}, []string{"id", "id_2", "id_3"}},
		{[]string{"id", "id", "id_2"}, []string{"id", "id_3", "id_2"}},
		{[]string{"id_2", "id", "id"}, []string{"id_2", "id", "id_3"}},
		{[]string{"?column?", "?column?"}, []string{"?column?", "?column?_2"}},
	} {
		if got := columnNames(c.in); !slices.Equal(got, c.want) {
			t.Errorf("columnNames(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestRowsKeepTheColumnOrder(t *testing.T) {
	keys := columnKeys([]string{"z", "a", "z_2"})
	got, err := appendRow(nil, pgtype.NewMap(), keys, []uint32{pgtype.Int4OID, pgtype.TextOID, pgtype.BoolOID}, [][]byte{[]byte("1"), nil, []byte("t")})
	if want := `{"z":1,"a":null,"z_2":true}`; err != nil || string(got) != want {
		t.Errorf("got %s, %v, want %s", got, err, want)
	}
}
