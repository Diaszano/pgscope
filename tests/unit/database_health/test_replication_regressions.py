from types import SimpleNamespace
from typing import Any
from unittest.mock import AsyncMock

import pytest

from pgscope.database_health.replication_calc import ReplicationCalc


@pytest.mark.asyncio
async def test_replica_with_unavailable_replay_timestamp_reports_health():
    def row(**values):
        return SimpleNamespace(cells=values)

    driver: Any = SimpleNamespace(
        execute_query=AsyncMock(
            side_effect=[
                [row(pg_is_in_recovery=True)],
                [row(server_version_num=160000)],
                [row(replication_lag=None)],
                [],
                [],
                [row(status="streaming")],
            ]
        )
    )

    report = (await ReplicationCalc(driver).replication_health_check()).summary
    assert "streaming" in report
    assert "Replication lag:" not in report
