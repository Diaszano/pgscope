package postgres

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
)

// arrayElements maps the array types that become JSON arrays to the type of their elements.
var arrayElements = map[uint32]uint32{
	pgtype.Int2ArrayOID:        pgtype.Int2OID,
	pgtype.Int4ArrayOID:        pgtype.Int4OID,
	pgtype.Int8ArrayOID:        pgtype.Int8OID,
	pgtype.OIDArrayOID:         pgtype.OIDOID,
	pgtype.BoolArrayOID:        pgtype.BoolOID,
	pgtype.Float4ArrayOID:      pgtype.Float4OID,
	pgtype.Float8ArrayOID:      pgtype.Float8OID,
	pgtype.NumericArrayOID:     pgtype.NumericOID,
	pgtype.DateArrayOID:        pgtype.DateOID,
	pgtype.TimestampArrayOID:   pgtype.TimestampOID,
	pgtype.TimestamptzArrayOID: pgtype.TimestamptzOID,
	pgtype.ByteaArrayOID:       pgtype.ByteaOID,
	pgtype.JSONArrayOID:        pgtype.JSONOID,
	pgtype.JSONBArrayOID:       pgtype.JSONBOID,
	pgtype.TextArrayOID:        pgtype.TextOID,
	pgtype.VarcharArrayOID:     pgtype.VarcharOID,
	pgtype.BPCharArrayOID:      pgtype.BPCharOID,
}

var errNotANumber = errors.New("not a number")

// columnNames gives a repeated name the first suffix that is not the name of another column.
func columnNames(names []string) []string {
	taken := make(map[string]bool, len(names))
	for _, name := range names {
		taken[name] = true
	}
	seen := make(map[string]bool, len(names))
	out := make([]string, len(names))
	for i, name := range names {
		out[i] = name
		if seen[name] {
			for n := 2; taken[out[i]]; n++ {
				out[i] = name + "_" + strconv.Itoa(n)
			}
			taken[out[i]] = true
		}
		seen[name] = true
	}
	return out
}

// columnKeys returns each name already encoded as a JSON key followed by its colon.
func columnKeys(names []string) [][]byte {
	keys := make([][]byte, len(names))
	for i, name := range names {
		keys[i], _ = json.Marshal(name) // a string always encodes
		keys[i] = append(keys[i], ':')
	}
	return keys
}

// appendRow encodes one row of text values as a JSON object with the keys in column order.
func appendRow(buf []byte, types *pgtype.Map, keys [][]byte, oids []uint32, values [][]byte) ([]byte, error) {
	buf = append(buf, '{')
	for i, value := range values {
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = append(buf, keys[i]...)
		var err error
		if buf, err = appendValue(buf, types, oids[i], value); err != nil {
			return nil, err
		}
	}
	return append(buf, '}'), nil
}

// appendValue encodes the PostgreSQL text of a value, nil for NULL, as JSON.
func appendValue(buf []byte, types *pgtype.Map, oid uint32, text []byte) ([]byte, error) {
	if text == nil {
		return append(buf, "null"...), nil
	}
	switch oid {
	case pgtype.Int2OID, pgtype.Int4OID, pgtype.Int8OID, pgtype.OIDOID:
		if _, err := strconv.ParseInt(string(text), 10, 64); err != nil {
			return nil, errNotANumber
		}
		return append(buf, text...), nil
	case pgtype.BoolOID:
		return strconv.AppendBool(buf, string(text) == "t"), nil
	case pgtype.Float4OID, pgtype.Float8OID:
		size := 64
		if oid == pgtype.Float4OID {
			size = 32
		}
		f, err := strconv.ParseFloat(string(text), size)
		if err != nil {
			return nil, errNotANumber
		}
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return append(buf, "null"...), nil
		}
		return strconv.AppendFloat(buf, f, 'g', -1, size), nil
	case pgtype.TimestampOID, pgtype.TimestamptzOID:
		return appendString(buf, isoTimestamp(string(text), oid == pgtype.TimestamptzOID)), nil
	case pgtype.ByteaOID:
		return appendString(buf, strings.TrimPrefix(string(text), `\x`)), nil // other formats keep their text
	case pgtype.JSONOID, pgtype.JSONBOID:
		// Marshal of a RawMessage validates and compacts it, keeping the digits of its numbers.
		raw, err := json.Marshal(json.RawMessage(text))
		if err != nil { // nested deeper than encoding/json accepts
			return appendString(buf, string(text)), nil
		}
		return append(buf, raw...), nil
	}
	if element, ok := arrayElements[oid]; ok {
		var array pgtype.Array[pgtype.Text]
		if err := types.Scan(pgtype.TextArrayOID, pgtype.TextFormatCode, text, &array); err != nil {
			return nil, err
		}
		if len(array.Dims) == 0 {
			return append(buf, "[]"...), nil
		}
		buf, _, err := appendArray(buf, types, element, array.Dims, array.Elements)
		return buf, err
	}
	return appendString(buf, string(text)), nil
}

// appendArray encodes the first dimension of dims and returns the elements it did not use.
func appendArray(buf []byte, types *pgtype.Map, oid uint32, dims []pgtype.ArrayDimension, elements []pgtype.Text) ([]byte, []pgtype.Text, error) {
	buf = append(buf, '[')
	for i := range dims[0].Length {
		if i > 0 {
			buf = append(buf, ',')
		}
		var err error
		if len(dims) > 1 {
			if buf, elements, err = appendArray(buf, types, oid, dims[1:], elements); err != nil {
				return nil, nil, err
			}
			continue
		}
		var text []byte
		if elements[0].Valid {
			text = []byte(elements[0].String)
		}
		if buf, err = appendValue(buf, types, oid, text); err != nil {
			return nil, nil, err
		}
		elements = elements[1:]
	}
	return append(buf, ']'), elements, nil
}

// isoTimestamp turns the ISO style of PostgreSQL into ISO 8601. Any other text keeps its form: infinity, years BC,
// and the styles that SQL of the client can set with set_config.
func isoTimestamp(text string, zoned bool) string {
	if len(text) < 5 || text[4] != '-' || strings.ContainsFunc(text[:4], func(r rune) bool { return r < '0' || r > '9' }) ||
		strings.HasSuffix(text, " BC") {
		return text
	}
	text = strings.Replace(text, " ", "T", 1)
	if zoned {
		if i := strings.LastIndexAny(text, "+-"); i > strings.IndexByte(text, 'T') && len(text)-i == 3 {
			text += ":00"
		}
	}
	return text
}

func appendString(buf []byte, s string) []byte {
	encoded, _ := json.Marshal(s) // a string always encodes
	return append(buf, encoded...)
}

// lastTexts copies values, which the driver reuses, keeping NULL as nil.
func lastTexts(values [][]byte) []*string {
	out := make([]*string, len(values))
	for i, value := range values {
		if value != nil {
			s := string(value)
			out[i] = &s
		}
	}
	return out
}
