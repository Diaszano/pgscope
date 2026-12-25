package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/catalog"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

// stubCatalog records the arguments of every call. Without outcomes, each method answers for the default database.
// With truncated, every list that succeeds is marked as cut.
type stubCatalog struct {
	schemas   []app.Outcome[[]catalog.Schema]
	objects   []app.Outcome[[]catalog.Object]
	details   []app.Outcome[catalog.Details]
	err       error
	truncated bool

	calls []string
	names [][]string
}

func (s *stubCatalog) record(databases []string, call ...any) {
	s.names = append(s.names, databases)
	s.calls = append(s.calls, fmt.Sprint(call...))
}

// asLists turns the outcomes of a stub into lists.
func asLists[T any](outcomes []app.Outcome[[]T], truncated bool) []app.Outcome[app.List[T]] {
	if outcomes == nil {
		return nil
	}
	out := make([]app.Outcome[app.List[T]], len(outcomes))
	for i, o := range outcomes {
		out[i] = app.Outcome[app.List[T]]{Database: o.Database, Authorized: o.Authorized, Err: o.Err}
		if o.Err == nil {
			out[i].Data = app.List[T]{Items: o.Data, Truncated: truncated}
		}
	}
	return out
}

func (s *stubCatalog) Schemas(_ context.Context, databases []string, _ func(catalog.Schema) int) ([]app.Outcome[app.List[catalog.Schema]], error) {
	s.record(databases, "schemas")
	return asLists(s.schemas, s.truncated), s.err
}

func (s *stubCatalog) Objects(_ context.Context, databases []string, schema string, t catalog.ObjectType,
	_ func(catalog.Object) int,
) ([]app.Outcome[app.List[catalog.Object]], error) {
	s.record(databases, "objects ", schema, " ", t)
	return asLists(s.objects, s.truncated), s.err
}

func (s *stubCatalog) Details(_ context.Context, databases []string, schema, name string, t catalog.ObjectType,
	_ func(catalog.Details) int,
) ([]app.Outcome[catalog.Details], error) {
	s.record(databases, "details ", schema, " ", name, " ", t)
	return s.details, s.err
}

func connectCatalog(t *testing.T, c Catalog) (*mcp.ClientSession, *syncBuffer) {
	t.Helper()
	logger, logs := newLogger()
	client, err := connectTo(t, New("1.2.3", &stubLister{}, c, nil, nil, nil, nil, true, false, Confirmation{}, logger), nil)
	if err != nil {
		t.Fatal(err)
	}
	return client, logs
}

func callTool(t *testing.T, client *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// assertAnswer checks the structured answer and that the text has the same JSON. A successful answer is
// also valid in the output schema of the tool: the SDK checks it, and a mismatch would be INTERNAL_ERROR.
func assertAnswer(t *testing.T, res *mcp.CallToolResult, isError bool, want string) {
	t.Helper()
	if res.IsError != isError {
		t.Errorf("isError = %v, want %v", res.IsError, isError)
	}
	assertJSON(t, toJSON(t, res.StructuredContent), want)
	assertJSON(t, text(t, res), want)
}

func manyNames(n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("db%d", i)
	}
	return names
}

