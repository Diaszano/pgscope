from datetime import UTC
from datetime import datetime
from types import SimpleNamespace
from typing import Any
from unittest.mock import AsyncMock

import pytest
from psycopg.errors import InsufficientPrivilege


def row(**values):
    return SimpleNamespace(cells=values)


def driver_returning(*results) -> Any:
    return SimpleNamespace(execute_query=AsyncMock(side_effect=list(results)))


# --- transactions.long_running ---


def session(pid: int, xact_seconds: float | None, *, state: str | None = "active", hidden: bool = False):
    return row(pid=pid, state=state, usename="app", application_name="api", xact_seconds=xact_seconds, state_seconds=xact_seconds, hidden=hidden)


async def long_running(*rows):
    from pgscope.database_health.transaction_health_calc import TransactionHealthCalc

    return await TransactionHealthCalc(driver_returning(list(rows))).long_running_check()


@pytest.mark.asyncio
async def test_no_sessions_is_ok():
    f = await long_running()
    assert (f.check, f.status, f.scope, f.items) == ("transactions.long_running", "ok", "database", [])
    assert f.summary == "No long-running transactions found."
    assert f.metrics == {
        "count": 0,
        "oldest_seconds": None,
        "idle_in_transaction": 0,
        "hidden_sessions": 0,
        "warning_seconds": 300,
        "critical_seconds": 3600,
    }


@pytest.mark.asyncio
@pytest.mark.parametrize(("seconds", "expected"), [(299, "ok"), (300, "warning"), (3599, "warning"), (3600, "critical")])
async def test_long_running_thresholds(seconds, expected):
    f = await long_running(session(10, seconds))
    assert f.status == expected
    assert f.metrics["oldest_seconds"] == seconds


@pytest.mark.asyncio
async def test_long_running_items_and_text():
    f = await long_running(session(11, 4000, state="idle in transaction"), session(12, 400), session(13, 5))
    assert f.status == "critical"
    assert f.metrics["count"] == 2
    assert f.metrics["idle_in_transaction"] == 1
    assert f.items == [
        {"pid": 11, "state": "idle in transaction", "xact_seconds": 4000, "state_seconds": 4000, "usename": "app", "application_name": "api"},
        {"pid": 12, "state": "active", "xact_seconds": 400, "state_seconds": 400, "usename": "app", "application_name": "api"},
    ]
    assert f.summary == (
        "Long-running transactions found:\n"
        "PID 11 (idle in transaction, user app) has had a transaction open for 4000s\n"
        "PID 12 (active, user app) has had a transaction open for 400s"
    )


@pytest.mark.asyncio
async def test_long_running_truncates_items_but_keeps_real_count():
    f = await long_running(*[session(100 + n, 1000 - n) for n in range(21)])
    assert len(f.items) == 20
    assert f.truncated is True
    assert f.metrics["count"] == 21
    assert f.summary.endswith("Additional transactions omitted.")


@pytest.mark.asyncio
async def test_hidden_sessions_alone_are_unavailable_not_ok():
    f = await long_running(session(20, None, state=None, hidden=True), session(21, None, state=None, hidden=True))
    assert f.status == "unavailable"
    assert f.metrics["hidden_sessions"] == 2
    assert f.items == []
    assert "2 sessions could not be inspected" in f.summary


@pytest.mark.asyncio
async def test_visible_long_transaction_wins_over_hidden_sessions():
    f = await long_running(session(12, 400), session(20, None, state=None, hidden=True))
    assert f.status == "warning"
    assert f.metrics["hidden_sessions"] == 1
    assert "1 session could not be inspected" in f.summary


# --- transactions.xmin_holders ---


async def xmin_holders(prepared, slots):
    from pgscope.database_health.transaction_health_calc import TransactionHealthCalc

    return await TransactionHealthCalc(driver_returning(prepared, slots)).xmin_holders_check()


@pytest.mark.asyncio
async def test_no_xmin_holders_is_ok():
    f = await xmin_holders([], [])
    assert (f.check, f.status, f.scope, f.items) == ("transactions.xmin_holders", "ok", "instance", [])
    assert f.summary == "No prepared transactions or replication slots are holding back xmin."
    assert f.metrics == {"prepared_count": 0, "slot_count": 0, "oldest_xmin_age": None}


@pytest.mark.asyncio
@pytest.mark.parametrize(("seconds", "expected"), [(3599, "ok"), (3600, "warning")])
async def test_old_prepared_transaction_warns(seconds, expected):
    f = await xmin_holders([row(gid="tx1", database="app", xmin_age=500, age_seconds=seconds)], [])
    assert f.status == expected
    assert f.items == [{"kind": "prepared", "name": "tx1", "database": "app", "xmin_age": 500, "active": None, "age_seconds": seconds}]
    assert f.metrics == {"prepared_count": 1, "slot_count": 0, "oldest_xmin_age": 500}


