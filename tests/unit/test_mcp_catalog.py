# pyright: reportPrivateUsage=false

import json
import re
from pathlib import Path
from typing import Any

import pytest
from mcp import Client
from mcp.server.mcpserver import MCPServer
from mcp.shared.exceptions import MCPError
from mcp.types import PromptReference
from mcp.types import ResourceTemplateReference

import pgscope.server as app
from pgscope.database_config import parse_database_config
from pgscope.database_health import HealthType
from pgscope.mcp_catalog import register_catalog

OBJECT_TEMPLATE = "pgscope://{database}/{schema}/{object_type}/{name}"
ROWS = [{"name": "app", "is_default": True}, {"name": "Analytics", "is_default": False}, {"name": None, "is_default": False}]


class FakeInspection:
    def __init__(self, error: Exception | None = None, names: int = 2):
        self.calls: list[tuple[Any, ...]] = []
        self.error = error
        self.names = names

    def _record(self, *call: Any) -> None:
        self.calls.append(call)
        if self.error:
            raise self.error

    async def list_schemas(self, database: str | None = None) -> list[dict[str, Any]]:
        self._record("schemas", database)
        return [{"schema_name": "public"}, {"schema_name": "Sales.EU"}, {"schema_name": "pg_catalog"}]

    async def list_objects(self, schema_name: str, object_type: str = "table", database: str | None = None) -> list[dict[str, Any]]:
        self._record("objects", schema_name, object_type, database)
        return [{"schema": schema_name, "name": f"t{n:03d}"} for n in range(self.names)]

    async def get_object_details(self, schema_name: str, object_name: str, object_type: str = "table", database: str | None = None):
        self._record("details", schema_name, object_name, object_type, database)
        return {"basic": {"schema": schema_name, "name": object_name, "type": object_type}, "columns": []}


def catalog_server(inspection: FakeInspection | None = None, rows: Any = ROWS) -> tuple[MCPServer, FakeInspection]:
    fake = inspection or FakeInspection()

    async def list_databases() -> list[dict[str, Any]]:
        if isinstance(rows, Exception):
            raise rows
        return rows

    server = MCPServer("catalog-test")
    register_catalog(server, inspection=lambda: fake, list_databases=list_databases)  # type: ignore[arg-type]
    return server, fake


async def read(server: MCPServer, uri: str) -> Any:
    async with Client(server) as client:
        result = await client.read_resource(uri)
        content = result.contents[0]
        assert content.mime_type == "application/json"
        return json.loads(content.text)  # type: ignore[union-attr]


@pytest.mark.asyncio
async def test_tool_contract_is_unchanged():
    expected = json.loads((Path(__file__).parent / "data" / "tool_contract.json").read_text())
    # execute_sql is registered at startup according to the access mode, so other tests may have added it.
    tools = [t for t in await app.mcp.list_tools() if t.name != "execute_sql"]
    assert [t.model_dump(mode="json", by_alias=True, exclude_none=True) for t in tools] == expected


@pytest.mark.asyncio
async def test_list_database_rows_legacy(monkeypatch):
    monkeypatch.setattr(app, "database_config", parse_database_config({}, "postgresql://u:p@h/appdb", "restricted"))
    rows = await app.list_database_rows()
    assert [(r["name"], r["is_default"], r["catalog_stale"]) for r in rows] == [("appdb", True, False)]


@pytest.mark.asyncio
async def test_databases_resource_and_listing():
    server, _ = catalog_server()
    assert await read(server, "pgscope://databases") == ROWS
    async with Client(server) as client:
        assert [str(r.uri) for r in (await client.list_resources()).resources] == ["pgscope://databases"]
        templates = [t.uri_template for t in (await client.list_resource_templates()).resource_templates]
    assert sorted(templates) == sorted(["pgscope://{database}/schemas", "pgscope://{database}/{schema}/{object_type}", OBJECT_TEMPLATE])


@pytest.mark.asyncio
async def test_template_resources_return_the_service_value():
    server, fake = catalog_server()
    assert await read(server, "pgscope://app/schemas") == await FakeInspection().list_schemas("app")
    assert await read(server, "pgscope://app/public/table") == await FakeInspection().list_objects("public", "table", "app")
    assert (await read(server, "pgscope://app/public/table/orders"))["basic"] == {"schema": "public", "name": "orders", "type": "table"}
    assert fake.calls == [("schemas", "app"), ("objects", "public", "table", "app"), ("details", "public", "orders", "table", "app")]


@pytest.mark.asyncio
async def test_identifiers_are_decoded():
    server, fake = catalog_server()
    await read(server, "pgscope://My%20Db/Sales.EU/view")
    assert fake.calls == [("objects", "Sales.EU", "view", "My Db")]


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("uri", "code"),
    [
        ("pgscope://app/public/extension", "INVALID_OBJECT_TYPE"),
        ("pgscope://app/public/bogus/orders", "INVALID_OBJECT_TYPE"),
        ("pgscope://app/public/table/", "INVALID_ARGUMENT"),
        ("pgscope:///schemas", "INVALID_ARGUMENT"),
        ("pgscope://app//table", "INVALID_ARGUMENT"),
    ],
)
async def test_invalid_uri_is_a_public_error(uri: str, code: str):
    server, fake = catalog_server()
    async with Client(server) as client:
        with pytest.raises(MCPError) as err:
            await client.read_resource(uri)
    assert err.value.error.data["code"] == code
    assert fake.calls == []


