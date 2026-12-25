package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/catalog"
	"github.com/Diaszano/pgscope/internal/domain/database"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

const objectTemplate = "pgscope://{database}/{schema}/{object_type}/{name}"

// everyResource has one valid URI per resource, with the operation its failures are logged with.
var everyResource = map[string]string{
	"pgscope://databases":               "resource_databases",
	"pgscope://app/schemas":             "resource_schemas",
	"pgscope://app/public/table":        "resource_objects",
	"pgscope://app/public/table/orders": "resource_object_details",
}

func threeDatabases(context.Context) ([]app.DatabaseInfo, error) {
	first, second := "app", "Analytics"
	return []app.DatabaseInfo{
		{Name: &first, IsDefault: true, ConnectionState: database.NotConnected},
		{Name: &second, ConnectionState: database.NotConnected},
		{ConnectionState: database.NotConnected},
	}, nil
}

// fullCatalog answers every method for the database app, with n tables.
func fullCatalog(n int) *stubCatalog {
	objects := make([]catalog.Object, n)
	for i := range objects {
		objects[i] = catalog.Object{Schema: "public", Name: fmt.Sprintf("t%03d", i), Type: "BASE TABLE"}
	}
	return &stubCatalog{
		schemas: []app.Outcome[[]catalog.Schema]{{Database: "app", Authorized: true, Data: []catalog.Schema{
			{Name: "public", Owner: "postgres", Type: "User Schema"}, {Name: "Sales.EU"}, {Name: "pg_catalog"},
		}}},
		objects: []app.Outcome[[]catalog.Object]{{Database: "app", Authorized: true, Data: objects}},
		details: []app.Outcome[catalog.Details]{{Database: "app", Authorized: true, Data: catalog.Details{
			Schema: "public", Name: "orders", Type: catalog.TypeTable, Relation: &catalog.Relation{},
		}}},
	}
}

func connectResources(t *testing.T, lister DatabaseLister, c Catalog) (*mcp.ClientSession, *syncBuffer) {
	t.Helper()
	logger, logs := newLogger()
	client, err := connectTo(t, New("1.2.3", lister, c, nil, nil, nil, nil, true, false, Confirmation{}, logger), nil)
	if err != nil {
		t.Fatal(err)
	}
	return client, logs
}

func readResource(t *testing.T, client *mcp.ClientSession, uri string) *mcp.ReadResourceResult {
	t.Helper()
	res, err := client.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		t.Fatalf("%s: %v", uri, err)
	}
	if len(res.Contents) != 1 || res.Contents[0].URI != uri || res.Contents[0].MIMEType != "application/json" {
		t.Fatalf("%s: contents = %s", uri, toJSON(t, res.Contents))
	}
	return res
}

// readError returns the protocol error of a read that must fail.
func readError(t *testing.T, client *mcp.ClientSession, uri string) *jsonrpc.Error {
	t.Helper()
	res, err := client.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri})
	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok {
		t.Fatalf("%s: got %v, %v", uri, res, err)
	}
	return rpcErr
}

func assertPublicReadError(t *testing.T, got *jsonrpc.Error, code, message string, retryable bool) {
	t.Helper()
	if got.Code != jsonrpc.CodeInternalError || got.Message != message {
		t.Errorf("error = %d %q, want %d %q", got.Code, got.Message, jsonrpc.CodeInternalError, message)
	}
	assertJSON(t, string(got.Data), fmt.Sprintf(`{"code":%q,"retryable":%v}`, code, retryable))
}

