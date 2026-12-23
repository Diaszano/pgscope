"""Standardized MCP tool results with structured content and text fallbacks."""

from collections.abc import Mapping
from typing import Any

from mcp import types

from pgscope.security.errors import PublicToolError


class ToolResult(types.CallToolResult):
    """CallToolResult compatible with legacy code expecting indexed contents."""

    def __getitem__(self, index: int) -> types.ContentBlock:
        return self.content[index]

    def __len__(self) -> int:
        return len(self.content)


def error_result(
    error: PublicToolError,
    *,
    request_id: str | None = None,
    meta: Mapping[str, Any] | None = None,
) -> ToolResult:
    """Format a sanitized public error with is_error=True and structured error payload."""
    error_payload: dict[str, Any] = {
        "error": {
            "code": error.code,
            "message": error.message,
            "retryable": error.retryable,
        }
    }
    if request_id is not None:
        error_payload["error"]["request_id"] = request_id

    text = f"Error: {error.message}"
    return ToolResult(
        content=[types.TextContent(type="text", text=text)],
        structured_content=error_payload,
        is_error=True,
        _meta=dict(meta) if meta else None,
    )