@pytest.mark.asyncio
@pytest.mark.parametrize(("active", "expected"), [(True, "ok"), (False, "warning")])
async def test_inactive_slot_holding_xmin_warns(active, expected):
    f = await xmin_holders([], [row(slot_name="s1", database="app", active=active, xmin_age=900)])
    assert f.status == expected
    assert f.items == [{"kind": "slot", "name": "s1", "database": "app", "xmin_age": 900, "active": active, "age_seconds": None}]
    assert f.metrics["oldest_xmin_age"] == 900


@pytest.mark.asyncio
async def test_xmin_holders_without_privilege_is_unavailable():
    f = await xmin_holders(InsufficientPrivilege(), [])
    assert f.status == "unavailable"
    assert "pg_prepared_xacts" in f.summary


# --- bloat.dead_tuples ---


async def dead_tuples(*results):
    from pgscope.database_health.bloat_health_calc import BloatHealthCalc

    return await BloatHealthCalc(driver_returning(*results)).dead_tuples_check()


@pytest.mark.asyncio
async def test_no_dead_tuple_tables_is_ok():
    f = await dead_tuples([])
    assert (f.check, f.status, f.scope, f.items) == ("bloat.dead_tuples", "ok", "database", [])
    assert f.summary == "No tables with significant dead tuples found."
    assert f.metrics == {"count": 0, "min_dead_tuples": 10000, "min_dead_percent": 20.0}


@pytest.mark.asyncio
async def test_dead_tuple_tables_warn():
    f = await dead_tuples(
        [
            row(schema="public", table="events", dead_tuples=20000, live_tuples=0, dead_percent=100.0, seconds_since_vacuum=None),
            row(schema="public", table="orders", dead_tuples=20000, live_tuples=80000, dead_percent=20.0, seconds_since_vacuum=3600),
        ]
    )
    assert f.status == "warning"
    assert f.metrics["count"] == 2
    assert f.items == [
        {"schema": "public", "table": "events", "dead_tuples": 20000, "live_tuples": 0, "dead_percent": 100.0, "seconds_since_vacuum": None},
        {"schema": "public", "table": "orders", "dead_tuples": 20000, "live_tuples": 80000, "dead_percent": 20.0, "seconds_since_vacuum": 3600},
    ]
    assert f.summary == (
        "Tables with many dead tuples:\n"
        "Table 'public.events' has 20,000 dead tuples (100.0% of rows), never vacuumed\n"
        "Table 'public.orders' has 20,000 dead tuples (20.0% of rows), last vacuumed 3600s ago\n"
        "Counts are statistics estimates, not page measurements."
    )


@pytest.mark.asyncio
async def test_dead_tuples_without_privilege_is_unavailable():
    f = await dead_tuples(InsufficientPrivilege())
    assert f.status == "unavailable"
    assert "pg_stat_user_tables" in f.summary


# --- database.activity ---

RESET = datetime(2026, 12, 1, 10, 0, tzinfo=UTC)


def db_row(**overrides):
    values = {
        "deadlocks": 0,
        "temp_files": 0,
        "temp_bytes": 0,
        "xact_commit": 0,
        "xact_rollback": 0,
        "conflicts": 0,
        "checksum_failures": None,
        "stats_reset": RESET,
        "seconds_since_reset": 86400,
    }
    return row(**{**values, **overrides})


async def activity(*results):
    from pgscope.database_health.database_activity_calc import DatabaseActivityCalc

    return await DatabaseActivityCalc(driver_returning(*results)).activity_check()


@pytest.mark.asyncio
async def test_quiet_database_is_ok():
    f = await activity([db_row()])
    assert (f.check, f.status, f.scope) == ("database.activity", "ok", "database")
    assert f.metrics == {
        "deadlocks": 0,
        "temp_files": 0,
        "temp_bytes": 0,
        "xact_commit": 0,
        "xact_rollback": 0,
        "rollback_percent": None,
        "conflicts": 0,
        "checksum_failures": None,
        "stats_reset": "2026-12-01T10:00:00+00:00",
        "seconds_since_reset": 86400,
    }
    assert f.summary == (
        "0 deadlocks, 0 temp files (0 bytes), no transactions recorded since statistics were last reset (2026-12-01T10:00:00+00:00)."
    )


