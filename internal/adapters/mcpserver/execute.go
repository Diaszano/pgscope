package mcpserver

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

const maxSQLBytes = 1 << 20

// Executor runs or explains the SQL of the client in one or several databases.
type Executor interface {
	Execute(ctx context.Context, r app.ExecuteRequest) ([]app.Outcome[app.Execution], error)
	Scripts(r app.ExecuteRequest) bool
	NextPage(ctx context.Context, cursor string, pageSize *int, principal string) (app.Execution, error)
	Explain(ctx context.Context, r app.ExplainRequest) ([]app.Outcome[app.Explanation], error)
	Confirms(r app.ExplainRequest) (confirm, sampled bool)
}

type executeInput struct {
	target
	SQL            string `json:"sql" jsonschema:"SQL to run"`
	MaxRows        *int   `json:"max_rows,omitempty"`
	TimeoutSeconds *int   `json:"timeout_seconds,omitempty"`
	PageSize       *int   `json:"page_size,omitempty"`
	Pagination     string `json:"pagination,omitempty"`
}

type fetchPageInput struct {
	Cursor   string `json:"cursor"`
	PageSize *int   `json:"page_size,omitempty"`
}

type executeData struct {
	Rows            []json.RawMessage `json:"rows"`
	ReturnedRows    int               `json:"returned_rows"`
	Truncated       bool              `json:"truncated"`
	LimitReached    *string           `json:"limit_reached"`
	ExecutionTimeMS int64             `json:"execution_time_ms"`
	Command         string            `json:"command,omitzero"` // of a script without columns, or whose rows were cut
	*pageData
}

// pageData holds the fields of a paginated query, as in the PageResult of the Python version.
type pageData struct {
	Database          *string `json:"database"`
	TotalReturnedRows int     `json:"total_returned_rows"`
	MaxRows           int     `json:"max_rows"`
	PageSize          int     `json:"page_size"`
	Mode              string  `json:"mode"`
	HasMore           *bool   `json:"has_more"`
	NextCursor        *string `json:"next_cursor"`
	ExpiresInSeconds  int     `json:"expires_in_seconds"`
	Consistency       string  `json:"consistency"` // each page reads its own snapshot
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
	if p := x.Paging; p != nil {
		d.pageData = &pageData{
			TotalReturnedRows: p.TotalRows, MaxRows: p.MaxRows, PageSize: p.PageSize, Mode: p.Mode, HasMore: p.HasMore,
			ExpiresInSeconds: int(p.Expires.Seconds()), Consistency: "best_effort",
		}
		if p.Database != "" {
			d.Database = &p.Database
		}
		if p.Cursor != "" {
			d.NextCursor = &p.Cursor
		}
	}
	return d
}

// dataSchema returns the schema of executeData. With paged, every field of a page is required; otherwise
// they are optional, as only a paginated query has them.
func dataSchema(paged bool) *jsonschema.Schema {
	schema := must(jsonschema.For[executeData](&jsonschema.ForOptions{TypeSchemas: rawRows}))
	if !paged {
		page := must(jsonschema.For[pageData](nil))
		schema.Required = slices.DeleteFunc(schema.Required, func(name string) bool { return page.Properties[name] != nil })
	}
	return schema
}

func addExecuteTool(t toolSet, e Executor, readOnly bool, c *confirmer) {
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
		r := app.ExecuteRequest{
			SQL: in.SQL, Databases: databases, MaxRows: in.MaxRows, TimeoutSeconds: in.TimeoutSeconds,
			Pagination: in.Pagination, PageSize: in.PageSize, Principal: principal(ctx),
		}
		if e.Scripts(r) { // the other paths refuse what cannot be undone
			if err := c.check(ctx, in.SQL, first(databases), ""); err != nil {
				return nil, err
			}
		}
		return e.Execute(ctx, r)
	}, whole(toExecution), dataSchema(false))
}

// addFetchPageTool registers fetch_query_page, which answers without the envelope: the cursor knows its database.
func addFetchPageTool(t toolSet, e Executor) {
	tool := &mcp.Tool{
		Name:         "fetch_query_page",
		Description:  "Fetch the next page of a query using its cursor; only the page size can change.",
		Annotations:  &mcp.ToolAnnotations{Title: "Fetch Query Page", ReadOnlyHint: true},
		OutputSchema: dataSchema(true),
	}
	addResultTool(t, tool, func(ctx context.Context, in fetchPageInput) (*mcp.CallToolResult, any, error) {
		x, err := e.NextPage(ctx, in.Cursor, in.PageSize, principal(ctx))
		if err != nil {
			return nil, nil, err
		}
		res, err := rawResult(toExecution(x), false)
		return res, nil, err
	})
}