@pytest.mark.asyncio
async def test_internal_failure_is_sanitized(caplog):
    server, _ = catalog_server(FakeInspection(error=RuntimeError("connection password=secret failed")))
    async with Client(server) as client:
        with pytest.raises(MCPError) as err:
            await client.read_resource("pgscope://app/schemas")
    assert err.value.error.message == "The operation failed."
    assert err.value.error.data == {"code": "INTERNAL_ERROR", "retryable": False}
    assert "secret" not in caplog.text


async def complete(server: MCPServer, name: str, value: str, context: dict[str, str] | None = None, ref: Any = None):
    ref = ref or ResourceTemplateReference(type="ref/resource", uri=OBJECT_TEMPLATE)
    async with Client(server) as client:
        return (await client.complete(ref, {"name": name, "value": value}, context)).completion


@pytest.mark.asyncio
async def test_completion_of_each_argument():
    server, _ = catalog_server()
    assert (await complete(server, "database", "")).values == ["app", "Analytics"]
    assert (await complete(server, "database", "an")).values == ["Analytics"]
    assert (await complete(server, "schema", "p", {"database": "app"})).values == ["public", "pg_catalog"]
    assert (await complete(server, "schema", "p")).values == []
    assert (await complete(server, "object_type", "")).values == ["table", "view", "sequence"]
    context = {"database": "app", "schema": "public", "object_type": "table"}
    assert (await complete(server, "name", "t00", context)).values == ["t000", "t001"]
    assert (await complete(server, "name", "", {"database": "app", "schema": "public"})).values == []
    assert (await complete(server, "name", "", {**context, "object_type": "extension"})).values == []


@pytest.mark.asyncio
async def test_completion_is_capped_at_100():
    server, _ = catalog_server(FakeInspection(names=150))
    result = await complete(server, "name", "", {"database": "app", "schema": "public", "object_type": "table"})
    assert (len(result.values), result.total, result.has_more) == (100, 150, True)


@pytest.mark.asyncio
async def test_completion_never_fails():
    failing, _ = catalog_server(FakeInspection(error=RuntimeError("down")), rows=RuntimeError("discovery down"))
    assert (await complete(failing, "database", "")).values == []
    assert (await complete(failing, "schema", "", {"database": "app"})).values == []


@pytest.mark.asyncio
async def test_completion_for_prompt_arguments():
    server, _ = catalog_server()
    ref = PromptReference(type="ref/prompt", name="tune_query")
    assert (await complete(server, "database", "a", ref=ref)).values == ["app", "Analytics"]
    assert (await complete(server, "sql", "", ref=ref)).values == []


@pytest.mark.asyncio
async def test_prompts_are_listed_with_their_arguments():
    server, _ = catalog_server()
    async with Client(server) as client:
        prompts = {p.name: {a.name: a.required for a in p.arguments or []} for p in (await client.list_prompts()).prompts}
    assert prompts == {
        "health_review": {"database": False},
        "diagnose_slow_database": {"database": False},
        "tune_query": {"sql": True, "database": False},
    }


async def prompt_text(server: MCPServer, name: str, arguments: dict[str, str]) -> str:
    async with Client(server) as client:
        messages = (await client.get_prompt(name, arguments)).messages
    assert [m.role for m in messages] == ["user"]
    return messages[0].content.text  # type: ignore[union-attr]


@pytest.mark.asyncio
async def test_prompts_only_name_a_database_when_given():
    server, _ = catalog_server()
    assert 'database="app"' in await prompt_text(server, "health_review", {"database": "app"})
    assert "database=" not in await prompt_text(server, "health_review", {})
    tune = await prompt_text(server, "tune_query", {"sql": "SELECT * FROM orders WHERE id = 1"})
    assert "SELECT * FROM orders WHERE id = 1" in tune


@pytest.mark.asyncio
async def test_prompts_cite_only_existing_tools_and_health_types():
    server, _ = catalog_server()
    known = {t.name for t in await app.mcp.list_tools()} | {"execute_sql"} | {h.value for h in HealthType}
    for name, arguments in (("health_review", {}), ("diagnose_slow_database", {}), ("tune_query", {"sql": "SELECT 1"})):
        cited = set(re.findall(r"`([^`]+)`", await prompt_text(server, name, arguments)))
        assert cited, name
        assert cited <= known, (name, cited - known)


@pytest.mark.asyncio
async def test_completion_survives_malformed_rows():
    server, _ = catalog_server(rows=[{"name": 5}, {"name": "app"}])
    assert (await complete(server, "database", "a")).values == []
