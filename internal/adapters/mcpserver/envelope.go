package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"

	"github.com/google/jsonschema-go/jsonschema"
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
	Database  *string      `json:"database"` // null when the URI does not name it
	OK        bool         `json:"ok"`
	Data      *T           `json:"data,omitempty"`
	Truncated bool         `json:"truncated,omitempty"` // a list left out what did not fit in the response
	Error     *errorDetail `json:"error,omitempty"`
}

// databaseAttrs names the database of a failure in the log.
func databaseAttrs[T any](o app.Outcome[T]) []any {
	if !o.Authorized || o.Database == "" { // a name that was not accepted may be a connection string
		return nil
	}
	return []any{"database", o.Database}
}

// addDatabaseTool registers a tool that answers with the envelope. convert turns app data into its wire form
// and reports whether it was cut.
func addDatabaseTool[In, A, T any](t toolSet, tool *mcp.Tool, handler func(context.Context, In) ([]app.Outcome[A], error),
	convert func(A) (T, bool),
) {
	addResultTool(t, tool, func(ctx context.Context, in In) (*mcp.CallToolResult, envelope[T], error) {
		out, failed, err := answer(ctx, t, tool.Name, in, handler, convert)
		if err != nil || !failed {
			return nil, out, err
		}
		// The SDK drops the typed output of an error result.
		res, err := rawResult(out, true)
		return res, envelope[T]{}, err
	})
}

// rawRows describes the rows of a query, which are JSON objects.
var rawRows = map[reflect.Type]*jsonschema.Schema{reflect.TypeFor[json.RawMessage](): {Type: "object"}}

// must panics on a mistake in the types of a tool.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// addRawDatabaseTool is addDatabaseTool for data that the SDK must not decode: the check of the output
// would decode each object into a map, which loses the order of its keys. data is the schema of T.
func addRawDatabaseTool[In, A, T any](t toolSet, tool *mcp.Tool, handler func(context.Context, In) ([]app.Outcome[A], error),
	convert func(A) (T, bool), data *jsonschema.Schema,
) {
	tool.OutputSchema = must(jsonschema.For[envelope[T]](&jsonschema.ForOptions{TypeSchemas: map[reflect.Type]*jsonschema.Schema{reflect.TypeFor[T](): data}}))
	addResultTool(t, tool, func(ctx context.Context, in In) (*mcp.CallToolResult, any, error) {
		out, failed, err := answer(ctx, t, tool.Name, in, handler, convert)
		if q, ok := errors.AsType[*question](err); ok {
			return q.result, nil, nil
		}
		if err != nil {
			return nil, nil, err
		}
		res, err := rawResult(out, failed)
		return res, nil, err
	})
}

// whole is convert for data that is never cut.
func whole[A, T any](convert func(A) T) func(A) (T, bool) {
	return func(a A) (T, bool) { return convert(a), false }
}

// answer runs handler and builds the envelope. failed reports whether every database failed.
func answer[In, A, T any](ctx context.Context, t toolSet, name string, in In, handler func(context.Context, In) ([]app.Outcome[A], error),
	convert func(A) (T, bool),
) (out envelope[T], failed bool, err error) {
	outcomes, err := handler(ctx, in)
	if err != nil {
		return envelope[T]{}, false, err
	}
	out.Results = make([]databaseResult[T], len(outcomes))
	failures := 0
	for i, o := range outcomes {
		r := &out.Results[i]
		if o.Database != "" {
			r.Database = &o.Database
		}
		if o.Err != nil {
			failures++
			detail := detailOf(reportFailure(ctx, o.Err, name, t.logger, databaseAttrs(o)...))
			r.Error = &detail
			continue
		}
		data, truncated := convert(o.Data)
		r.OK, r.Data, r.Truncated = true, &data, truncated
	}
	return out, failures == len(outcomes), nil
}

// rawResult carries the JSON of out twice, as structured content and as text, as the SDK does.
func rawResult(out any, isError bool) (*mcp.CallToolResult, error) {
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return &mcp.CallToolResult{
		IsError:           isError,
		Content:           []mcp.Content{&mcp.TextContent{Text: string(raw)}},
		StructuredContent: json.RawMessage(raw),
	}, nil
}
