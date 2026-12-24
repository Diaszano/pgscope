// Package catalog describes what pgscope reads from the catalog of a database.
package catalog

import "github.com/Diaszano/pgscope/internal/domain/fault"

// ObjectType is a kind of object that the catalog tools know.
type ObjectType string

const (
	TypeTable     ObjectType = "table"
	TypeView      ObjectType = "view"
	TypeSequence  ObjectType = "sequence"
	TypeExtension ObjectType = "extension"
)

// ParseObjectType returns INVALID_OBJECT_TYPE for any other value. Empty means table.
func ParseObjectType(s string) (ObjectType, error) {
	switch t := ObjectType(s); t {
	case "":
		return TypeTable, nil
	case TypeTable, TypeView, TypeSequence, TypeExtension:
		return t, nil
	}
	return "", fault.New("INVALID_OBJECT_TYPE", "Unsupported object type; use one of: table, view, sequence, extension.", false)
}

// Schema is one schema of a database.
type Schema struct{ Name, Owner, Type string }

// Object is one line of a list. Only the fields of its type are set.
type Object struct {
	Schema, Name, Type string // Type is "BASE TABLE" or "VIEW"
	DataType           string // sequence
	Version            string // extension
	Relocatable        *bool  // extension
}

// Column is one column of a table or view.
type Column struct {
	Name, DataType, IsNullable string // IsNullable is "YES" or "NO"
	Default                    *string
}

// Constraint is one constraint of a table.
type Constraint struct {
	Name, Type string // CHECK, FOREIGN KEY, PRIMARY KEY, UNIQUE or EXCLUDE
	Columns    []string
}

// Index is one index of a table or materialized view.
type Index struct{ Name, Definition string }

// Relation holds the details of a table or view.
type Relation struct {
	Columns     []Column
	Constraints []Constraint
	Indexes     []Index
}

// Sequence holds the details of a sequence.
type Sequence struct{ DataType, StartValue, Increment string }

// Details has Relation for a table or view, Sequence for a sequence, Extension for an extension.
type Details struct {
	Schema, Name string
	Type         ObjectType
	Relation     *Relation
	Sequence     *Sequence
	Extension    *Object
}
