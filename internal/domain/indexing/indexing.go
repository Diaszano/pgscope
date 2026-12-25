// Package indexing chooses the indexes that pay for their size in the cost of a workload.
package indexing

// Usage is the columns of a table that the conditions of a query use.
type Usage struct {
	Table   string   // SQL name as written in the query
	Columns []string // SQL names used in its conditions, in order of first appearance
}

// Index is an index to create; names are SQL names.
type Index struct {
	Table   string
	Columns []string
	Using   string // candidates use "btree"
}

// Column is what the catalog knows of a column.
type Column struct {
	Width    int  // avg_width of pg_stats; 0 without statistics
	Measured bool // pg_stats has the column
	Text     bool // text, or varchar/char without limit or over 100 characters
}

// Existing is an index the table already has, without predicate nor expression; key columns only.
type Existing struct {
	Method  string
	Columns []string
}

// Table is what the catalog knows of a table.
type Table struct {
	Size     int64             // pg_total_relation_size
	Rows     float64           // reltuples; -1 before the first ANALYZE
	Columns  map[string]Column // by SQL name; a column missing here does not exist for the role
	Existing []Existing
}

// Candidate is an index the search may choose. LongText marks a text column that is short only on average.
type Candidate struct {
	Index
	LongText bool
}

// Size ports _estimate_index_size_internal: max(rows, 0) * (sum of widths + 12) / 0.9.
func Size(t Table, columns []string) int64 {
	width := 0
	for _, c := range columns {
		width += t.Columns[c].Width
	}
	// Per row: 8 bytes of header and 4 of line pointer. Pages are 90% full.
	return int64(max(t.Rows, 0) * float64(width+12) / 0.9)
}
