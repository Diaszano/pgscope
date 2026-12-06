"""MCPServer application factory with explicit lifespan and runtime isolation."""

from collections.abc import AsyncIterator
from contextlib import asynccontextmanager

from mcp.server.mcpserver import MCPServer

from pgscope.runtime import AppRuntime


def create_mcp_app(runtime: AppRuntime | None = None, name: str = "pgscope") -> MCPServer:
    """Create a configured MCPServer application instance bound to an explicit runtime."""
    active_runtime = runtime if runtime is not None else AppRuntime()

    @asynccontextmanager
    async def app_lifespan(server: MCPServer) -> AsyncIterator[dict[str, object]]:
        yield {"runtime": active_runtime}
        await active_runtime.close()

    app = MCPServer(name, lifespan=app_lifespan)
    # Store runtime reference on the MCPServer instance for direct test access
    app.runtime = active_runtime  # type: ignore[attr-defined]
    return app
