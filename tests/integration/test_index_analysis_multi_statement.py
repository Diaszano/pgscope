import pytest
import pytest_asyncio

import pgscope.server as app
from pgscope.database_config import parse_database_config
from pgscope.sql.database_catalog import DatabaseCatalog
from pgscope.sql.database_registry import DatabaseRegistry


@pytest_asyncio.fixture
async def unrestricted(multidb_postgres, hypopg_postgres, monkeypatch):
    with multidb_postgres.admin("app_development") as conn:
        conn.execute("DROP TABLE IF EXISTS scratch_idx")
        conn.execute("CREATE TABLE scratch_idx (id int)")
        conn.execute("INSERT INTO scratch_idx SELECT generate_series(1, 1000)")
        conn.execute("ANALYZE scratch_idx")  # the analysis stops early on tables without statistics
        conn.execute("ALTER TABLE scratch_idx OWNER TO mcp_test_role")
    config = parse_database_config(
        {"DATABASE_URI": multidb_postgres.mcp_bootstrap_uri, "DATABASE_AUTO_DISCOVER": "true", "DATABASE_DEFAULT_DATABASE": "app_development"},
        None,
        None,
    )
    registry = DatabaseRegistry(config, DatabaseCatalog(config))
    await registry.start()
    monkeypatch.setattr(app, "database_config", config)
    monkeypatch.setattr(app, "registry", registry)
    monkeypatch.setattr(app, "current_access_mode", app.AccessMode.UNRESTRICTED)
    yield
    await registry.close_all()
    with multidb_postgres.admin("app_development") as conn:
        conn.execute("DROP TABLE IF EXISTS scratch_idx")


@pytest.mark.asyncio
@pytest.mark.parametrize("method", ["llm", "dta"])
async def test_second_statement_of_an_analyzed_query_never_runs(unrestricted, multidb_postgres, method):
    await app.analyze_query_indexes(queries=["SELECT * FROM scratch_idx WHERE id = 1; DROP TABLE scratch_idx"], method=method)
    with multidb_postgres.admin("app_development") as conn:
        assert conn.execute("SELECT to_regclass('public.scratch_idx')").fetchone()[0] is not None
