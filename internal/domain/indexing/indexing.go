// Package indexing chooses hypothetical indexes for a workload, without a database.
package indexing

// Column is what the search knows of a column.
type Column struct {
	Width    int  // avg_width of pg_stats; 0 without statistics
	Measured bool // pg_stats has the column
	Text     bool // text, or varchar/char without limit or over 100 characters
}

// Existing is an index of a table, without predicate nor expression; key columns only.
type Existing struct {
	Method  string
	Columns []string
}

// Table is what the search knows of a table.
type Table struct {
	Size     int64             // pg_total_relation_size
	Rows     float64           // reltuples; -1 before the first ANALYZE
	Columns  map[string]Column // by SQL name; a column missing here does not exist for the role
	Existing []Existing
}

// Usage is the columns of a table that the conditions of a query use.
type Usage struct {
	Table   string   // SQL name as written in the query
	Columns []string // SQL names used in its conditions, in order of first appearance
}
