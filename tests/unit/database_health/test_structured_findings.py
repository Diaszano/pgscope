# pyright: reportPrivateUsage=false

from types import SimpleNamespace
from typing import Any
from unittest.mock import AsyncMock

import pytest

from pgscope.database_health.index_health_calc import IndexHealthCalc
from tests.type_helpers import text_at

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
    assert f.metrics == {"count": 0, "threshold": 10000000, "critical_threshold": 5_000_000}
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
    assert f.metrics == {"count": 2}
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
    assert f.metrics == {"count": None}
    assert f.summary.endswith("Additional blocking pairs omitted.")


# --- sequences and replication ---


def seq_row(sequence: str, last_value: int | None):
    return row(
        schema="public", sequence=sequence, table="orders", column="id", last_value=last_value,
        start_value=1, min_value=1, max_value=10000, increment=1, cycle=False,
    )  # fmt: skip


async def sequence_finding(*rows):
    from pgscope.database_health.sequence_health_calc import SequenceHealthCalc

    return await SequenceHealthCalc(driver_returning(list(rows))).sequence_danger_check()


@pytest.mark.asyncio
async def test_sequence_over_threshold_wins_over_unreadable():
    f = await sequence_finding(seq_row("full_seq", 9900), seq_row("hidden_seq", None), seq_row("fine_seq", 10))
    assert (f.check, f.status) == ("sequence.capacity", "warning")
    assert f.metrics == {"count": 2, "over_threshold": 1, "unreadable": 1, "threshold_percent": 90.0}
    assert f.items == [
        {
            "schema": "public",
            "sequence": "full_seq",
            "table": "orders",
            "column": "id",
            "percent_used": pytest.approx(99.0),
            "advances_remaining": 100,
        },
        {"schema": "public", "sequence": "hidden_seq", "table": "orders", "column": "id", "percent_used": None, "advances_remaining": None},
    ]
    assert f.summary == (
        "Sequence 'public.full_seq' used for orders.id: 99.0% used, 100 advances remaining.\n"
        "Sequence 'public.hidden_seq': last value unavailable or not yet called.\n"
        "Values may include preallocated sequence cache entries."
    )


@pytest.mark.asyncio
async def test_sequence_only_unreadable_is_unavailable():
    f = await sequence_finding(seq_row("hidden_seq", None))
    assert f.status == "unavailable"
    assert len(f.items) == 1
    assert (f.metrics["over_threshold"], f.metrics["unreadable"]) == (0, 1)


@pytest.mark.asyncio
async def test_sequence_healthy_or_absent_is_ok():
    healthy = await sequence_finding(seq_row("fine_seq", 10))
    assert (healthy.status, healthy.items, healthy.summary) == ("ok", [], "All sequences have healthy usage levels.")
    none = await sequence_finding()
    assert (none.status, none.summary) == ("ok", "No sequences found in the database.")


def replication_calc(
    *, is_replica: bool, lag: float | None, replicating: bool, slots: list[Any], receiver: list[Any] | None = None, recheck_lag: float | None = -1
):
    from pgscope.database_health.replication_calc import ReplicationCalc
    from pgscope.database_health.replication_calc import ReplicationMetrics

    calc = ReplicationCalc(driver_returning(receiver or []), lag_recheck_seconds=0)
    calc._get_replication_lag = AsyncMock(return_value=lag if recheck_lag == -1 else recheck_lag)  # type: ignore[method-assign]
    calc._get_replication_metrics = AsyncMock(return_value=ReplicationMetrics(is_replica, lag, replicating, slots))  # type: ignore[method-assign]
    return calc


@pytest.mark.asyncio
async def test_replication_inactive_slot_warns():
    from pgscope.database_health.replication_calc import ReplicationSlot

    slots = [ReplicationSlot("live", "app", True), ReplicationSlot("stale", "app", False)]
    f = await replication_calc(is_replica=False, lag=0, replicating=True, slots=slots).replication_health_check()
    assert (f.check, f.status, f.scope) == ("replication.status", "warning", "instance")
    assert f.metrics == {
        "is_replica": False,
        "lag_seconds": 0.0,
        "active_slots": 1,
        "inactive_slots": 1,
        "lag_visible": True,
        "slots_visible": True,
        "senders_visible": True,
        "lag_warning_seconds": 60,
        "lag_critical_seconds": 600,
        "lag_confirmed_seconds": None,
    }
    assert f.items == [
        {"slot_name": "live", "database": "app", "active": True},
        {"slot_name": "stale", "database": "app", "active": False},
    ]
    assert f.summary == (
        "This is a primary database.\nHas active replicas connected.\n\nActive replication slots:\n- live (database: app)\n"
        "\nInactive replication slots:\n- stale (database: app)"
    )