func TestCatalogToolDefinitions(t *testing.T) {
	client, _ := connectCatalog(t, &stubCatalog{})
	list, err := client.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	const (
		database   = "Database to use; omit for the default database"
		databases  = "Databases to use at the same time, instead of database"
		schemaName = "Schema name"
		objectType = "Object type: 'table', 'view', 'sequence', or 'extension'"
	)
	want := map[string]struct {
		title, description string
		arguments          map[string]any
		required           []any
	}{
		"list_databases": {"List Databases", "List the databases this server can use, with the default, connection state and whether the catalog is stale. " +
			"Never opens connections. Pass refresh=true to re-query the catalog.", map[string]any{"refresh": "Force a new catalog query"}, nil},
		"list_schemas": {"List Schemas", "List all schemas in the database", map[string]any{"database": database, "databases": databases}, nil},
		"list_objects": {"List Objects", "List objects in a schema", map[string]any{
			"database": database, "databases": databases, "schema_name": schemaName, "object_type": objectType,
		}, []any{"schema_name"}},
		"get_object_details": {"Get Object Details", "Show detailed information about a database object", map[string]any{
			"database": database, "databases": databases, "schema_name": schemaName, "object_name": "Object name", "object_type": objectType,
		}, []any{"schema_name", "object_name"}},
		"analyze_db_health": {"Analyze Database Health", "Analyzes database health. Here are the available health checks:\n" +
			"- index - checks for invalid, duplicate, and bloated indexes\n" +
			"- connection - checks the number of connection and their utilization\n" +
			"- vacuum - checks vacuum health for transaction id wraparound\n" +
			"- sequence - checks sequences at risk of exceeding their maximum value\n" +
			"- replication - checks replication health including lag and slots\n" +
			"- buffer - checks for buffer cache hit rates for indexes and tables\n" +
			"- constraint - checks for invalid constraints\n" +
			"- locks - checks for sessions blocked by other sessions\n" +
			"- transactions - checks for long-running transactions and for prepared transactions or slots holding back xmin\n" +
			"- bloat - checks for tables with many dead tuples\n" +
			"- database - checks database counters: deadlocks, temp files, rollbacks, checksum failures\n" +
			"- checkpoint - checks how often checkpoints are forced by WAL volume\n" +
			"- all - runs all checks\n" +
			"You can optionally specify a single health check or a comma-separated list of health checks. The default is 'all' checks.\n" +
			"The structured result carries an overall status (ok, warning, critical or unavailable) and one typed finding per check " +
			"(status, metrics, affected items).", map[string]any{
			"database": database, "databases": databases, "health_type": "Optional. Valid values are: all, bloat, buffer, checkpoint, connection, " +
				"constraint, database, index, locks, replication, sequence, transactions, vacuum.",
		}, nil},
		"execute_sql": {"Execute SQL (Read-Only)", "Execute a read-only SQL query", map[string]any{
			"database": database, "databases": databases, "sql": "SQL to run", "max_rows": nil, "timeout_seconds": nil,
			"page_size": nil, "pagination": nil,
		}, []any{"sql"}},
		"get_top_queries": {"Get Top Queries", "Reports the slowest or most resource-intensive queries using data from the 'pg_stat_statements' extension.", map[string]any{
			"database": database, "databases": databases,
			"sort_by": "Ranking criteria: 'total_time' for total execution time or 'mean_time' for mean execution time per call, or 'resources' for resource-intensive queries",
			"limit":   "Number of queries to return when ranking based on mean_time or total_time",
		}, nil},
		"explain_query": {
			"Explain Query", "Explains the execution plan for a SQL query, showing how the database will execute it and provides detailed cost estimates.",
			map[string]any{
				"database": database, "databases": databases, "sql": "SQL query to explain",
				"analyze":              "When True, actually runs the query to show real execution statistics instead of estimates. Takes longer but provides more accurate information.",
				"hypothetical_indexes": "A list of hypothetical indexes to simulate. If there is no hypothetical index, you can pass an empty list.",
			},
			[]any{"sql"},
		},
		"analyze_workload_indexes": {
			"Analyze Workload Indexes", "Analyze frequently executed queries in the database and recommend optimal indexes",
			map[string]any{"database": database, "databases": databases, "max_index_size_mb": "Max index size in MB", "method": "Method to use for analysis"},
			nil,
		},
		"analyze_query_indexes": {
			"Analyze Query Indexes", "Analyze a list of (up to 10) SQL queries and recommend optimal indexes",
			map[string]any{
				"database": database, "databases": databases, "max_index_size_mb": "Max index size in MB", "method": "Method to use for analysis",
				"queries": "List of Query strings to analyze",
			},
			[]any{"queries"},
		},
		"fetch_query_page": {
			"Fetch Query Page", "Fetch the next page of a query using its cursor; only the page size can change.",
			map[string]any{"cursor": nil, "page_size": nil},
			[]any{"cursor"},
		},
	}
	if len(list.Tools) != len(want) {
		t.Errorf("got %d tools, want %d", len(list.Tools), len(want))
	}
	for _, tool := range list.Tools {
		w := want[tool.Name]
		if tool.Description != w.description {
			t.Errorf("%s: description = %q", tool.Name, tool.Description)
		}
		if a := tool.Annotations; a == nil || a.Title != w.title || !a.ReadOnlyHint {
			t.Errorf("%s: annotations = %+v", tool.Name, a)
		}
		if tool.OutputSchema == nil {
			t.Errorf("%s: no output schema", tool.Name)
		}
		input := tool.InputSchema.(map[string]any)
		descriptions := map[string]any{}
		for name, property := range input["properties"].(map[string]any) {
			descriptions[name] = property.(map[string]any)["description"]
		}
		assertJSON(t, toJSON(t, descriptions), toJSON(t, w.arguments))
		required, _ := input["required"].([]any)
		if !slices.Equal(required, w.required) {
			t.Errorf("%s: required = %v, want %v", tool.Name, required, w.required)
		}
	}
}

