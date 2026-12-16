# pyright: reportPrivateUsage=false

import time
from contextlib import asynccontextmanager
from typing import Any
from unittest.mock import MagicMock

import pytest
from mcp import Client
from mcp.server.mcpserver import MCPServer

import pgscope.server as app
from pgscope.index.dta_calc import DatabaseTuningAdvisor


def advisor(progress: Any, elapsed: float = 0.0, budget: int = 30) -> DatabaseTuningAdvisor:
    dta = DatabaseTuningAdvisor(MagicMock(), max_runtime_seconds=budget, progress=progress)
    dta._analysis_start_time = time.time() - elapsed
    return dta


@pytest.mark.asyncio
async def test_progress_is_elapsed_time_over_the_budget():
    seen: list[tuple[float, float | None, str]] = []

    async def record(progress: float, total: float | None, message: str) -> None:
        seen.append((progress, total, message))

    dta = advisor(record, elapsed=10)
    await dta._report("Generating candidates")
    dta._analysis_start_time = time.time() - 5  # the clock going backwards must not lower the value
    await dta._report("Round 1")
    dta._analysis_start_time = time.time() - 500  # past the budget stays below the total
    await dta._report("Round 2")

    values = [progress for progress, _, _ in seen]
    assert values == sorted(values)
    assert 9.5 < values[0] < 11 and values[-1] < 30
    assert [(total, message) for _, total, message in seen] == [(30, "Generating candidates"), (30, "Round 1"), (30, "Round 2")]


@pytest.mark.asyncio
async def test_failing_progress_callback_does_not_stop_the_analysis():
    async def broken(progress: float, total: float | None, message: str) -> None:
        raise RuntimeError("client went away")

    await advisor(broken)._report("Generating candidates")
    await advisor(None)._report("Generating candidates")


@pytest.mark.asyncio
@pytest.mark.parametrize("mode", ["auto", "legacy"])
async def test_index_tools_report_progress_to_the_client(monkeypatch, mode: str):
    class FakePresentation:
        def __init__(self, sql_driver: Any, index_tuning: Any) -> None:
            self.index_tuning = index_tuning

        async def analyze_workload(self, **kwargs: Any) -> str:
            await self.index_tuning._report("Evaluating 3 candidates")
            return "no recommendations"

        async def analyze_queries(self, **kwargs: Any) -> str:
            return await self.analyze_workload()

    @asynccontextmanager
    async def fake_session(*args: Any, **kwargs: Any):
        yield MagicMock()

    monkeypatch.setattr(app, "TextPresentation", FakePresentation)
    monkeypatch.setattr(app, "database_session", fake_session)
    monkeypatch.setattr(app, "current_access_mode", app.AccessMode.UNRESTRICTED)
    wire = MCPServer("progress-test")
    wire.add_tool(app.analyze_workload_indexes)
    wire.add_tool(app.analyze_query_indexes)

    for tool, arguments in (("analyze_workload_indexes", {}), ("analyze_query_indexes", {"queries": ["SELECT 1"]})):
        seen: list[tuple[float, float | None, str | None]] = []

        async def record(progress: float, total: float | None, message: str | None, seen: Any = seen) -> None:
            seen.append((progress, total, message))

        async with Client(wire, mode=mode) as client:  # type: ignore[arg-type]
            result = await client.call_tool(tool, arguments, progress_callback=record)
            quiet = await client.call_tool(tool, arguments)
        assert result.is_error is False and quiet.is_error is False
        assert seen[0][2] == "Evaluating 3 candidates"
        assert seen[-1][0] == seen[-1][1] == 30


@pytest.mark.asyncio
async def test_index_tools_still_work_when_called_directly(monkeypatch):
    @asynccontextmanager
    async def fake_session(*args: Any, **kwargs: Any):
        yield MagicMock()

    class FakePresentation:
        def __init__(self, sql_driver: Any, index_tuning: Any) -> None:
            pass

        async def analyze_workload(self, **kwargs: Any) -> str:
            return "ok"

    monkeypatch.setattr(app, "TextPresentation", FakePresentation)
    monkeypatch.setattr(app, "database_session", fake_session)
    assert "ok" in str(await app.analyze_workload_indexes())
