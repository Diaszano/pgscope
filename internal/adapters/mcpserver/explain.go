package mcpserver

import (
	"context"
	"encoding/json"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

type explainInput struct {
	target
	SQL     string              `json:"sql" jsonschema:"SQL query to explain"`
	Analyze bool                `json:"analyze,omitempty" jsonschema:"When True, actually runs the query to show real execution statistics instead of estimates. Takes longer but provides more accurate information."`
	Indexes []hypotheticalIndex `json:"hypothetical_indexes,omitempty" jsonschema:"A list of hypothetical indexes to simulate. If there is no hypothetical index, you can pass an empty list."`
}

type hypotheticalIndex struct {
	Table   string   `json:"table" jsonschema:"The table name to add the index to (e.g., 'users')"`
	Columns []string `json:"columns" jsonschema:"List of column names to include in the index (e.g., ['email'] or ['last_name', 'first_name'])"`
	Using   string   `json:"using,omitempty" jsonschema:"Optional index method (default: 'btree', other options include 'hash', 'gist', etc.)"`
}

type explainData struct {
	Plan json.RawMessage `json:"plan"`
	Text string          `json:"text"`
}

func toExplanation(x app.Explanation) explainData { return explainData(x) }

func addExplainTool(t toolSet, e Executor, readOnly bool, c *confirmer) {
	tool := &mcp.Tool{
		Name:        "explain_query",
		Description: "Explains the execution plan for a SQL query, showing how the database will execute it and provides detailed cost estimates.",
		Annotations: &mcp.ToolAnnotations{Title: "Explain Query", DestructiveHint: new(true)}, // analyze runs the statement
	}
	if readOnly {
		tool.Annotations = &mcp.ToolAnnotations{Title: "Explain Query", ReadOnlyHint: true}
	}
	addRawDatabaseTool(t, tool, func(ctx context.Context, in explainInput) ([]app.Outcome[app.Explanation], error) {
		databases, err := in.names()
		if err != nil {
			return nil, err
		}
		if len(in.SQL) > maxSQLBytes {
			return nil, fault.New(codeInvalidArgument, "sql must have at most 1 MiB.", false)
		}
		r := app.ExplainRequest{SQL: in.SQL, Databases: databases, Analyze: in.Analyze}
		for _, x := range in.Indexes {
			r.Indexes = append(r.Indexes, app.HypotheticalIndex(x))
		}
		if e.Confirms(r) {
			if err := c.check(ctx, in.SQL, first(databases)); err != nil {
				return nil, err
			}
		}
		return e.Explain(ctx, r)
	}, whole(toExplanation), must(jsonschema.For[explainData](&jsonschema.ForOptions{TypeSchemas: rawRows})))
}

// first is the database a statement that runs for real runs in, however often it is named; "" is the default one.
func first(databases []string) string {
	if len(databases) == 0 {
		return ""
	}
	return databases[0]
}
