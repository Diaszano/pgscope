package mcpserver

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/catalog"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

const (
	resourceScheme = "pgscope://"
	resourceMIME   = "application/json"

	maxCompletions = 100 // protocol limit for one result
)

// resourceTypes leaves out extensions: they are not schema objects and have no place in the URIs.
func resourceTypes() []catalog.ObjectType {
	return []catalog.ObjectType{catalog.TypeTable, catalog.TypeView, catalog.TypeSequence}
}

func addResources(s *mcp.Server, databases DatabaseLister, c Catalog, logger *slog.Logger) {
	s.AddResource(&mcp.Resource{
		URI: resourceScheme + "databases", Name: "databases", Title: "Databases", MIMEType: resourceMIME,
		Description: "Databases this server can use.",
	}, readWith(logger, "resource_databases", nil, func(ctx context.Context, _ []string) (any, []any, error) {
		infos, err := databases.List(ctx, false)
		return toDatabases(infos), nil, err
	}))

	s.AddResourceTemplate(&mcp.ResourceTemplate{
		URITemplate: resourceScheme + "{database}/schemas", Name: "schemas", Title: "Schemas", MIMEType: resourceMIME,
		Description: "Schemas of a database.",
	}, readWith(logger, "resource_schemas", []string{"database"}, func(ctx context.Context, v []string) (any, []any, error) {
		schemas, attrs, err := entire(c.Schemas(ctx, v[:1], schemaCost))
		return entries(schemas, toSchema), attrs, err
	}))

	s.AddResourceTemplate(&mcp.ResourceTemplate{
		URITemplate: resourceScheme + "{database}/{schema}/{object_type}", Name: "objects", Title: "Schema Objects", MIMEType: resourceMIME,
		Description: "Tables, views or sequences of a schema (object_type: table, view or sequence).",
	}, readWith(logger, "resource_objects", []string{"database", "schema", "object_type"}, func(ctx context.Context, v []string) (any, []any, error) {
		objects, attrs, err := entire(c.Objects(ctx, v[:1], v[1], catalog.ObjectType(v[2]), objectCost))
		return entries(objects, toObject), attrs, err
	}))

	s.AddResourceTemplate(&mcp.ResourceTemplate{
		URITemplate: resourceScheme + "{database}/{schema}/{object_type}/{name}", Name: "object", Title: "Object Details", MIMEType: resourceMIME,
		Description: "Columns, constraints and indexes of a table or view, or the definition of a sequence.",
	}, readWith(logger, "resource_object_details", []string{"database", "schema", "object_type", "name"}, func(ctx context.Context, v []string) (any, []any, error) {
		details, attrs, err := only(c.Details(ctx, v[:1], v[1], v[3], catalog.ObjectType(v[2]), detailsCost))
		return toDetails(details), attrs, err
	}))
}

// readWith returns a handler that answers with the JSON of read. read gets the decoded segments of the
// URI, in the order of names, and also returns the log attributes of its error.
func readWith(logger *slog.Logger, operation string, names []string, read func(context.Context, []string) (any, []any, error)) mcp.ResourceHandler {
	return func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		var (
			data  any
			attrs []any
			raw   []byte
		)
		segments, err := resourceSegments(req.Params.URI, names)
		if err == nil {
			data, attrs, err = read(ctx, segments)
		}
		if err == nil {
			raw, err = json.Marshal(data)
		}
		if err != nil {
			return nil, protocolError(reportFailure(ctx, err, operation, logger, attrs...))
		}
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{Text: string(raw)}}}, nil
	}
}

// resourceSegments decodes and checks the segments of a URI. The SDK already matched it with its
// template, so it has at least one segment per name.
func resourceSegments(uri string, names []string) ([]string, error) {
	segments := strings.Split(strings.TrimPrefix(uri, resourceScheme), "/")
	for i, name := range names {
		value, err := url.PathUnescape(segments[i])
		if err != nil {
			return nil, err
		}
		if value == "" {
			return nil, fault.New(codeInvalidArgument, "The resource URI is missing its "+name+".", false)
		}
		if !utf8.ValidString(value) || strings.Contains(value, "\x00") { // PostgreSQL would refuse it as an error of the server
			return nil, fault.New(codeInvalidArgument, "The resource URI has an invalid "+name+".", false)
		}
		if name == "object_type" && !slices.Contains(resourceTypes(), catalog.ObjectType(value)) {
			return nil, fault.New(codeInvalidObjectType, "Unsupported object type; use one of: table, view, sequence.", false)
		}
		segments[i] = value
	}
	return segments, nil
}

