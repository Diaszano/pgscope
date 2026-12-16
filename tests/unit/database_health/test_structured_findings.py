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


# --- connection, vacuum, buffer, constraint, locks ---


@pytest.mark.asyncio
async def test_connection_usage_high():
    from pgscope.database_health.connection_health_calc import ConnectionHealthCalc

    f = await ConnectionHealthCalc(driver_returning([row(total=91, idle=2, capacity=95)])).connection_health_check()
    assert (f.check, f.status, f.scope) == ("connection.usage", "warning", "instance")
    assert f.metrics["percent"] == pytest.approx(95.79, abs=0.01)
    assert {k: f.metrics[k] for k in ("clients", "capacity", "idle_in_transaction", "threshold_percent", "max_idle_in_transaction")} == {
        "clients": 91,
        "capacity": 95,
        "idle_in_transaction": 2,
        "threshold_percent": 90,
        "max_idle_in_transaction": 100,
    }
    assert f.summary == "High connection usage: 91/95 clients (95.8%), 2 idle in transaction"


@pytest.mark.asyncio
async def test_connection_usage_healthy():
    from pgscope.database_health.connection_health_calc import ConnectionHealthCalc

    f = await ConnectionHealthCalc(driver_returning([row(total=10, idle=0, capacity=95)])).connection_health_check()
    assert f.status == "ok"
    assert f.summary == "Connections healthy: 10/95 clients (10.5%), 0 idle in transaction"


@pytest.mark.asyncio
async def test_connection_idle_in_transaction_alone_warns():
    from pgscope.database_health.connection_health_calc import ConnectionHealthCalc

    calc = ConnectionHealthCalc(driver_returning([row(total=10, idle=6, capacity=95)]), max_idle_connections=5)
    assert (await calc.connection_health_check()).status == "warning"


def vacuum_calc(metrics: list[Any]):
    from pgscope.database_health.vacuum_health_calc import VacuumHealthCalc

    calc = VacuumHealthCalc(driver_returning())
    calc._get_transaction_id_metrics = AsyncMock(return_value=metrics)  # type: ignore[method-assign]
    return calc


@pytest.mark.asyncio
async def test_vacuum_wraparound_healthy():
    from pgscope.database_health.vacuum_health_calc import TransactionIdMetrics

    f = await vacuum_calc([TransactionIdMetrics("public", "t", 2_000_000_000, True)]).transaction_id_danger_check()
    assert (f.check, f.status, f.items) == ("vacuum.wraparound", "ok", [])
    assert f.summary == "All tables have healthy transaction ID age."
    assert f.metrics == {"count": 0, "threshold": 10000000}
    assert (await vacuum_calc([]).transaction_id_danger_check()).summary == "No tables found with transaction ID wraparound danger."


@pytest.mark.asyncio
async def test_vacuum_wraparound_reported():
    from pgscope.database_health.vacuum_health_calc import TransactionIdMetrics

    f = await vacuum_calc(
        [TransactionIdMetrics("public", "ok_t", 2_000_000_000, True), TransactionIdMetrics("public", "old", 5_000_000, False)]
    ).transaction_id_danger_check()
    assert f.status == "warning"
    assert f.items == [{"schema": "public", "table": "old", "transactions_left": 5_000_000}]
    assert f.summary == (
        "Tables approaching transaction ID wraparound:\n"
        "Table 'public.old' has 5,000,000 transactions remaining before wraparound (threshold: 10,000,000)"
    )


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("method", "check", "noun"), [("index_hit_rate", "buffer.index_hit_rate", "Index"), ("table_hit_rate", "buffer.table_hit_rate", "Table")]
)
async def test_buffer_hit_rate(method, check, noun):
    from decimal import Decimal

    from pgscope.database_health.buffer_health_calc import BufferHealthCalc

    good = await getattr(BufferHealthCalc(driver_returning([row(rate=Decimal("0.991"))])), method)()
    assert (good.check, good.status) == (check, "ok")
    assert good.metrics == {"hit_rate_percent": pytest.approx(99.1), "threshold_percent": 95.0}
    assert good.summary == f"{noun} cache hit rate: 99.1% (above 95.0% threshold)"

    low = await getattr(BufferHealthCalc(driver_returning([row(rate=Decimal("0.5"))])), method)()
    assert low.status == "warning"
    assert low.summary == f"{noun} cache hit rate: 50.0% (below 95.0% threshold)"

    for rows in ([], [row(rate=None)]):
        missing = await getattr(BufferHealthCalc(driver_returning(rows)), method)()
        assert missing.status == "unavailable"
        assert missing.summary == f"No {noun.lower()} cache statistics available."
        assert missing.metrics == {"hit_rate_percent": None, "threshold_percent": 95.0}