func TestResourceDefinitions(t *testing.T) {
	client, _ := connectResources(t, &stubLister{}, fullCatalog(0))
	list, err := client.ListResources(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, toJSON(t, list.Resources), `[{"uri":"pgscope://databases","name":"databases","title":"Databases",
		"description":"Databases this server can use.","mimeType":"application/json"}]`)
	templates, err := client.ListResourceTemplates(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(templates.ResourceTemplates, func(a, b *mcp.ResourceTemplate) int { return len(a.URITemplate) - len(b.URITemplate) })
	assertJSON(t, toJSON(t, templates.ResourceTemplates), `[
		{"uriTemplate":"pgscope://{database}/schemas","name":"schemas","title":"Schemas","description":"Schemas of a database.","mimeType":"application/json"},
		{"uriTemplate":"pgscope://{database}/{schema}/{object_type}","name":"objects","title":"Schema Objects",
			"description":"Tables, views or sequences of a schema (object_type: table, view or sequence).","mimeType":"application/json"},
		{"uriTemplate":"`+objectTemplate+`","name":"object","title":"Object Details",
			"description":"Columns, constraints and indexes of a table or view, or the definition of a sequence.","mimeType":"application/json"}]`)
	for name, c := range map[string]mcp.Cacheable{"resources": list.Cacheable, "templates": templates.Cacheable} {
		if c.TTLMs != 300_000 || c.CacheScope != "public" {
			t.Errorf("%s: cache = %+v", name, c)
		}
	}
}

func TestResourceAnswers(t *testing.T) {
	stub := fullCatalog(1)
	lister := &stubLister{list: threeDatabases}
	client, logs := connectResources(t, lister, stub)
	for uri, want := range map[string]string{
		"pgscope://databases": `[{"name":"app","is_default":true,"connection_state":"not_connected","catalog_stale":false},
			{"name":"Analytics","is_default":false,"connection_state":"not_connected","catalog_stale":false},
			{"name":null,"is_default":false,"connection_state":"not_connected","catalog_stale":false}]`,
		"pgscope://app/schemas": `[{"schema_name":"public","schema_owner":"postgres","schema_type":"User Schema"},
			{"schema_name":"Sales.EU","schema_owner":"","schema_type":""},{"schema_name":"pg_catalog","schema_owner":"","schema_type":""}]`,
		"pgscope://app/public/table":        `[{"schema":"public","name":"t000","type":"BASE TABLE"}]`,
		"pgscope://app/public/table/orders": `{"basic":{"schema":"public","name":"orders","type":"table"},"columns":[],"constraints":[],"indexes":[]}`,
	} {
		res := readResource(t, client, uri)
		assertJSON(t, res.Contents[0].Text, want)
		if res.TTLMs != 0 || res.CacheScope != "private" {
			t.Errorf("%s: cache = %+v", uri, res.Cacheable)
		}
	}
	if got := lister.recorded(); !slices.Equal(got, []bool{false}) {
		t.Errorf("refresh values = %v, want [false]", got)
	}
	slices.Sort(stub.calls)
	if want := []string{"details public orders table", "objects public table", "schemas"}; !slices.Equal(stub.calls, want) {
		t.Errorf("calls = %q, want %q", stub.calls, want)
	}
	if logs.String() != "" {
		t.Errorf("logs = %s", logs)
	}
}

func TestEmptyResourceIsAnEmptyList(t *testing.T) {
	client, _ := connectResources(t, &stubLister{list: func(context.Context) ([]app.DatabaseInfo, error) { return nil, nil }}, &stubCatalog{
		schemas: []app.Outcome[[]catalog.Schema]{{}}, objects: []app.Outcome[[]catalog.Object]{{}},
	})
	for _, uri := range []string{"pgscope://databases", "pgscope://app/schemas", "pgscope://app/public/table"} {
		if got := readResource(t, client, uri).Contents[0].Text; got != "[]" {
			t.Errorf("%s = %s", uri, got)
		}
	}
}

func TestResourceSegmentsAreDecoded(t *testing.T) {
	for uri, want := range map[string]struct{ database, call string }{
		"pgscope://My%20Db/schemas":                     {"My Db", "schemas"},
		"pgscope://schemas/schemas":                     {"schemas", "schemas"},
		"pgscope://My%20Db/Sales.EU/view":               {"My Db", "objects Sales.EU view"},
		"pgscope://my%20db/a%2Fb/table/n%C3%A3o":        {"my db", "details a/b não table"},
		"pgscope://app/a%2Bb/sequence/%2525%22%3F%252F": {"app", `details a+b %25"?%2F sequence`},
	} {
		stub := fullCatalog(0)
		client, _ := connectResources(t, &stubLister{}, stub)
		readResource(t, client, uri)
		if !slices.Equal(stub.calls, []string{want.call}) || !slices.Equal(stub.names[0], []string{want.database}) {
			t.Errorf("%s: calls = %q %q, want %q %q", uri, stub.names, stub.calls, want.database, want.call)
		}
	}
}

func TestResourceInvalidURI(t *testing.T) {
	const badType = "Unsupported object type; use one of: table, view, sequence."
	for _, c := range []struct{ uri, operation, code, message string }{
		{"pgscope://app/public/extension", "resource_objects", "INVALID_OBJECT_TYPE", badType},
		{"pgscope://app/public/extension/plpgsql", "resource_object_details", "INVALID_OBJECT_TYPE", badType},
		{"pgscope://app/public/s3cret/orders", "resource_object_details", "INVALID_OBJECT_TYPE", badType},
		{"pgscope://app/public/TABLE", "resource_objects", "INVALID_OBJECT_TYPE", badType},
		{"pgscope:///schemas", "resource_schemas", "INVALID_ARGUMENT", "The resource URI is missing its database."},
		{"pgscope:///s3cret/table", "resource_objects", "INVALID_ARGUMENT", "The resource URI is missing its database."},
		{"pgscope://app//table", "resource_objects", "INVALID_ARGUMENT", "The resource URI is missing its schema."},
		{"pgscope://app/public/", "resource_objects", "INVALID_ARGUMENT", "The resource URI is missing its object_type."},
		{"pgscope://app/s3cret/table/", "resource_object_details", "INVALID_ARGUMENT", "The resource URI is missing its name."},
		{"pgscope://app/s3cret%00/table", "resource_objects", "INVALID_ARGUMENT", "The resource URI has an invalid schema."},
		{"pgscope://app/public/table/s3cret%FF", "resource_object_details", "INVALID_ARGUMENT", "The resource URI has an invalid name."},
	} {
		t.Run(c.uri, func(t *testing.T) {
			stub := fullCatalog(0)
			client, logs := connectResources(t, &stubLister{}, stub)
			got := readError(t, client, c.uri)
			assertPublicReadError(t, got, c.code, c.message, false)
			if len(stub.calls) != 0 {
				t.Errorf("calls = %v", stub.calls)
			}
			assertLogged(t, logs, logRecord{Level: "DEBUG", Operation: c.operation, ErrorType: "*fault.Error", Code: c.code})
			if strings.Contains(toJSON(t, got)+logs.String(), "s3cret") {
				t.Errorf("the URI leaked: %s, logs %s", toJSON(t, got), logs)
			}
		})
	}
}

func TestResourceNotFoundDoesNotRepeatTheURI(t *testing.T) {
	for _, uri := range []string{
		"pgscope://s3cret/%zz/table",
		"pgscope://s3cret/não/table",
		"pgscope://app/public/table/orders/s3cret",
		"pgscope://s3cret",
		refusedName,
	} {
		t.Run(uri, func(t *testing.T) {
			stub := fullCatalog(0)
			client, logs := connectResources(t, &stubLister{}, stub)
			got := readError(t, client, uri)
			if got.Code != jsonrpc.CodeInvalidParams || got.Message != "Resource not found" || len(got.Data) != 0 {
				t.Errorf("error = %s", toJSON(t, got))
			}
			if len(stub.calls) != 0 || logs.String() != "" {
				t.Errorf("calls = %v, logs = %s", stub.calls, logs)
			}
		})
	}
}

func TestResourceUnknownErrorIsHidden(t *testing.T) {
	secret := fmt.Errorf("outer: %w", errors.New("password=s3cret"))
	for uri, operation := range everyResource {
		for name, stub := range map[string]*stubCatalog{
			"of the call": {err: secret},
			"of the database": {
				schemas: []app.Outcome[[]catalog.Schema]{{Database: "app", Authorized: true, Err: secret}},
				objects: []app.Outcome[[]catalog.Object]{{Database: "app", Authorized: true, Err: secret}},
				details: []app.Outcome[catalog.Details]{{Database: "app", Authorized: true, Err: secret}},
			},
		} {
			t.Run(operation+"/"+name, func(t *testing.T) {
				client, logs := connectResources(t, &stubLister{list: func(context.Context) ([]app.DatabaseInfo, error) { return nil, secret }}, stub)
				got := readError(t, client, uri)
				assertPublicReadError(t, got, "INTERNAL_ERROR", "The operation failed.", false)
				if strings.Contains(toJSON(t, got)+logs.String(), "s3cret") {
					t.Errorf("the secret leaked: %s, logs %s", toJSON(t, got), logs)
				}
				want := logRecord{Level: "ERROR", Operation: operation, ErrorType: "*errors.errorString"}
				if name == "of the database" && operation != "resource_databases" {
					want.Database = "app"
				}
				assertLogged(t, logs, want)
			})
		}
	}
}

func TestResourcePublicErrors(t *testing.T) {
	for _, c := range []struct {
		name, level, logged string
		outcome             app.Outcome[catalog.Details]
		code                string
		retryable           bool
	}{
		{"missing object", "DEBUG", "a", app.Outcome[catalog.Details]{Database: "a", Authorized: true, Err: app.ErrObjectNotFound()}, "OBJECT_NOT_FOUND", false},
		{"unavailable", "ERROR", "a", app.Outcome[catalog.Details]{Database: "a", Authorized: true, Err: fault.New("DATABASE_UNAVAILABLE", "m", true)}, "DATABASE_UNAVAILABLE", true},
		{"unnamed", "ERROR", "", app.Outcome[catalog.Details]{Authorized: true, Err: fault.New("QUERY_TIMEOUT", "m", true)}, "QUERY_TIMEOUT", true},
		{"refused", "ERROR", "", app.Outcome[catalog.Details]{Database: refusedName, Err: fault.New("DATABASE_NOT_ALLOWED", "m", false)}, "DATABASE_NOT_ALLOWED", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			client, logs := connectResources(t, &stubLister{}, &stubCatalog{details: []app.Outcome[catalog.Details]{c.outcome}})
			f, _ := errors.AsType[*fault.Error](c.outcome.Err)
			assertPublicReadError(t, readError(t, client, "pgscope://a/s/table/o"), c.code, f.Message, c.retryable)
			assertLogged(t, logs, logRecord{Level: c.level, Operation: "resource_object_details", ErrorType: "*fault.Error", Code: c.code, Database: c.logged})
		})
	}
}

