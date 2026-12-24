package mcpserver

import (
	"context"
	"log/slog"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/database"
)

// DatabaseLister lists the databases a client may use.
type DatabaseLister interface {
	List(ctx context.Context, refresh bool) ([]app.DatabaseInfo, error)
}

type listDatabasesInput struct {
	Refresh bool `json:"refresh,omitempty" jsonschema:"Force a new catalog query"`
}

type listDatabasesOutput struct {
	Databases []databaseEntry `json:"databases"`
}

// databaseEntry is app.DatabaseInfo with its wire names.
type databaseEntry struct {
	Name            *string        `json:"name"`
	IsDefault       bool           `json:"is_default"`
	ConnectionState database.State `json:"connection_state"`
	CatalogStale    bool           `json:"catalog_stale"`
}

func addListDatabases(s *mcp.Server, databases DatabaseLister, logger *slog.Logger) {
	const name = "list_databases"
	mcp.AddTool(s, &mcp.Tool{
		Name: name,
		Description: "List the databases this server can use, with the default, connection state and whether the catalog is stale. " +
			"Never opens connections. Pass refresh=true to re-query the catalog.",
		Annotations: &mcp.ToolAnnotations{Title: "List Databases", ReadOnlyHint: true},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in listDatabasesInput) (*mcp.CallToolResult, listDatabasesOutput, error) {
		infos, err := databases.List(ctx, in.Refresh)
		if err != nil {
			return errorResult(err, name, logger), listDatabasesOutput{}, nil
		}
		out := listDatabasesOutput{Databases: make([]databaseEntry, len(infos))}
		for i, info := range infos {
			out.Databases[i] = databaseEntry(info)
		}
		return nil, out, nil
	})
}
