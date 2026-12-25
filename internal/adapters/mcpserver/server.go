// Package mcpserver exposes the use cases of pgscope over MCP.
package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/domain/fault"
)

const (
	protocolVersion = "2026-07-28"
	listTTLMs       = 300_000

	codeInvalidArgument   = "INVALID_ARGUMENT"
	codeInvalidObjectType = "INVALID_OBJECT_TYPE"
	internalMessage       = "The operation failed."
)

// New returns the MCP server with every tool and resource registered. readOnly describes execute_sql as
// the restricted mode does, and explain_query as read-only; includeTrace adds the trace of the search to the index
// analysis; confirm says when to ask the user before a statement runs.
func New(version string, databases DatabaseLister, catalog Catalog, health Health, executor Executor, workload Workload, indexes Indexes,
	readOnly, includeTrace bool, confirm Confirmation, logger *slog.Logger,
) *mcp.Server {
	// The SDK gets no logger: its records can hold request ids, results and handler errors.
	s := mcp.NewServer(&mcp.Implementation{Name: "pgscope", Version: version}, &mcp.ServerOptions{
		SupportedProtocolVersions: []string{protocolVersion},
		SetCacheable:              cacheLists,
		CompletionHandler:         complete(databases, catalog, logger),
		// The lists never change and nothing is logged to the client, so neither is advertised.
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}, Resources: &mcp.ResourceCapabilities{}, Prompts: &mcp.PromptCapabilities{}},
	})
	t := toolSet{server: s, names: map[string]bool{}, logger: logger}
	s.AddReceivingMiddleware(containFailures(t.names, logger))
	addListDatabases(t, databases)
	addCatalogTools(t, catalog)
	addHealthTool(t, health)
	c := newConfirmer(confirm, time.Now)
	addExecuteTool(t, executor, readOnly, c)
	addFetchPageTool(t, executor)
	addExplainTool(t, executor, readOnly, c)
	addTopQueriesTool(t, workload)
	addIndexTools(t, indexes, includeTrace)
	addResources(s, databases, catalog, logger)
	addPrompts(s)
	return s
}

// cacheLists marks the lists as cacheable: they are the same for every client and fixed while the server runs.
// The content of a resource is neither.
func cacheLists(_ context.Context, req mcp.Request, c *mcp.Cacheable) {
	switch req.(type) {
	case *mcp.ListToolsRequest, *mcp.ListPromptsRequest, *mcp.ListResourcesRequest, *mcp.ListResourceTemplatesRequest:
		c.TTLMs, c.CacheScope = listTTLMs, "public"
	case *mcp.ReadResourceRequest:
		c.TTLMs, c.CacheScope = 0, "private"
	}
}

// toolSet registers tools with addTool. names is only written while New runs.
type toolSet struct {
	server *mcp.Server
	names  map[string]bool
	logger *slog.Logger
}

type (
	handlerStartedKey struct{}
	principalKey      struct{}
	requestKey        struct{}
)

// principal returns who may read the next pages of a query: the user of the HTTP token, or empty.
func principal(ctx context.Context) string {
	p, _ := ctx.Value(principalKey{}).(string)
	return p
}

// addTool registers a tool whose handler returns its errors as they are: containFailures
// makes them public. The mark it sets separates them from rejected arguments.
func addTool[In, Out any](t toolSet, tool *mcp.Tool, handler func(context.Context, In) (Out, error)) {
	addResultTool(t, tool, func(ctx context.Context, in In) (*mcp.CallToolResult, Out, error) {
		out, err := handler(ctx, in)
		return nil, out, err
	})
}

// addResultTool is addTool for a handler that may also build the result itself.
func addResultTool[In, Out any](t toolSet, tool *mcp.Tool, handler func(context.Context, In) (*mcp.CallToolResult, Out, error)) {
	t.names[tool.Name] = true
	mcp.AddTool(t.server, tool, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		*ctx.Value(handlerStartedKey{}).(*bool) = true
		if extra := req.GetExtra(); extra != nil && extra.TokenInfo != nil {
			ctx = context.WithValue(ctx, principalKey{}, extra.TokenInfo.UserID)
		}
		return handler(context.WithValue(ctx, requestKey{}, req), in)
	})
}