func TestResourceListThatDoesNotFitIsTooLarge(t *testing.T) {
	for _, uri := range []string{"pgscope://app/schemas", "pgscope://app/public/table"} {
		stub := fullCatalog(1)
		stub.truncated = true
		client, _ := connectResources(t, &stubLister{}, stub)
		assertPublicReadError(t, readError(t, client, uri), "RESULT_TOO_LARGE", "The query result exceeds the response size limit.", false)
	}
}

// panicOnce panics in the first call of Schemas.
type panicOnce struct {
	*stubCatalog
	done *bool
}

func (p panicOnce) Schemas(ctx context.Context, databases []string, cost func(catalog.Schema) int) ([]app.Outcome[app.List[catalog.Schema]], error) {
	if !*p.done {
		*p.done = true
		panic(errors.New("password=s3cret"))
	}
	return p.stubCatalog.Schemas(ctx, databases, cost)
}

func TestResourcePanicDoesNotEndTheServer(t *testing.T) {
	client, logs := connectResources(t, &stubLister{}, panicOnce{fullCatalog(0), new(bool)})
	assertPublicReadError(t, readError(t, client, "pgscope://app/schemas"), "INTERNAL_ERROR", "The operation failed.", false)
	assertLogged(t, logs, logRecord{Level: "ERROR", Operation: "resources/read", ErrorType: "*errors.errorString"})
	readResource(t, client, "pgscope://app/schemas")
}

