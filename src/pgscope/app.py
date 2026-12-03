"""FastMCP application factory with explicit lifespan and runtime isolation."""

from collections.abc import AsyncIterator
from contextlib import asynccontextmanager

from mcp.server.fastmcp import FastMCP

from pgscope.runtime import AppRuntime


def create_mcp_app(runtime: AppRuntime | None = None, name: str = "pgscope") -> FastMCP:
    """Create a configured FastMCP application instance bound to an explicit runtime."""
    active_runtime = runtime if runtime is not None else AppRuntime()

    @asynccontextmanager
    async def app_lifespan(server: FastMCP) -> AsyncIterator[dict[str, object]]:
        yield {"runtime": active_runtime}
        await active_runtime.close()

    app = FastMCP(name, lifespan=app_lifespan)
    # Store runtime reference on the FastMCP instance for direct test access
    app.runtime = active_runtime  # type: ignore[attr-defined]
    return app