@pytest.mark.asyncio
async def test_replication_streaming_replica_is_ok():
    calc = replication_calc(is_replica=True, lag=0, replicating=False, slots=[], receiver=[row(status="streaming")])
    f = await calc.replication_health_check()
    assert f.status == "ok"
    assert f.metrics["is_replica"] is True


@pytest.mark.asyncio
async def test_replication_without_privilege_is_unavailable_with_unchanged_text():
    from psycopg.errors import InsufficientPrivilege

    from pgscope.database_health.replication_calc import ReplicationCalc

    driver = driver_returning(
        [row(pg_is_in_recovery=False)], [row(server_version_num=160000)], [row(replication_lag=0)], InsufficientPrivilege(), InsufficientPrivilege()
    )
    f = await ReplicationCalc(driver).replication_health_check()
    assert f.status == "unavailable"
    assert f.summary == "This is a primary database.\nNo active replicas connected.\n\nNo replication slots found."


# --- report orchestration and MCP boundary ---


@pytest.mark.asyncio
async def test_repeated_health_types_yield_each_finding_once_in_fixed_order():
    from unittest.mock import patch

    from pgscope.database_health import DatabaseHealthTool
    from pgscope.database_health.findings import make_finding

    tool = DatabaseHealthTool(driver_returning([row(current_database="db_a")]))
    with (
        patch("pgscope.database_health.database_health.IndexHealthCalc") as idx,
        patch("pgscope.database_health.database_health.VacuumHealthCalc") as vac,
    ):
        idx.return_value.invalid_index_check = AsyncMock(return_value=make_finding("index.invalid", "ok", "i"))
        idx.return_value.duplicate_index_check = AsyncMock(return_value=make_finding("index.duplicate", "warning", "i"))
        idx.return_value.index_bloat = AsyncMock(return_value=make_finding("index.bloat", "ok", "i"))
        idx.return_value.unused_indexes = AsyncMock(return_value=make_finding("index.unused", "ok", "i"))
        vac.return_value.transaction_id_danger_check = AsyncMock(return_value=make_finding("vacuum.wraparound", "ok", "v"))
        report = await tool.health("vacuum, index, index")
    assert [f.check for f in report.findings] == ["index.invalid", "index.duplicate", "index.bloat", "index.unused", "vacuum.wraparound"]
    assert (report.database, report.status) == ("db_a", "warning")


@pytest.mark.asyncio
async def test_analyze_db_health_returns_text_and_structured_report():
    from contextlib import asynccontextmanager
    from unittest.mock import patch

    import mcp.types as types

    from pgscope.database_health import HealthReport
    from pgscope.server import analyze_db_health

    driver = driver_returning([row(current_database="db_a")], [row(total=91, idle=2, capacity=95)])

    @asynccontextmanager
    async def fake_driver(database=None):
        yield driver

    with patch("pgscope.server.get_sql_driver", fake_driver):
        result: Any = await analyze_db_health("connection")
    assert isinstance(result, types.CallToolResult)
    assert result.is_error is False
    assert text_at(result.content) == "Connection health: [instance-wide] High connection usage: 91/95 clients (95.8%), 2 idle in transaction\n"
    report = HealthReport.model_validate(result.structured_content)
    assert (report.database, report.status) == ("db_a", "warning")
    assert report.findings[0].metrics["clients"] == 91
    assert "result" not in result.structured_content


def test_analyze_db_health_description_lists_every_health_type():
    from pgscope.database_health import HealthType
    from pgscope.server import mcp

    tool = mcp._tool_manager.get_tool("analyze_db_health")
    assert tool is not None
    for health_type in HealthType:
        assert f"- {health_type.value} - " in tool.description
    assert tool.description.index("- index - ") < tool.description.index("- locks - ") < tool.description.index("- all - ")


