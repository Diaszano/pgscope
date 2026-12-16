# pyright: reportPrivateUsage=false

from types import SimpleNamespace
from typing import Any
from unittest.mock import AsyncMock

import pytest

from pgscope.database_health.index_health_calc import IndexHealthCalc

MB = 1024 * 1024


def row(**values):
    return SimpleNamespace(cells=values)


def driver_returning(*results) -> Any:
    return SimpleNamespace(execute_query=AsyncMock(side_effect=list(results)))


def index(name: str, columns: list[str], *, valid: bool = True, primary: bool = False, unique: bool = False) -> dict[str, Any]:
    return {
        "schema": "public",
        "table": "orders",
        "name": name,
        "columns": columns,
        "valid": valid,
        "primary": primary,
        "unique": unique,
        "using": "btree",
        "indexprs": None,
        "indpred": None,
    }


def index_calc(indexes: list[dict[str, Any]]) -> IndexHealthCalc:
    calc = IndexHealthCalc(driver_returning())
    calc._indexes = AsyncMock(return_value=indexes)  # type: ignore[method-assign]
    return calc


@pytest.mark.asyncio
async def test_invalid_index_healthy():
    f = await index_calc([index("idx_a", ["a"])]).invalid_index_check()
    assert (f.check, f.status, f.items) == ("index.invalid", "ok", [])
    assert f.summary == "No invalid indexes found."
    assert f.metrics == {"count": 0}


@pytest.mark.asyncio
async def test_invalid_index_reported():
    f = await index_calc([index("idx_a", ["a"], valid=False)]).invalid_index_check()
    assert f.status == "warning"
    assert f.items == [{"index": "idx_a", "table": "orders"}]
    assert f.summary == "Invalid indexes found: idx_a on orders is invalid."


@pytest.mark.asyncio
async def test_duplicate_index_healthy():
    f = await index_calc([index("idx_a", ["a"]), index("idx_b", ["b"])]).duplicate_index_check()
    assert (f.check, f.status, f.items) == ("index.duplicate", "ok", [])
    assert f.summary == "No duplicate indexes found."


@pytest.mark.asyncio
async def test_duplicate_index_reported():
    f = await index_calc([index("idx_a", ["a"]), index("idx_ab", ["a", "b"])]).duplicate_index_check()
    assert f.status == "warning"
    assert f.metrics == {"count": 1}
    assert f.items == [{"index": "idx_a", "table": "orders", "covered_by": "idx_ab"}]
    assert f.summary == "Duplicate indexes found:\nIndex 'idx_a' on table 'orders' is covered by index 'idx_ab'"


@pytest.mark.asyncio
async def test_index_bloat_healthy():
    f = await IndexHealthCalc(driver_returning([])).index_bloat()
    assert (f.check, f.status, f.items) == ("index.bloat", "ok", [])
    assert f.summary == "No bloated indexes found."
    assert f.metrics == {"count": 0, "min_size_bytes": 104857600}


@pytest.mark.asyncio
async def test_index_bloat_reported_in_bytes():
    rows = [row(index="idx_a", table="orders", bloat_bytes=150 * MB, index_bytes=300 * MB)]
    f = await IndexHealthCalc(driver_returning(rows)).index_bloat()
    assert f.status == "warning"
    assert f.items == [{"index": "idx_a", "table": "orders", "bloat_bytes": 150 * MB, "total_bytes": 300 * MB}]
    assert f.summary == "Bloated indexes found:\nIndex 'idx_a' on table 'orders' has 150.0MB bloat out of 300.0MB total size"


@pytest.mark.asyncio
async def test_unused_index_healthy():
    f = await IndexHealthCalc(driver_returning([])).unused_indexes()
    assert (f.check, f.status, f.items) == ("index.unused", "ok", [])
    assert f.summary == "No unused indexes found."
    assert f.metrics == {"count": 0, "max_scans": 50}


@pytest.mark.asyncio
async def test_unused_index_reported():
    rows = [row(schema="public", table="orders", index="idx_a", size_bytes=2 * MB, index_scans=3, definition="d", primary=False)]
    f = await IndexHealthCalc(driver_returning(rows)).unused_indexes()
    assert f.status == "warning"
    assert f.items == [{"index": "idx_a", "table": "orders", "index_scans": 3, "size_bytes": 2 * MB}]
    assert f.summary == ("Rarely used indexes found:\nIndex 'idx_a' on table 'orders' has only been scanned 3 times and uses 2.0MB of space")


@pytest.mark.asyncio
async def test_unused_index_only_primary_keys_is_ok_with_unchanged_text():
    rows = [row(schema="public", table="orders", index="orders_pkey", size_bytes=2 * MB, index_scans=0, definition="d", primary=True)]
    f = await IndexHealthCalc(driver_returning(rows)).unused_indexes()
    assert (f.status, f.items) == ("ok", [])
    assert f.metrics["count"] == 0
    assert f.summary == "Rarely used indexes found:"