func completeArgument(t *testing.T, client *mcp.ClientSession, name, value string, given map[string]string) mcp.CompletionResultDetails {
	t.Helper()
	params := &mcp.CompleteParams{
		Ref:      &mcp.CompleteReference{Type: "ref/resource", URI: objectTemplate},
		Argument: mcp.CompleteParamsArgument{Name: name, Value: value},
	}
	if given != nil {
		params.Context = &mcp.CompleteContext{Arguments: given}
	}
	res, err := client.Complete(t.Context(), params)
	if err != nil {
		t.Fatalf("%s %q: %v", name, value, err)
	}
	return res.Completion
}

func TestCompletionOfEachArgument(t *testing.T) {
	inApp := map[string]string{"database": "app"}
	objects := func(objectType string) map[string]string {
		return map[string]string{"database": "app", "schema": "public", "object_type": objectType}
	}
	for _, c := range []struct {
		name, value string
		given       map[string]string
		want, calls []string
	}{
		{"database", "", nil, []string{"app", "Analytics"}, nil},
		{"database", "an", nil, []string{"Analytics"}, nil},
		{"database", "AP", nil, []string{"app"}, nil},
		{"schema", "p", inApp, []string{"public", "pg_catalog"}, []string{"schemas"}},
		{"schema", "SALES", inApp, []string{"Sales.EU"}, []string{"schemas"}},
		{"schema", "p", nil, []string{}, nil},
		{"schema", "p", map[string]string{"database": ""}, []string{}, nil},
		{"object_type", "", nil, []string{"table", "view", "sequence"}, nil},
		{"object_type", "V", nil, []string{"view"}, nil},
		{"name", "t00", objects("table"), []string{"t000", "t001"}, []string{"objects public table"}},
		{"name", "x", objects("view"), []string{}, []string{"objects public view"}},
		{"name", "", inApp, []string{}, nil},
		{"name", "", map[string]string{"database": "app", "schema": "public"}, []string{}, nil},
		{"name", "", objects("extension"), []string{}, nil},
		{"other", "", objects("table"), []string{}, nil},
	} {
		stub, lister := fullCatalog(2), &stubLister{list: threeDatabases}
		client, logs := connectResources(t, lister, stub)
		got := completeArgument(t, client, c.name, c.value, c.given)
		if !slices.Equal(got.Values, c.want) || got.Values == nil || got.Total != len(c.want) || got.HasMore {
			t.Errorf("%s %q %v = %+v, want %q", c.name, c.value, c.given, got, c.want)
		}
		if !slices.Equal(stub.calls, c.calls) || (len(stub.names) == 1 && !slices.Equal(stub.names[0], []string{"app"})) {
			t.Errorf("%s %q %v: calls = %q %q", c.name, c.value, c.given, stub.names, stub.calls)
		}
		if slices.Contains(lister.recorded(), true) {
			t.Errorf("%s %q forced a discovery", c.name, c.value)
		}
		if logs.String() != "" {
			t.Errorf("logs = %s", logs)
		}
	}
}

