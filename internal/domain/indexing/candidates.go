package indexing

import "slices"

const (
	maxWidth     = 3  // columns in a candidate
	maxTextWidth = 40 // bytes; 40% of the 100 characters that make a text column long
)

// Candidates ports generate_candidates: combinations of 1 to 3 condition columns of each table in tables, in
// order of appearance, without those an existing index already has, without unknown columns, and without text
// columns over 40 bytes wide or never measured; LongText marks the others.
func Candidates(usages []Usage, tables map[string]Table) []Candidate {
	var order []string
	columns := map[string][]string{}
	for _, u := range usages {
		t, ok := tables[u.Table]
		if !ok {
			continue
		}
		if _, seen := columns[u.Table]; !seen {
			columns[u.Table] = nil
			order = append(order, u.Table)
		}
		for _, name := range u.Columns {
			c, known := t.Columns[name]
			if known && (!c.Text || c.Measured && c.Width <= maxTextWidth) && !slices.Contains(columns[u.Table], name) {
				columns[u.Table] = append(columns[u.Table], name)
			}
		}
	}

	var found []Candidate
	for _, table := range order {
		t, cols := tables[table], columns[table]
		for width := 1; width <= min(maxWidth, len(cols)); width++ {
			var pick func(start int, picked []string)
			pick = func(start int, picked []string) {
				if len(picked) == width {
					if !exists(t, picked) {
						longText := slices.ContainsFunc(picked, func(c string) bool { return t.Columns[c].Text })
						found = append(found, Candidate{Index{table, slices.Clone(picked), "btree"}, longText})
					}
					return
				}
				for i := start; i < len(cols); i++ {
					pick(i+1, append(picked, cols[i]))
				}
			}
			pick(0, nil)
		}
	}
	return found
}

// exists ports _index_exists for a btree candidate: a btree index with the same columns in the same order.
func exists(t Table, columns []string) bool {
	return slices.ContainsFunc(t.Existing, func(e Existing) bool {
		return e.Method == "btree" && slices.Equal(e.Columns, columns)
	})
}
