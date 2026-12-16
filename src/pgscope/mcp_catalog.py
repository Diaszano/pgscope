"""Catalog resources, argument completion and investigation prompts.

Everything here reuses the inspection service the tools use, so database filters and the access mode apply unchanged.
"""

import json
import logging
from collections.abc import Awaitable
from collections.abc import Callable
from typing import Any

from mcp.server.mcpserver import MCPServer
from mcp.shared.exceptions import MCPError
from mcp.types import INTERNAL_ERROR
from mcp.types import Completion

from pgscope.application.database_service import DatabaseInspectionService
from pgscope.security.errors import PublicToolError
from pgscope.security.errors import log_public_error
from pgscope.security.errors import to_public_error

logger = logging.getLogger(__name__)

# The service also lists extensions, but they are not schema objects and have no place in these URIs.
OBJECT_TYPES = ("table", "view", "sequence")
MAX_COMPLETIONS = 100  # protocol limit for one completion result
JSON = "application/json"


def _check(object_type: str | None = None, **segments: str) -> None:
    if object_type is not None and object_type not in OBJECT_TYPES:
        raise PublicToolError("INVALID_OBJECT_TYPE", f"Unsupported object type; use one of: {', '.join(OBJECT_TYPES)}.")
    for name, value in segments.items():
        if not value:
            raise PublicToolError("INVALID_ARGUMENT", f"The resource URI is missing its {name}.")


async def _read(operation: str, load: Callable[[], Awaitable[Any]]) -> str:
    try:
        return json.dumps(await load(), default=str)
    except Exception as exc:
        # Raising anything else would make the SDK log the original exception text.
        log_public_error(logger, operation, exc)
        public = to_public_error(exc)
        raise MCPError(INTERNAL_ERROR, public.message, {"code": public.code, "retryable": public.retryable}) from None


def _with_database(text: str, database: str | None) -> str:
    return f'{text}\n\nPass database="{database}" to every tool call.' if database else text


def register_catalog(
    mcp: MCPServer,
    *,
    inspection: Callable[[], DatabaseInspectionService],
    list_databases: Callable[[], Awaitable[list[dict[str, Any]]]],
) -> None:
    """Register the catalog on `mcp`. Both callables are resolved on each request, never captured as values."""

    @mcp.resource("pgscope://databases", name="databases", title="Databases", mime_type=JSON)
    async def databases() -> str:
        """Databases this server can use."""
        return await _read("resource_databases", list_databases)

    @mcp.resource("pgscope://{database}/schemas", name="schemas", title="Schemas", mime_type=JSON)
    async def schemas(database: str) -> str:
        """Schemas of a database."""

        async def load() -> Any:
            _check(database=database)
            return await inspection().list_schemas(database)

        return await _read("resource_schemas", load)

    @mcp.resource("pgscope://{database}/{schema}/{object_type}", name="objects", title="Schema Objects", mime_type=JSON)
    async def objects(database: str, schema: str, object_type: str) -> str:
        """Tables, views or sequences of a schema (object_type: table, view or sequence)."""

        async def load() -> Any:
            _check(object_type, database=database, schema=schema)
            return await inspection().list_objects(schema, object_type, database)

        return await _read("resource_objects", load)

    @mcp.resource("pgscope://{database}/{schema}/{object_type}/{name}", name="object", title="Object Details", mime_type=JSON)
    async def object_details(database: str, schema: str, object_type: str, name: str) -> str:
        """Columns, constraints and indexes of a table or view, or the definition of a sequence."""

        async def load() -> Any:
            _check(object_type, database=database, schema=schema, name=name)
            return await inspection().get_object_details(schema, name, object_type, database)

        return await _read("resource_object_details", load)

    async def candidates(argument: str, given: dict[str, str]) -> list[str]:
        database, schema, object_type = given.get("database"), given.get("schema"), given.get("object_type")
        if argument == "database":
            return [row["name"] for row in await list_databases() if row.get("name")]
        if argument == "object_type":
            return list(OBJECT_TYPES)
        if argument == "schema" and database:
            return [row["schema_name"] for row in await inspection().list_schemas(database)]
        if argument == "name" and database and schema and object_type in OBJECT_TYPES:
            return [row["name"] for row in await inspection().list_objects(schema, object_type, database)]
        return []

    @mcp.completion()
    async def complete(ref: Any, argument: Any, context: Any) -> Completion:
        try:
            prefix = argument.value.lower()
            values = await candidates(argument.name, (context.arguments if context else None) or {})
            matches = [value for value in values if value.lower().startswith(prefix)]
        except Exception as exc:
            # Completion is a convenience: a failing database must not surface as an error while the user types.
            log_public_error(logger, "catalog_completion", exc, level=logging.DEBUG)
            matches = []
        return Completion(values=matches[:MAX_COMPLETIONS], total=len(matches), has_more=len(matches) > MAX_COMPLETIONS)

    @mcp.prompt(title="Database Health Review", description="Review the health of a database and prioritise what to fix.")
    def health_review(database: str | None = None) -> str:
        return _with_database(
            "Review the health of this PostgreSQL database.\n\n"
            "1. Call `analyze_db_health` with health_type `all`.\n"
            "2. Go through the findings from most to least severe. For each problem, say what it means, "
            "what happens if it is left alone, and the exact statement or setting that fixes it.\n"
            "3. List what could not be checked and why (for example, missing privileges), so it is not read as healthy.\n"
            "4. End with a short ordered action list. Do not run anything that changes the database.",
            database,
        )

    @mcp.prompt(title="Diagnose a Slow Database", description="Find out why a database is slow, starting from its most expensive queries.")
    def diagnose_slow_database(database: str | None = None) -> str:
        return _with_database(
            "Find out why this PostgreSQL database is slow.\n\n"
            "1. Call `get_top_queries` to find the most expensive queries. If pg_stat_statements is not installed, "
            "say so and carry on with the next steps.\n"
            "2. Call `explain_query` on the worst ones and point out sequential scans, bad row estimates and sorts or hashes that spill to disk.\n"
            "3. Call `analyze_db_health` once, with the health types `connection`, `buffer`, `vacuum` and `locks` "
            "joined by commas, to check for pressure outside the queries.\n"
            "4. Call `analyze_workload_indexes` for index recommendations. "
            "If pg_stat_statements or hypopg is not installed, say so and skip this step.\n"
            "5. Report the most likely cause first, with the evidence for it, then the changes you recommend. "
            "Do not run anything that changes the database.",
            database,
        )

    @mcp.prompt(title="Tune a Query", description="Explain one query and propose indexes or a rewrite for it.")
    def tune_query(sql: str, database: str | None = None) -> str:
        return _with_database(
            f"Tune this PostgreSQL query:\n\n{sql}\n\n"
            "1. Call `explain_query` on it and describe where the time goes.\n"
            "2. Call `get_object_details` for each table it reads, to see the existing columns and indexes.\n"
            "3. Call `analyze_query_indexes` for index recommendations. If hypopg is not installed, say so and reason from the plan instead.\n"
            "4. Propose the smallest change that helps (an index or a rewrite), then call `explain_query` again "
            "with the proposal to show the difference; testing an index this way needs hypopg, so without it "
            "explain the expected effect instead. Do not create anything in the database.",
            database,
        )
