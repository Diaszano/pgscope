import json

import pytest
import pytest_asyncio
from mcp import Client
from mcp.shared.exceptions import MCPError
from mcp.types import ResourceTemplateReference

import pgscope.server as app
from pgscope.database_config import parse_database_config
from pgscope.sql.database_catalog import DatabaseCatalog
from pgscope.sql.database_registry import DatabaseRegistry

TABLE_URI = "pgscope://app_development/public/table/development_marker"


@pytest_asyncio.fixture
async def catalog_app(multidb_postgres, monkeypatch):
    config = parse_database_config(
        {
            "DATABASE_URI": multidb_postgres.mcp_bootstrap_uri,
            "DATABASE_AUTO_DISCOVER": "true",
            "DATABASE_DEFAULT_DATABASE": "app_development",
            "DATABASE_EXCLUDED_DATABASES": "analytics",
        },
        None,
        None,
    )
    registry = DatabaseRegistry(config, DatabaseCatalog(config))
    await registry.start()
    monkeypatch.setattr(app, "database_config", config)
    monkeypatch.setattr(app, "registry", registry)
    monkeypatch.setattr(app, "current_access_mode", app.AccessMode.RESTRICTED)
    yield app.mcp
    await registry.close_all()


@pytest.mark.asyncio
async def test_catalog_resources_read_a_real_table(catalog_app):
    async with Client(catalog_app) as client:
        databases = json.loads((await client.read_resource("pgscope://databases")).contents[0].text)  # type: ignore[union-attr]
        assert "app_development" in {row["name"] for row in databases}
        assert "analytics" not in {row["name"] for row in databases}

        tables = json.loads((await client.read_resource("pgscope://app_development/public/table")).contents[0].text)  # type: ignore[union-attr]
        assert "development_marker" in {row["name"] for row in tables}

        details = await client.read_resource(TABLE_URI)
        assert (details.ttl_ms, details.cache_scope) == (60_000, "private")
        columns = json.loads(details.contents[0].text)["columns"]  # type: ignore[union-attr]
        assert [column["column"] for column in columns] == ["id", "label"]

        listing = await client.list_resources()
        assert (listing.ttl_ms, listing.cache_scope) == (300_000, "public")

        ref = ResourceTemplateReference(type="ref/resource", uri="pgscope://{database}/{schema}/{object_type}/{name}")
        schemas = await client.complete(ref, {"name": "schema", "value": "pub"}, {"database": "app_development"})
        assert schemas.completion.values == ["public"]


@pytest.mark.asyncio
@pytest.mark.parametrize("database", ["analytics", "blocked_db", "does_not_exist"])
async def test_filtered_databases_cannot_be_read_as_resources(catalog_app, multidb_postgres, database):
    async with Client(catalog_app) as client:
        with pytest.raises(MCPError) as err:
            await client.read_resource(f"pgscope://{database}/schemas")
    assert err.value.error.message == "The requested database is not available."
    assert multidb_postgres.mcp_password not in str(err.value.error)


@pytest.mark.asyncio
async def test_legacy_protocol_client_reads_without_cache_fields(catalog_app):
    async with Client(catalog_app, mode="legacy") as client:
        details = await client.read_resource(TABLE_URI)
        assert "development_marker" in details.contents[0].text  # type: ignore[union-attr]
        assert "ttl_ms" not in details.model_fields_set
        prompts = await client.list_prompts()
        assert {p.name for p in prompts.prompts} == {"health_review", "diagnose_slow_database", "tune_query"}
