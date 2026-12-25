package mcpserver

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// progress returns the reporter of the call in ctx, or nil when the client sent no progressToken. Progress is a
// convenience: a notification that fails only goes to the log, at debug level.
func progress(ctx context.Context, logger *slog.Logger) func(elapsed, total float64, message string) {
	req, _ := ctx.Value(requestKey{}).(*mcp.CallToolRequest)
	if req == nil || req.Session == nil || req.Params == nil {
		return nil
	}
	token := req.Params.GetProgressToken()
	if token == nil {
		return nil
	}
	return func(elapsed, total float64, message string) {
		err := req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ProgressToken: token, Progress: elapsed, Total: total, Message: message})
		if err != nil {
			logger.Debug("progress notification failed", "error_type", fmt.Sprintf("%T", innermost(err)))
		}
	}
}
