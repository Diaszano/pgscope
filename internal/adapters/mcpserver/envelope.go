package mcpserver

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

const maxDatabaseNames = 100

// target is embedded in the input of every tool that takes databases.
type target struct {
	Database  *string  `json:"database,omitempty" jsonschema:"Database to use; omit for the default database"`
	Databases []string `json:"databases,omitempty" jsonschema:"Databases to use at the same time, instead of database"`
}

// names returns the requested databases; nil means the default one.
func (t target) names() ([]string, error) {
	names := t.Databases
	switch {
	case len(names) > maxDatabaseNames:
		return nil, fault.New(codeInvalidArgument, "databases must have at most 100 names.", false)
	case t.Database != nil && names != nil:
		return nil, fault.New(codeInvalidArgument, "Use either database or databases, not both.", false)
	case t.Database != nil:
		names = []string{*t.Database}
	case names != nil && len(names) == 0:
		return nil, fault.New(codeInvalidArgument, "databases must have at least one name.", false)
	}
	if slices.Contains(names, "") {
		return nil, fault.New(codeInvalidArgument, "Database names must not be empty.", false)
	}
	return names, nil
}

// envelope is the answer of every tool that takes databases, in the order of the request.
type envelope[T any] struct {
	Results []databaseResult[T] `json:"results"`
}

type databaseResult[T any] struct {
	Database *string      `json:"database"` // null when the URI does not name it
	OK       bool         `json:"ok"`
	Data     *T           `json:"data,omitempty"`
	Error    *errorDetail `json:"error,omitempty"`
}

// databaseAttrs names the database of a failure in the log.
func databaseAttrs[T any](o app.Outcome[T]) []any {
	if !o.Authorized || o.Database == "" { // a name that was not accepted may be a connection string
		return nil
	}
	return []any{"database", o.Database}
}

// addDatabaseTool registers a tool that answers with the envelope. convert turns app data into its wire form.
func addDatabaseTool[In, A, T any](t toolSet, tool *mcp.Tool, handler func(context.Context, In) ([]app.Outcome[A], error), convert func(A) T) {
	addResultTool(t, tool, func(ctx context.Context, in In) (*mcp.CallToolResult, envelope[T], error) {
		outcomes, err := handler(ctx, in)
		if err != nil {
			return nil, envelope[T]{}, err
		}
		out := envelope[T]{Results: make([]databaseResult[T], len(outcomes))}
		failed := 0
		for i, o := range outcomes {
			r := &out.Results[i]
			if o.Database != "" {
				r.Database = &o.Database
			}
			if o.Err != nil {
				failed++
				detail := detailOf(reportFailure(ctx, o.Err, tool.Name, t.logger, databaseAttrs(o)...))
				r.Error = &detail
				continue
			}
			data := convert(o.Data)
			r.OK, r.Data = true, &data
		}
		if failed < len(outcomes) {
			return nil, out, nil
		}
		// The SDK drops the typed output of an error result.
		raw, err := json.Marshal(out)
		if err != nil {
			return nil, envelope[T]{}, err
		}
		return &mcp.CallToolResult{
			IsError:           true,
			Content:           []mcp.Content{&mcp.TextContent{Text: string(raw)}},
			StructuredContent: json.RawMessage(raw),
		}, envelope[T]{}, nil
	})
}