func TestCompletionIgnoresTheCaseOfAccents(t *testing.T) {
	stub := &stubCatalog{schemas: []app.Outcome[[]catalog.Schema]{{Data: []catalog.Schema{{Name: "ÁGUA"}, {Name: "agua"}}}}}
	client, _ := connectResources(t, &stubLister{}, stub)
	if got := completeArgument(t, client, "schema", "ág", map[string]string{"database": "app"}); !slices.Equal(got.Values, []string{"ÁGUA"}) {
		t.Errorf("completion = %+v", got)
	}
}

// Only the errors of resources/read are replaced.
func TestCompletionWithoutRefKeepsItsError(t *testing.T) {
	client, _ := connectResources(t, &stubLister{}, fullCatalog(0))
	_, err := client.Complete(t.Context(), &mcp.CompleteParams{Argument: mcp.CompleteParamsArgument{Name: "schema"}})
	if err == nil || !strings.Contains(err.Error(), "ref") {
		t.Errorf("error = %v", err)
	}
}

func TestCompletionIsCappedAt100(t *testing.T) {
	for n, more := range map[int]bool{100: false, 150: true} {
		client, _ := connectResources(t, &stubLister{}, fullCatalog(n))
		got := completeArgument(t, client, "name", "", map[string]string{"database": "app", "schema": "public", "object_type": "table"})
		if len(got.Values) != 100 || got.Total != n || got.HasMore != more {
			t.Errorf("%d names: %d values, total %d, hasMore %v", n, len(got.Values), got.Total, got.HasMore)
		}
	}
}

func TestCompletionNeverFails(t *testing.T) {
	secret := errors.New("password=s3cret")
	refused := fault.New("DATABASE_NOT_ALLOWED", "m", false)
	for _, c := range []struct {
		name, argument string
		lister         func(context.Context) ([]app.DatabaseInfo, error)
		catalog        Catalog
		want           logRecord
	}{
		{"databases", "database", func(context.Context) ([]app.DatabaseInfo, error) { return nil, secret }, &stubCatalog{}, logRecord{ErrorType: "*errors.errorString"}},
		{"panic in databases", "database", func(context.Context) ([]app.DatabaseInfo, error) { panic("s3cret") }, &stubCatalog{}, logRecord{ErrorType: "string"}},
		{"whole call", "schema", nil, &stubCatalog{err: secret}, logRecord{ErrorType: "*errors.errorString"}},
		{"one database", "schema", nil, &stubCatalog{schemas: []app.Outcome[[]catalog.Schema]{{Database: "app", Authorized: true, Err: secret}}}, logRecord{ErrorType: "*errors.errorString", Database: "app"}},
		{"refused", "schema", nil, &stubCatalog{schemas: []app.Outcome[[]catalog.Schema]{{Database: refusedName, Err: refused}}}, logRecord{ErrorType: "*fault.Error", Code: "DATABASE_NOT_ALLOWED"}},
		{"panic in the catalog", "schema", nil, panicOnce{fullCatalog(0), new(bool)}, logRecord{ErrorType: "*errors.errorString"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			client, logs := connectResources(t, &stubLister{list: c.lister}, c.catalog)
			got := completeArgument(t, client, c.argument, "s3cret", map[string]string{"database": refusedName})
			if got.Values == nil || len(got.Values) != 0 || got.Total != 0 || got.HasMore {
				t.Errorf("completion = %+v", got)
			}
			c.want.Level, c.want.Operation = "DEBUG", "catalog_completion"
			assertLogged(t, logs, c.want)
			if strings.Contains(logs.String(), "s3cret") {
				t.Errorf("the secret was logged: %s", logs)
			}
			if got := completeArgument(t, client, "object_type", "", nil); len(got.Values) != 3 {
				t.Errorf("the completion after the failure = %+v", got)
			}
		})
	}
}