@pytest.mark.asyncio
async def test_invalid_constraints():
    from pgscope.database_health.constraint_health_calc import ConstraintHealthCalc
    from pgscope.database_health.constraint_health_calc import ConstraintMetrics

    calc = ConstraintHealthCalc(driver_returning())
    calc._get_invalid_constraints = AsyncMock(return_value=[])  # type: ignore[method-assign]
    healthy = await calc.invalid_constraints_check()
    assert (healthy.check, healthy.status, healthy.items) == ("constraint.invalid", "ok", [])
    assert healthy.summary == "No invalid constraints found."

    calc._get_invalid_constraints = AsyncMock(  # type: ignore[method-assign]
        return_value=[ConstraintMetrics("public", "orders", "fk_c", "public", "customers"), ConstraintMetrics("public", "orders", "chk", None, None)]
    )
    f = await calc.invalid_constraints_check()
    assert f.status == "warning"
    assert f.metrics == {"count": 2}
    assert f.items == [
        {"name": "fk_c", "schema": "public", "table": "orders", "referenced_schema": "public", "referenced_table": "customers"},
        {"name": "chk", "schema": "public", "table": "orders", "referenced_schema": None, "referenced_table": None},
    ]
    assert f.summary == (
        "Invalid constraints found:\n"
        "Constraint 'fk_c' on table 'public.orders' referencing 'public.customers' is invalid\n"
        "Constraint 'chk' on table 'public.orders' is invalid"
    )


@pytest.mark.asyncio
async def test_locks_none():
    from pgscope.database_health.lock_health_calc import LockHealthCalc

    f = await LockHealthCalc(driver_returning([])).lock_health_check()
    assert (f.check, f.status, f.items, f.truncated) == ("locks.blocking", "ok", [], False)
    assert f.summary == "No blocking sessions found."


@pytest.mark.asyncio
async def test_locks_pair_with_and_without_wait_duration():
    from decimal import Decimal

    from pgscope.database_health.lock_health_calc import LockHealthCalc

    rows = [row(waiting_pid=12, blocking_pid=34, wait_seconds=Decimal("2.5")), row(waiting_pid=13, blocking_pid=34, wait_seconds=None)]
    f = await LockHealthCalc(driver_returning(rows)).lock_health_check()
    assert f.status == "warning"
    assert f.items == [
        {"waiting_pid": 12, "blocking_pid": 34, "wait_seconds": 2.5},
        {"waiting_pid": 13, "blocking_pid": 34, "wait_seconds": None},
    ]
    assert f.summary == "Waiting PID 12 blocked by PID 34 (wait 2.5s)\nWaiting PID 13 blocked by PID 34 (wait duration unavailable)"


@pytest.mark.asyncio
async def test_locks_truncated_at_twenty_pairs():
    from pgscope.database_health.lock_health_calc import LockHealthCalc

    rows = [row(waiting_pid=n, blocking_pid=1, wait_seconds=1) for n in range(100, 121)]
    f = await LockHealthCalc(driver_returning(rows)).lock_health_check()
    assert len(f.items) == 20
    assert f.truncated is True
    assert f.summary.endswith("Additional blocking pairs omitted.")
