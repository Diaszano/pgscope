package mcpserver

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/catalog"
)

// Catalog reads the catalog of several databases; no name means the default one. Each database leaves
// out what does not fit in its share of the response, measured with cost.
type Catalog interface {
	Schemas(ctx context.Context, databases []string, cost func(catalog.Schema) int) ([]app.Outcome[app.List[catalog.Schema]], error)
	Objects(ctx context.Context, databases []string, schema string, t catalog.ObjectType,
		cost func(catalog.Object) int) ([]app.Outcome[app.List[catalog.Object]], error)
	Details(ctx context.Context, databases []string, schema, name string, t catalog.ObjectType,
		cost func(catalog.Details) int) ([]app.Outcome[catalog.Details], error)
}

type listSchemasInput struct{ target }

type listObjectsInput struct {
	target
	SchemaName string `json:"schema_name" jsonschema:"Schema name"`
	ObjectType string `json:"object_type,omitempty" jsonschema:"Object type: 'table', 'view', 'sequence', or 'extension'"`
}

type getObjectDetailsInput struct {
	target
	SchemaName string `json:"schema_name" jsonschema:"Schema name"`
	ObjectName string `json:"object_name" jsonschema:"Object name"`
	ObjectType string `json:"object_type,omitempty" jsonschema:"Object type: 'table', 'view', 'sequence', or 'extension'"`
}

// The types below are those of the catalog package with their wire names.

type schemaEntry struct {
	Name  string `json:"schema_name"`
	Owner string `json:"schema_owner"`
	Type  string `json:"schema_type"`
}

type objectEntry struct {
	Schema      string `json:"schema,omitzero"`
	Name        string `json:"name"`
	Type        string `json:"type,omitzero"`
	DataType    string `json:"data_type,omitzero"`
	Version     string `json:"version,omitzero"`
	Relocatable *bool  `json:"relocatable,omitzero"`
}

type basicEntry struct {
	Schema string             `json:"schema"`
	Name   string             `json:"name"`
	Type   catalog.ObjectType `json:"type"`
}

type columnEntry struct {
	Name       string  `json:"column"`
	DataType   string  `json:"data_type"`
	IsNullable string  `json:"is_nullable"`
	Default    *string `json:"default"`
}

type constraintEntry struct {
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	Columns []string `json:"columns"`
}

type indexEntry struct {
	Name       string `json:"name"`
	Definition string `json:"definition"`
}

// detailsEntry has the fields of one kind of object: a table or view, a sequence, or an extension.
type detailsEntry struct {
	Basic       *basicEntry       `json:"basic,omitzero"`
	Columns     []columnEntry     `json:"columns,omitzero"`
	Constraints []constraintEntry `json:"constraints,omitzero"`
	Indexes     []indexEntry      `json:"indexes,omitzero"`

	Schema     string `json:"schema,omitzero"`
	Name       string `json:"name,omitzero"`
	DataType   string `json:"data_type,omitzero"`
	StartValue string `json:"start_value,omitzero"`
	Increment  string `json:"increment,omitzero"`

	Version     string `json:"version,omitzero"`
	Relocatable *bool  `json:"relocatable,omitzero"`
}

// entries converts each item. It never returns nil, which would be null in JSON.
func entries[A, T any](items []A, convert func(A) T) []T {
	out := make([]T, len(items))
	for i, item := range items {
		out[i] = convert(item)
	}
	return out
}

func toSchema(s catalog.Schema) schemaEntry { return schemaEntry(s) }

func toObject(o catalog.Object) objectEntry { return objectEntry(o) }

// toSchemas and toObjects also report whether the list was cut.
func toSchemas(l app.List[catalog.Schema]) ([]schemaEntry, bool) {
	return entries(l.Items, toSchema), l.Truncated
}

func toObjects(l app.List[catalog.Object]) ([]objectEntry, bool) {
	return entries(l.Items, toObject), l.Truncated
}

// costOf measures an item in its wire form.
func costOf[A, T any](convert func(A) T) func(A) int {
	return func(a A) int {
		raw, _ := json.Marshal(convert(a)) // these types always marshal
		return app.Cost(raw)
	}
}

var (
	schemaCost  = costOf(toSchema)
	objectCost  = costOf(toObject)
	detailsCost = costOf(toDetails)
)

func toDetails(d catalog.Details) detailsEntry {
	switch {
	case d.Relation != nil:
		return detailsEntry{
			Basic:   &basicEntry{d.Schema, d.Name, d.Type},
			Columns: entries(d.Relation.Columns, func(c catalog.Column) columnEntry { return columnEntry(c) }),
			Constraints: entries(d.Relation.Constraints, func(c catalog.Constraint) constraintEntry {
				return constraintEntry{c.Name, c.Type, append([]string{}, c.Columns...)}
			}),
			Indexes: entries(d.Relation.Indexes, func(i catalog.Index) indexEntry { return indexEntry(i) }),
		}
	case d.Sequence != nil:
		return detailsEntry{
			Schema: d.Schema, Name: d.Name,
			DataType: d.Sequence.DataType, StartValue: d.Sequence.StartValue, Increment: d.Sequence.Increment,
		}
	case d.Extension != nil:
		return detailsEntry{Name: d.Extension.Name, Version: d.Extension.Version, Relocatable: d.Extension.Relocatable}
	}
	return detailsEntry{}
}

func addCatalogTools(t toolSet, c Catalog) {
	addDatabaseTool(t, &mcp.Tool{
		Name:        "list_schemas",
		Description: "List all schemas in the database",
		Annotations: &mcp.ToolAnnotations{Title: "List Schemas", ReadOnlyHint: true},
	}, func(ctx context.Context, in listSchemasInput) ([]app.Outcome[app.List[catalog.Schema]], error) {
		databases, err := in.names()
		if err != nil {
			return nil, err
		}
		return c.Schemas(ctx, databases, schemaCost)
	}, toSchemas)

	addDatabaseTool(t, &mcp.Tool{
		Name:        "list_objects",
		Description: "List objects in a schema",
		Annotations: &mcp.ToolAnnotations{Title: "List Objects", ReadOnlyHint: true},
	}, func(ctx context.Context, in listObjectsInput) ([]app.Outcome[app.List[catalog.Object]], error) {
		databases, err := in.names()
		if err != nil {
			return nil, err
		}
		objectType, err := catalog.ParseObjectType(in.ObjectType)
		if err != nil {
			return nil, err
		}
		return c.Objects(ctx, databases, in.SchemaName, objectType, objectCost)
	}, toObjects)

	addDatabaseTool(t, &mcp.Tool{
		Name:        "get_object_details",
		Description: "Show detailed information about a database object",
		Annotations: &mcp.ToolAnnotations{Title: "Get Object Details", ReadOnlyHint: true},
	}, func(ctx context.Context, in getObjectDetailsInput) ([]app.Outcome[catalog.Details], error) {
		databases, err := in.names()
		if err != nil {
			return nil, err
		}
		objectType, err := catalog.ParseObjectType(in.ObjectType)
		if err != nil {
			return nil, err
		}
		return c.Details(ctx, databases, in.SchemaName, in.ObjectName, objectType, detailsCost)
	}, whole(toDetails))
}
