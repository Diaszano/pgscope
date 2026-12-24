package mcpserver

import (
	"context"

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

func toDatabases(infos []app.DatabaseInfo) []databaseEntry {
	return entries(infos, func(i app.DatabaseInfo) databaseEntry { return databaseEntry(i) })
}

func addListDatabases(t toolSet, databases DatabaseLister) {
	addTool(t, &mcp.Tool{
		Name: "list_databases",
		Description: "List the databases this server can use, with the default, connection state and whether the catalog is stale. " +
			"Never opens connections. Pass refresh=true to re-query the catalog.",
		Annotations: &mcp.ToolAnnotations{Title: "List Databases", ReadOnlyHint: true},
	}, func(ctx context.Context, in listDatabasesInput) (listDatabasesOutput, error) {
		infos, err := databases.List(ctx, in.Refresh)
		if err != nil {
			return listDatabasesOutput{}, err
		}
		return listDatabasesOutput{Databases: toDatabases(infos)}, nil
	})
}