func TestInvalidTargetNeverReachesTheCatalog(t *testing.T) {
	tools := map[string]map[string]any{
		"list_schemas":       {},
		"list_objects":       {"schema_name": "public"},
		"get_object_details": {"schema_name": "public", "object_name": "t"},
	}
	for _, c := range []struct {
		name, code, message string
		args                map[string]any
	}{
		{"both", "INVALID_ARGUMENT", "Use either database or databases, not both.", map[string]any{"database": "a", "databases": []string{"b"}}},
		{"both, one empty", "INVALID_ARGUMENT", "Use either database or databases, not both.", map[string]any{"database": "a", "databases": []string{}}},
		{"no names", "INVALID_ARGUMENT", "databases must have at least one name.", map[string]any{"databases": []string{}}},
		{"empty name", "INVALID_ARGUMENT", "Database names must not be empty.", map[string]any{"database": ""}},
		{"empty name in the list", "INVALID_ARGUMENT", "Database names must not be empty.", map[string]any{"databases": []string{"a", ""}}},
		{"too many", "INVALID_ARGUMENT", "databases must have at most 100 names.", map[string]any{"databases": manyNames(101)}},
		{"too many, even repeated or empty", "INVALID_ARGUMENT", "databases must have at most 100 names.", map[string]any{"database": "a", "databases": make([]string, 101)}},
		{"object type", "INVALID_OBJECT_TYPE", "Unsupported object type; use one of: table, view, sequence, extension.", map[string]any{"object_type": "s3cret"}},
	} {
		for tool, args := range tools {
			if tool == "list_schemas" && c.name == "object type" {
				continue
			}
			t.Run(c.name+"/"+tool, func(t *testing.T) {
				stub := &stubCatalog{}
				client, logs := connectCatalog(t, stub)
				all := map[string]any{}
				for _, m := range []map[string]any{args, c.args} {
					for k, v := range m {
						all[k] = v
					}
				}
				res := callTool(t, client, tool, all)
				if !res.IsError || text(t, res) != "Error: "+c.message {
					t.Errorf("result = %s", toJSON(t, res))
				}
				assertJSON(t, toJSON(t, res.StructuredContent), `{"error":{"code":"`+c.code+`","message":"`+c.message+`","retryable":false}}`)
				if len(stub.calls) != 0 {
					t.Errorf("calls = %v", stub.calls)
				}
				if got := onlyRecord(t, logs); got.Level != "DEBUG" || got.Code != c.code || strings.Contains(logs.String(), "s3cret") {
					t.Errorf("log = %s", logs)
				}
			})
		}
	}
}

func TestRejectedArgumentsAreNotRepeated(t *testing.T) {
	const uri = refusedName
	for _, c := range []struct {
		name, tool string
		args       any
	}{
		{"databases is a string", "list_schemas", map[string]any{"databases": uri}},
		{"database is a list", "list_schemas", map[string]any{"database": []string{uri}}},
		{"database is an object", "list_schemas", map[string]any{"database": map[string]any{"uri": uri}}},
		{"schema_name is a list", "list_objects", map[string]any{"schema_name": []string{uri}}},
		{"object_name is an object", "get_object_details", map[string]any{"schema_name": "s", "object_name": map[string]any{"name": uri}}},
		{"unknown field", "list_schemas", map[string]any{uri: "x"}},
		{"arguments are a list", "list_schemas", []string{uri}},
		{"missing schema_name", "list_objects", map[string]any{"database": uri}},
	} {
		t.Run(c.name, func(t *testing.T) {
			stub := &stubCatalog{}
			client, logs := connectCatalog(t, stub)
			res, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: c.tool, Arguments: c.args})
			if err != nil {
				t.Fatal(err)
			}
			assertRejected(t, res, logs, c.tool)
			if len(stub.calls) != 0 {
				t.Errorf("calls = %v", stub.calls)
			}
		})
	}
}

