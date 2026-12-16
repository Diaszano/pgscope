# pyright: reportPrivateUsage=false

from types import SimpleNamespace
from typing import Any
from unittest.mock import AsyncMock

import pytest

from pgscope.database_health.connection_health_calc import ConnectionHealthCalc
from pgscope.database_health.replication_calc import ReplicationCalc
from pgscope.database_health.sequence_health_calc import SequenceHealthCalc


def row(**values):
    return SimpleNamespace(cells=values)


@pytest.mark.asyncio
async def test_replica_reports_receiver_without_false_alert():
    driver: Any = SimpleNamespace(
        execute_query=AsyncMock(
            side_effect=[
                [row(pg_is_in_recovery=True)],
                [row(server_version_num=160000)],
                [row(replication_lag=0)],
                [],
                [],
                [row(status="streaming")],
            ]
        )
    )
    result = (await ReplicationCalc(driver).replication_health_check()).summary
    assert "streaming" in result
    assert "not actively replicating" not in result


@pytest.mark.asyncio
async def test_connection_capacity_uses_server_settings():
    driver: Any = SimpleNamespace(execute_query=AsyncMock(return_value=[row(total=86, idle=2, capacity=95)]))
    result = (await ConnectionHealthCalc(driver).connection_health_check()).summary
    assert "86" in result and "95" in result
    assert "90" in result or "warning" in result.lower() or "high" in result.lower()


@pytest.mark.asyncio
async def test_sequence_uses_real_maximum():
    driver: Any = SimpleNamespace(
        execute_query=AsyncMock(
            return_value=[
                row(
                    schema="public",
                    sequence="seq",
                    table="items",
                    column="id",
                    last_value=9900,
                    start_value=1,
                    min_value=1,
                    max_value=10000,
                    increment=1,
                    cycle=False,
                )
            ]
        )
    )
    result = (await SequenceHealthCalc(driver).sequence_danger_check()).summary
    assert "100" in result
    assert "seq" in result


@pytest.mark.asyncio
async def test_lock_report_identifies_waiter_and_blocker():
    from pgscope.database_health.lock_health_calc import LockHealthCalc

    driver: Any = SimpleNamespace(execute_query=AsyncMock(return_value=[row(waiting_pid=12, blocking_pid=34, wait_seconds=2)]))
    result = (await LockHealthCalc(driver).lock_health_check()).summary
    assert "12" in result and "34" in result


@pytest.mark.asyncio
async def test_replication_timeout_is_not_reported_as_no_replicas():
    from pgscope.security.errors import PublicToolError

    driver: Any = SimpleNamespace(execute_query=AsyncMock(side_effect=PublicToolError("QUERY_TIMEOUT", "timed out", True)))
    with pytest.raises(PublicToolError, match="timed out"):
        await ReplicationCalc(driver)._is_replicating()
