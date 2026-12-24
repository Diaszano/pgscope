// Package mcpserver exposes the use cases of pgscope over MCP.
package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/domain/fault"
)

const (
	protocolVersion = "2026-07-28"
	listTTLMs       = 300_000

	internalMessage = "The operation failed."
)

// New returns the MCP server with every tool registered.
func New(version string, databases DatabaseLister, logger *slog.Logger) *mcp.Server {
	// The SDK gets no logger: its records can hold request ids, results and handler errors.
	s := mcp.NewServer(&mcp.Implementation{Name: "pgscope", Version: version}, &mcp.ServerOptions{
		SupportedProtocolVersions: []string{protocolVersion},
		SetCacheable:              cacheLists,
	})
	s.AddReceivingMiddleware(recoverPanics(logger))
	addListDatabases(s, databases, logger)
	return s
}

// cacheLists marks the lists as cacheable: they are the same for every client and fixed while the server runs.
func cacheLists(_ context.Context, req mcp.Request, c *mcp.Cacheable) {
	switch req.(type) {
	case *mcp.ListToolsRequest, *mcp.ListPromptsRequest, *mcp.ListResourcesRequest, *mcp.ListResourceTemplatesRequest:
		c.TTLMs, c.CacheScope = listTTLMs, "public"
	}
}

// recoverPanics turns a panic into the same internal error that an unknown failure gives.
// Without it the SDK lets the panic end the process and print its value.
func recoverPanics(logger *slog.Logger) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (res mcp.Result, err error) {
			defer func() {
				v := recover()
				if v == nil {
					return
				}
				if call, ok := req.(*mcp.CallToolRequest); ok {
					logFailure(logger, slog.LevelError, call.Params.Name, v)
					res, err = publicError(internalFault()), nil
					return
				}
				logFailure(logger, slog.LevelError, method, v)
				res, err = nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: internalMessage}
			}()
			return next(ctx, method, req)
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

// errorResult is the result every tool returns for a failed operation. Only a
// fault.Error reaches the client; any other error is logged by type and hidden.
func errorResult(err error, operation string, logger *slog.Logger) *mcp.CallToolResult {
	level := slog.LevelError
	if errors.Is(err, context.Canceled) { // the client left: nothing is wrong with the server
		level = slog.LevelDebug
	}
	logFailure(logger, level, operation, err)
	if f, ok := errors.AsType[*fault.Error](err); ok {
		return publicError(f)
	}
	return publicError(internalFault())
}

func internalFault() *fault.Error { return fault.New("INTERNAL_ERROR", internalMessage, false) }

func publicError(f *fault.Error) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		IsError:           true,
		Content:           []mcp.Content{&mcp.TextContent{Text: "Error: " + f.Message}},
		StructuredContent: errorBody{errorDetail{f.Code, f.Message, f.Retryable}},
	}
}

// logFailure logs the type of an error or panic value, never the value: it may hold a password.
func logFailure(logger *slog.Logger, level slog.Level, operation string, v any) {
	logger.Log(context.Background(), level, "operation failed", "operation", operation, "error_type", fmt.Sprintf("%T", v))
}