func TestTargetReachesTheCatalog(t *testing.T) {
	hundred := manyNames(100)
	for _, c := range []struct {
		name string
		args map[string]any
		want []string
	}{
		{"nothing", nil, nil},
		{"null database", map[string]any{"database": nil}, nil},
		{"null databases", map[string]any{"databases": nil}, nil},
		{"both null", map[string]any{"database": nil, "databases": nil}, nil},
		{"one", map[string]any{"database": "a"}, []string{"a"}},
		{"one beside null", map[string]any{"database": "a", "databases": nil}, []string{"a"}},
		{"several beside null", map[string]any{"database": nil, "databases": []string{"b", "a"}}, []string{"b", "a"}},
		{"a hundred", map[string]any{"databases": hundred}, hundred},
	} {
		t.Run(c.name, func(t *testing.T) {
			stub := &stubCatalog{schemas: []app.Outcome[[]catalog.Schema]{{Database: "a"}}}
			client, _ := connectCatalog(t, stub)
			if res := callTool(t, client, "list_schemas", c.args); res.IsError {
				t.Fatalf("result = %s", toJSON(t, res))
			}
			if len(stub.names) != 1 || !slices.Equal(stub.names[0], c.want) {
				t.Errorf("names = %v, want %v", stub.names, c.want)
			}
		})
	}
}

func TestObjectArgumentsReachTheCatalog(t *testing.T) {
	stub := &stubCatalog{objects: []app.Outcome[[]catalog.Object]{{}}, details: []app.Outcome[catalog.Details]{{}}}
	client, _ := connectCatalog(t, stub)
	callTool(t, client, "list_objects", map[string]any{"schema_name": "s"})
	callTool(t, client, "list_objects", map[string]any{"schema_name": "s", "object_type": "view"})
	callTool(t, client, "get_object_details", map[string]any{"schema_name": "s", "object_name": "o"})
	callTool(t, client, "get_object_details", map[string]any{"schema_name": "s", "object_name": "o", "object_type": "extension"})
	if want := []string{"objects s table", "objects s view", "details s o table", "details s o extension"}; !slices.Equal(stub.calls, want) {
		t.Errorf("calls = %q, want %q", stub.calls, want)
	}
}

func TestListSchemasAnswer(t *testing.T) {
	client, _ := connectCatalog(t, &stubCatalog{schemas: []app.Outcome[[]catalog.Schema]{
		{Database: "b", Data: []catalog.Schema{{Name: "public", Owner: "postgres", Type: "User Schema"}}},
		{Database: "a"},
		{}, // the URI does not name the database
	}})
	assertAnswer(t, callTool(t, client, "list_schemas", nil), false, `{"results":[
		{"database":"b","ok":true,"data":[{"schema_name":"public","schema_owner":"postgres","schema_type":"User Schema"}]},
		{"database":"a","ok":true,"data":[]},
		{"database":null,"ok":true,"data":[]}]}`)
}

func TestListObjectsAnswer(t *testing.T) {
	no := false
	client, _ := connectCatalog(t, &stubCatalog{objects: []app.Outcome[[]catalog.Object]{{Database: "a", Data: []catalog.Object{
		{Schema: "s", Name: "t", Type: "BASE TABLE"},
		{Schema: "s", Name: "q", DataType: "bigint"},
		{Name: "plpgsql", Version: "1.0", Relocatable: &no},
	}}}})
	assertAnswer(t, callTool(t, client, "list_objects", map[string]any{"schema_name": "s"}), false, `{"results":[{"database":"a","ok":true,"data":[
		{"schema":"s","name":"t","type":"BASE TABLE"},
		{"schema":"s","name":"q","data_type":"bigint"},
		{"name":"plpgsql","version":"1.0","relocatable":false}]}]}`)
}