@pytest.mark.asyncio
async def test_deadlocks_warn_and_checksum_failures_are_critical():
    assert (await activity([db_row(deadlocks=1)])).status == "warning"
    critical = await activity([db_row(deadlocks=1, checksum_failures=2)])
    assert critical.status == "critical"
    assert critical.summary.startswith("Data checksum failures detected: 2. ")
    assert (await activity([db_row(checksum_failures=0)])).status == "ok"


@pytest.mark.asyncio
async def test_rollback_rate_is_reported_but_never_changes_status():
    f = await activity([db_row(xact_commit=5000, xact_rollback=5000)])
    assert f.status == "ok"
    assert f.metrics["rollback_percent"] == 50.0
    assert "50.0% of 10,000 transactions rolled back" in f.summary


@pytest.mark.asyncio
async def test_missing_stats_reset_is_reported_as_unknown():
    f = await activity([db_row(stats_reset=None, seconds_since_reset=None)])
    assert f.metrics["stats_reset"] is None
    assert f.metrics["seconds_since_reset"] is None
    assert f.summary.endswith("since statistics were created (never reset).")


@pytest.mark.asyncio
async def test_database_activity_unavailable():
    assert (await activity(InsufficientPrivilege())).status == "unavailable"
    assert (await activity([])).status == "unavailable"


# --- checkpoint.pressure ---


async def checkpoints(version: int, stats):
    from pgscope.database_health.checkpoint_health_calc import CheckpointHealthCalc

    driver = driver_returning([row(version=version)], stats)
    return await CheckpointHealthCalc(driver).pressure_check(), driver


def cp_row(timed: int, requested: int, **extra):
    return row(**{"timed": timed, "requested": requested, "stats_reset": RESET, "seconds_since_reset": 86400, **extra})


@pytest.mark.asyncio
@pytest.mark.parametrize(("version", "view"), [(160004, "pg_stat_bgwriter"), (170000, "pg_stat_checkpointer"), (180001, "pg_stat_checkpointer")])
async def test_checkpoint_view_follows_server_version(version, view):
    f, driver = await checkpoints(version, [cp_row(6, 4)])
    assert view in driver.execute_query.await_args_list[1].args[0]
    assert (f.check, f.status, f.scope) == ("checkpoint.pressure", "ok", "instance")
    assert f.metrics == {
        "timed": 6,
        "requested": 4,
        "requested_percent": 40.0,
        "stats_reset": "2026-12-01T10:00:00+00:00",
        "seconds_since_reset": 86400,
        "min_checkpoints": 10,
        "requested_warning_percent": 50.0,
    }
    assert f.summary == "Checkpoints: 6 timed, 4 requested (40.0% requested) since 2026-12-01T10:00:00+00:00."


@pytest.mark.asyncio
async def test_half_requested_checkpoints_warn():
    f, _ = await checkpoints(160000, [cp_row(5, 5)])
    assert f.status == "warning"
    assert "max_wal_size" in f.summary


@pytest.mark.asyncio
async def test_few_checkpoints_do_not_warn():
    f, _ = await checkpoints(160000, [cp_row(1, 8)])
    assert f.status == "ok"


@pytest.mark.asyncio
async def test_zero_checkpoints_has_no_percentage():
    f, _ = await checkpoints(160000, [cp_row(0, 0, stats_reset=None, seconds_since_reset=None)])
    assert f.status == "ok"
    assert f.metrics["requested_percent"] is None
    assert f.summary == "Checkpoints: 0 timed, 0 requested since statistics were created (never reset)."


@pytest.mark.asyncio
async def test_checkpoint_stats_unavailable():
    f, _ = await checkpoints(160000, InsufficientPrivilege())
    assert f.status == "unavailable"


@pytest.mark.asyncio
async def test_hidden_sessions_exclude_background_workers():
    from pgscope.database_health.transaction_health_calc import TransactionHealthCalc

    driver = driver_returning([])
    await TransactionHealthCalc(driver).long_running_check()
    # Autovacuum and other workers have no user; without this they look like masked client sessions.
    assert driver.execute_query.await_args.args[0].count("a.usesysid IS NOT NULL") == 2


@pytest.mark.asyncio
async def test_dead_tuple_text_lists_twenty_tables_and_counts_the_rest():
    rows = [
        row(schema="public", table=f"t{n:02d}", dead_tuples=20000, live_tuples=0, dead_percent=100.0, seconds_since_vacuum=None) for n in range(25)
    ]
    f = await dead_tuples(rows)
    assert len(f.items) == 25
    assert f.metrics["count"] == 25
    assert "Table 'public.t19'" in f.summary
    assert "Table 'public.t20'" not in f.summary
    assert f.summary.endswith("5 more tables omitted.\nCounts are statistics estimates, not page measurements.")