// only returns the result of a call for one database, with the log attributes of its error.
func only[T any](outcomes []app.Outcome[T], err error) (T, []any, error) {
	if err != nil {
		return *new(T), nil, err
	}
	return outcomes[0].Data, databaseAttrs(outcomes[0]), outcomes[0].Err
}

// entire is only for a list, which a resource cannot mark as cut: one that did not fit is RESULT_TOO_LARGE.
func entire[T any](outcomes []app.Outcome[app.List[T]], err error) ([]T, []any, error) {
	l, attrs, err := only(outcomes, err)
	if err == nil && l.Truncated {
		err = app.ErrResultTooLarge()
	}
	return l.Items, attrs, err
}

// complete suggests values for the arguments of the resource URIs. It is a convenience, so a failure
// gives an empty list instead of an error while the user types.
func complete(databases DatabaseLister, c Catalog, logger *slog.Logger) func(context.Context, *mcp.CompleteRequest) (*mcp.CompleteResult, error) {
	const operation = "catalog_completion"
	return func(ctx context.Context, req *mcp.CompleteRequest) (res *mcp.CompleteResult, _ error) {
		defer func() {
			if v := recover(); v != nil {
				logFailure(logger, slog.LevelDebug, operation, v)
				res = &mcp.CompleteResult{}
			}
		}()
		var given map[string]string
		if req.Params.Context != nil {
			given = req.Params.Context.Arguments
		}
		values, attrs, err := candidates(ctx, databases, c, req.Params.Argument.Name, given)
		if err != nil {
			logFailure(logger, slog.LevelDebug, operation, err, attrs...)
			return &mcp.CompleteResult{}, nil
		}
		prefix := strings.ToLower(req.Params.Argument.Value)
		values = slices.DeleteFunc(values, func(v string) bool { return !strings.HasPrefix(strings.ToLower(v), prefix) })
		total := len(values)
		return &mcp.CompleteResult{Completion: mcp.CompletionResultDetails{
			Values: values[:min(total, maxCompletions)], Total: total, HasMore: total > maxCompletions,
		}}, nil
	}
}

// candidates returns every value of an argument, or none while the arguments it depends on are missing.
func candidates(ctx context.Context, databases DatabaseLister, c Catalog, argument string, given map[string]string) ([]string, []any, error) {
	database, schema, objectType := given["database"], given["schema"], catalog.ObjectType(given["object_type"])
	switch {
	case argument == "database":
		infos, err := databases.List(ctx, false)
		var names []string
		for _, info := range infos {
			if info.Name != nil {
				names = append(names, *info.Name)
			}
		}
		return names, nil, err
	case argument == "object_type":
		return entries(resourceTypes(), func(t catalog.ObjectType) string { return string(t) }), nil, nil
	case argument == "schema" && database != "":
		schemas, attrs, err := only(c.Schemas(ctx, []string{database}, schemaCost))
		return entries(schemas.Items, func(s catalog.Schema) string { return s.Name }), attrs, err
	case argument == "name" && database != "" && schema != "" && slices.Contains(resourceTypes(), objectType):
		objects, attrs, err := only(c.Objects(ctx, []string{database}, schema, objectType, objectCost))
		return entries(objects.Items, func(o catalog.Object) string { return o.Name }), attrs, err
	}
	return nil, nil, nil
}

// protocolError is the public form of a failure outside a tool.
func protocolError(f *fault.Error) *jsonrpc.Error {
	data, _ := json.Marshal(struct { // a string and a bool always marshal
		Code      string `json:"code"`
		Retryable bool   `json:"retryable"`
	}{f.Code, f.Retryable})
	return &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: f.Message, Data: data}
}