func TestCatalogCostIsThatOfTheWireForm(t *testing.T) {
	no := false
	for _, c := range []struct {
		got  int
		wire string
	}{
		{schemaCost(catalog.Schema{Name: "s", Owner: "o", Type: "User Schema"}), `{"schema_name":"s","schema_owner":"o","schema_type":"User Schema"}`},
		{objectCost(catalog.Object{Name: "plpgsql", Version: "1.0", Relocatable: &no}), `{"name":"plpgsql","version":"1.0","relocatable":false}`},
		{
			detailsCost(catalog.Details{Schema: "s", Name: "q", Type: catalog.TypeSequence, Sequence: &catalog.Sequence{DataType: "bigint", StartValue: "1", Increment: "1"}}),
			`{"schema":"s","name":"q","data_type":"bigint","start_value":"1","increment":"1"}`,
		},
	} {
		if want := app.Cost([]byte(c.wire)); c.got != want {
			t.Errorf("%s: cost %d, want %d", c.wire, c.got, want)
		}
	}
}

func TestListThatDoesNotFitIsTruncated(t *testing.T) {
	three := func() ([]catalog.Schema, error) {
		return []catalog.Schema{{Name: "s1"}, {Name: "s2"}, {Name: "s3"}}, nil
	}
	both := func() ([]string, error) { return []string{"a", "b"}, nil }
	two := 1024 + 2*schemaCost(catalog.Schema{Name: "s1"}) // the share of a database that keeps two schemas
	const kept = `[{"schema_name":"s1","schema_owner":"","schema_type":""},{"schema_name":"s2","schema_owner":"","schema_type":""}]`
	for _, c := range []struct {
		name      string
		maxBytes  int
		databases []string
		want      string
	}{
		{"one database", two, nil, `{"results":[{"database":"a","ok":true,"data":` + kept + `,"truncated":true}]}`},
		{
			"two databases share the limit", 2 * two,
			[]string{"a", "b"},
			`{"results":[{"database":"a","ok":true,"data":` + kept + `,"truncated":true},{"database":"b","ok":true,"data":` + kept + `,"truncated":true}]}`,
		},
		{"room for all", 2 * two, nil, `{"results":[{"database":"a","ok":true,"data":[` +
			`{"schema_name":"s1","schema_owner":"","schema_type":""},{"schema_name":"s2","schema_owner":"","schema_type":""},` +
			`{"schema_name":"s3","schema_owner":"","schema_type":""}]}]}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			client, _ := connectLimited(t, fakeDatabase{discover: both, schemas: three}, c.maxBytes)
			args := map[string]any{}
			if c.databases != nil {
				args["databases"] = c.databases
			}
			assertAnswer(t, callTool(t, client, "list_schemas", args), false, c.want)
		})
	}
}

func TestTruncatedObjectsAnswer(t *testing.T) {
	client, _ := connectCatalog(t, &stubCatalog{truncated: true, objects: []app.Outcome[[]catalog.Object]{
		{Database: "a", Data: []catalog.Object{{Schema: "s", Name: "t", Type: "BASE TABLE"}}},
		{Database: "b", Err: app.ErrObjectNotFound()},
	}})
	assertAnswer(t, callTool(t, client, "list_objects", map[string]any{"schema_name": "s"}), false, `{"results":[
		{"database":"a","ok":true,"data":[{"schema":"s","name":"t","type":"BASE TABLE"}],"truncated":true},
		{"database":"b","ok":false,"error":{"code":"OBJECT_NOT_FOUND","message":"The object was not found, or the database user cannot see it.","retryable":false}}]}`)
}

func TestDetailsThatDoNotFitAreTooLarge(t *testing.T) {
	d := &catalog.Details{Schema: "s", Name: "q", Type: catalog.TypeSequence, Sequence: &catalog.Sequence{DataType: "bigint"}}
	fits := 1024 + detailsCost(*d)
	client, _ := connectLimited(t, fakeDatabase{details: d}, fits-1)
	assertAnswer(t, callTool(t, client, "get_object_details", map[string]any{"schema_name": "s", "object_name": "q", "object_type": "sequence"}), true,
		`{"results":[{"database":"a","ok":false,"error":{"code":"RESULT_TOO_LARGE","message":"The query result exceeds the response size limit.","retryable":false}}]}`)
	client, _ = connectLimited(t, fakeDatabase{details: d}, fits)
	if res := callTool(t, client, "get_object_details", map[string]any{"schema_name": "s", "object_name": "q", "object_type": "sequence"}); res.IsError {
		t.Errorf("result = %s", toJSON(t, res))
	}
}

func TestGetObjectDetailsAnswer(t *testing.T) {
	seven, no := "7", false
	for _, c := range []struct {
		name, want string
		details    catalog.Details
	}{
		{
			"table", `{"basic":{"schema":"s","name":"t","type":"table"},
				"columns":[{"column":"a","data_type":"integer","is_nullable":"NO","default":"7"},{"column":"b","data_type":"text","is_nullable":"YES","default":null}],
				"constraints":[{"name":"t_pk","type":"PRIMARY KEY","columns":["a"]},{"name":"t_ex","type":"EXCLUDE","columns":[]}],
				"indexes":[{"name":"t_pk","definition":"CREATE"}]}`,
			catalog.Details{Schema: "s", Name: "t", Type: catalog.TypeTable, Relation: &catalog.Relation{
				Columns:     []catalog.Column{{Name: "a", DataType: "integer", IsNullable: "NO", Default: &seven}, {Name: "b", DataType: "text", IsNullable: "YES"}},
				Constraints: []catalog.Constraint{{Name: "t_pk", Type: "PRIMARY KEY", Columns: []string{"a"}}, {Name: "t_ex", Type: "EXCLUDE"}},
				Indexes:     []catalog.Index{{Name: "t_pk", Definition: "CREATE"}},
			}},
		},
		{
			"empty view", `{"basic":{"schema":"s","name":"v","type":"view"},"columns":[],"constraints":[],"indexes":[]}`,
			catalog.Details{Schema: "s", Name: "v", Type: catalog.TypeView, Relation: &catalog.Relation{}},
		},
		{
			"sequence", `{"schema":"s","name":"q","data_type":"bigint","start_value":"1","increment":"2"}`,
			catalog.Details{Schema: "s", Name: "q", Type: catalog.TypeSequence, Sequence: &catalog.Sequence{DataType: "bigint", StartValue: "1", Increment: "2"}},
		},
		{
			"extension", `{"name":"plpgsql","version":"1.0","relocatable":false}`,
			catalog.Details{Schema: "ignored", Name: "plpgsql", Type: catalog.TypeExtension, Extension: &catalog.Object{Name: "plpgsql", Version: "1.0", Relocatable: &no}},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			client, _ := connectCatalog(t, &stubCatalog{details: []app.Outcome[catalog.Details]{{Database: "a", Data: c.details}}})
			res := callTool(t, client, "get_object_details", map[string]any{"schema_name": "s", "object_name": "x"})
			assertAnswer(t, res, false, `{"results":[{"database":"a","ok":true,"data":`+c.want+`}]}`)
		})
	}
}

const refusedName = "postgresql://u:s3cret@h/db" //nolint:gosec // fake credentials: the test checks they never leak

func TestOneFailedDatabaseDoesNotFailTheCall(t *testing.T) {
	client, logs := connectCatalog(t, &stubCatalog{schemas: []app.Outcome[[]catalog.Schema]{
		{Database: "a", Data: []catalog.Schema{}},
		{Database: refusedName, Err: fault.New("DATABASE_NOT_ALLOWED", "m", false)},
	}})
	res := callTool(t, client, "list_schemas", nil)
	assertAnswer(t, res, false, `{"results":[{"database":"a","ok":true,"data":[]},
		{"database":"`+refusedName+`","ok":false,"error":{"code":"DATABASE_NOT_ALLOWED","message":"m","retryable":false}}]}`)
	if strings.Contains(logs.String(), "s3cret") {
		t.Errorf("the name was logged: %s", logs)
	}
	assertLogged(t, logs, logRecord{Level: "ERROR", Operation: "list_schemas", ErrorType: "*fault.Error", Code: "DATABASE_NOT_ALLOWED"})
}

func TestAllDatabasesFailed(t *testing.T) {
	client, logs := connectCatalog(t, &stubCatalog{schemas: []app.Outcome[[]catalog.Schema]{
		{Database: "a", Err: fmt.Errorf("outer: %w", errors.New("password=s3cret"))},
		{Database: "b", Err: fmt.Errorf("outer: %w", fault.New("DATABASE_UNAVAILABLE", "m", true))},
	}})
	res := callTool(t, client, "list_schemas", nil)
	assertAnswer(t, res, true, `{"results":[
		{"database":"a","ok":false,"error":{"code":"INTERNAL_ERROR","message":"The operation failed.","retryable":false}},
		{"database":"b","ok":false,"error":{"code":"DATABASE_UNAVAILABLE","message":"m","retryable":true}}]}`)
	if strings.Contains(toJSON(t, res)+logs.String(), "s3cret") {
		t.Errorf("the secret leaked: result %s, logs %s", toJSON(t, res), logs)
	}
	if got := logs.String(); strings.Count(got, "\n") != 2 || !strings.Contains(got, `"error_type":"*errors.errorString"`) || !strings.Contains(got, `"code":"DATABASE_UNAVAILABLE"`) {
		t.Errorf("want one record per database, got %s", got)
	}
}

func TestErrorOfTheWholeCallHasNoEnvelope(t *testing.T) {
	client, _ := connectCatalog(t, &stubCatalog{err: context.Canceled})
	assertInternalError(t, callTool(t, client, "list_schemas", nil))
}

func TestMissingObjectIsLoggedAtDebug(t *testing.T) {
	client, logs := connectCatalog(t, &stubCatalog{details: []app.Outcome[catalog.Details]{{Database: "a", Err: app.ErrObjectNotFound()}}})
	res := callTool(t, client, "get_object_details", map[string]any{"schema_name": "s", "object_name": "o"})
	if !res.IsError {
		t.Error("isError is false")
	}
	assertLogged(t, logs, logRecord{Level: "DEBUG", Operation: "get_object_details", ErrorType: "*fault.Error", Code: "OBJECT_NOT_FOUND"})
}

// fakeDatabase is a discoverer, a connector, a pool and a catalog reader with the given behaviour.
type fakeDatabase struct {
	app.CatalogReader
	app.Pool // only WithSession and Close are used
	discover func() ([]string, error)
	schemas  func() ([]catalog.Schema, error)
	details  *catalog.Details
}

func (f fakeDatabase) Discover(context.Context) ([]string, error)     { return f.discover() }
func (f fakeDatabase) Open(context.Context, string) (app.Pool, error) { return f, nil }
func (fakeDatabase) Close()                                           {}
func (fakeDatabase) WithSession(ctx context.Context, _ app.SessionOptions, fn func(context.Context, app.Session) error) error {
	return fn(ctx, nil)
}

func (f fakeDatabase) Schemas(context.Context, app.Session) ([]catalog.Schema, error) {
	return f.schemas()
}

func (f fakeDatabase) Details(context.Context, app.Session, string, string, catalog.ObjectType) (*catalog.Details, error) {
	return f.details, nil
}

// connectDatabase serves f through the real use cases. "a" is the default database.
func connectDatabase(t *testing.T, f fakeDatabase) (*mcp.ClientSession, *syncBuffer) {
	t.Helper()
	return connectLimited(t, f, 2097152)
}

// connectLimited is connectDatabase with a limit on the size of a response.
func connectLimited(t *testing.T, f fakeDatabase, maxBytes int) (*mcp.ClientSession, *syncBuffer) {
	t.Helper()
	directory := app.NewDirectory(app.DirectoryConfig{AutoDiscover: f.discover != nil, Default: "a", TTL: time.Minute}, f, time.Now)
	pools := app.NewPools(app.PoolsConfig{MaxPools: 1, Idle: time.Minute}, directory, f, time.Now)
	t.Cleanup(func() { pools.Close(context.Background()) })
	return connectCatalog(t, app.NewCatalog(pools, f, maxBytes))
}

func TestPanicInADatabaseCallIsHiddenAndLoggedByItsCause(t *testing.T) {
	f := fault.New("OBJECT_NOT_FOUND", "s3cret", false)
	for _, c := range []struct {
		name, errorType string
		value           error
	}{
		{"ordinary error", "*net.ParseError", fmt.Errorf("outer: %w", &net.ParseError{Type: "password=s3cret"})},
		{"fault", "app.panicError", f},
		{"joined fault", "app.panicError", errors.Join(errors.New("s3cret"), f)},
	} {
		t.Run(c.name, func(t *testing.T) {
			client, logs := connectDatabase(t, fakeDatabase{schemas: func() ([]catalog.Schema, error) { panic(c.value) }})
			res := callTool(t, client, "list_schemas", nil)
			assertAnswer(t, res, true, `{"results":[{"database":"a","ok":false,"error":{"code":"INTERNAL_ERROR","message":"The operation failed.","retryable":false}}]}`)
			if strings.Contains(toJSON(t, res)+logs.String(), "s3cret") {
				t.Errorf("the secret leaked: result %s, logs %s", toJSON(t, res), logs)
			}
			assertLogged(t, logs, logRecord{Level: "ERROR", Operation: "list_schemas", ErrorType: c.errorType, Database: "a"})
		})
	}
}

func TestOnlyAnAuthorizedDatabaseIsNamedInTheLog(t *testing.T) {
	found := func() ([]string, error) { return []string{"a", "slow"}, nil }
	for _, c := range []struct {
		name, database, code, logged string
		discover                     func() ([]string, error)
	}{
		{"slow", "slow", "QUERY_TIMEOUT", "slow", found},
		{"refused", refusedName, "DATABASE_NOT_ALLOWED", "", found},
		{"discovery failed", refusedName, "DATABASE_UNAVAILABLE", "", func() ([]string, error) { return nil, errors.New("down") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			client, logs := connectDatabase(t, fakeDatabase{discover: c.discover, schemas: func() ([]catalog.Schema, error) {
				return nil, fault.New("QUERY_TIMEOUT", "m", true)
			}})
			if res := callTool(t, client, "list_schemas", map[string]any{"database": c.database}); !res.IsError {
				t.Errorf("result = %s", toJSON(t, res))
			}
			assertLogged(t, logs, logRecord{Level: "ERROR", Operation: "list_schemas", ErrorType: "*fault.Error", Code: c.code, Database: c.logged})
			if strings.Contains(logs.String(), "s3cret") {
				t.Errorf("the name was logged: %s", logs)
			}
		})
	}
}

// waitingCatalog answers only when the context of the call ends.
type waitingCatalog struct{ started, cancelled, release chan struct{} }

func (w waitingCatalog) wait(ctx context.Context) error {
	close(w.started)
	select {
	case <-ctx.Done():
		close(w.cancelled)
	case <-w.release:
	}
	return ctx.Err()
}

func (w waitingCatalog) Schemas(ctx context.Context, _ []string, _ func(catalog.Schema) int) ([]app.Outcome[app.List[catalog.Schema]], error) {
	return nil, w.wait(ctx)
}

func (w waitingCatalog) Objects(ctx context.Context, _ []string, _ string, _ catalog.ObjectType,
	_ func(catalog.Object) int,
) ([]app.Outcome[app.List[catalog.Object]], error) {
	return nil, w.wait(ctx)
}

func (w waitingCatalog) Details(ctx context.Context, _ []string, _, _ string, _ catalog.ObjectType,
	_ func(catalog.Details) int,
) ([]app.Outcome[catalog.Details], error) {
	return nil, w.wait(ctx)
}

func TestCancelledCallCancelsTheCatalog(t *testing.T) {
	for tool, args := range map[string]map[string]any{
		"list_schemas":       {},
		"list_objects":       {"schema_name": "s"},
		"get_object_details": {"schema_name": "s", "object_name": "o"},
	} {
		t.Run(tool, func(t *testing.T) {
			w := waitingCatalog{make(chan struct{}), make(chan struct{}), make(chan struct{})}
			client, _ := connectCatalog(t, w)
			// Runs before the server closes, which would otherwise wait forever for a call that was not cancelled.
			t.Cleanup(func() { close(w.release) })
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			go func() {
				<-w.started
				cancel()
			}()
			if _, err := client.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args}); !errors.Is(err, context.Canceled) {
				t.Errorf("error = %v", err)
			}
			select {
			case <-w.cancelled:
			case <-time.After(2 * time.Second):
				t.Fatal("the context of the catalog was not cancelled")
			}
		})
	}
}
