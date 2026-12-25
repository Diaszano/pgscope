package mcpserver

import (
	"context"
	"encoding/json"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/app"
)

// Workload reads the statistics of the statements of several databases; no name means the default one.
type Workload interface {
	TopQueries(ctx context.Context, databases []string, sortBy string, limit int) ([]app.Outcome[app.Page], error)
}

type topQueriesInput struct {
	target
	SortBy *string `json:"sort_by,omitempty" jsonschema:"Ranking criteria: 'total_time' for total execution time or 'mean_time' for mean execution time per call, or 'resources' for resource-intensive queries"`
	Limit  *int    `json:"limit,omitempty" jsonschema:"Number of queries to return when ranking based on mean_time or total_time"`
}

type topQueriesData struct {
	Queries []json.RawMessage `json:"queries"`
}

func toTopQueries(p app.Page) (topQueriesData, bool) {
	if p.Rows == nil {
		p.Rows = []json.RawMessage{}
	}
	return topQueriesData{p.Rows}, p.Limit != ""
}

func addTopQueriesTool(t toolSet, w Workload) {
	addRawDatabaseTool(t, &mcp.Tool{
		Name:        "get_top_queries",
		Description: "Reports the slowest or most resource-intensive queries using data from the 'pg_stat_statements' extension.",
		Annotations: &mcp.ToolAnnotations{Title: "Get Top Queries", ReadOnlyHint: true},
	}, func(ctx context.Context, in topQueriesInput) ([]app.Outcome[app.Page], error) {
		databases, err := in.names()
		if err != nil {
			return nil, err
		}
		sortBy, limit := "resources", 10
		if in.SortBy != nil {
			sortBy = *in.SortBy
		}
		if in.Limit != nil {
			limit = *in.Limit
		}
		return w.TopQueries(ctx, databases, sortBy, limit)
	}, toTopQueries, must(jsonschema.For[topQueriesData](&jsonschema.ForOptions{TypeSchemas: rawRows})))
}
