// Package access decides which SQL the restricted mode runs, from facts about its parsed form.
package access

// Names are the unqualified names that PostgreSQL resolves through search_path, sorted and without repeats.
type Names struct {
	Functions, Operators []string
	Types                []string // also the last part of a qualified type: a domain in pg_catalog is not trusted either
	RowFields            []string // b in a.b, with a being a row: PostgreSQL may call it as a function of the row
	ValueFields          []string // b in (a).b, or in a.b when a is a function in FROM: may be called with any value
}

// Facts describe one SQL text. The zero value has no statement and is refused.
type Facts struct {
	Statements                  []string   // node type of each statement
	Nodes                       []string   // every node type found, at any depth
	Functions, Operators, Types [][]string // name parts as written, qualified or not
	Names                       Names
	LikeNotConstant             bool
	ExplainOptions              []string   // as the parser names them
	SamplingMethods             [][]string // of TABLESAMPLE; not in Names because only built-in ones are allowed
}