@pytest.mark.asyncio
async def test_replication_visible_inactive_slot_warns_even_when_privilege_is_limited():
    from psycopg.errors import InsufficientPrivilege

    from pgscope.database_health.replication_calc import ReplicationCalc

    driver = driver_returning(
        [row(pg_is_in_recovery=False)],
        [row(server_version_num=160000)],
        [row(replication_lag=0)],
        InsufficientPrivilege(),
        [row(slot_name="stale", database="app", active=False)],
    )
    f = await ReplicationCalc(driver).replication_health_check()
    assert f.metrics["inactive_slots"] == 1
    assert f.status == "warning"
    assert (f.metrics["lag_visible"], f.metrics["slots_visible"], f.metrics["senders_visible"]) == (True, True, False)


# --- critical status ---

STREAMING = [SimpleNamespace(cells={"status": "streaming"})]


@pytest.mark.asyncio
@pytest.mark.parametrize(("lag", "expected"), [(59, "ok"), (60, "warning"), (599, "warning"), (600, "critical"), (700, "critical")])
async def test_replica_lag_sets_status_when_streaming(lag, expected):
    calc = replication_calc(is_replica=True, lag=lag, replicating=False, slots=[], receiver=STREAMING)
    f = await calc.replication_health_check()
    assert f.status == expected
    assert f"Replication lag: {lag:.1f} seconds" in f.summary


@pytest.mark.asyncio
async def test_replica_lag_without_streaming_receiver_does_not_change_status():
    f = await replication_calc(is_replica=True, lag=700, replicating=False, slots=[]).replication_health_check()
    assert f.status == "ok"
    assert f.metrics["lag_seconds"] == 700
    assert "No streaming WAL receiver; recovery may use archived WAL." in f.summary


@pytest.mark.asyncio
async def test_primary_lag_value_does_not_change_status():
    f = await replication_calc(is_replica=False, lag=700, replicating=True, slots=[]).replication_health_check()
    assert f.status == "ok"


@pytest.mark.asyncio
async def test_critical_lag_wins_over_inactive_slot():
    from pgscope.database_health.replication_calc import ReplicationSlot

    calc = replication_calc(is_replica=True, lag=700, replicating=False, slots=[ReplicationSlot("stale", "app", False)], receiver=STREAMING)
    assert (await calc.replication_health_check()).status == "critical"


@pytest.mark.asyncio
@pytest.mark.parametrize(("left", "expected"), [(6_000_000, "warning"), (5_000_000, "warning"), (4_999_999, "critical")])
async def test_wraparound_critical_threshold(left, expected):
    from pgscope.database_health.vacuum_health_calc import TransactionIdMetrics

    f = await vacuum_calc([TransactionIdMetrics("public", "old", left, False)]).transaction_id_danger_check()
    assert f.status == expected
    assert f.metrics["critical_threshold"] == 5_000_000
    assert f.summary == (
        "Tables approaching transaction ID wraparound:\n"
        f"Table 'public.old' has {left:,} transactions remaining before wraparound (threshold: 10,000,000)"
    )


@pytest.mark.asyncio
async def test_lag_that_clears_on_recheck_does_not_alarm():
    # After an idle period the first new commit makes "time since last replayed commit" look like a long lag.
    calc = replication_calc(is_replica=True, lag=700, replicating=False, slots=[], receiver=STREAMING, recheck_lag=0)
    f = await calc.replication_health_check()
    assert f.status == "ok"
    assert (f.metrics["lag_seconds"], f.metrics["lag_confirmed_seconds"]) == (700, 0)
    assert "Replication lag: 700.0 seconds" in f.summary


@pytest.mark.asyncio
async def test_lag_status_uses_the_smaller_of_two_samples():
    calc = replication_calc(is_replica=True, lag=700, replicating=False, slots=[], receiver=STREAMING, recheck_lag=90)
    f = await calc.replication_health_check()
    assert f.status == "warning"
    assert f.metrics["lag_confirmed_seconds"] == 90


@pytest.mark.asyncio
async def test_small_lag_is_not_rechecked():
    calc = replication_calc(is_replica=True, lag=5, replicating=False, slots=[], receiver=STREAMING)
    f = await calc.replication_health_check()
    assert f.metrics["lag_confirmed_seconds"] is None
    calc._get_replication_lag.assert_not_awaited()  # type: ignore[attr-defined]
