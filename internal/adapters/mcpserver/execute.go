package mcpserver

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

const maxSQLBytes = 1 << 20

// Executor runs the SQL of the client in one or several databases.
type Executor interface {
	Execute(ctx context.Context, r app.ExecuteRequest) ([]app.Outcome[app.Execution], error)
}

type executeInput struct {
	target
	SQL            string `json:"sql" jsonschema:"SQL to run"`
	MaxRows        *int   `json:"max_rows,omitempty"`
	TimeoutSeconds *int   `json:"timeout_seconds,omitempty"`
}

type executeData struct {
	Rows            []json.RawMessage `json:"rows"`
	ReturnedRows    int               `json:"returned_rows"`
	Truncated       bool              `json:"truncated"`
	LimitReached    *string           `json:"limit_reached"`
	ExecutionTimeMS int64             `json:"execution_time_ms"`
	Command         string            `json:"command,omitzero"` // of a script without columns, or whose rows were cut
}

func toExecution(x app.Execution) executeData {
	d := executeData{
		Rows:            x.Rows,
		ReturnedRows:    len(x.Rows),
		Truncated:       x.Limit != "",
		ExecutionTimeMS: x.Elapsed.Milliseconds(),
	}
	if d.Rows == nil {
		d.Rows = []json.RawMessage{}
	}
	if x.Limit != "" {
		d.LimitReached = &x.Limit
	}
	if len(x.Columns) == 0 || x.Limit != "" { // a script whose rows did not fit still ran: its tag says what it did
		d.Command = x.Command
	}
	return d
}

func addExecuteTool(t toolSet, e Executor, readOnly bool) {
	tool := &mcp.Tool{
		Name: "execute_sql",
		Description: "Execute any SQL query. Statements that cannot be undone (DROP, TRUNCATE, DELETE or UPDATE without WHERE) " +
			"ask the user for confirmation first when the client supports it.",
		Annotations: &mcp.ToolAnnotations{Title: "Execute SQL", DestructiveHint: new(true)},
	}
	if readOnly {
		tool.Description = "Execute a read-only SQL query"
		tool.Annotations = &mcp.ToolAnnotations{Title: "Execute SQL (Read-Only)", ReadOnlyHint: true}
	}
	addRawDatabaseTool(t, tool, func(ctx context.Context, in executeInput) ([]app.Outcome[app.Execution], error) {
		databases, err := in.names()
		if err != nil {
			return nil, err
		}
		if len(in.SQL) > maxSQLBytes {
			return nil, fault.New(codeInvalidArgument, "sql must have at most 1 MiB.", false)
		}
		return e.Execute(ctx, app.ExecuteRequest{SQL: in.SQL, Databases: databases, MaxRows: in.MaxRows, TimeoutSeconds: in.TimeoutSeconds})
	}, toExecution)
}