// containFailures gives every failure of a tool the public error format, including the ones
// the SDK builds around a handler. It also recovers panics of every method: without it the
// SDK lets a panic end the process and print its value.
//
// Only the tools in names report rejected arguments. Any other tool does not set the mark,
// so its failures stay hidden rather than risk showing an error of its handler.
func containFailures(names map[string]bool, logger *slog.Logger) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (res mcp.Result, err error) {
			call, isTool := req.(*mcp.CallToolRequest)
			operation := method
			if isTool {
				operation = call.Params.Name
			}
			defer func() {
				v := recover()
				if v == nil {
					return
				}
				logFailure(logger, slog.LevelError, operation, v)
				if isTool {
					res, err = publicError(internalFault()), nil
				} else {
					res, err = nil, protocolError(internalFault())
				}
			}()
			if !isTool {
				res, err = next(ctx, method, req)
				if e, ok := errors.AsType[*jsonrpc.Error](err); ok && method == "resources/read" && e.Code == jsonrpc.CodeInvalidParams {
					// Not the error of the SDK: its data repeats the URI, which may be a connection string.
					err = &jsonrpc.Error{Code: e.Code, Message: "Resource not found"}
				}
				return res, err
			}

			started := false
			res, err = next(context.WithValue(ctx, handlerStartedKey{}, &started), method, req)
			if err != nil {
				// Not errors.As: the text around a wrapped protocol error is not known to be safe.
				if _, ok := err.(*jsonrpc.Error); ok { //nolint:errorlint // see above
					return nil, err
				}
				return errorResult(ctx, err, operation, logger), nil
			}
			if result, ok := res.(*mcp.CallToolResult); ok && result.GetError() != nil {
				failure := result.GetError()
				if names[operation] && !started {
					// Not the text of the SDK: it repeats the rejected value, which may be a connection string.
					failure = fault.New(codeInvalidArgument, "The arguments do not match the input schema of this tool.", false)
				}
				return errorResult(ctx, failure, operation, logger), nil
			}
			return res, nil
		}
	}
}

type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

// errorResult logs a failed operation and returns its public result.
func errorResult(ctx context.Context, err error, operation string, logger *slog.Logger) *mcp.CallToolResult {
	return publicError(reportFailure(ctx, err, operation, logger))
}

// reportFailure logs a failure and returns its public form. Only a fault.Error
// reaches the client; any other error is logged by type and hidden.
func reportFailure(ctx context.Context, err error, operation string, logger *slog.Logger, attrs ...any) *fault.Error {
	f, ok := errors.AsType[*fault.Error](err)
	if !ok {
		f = internalFault()
	}
	level := slog.LevelError
	clientLeft := errors.Is(err, context.Canceled) && ctx.Err() != nil
	clientMistake := slices.Contains([]string{
		codeInvalidArgument, codeInvalidObjectType, "OBJECT_NOT_FOUND", "SQL_VALIDATION_FAILED", "INVALID_QUERY_OPTIONS", "LIMIT_EXCEEDED",
		"PAGINATION_NOT_SUPPORTED", "CURSOR_INVALID", "CURSOR_EXPIRED", codeDeclined, codeUnavailable, "EXTENSION_NOT_INSTALLED", "INVALID_HEALTH_TYPE", "STATISTICS_MISSING", "NO_ANALYZABLE_QUERIES",
	}, f.Code)
	if clientLeft || clientMistake { // nothing is wrong with the server
		level = slog.LevelDebug
	}
	logFailure(logger, level, operation, err, attrs...)
	return f
}

func internalFault() *fault.Error { return fault.New("INTERNAL_ERROR", internalMessage, false) }

func detailOf(f *fault.Error) errorDetail { return errorDetail{f.Code, f.Message, f.Retryable} }

func publicError(f *fault.Error) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		IsError:           true,
		Content:           []mcp.Content{&mcp.TextContent{Text: "Error: " + f.Message}},
		StructuredContent: errorBody{detailOf(f)},
	}
}

// logFailure logs the type of an error or panic value, never the value: it may hold a password.
func logFailure(logger *slog.Logger, level slog.Level, operation string, v any, attrs ...any) {
	attrs = append([]any{"operation", operation}, attrs...)
	if err, ok := v.(error); ok {
		if f, ok := errors.AsType[*fault.Error](err); ok {
			v, attrs = f, append(attrs, "code", f.Code)
		} else {
			v = innermost(err)
		}
	}
	logger.Log(context.Background(), level, "operation failed", append(attrs, "error_type", fmt.Sprintf("%T", v))...)
}

// innermost follows the first cause of err to its end: the type of a wrapper says nothing.
func innermost(err error) error {
	for {
		var next error
		switch e := err.(type) { //nolint:errorlint // walks the chain itself
		case interface{ Unwrap() error }:
			next = e.Unwrap()
		case interface{ Unwrap() []error }:
			if causes := e.Unwrap(); len(causes) > 0 {
				next = causes[0]
			}
		}
		if next == nil {
			return err
		}
		err = next
	}
}
