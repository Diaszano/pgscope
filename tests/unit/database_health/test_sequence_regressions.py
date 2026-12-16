from types import SimpleNamespace
from typing import Any
from unittest.mock import AsyncMock

import pytest

from pgscope.database_health.sequence_health_calc import SequenceHealthCalc


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("start", "minimum", "maximum", "increment"),
    [(99, 1, 100, 10), (2, 1, 100, -10)],
)
async def test_last_available_value_is_reported_exhausted(start, minimum, maximum, increment):
    values = dict(
        schema="public",
        sequence="seq",
        table="items",
        column="id",
        last_value=start,
        start_value=start,
        min_value=minimum,
        max_value=maximum,
        increment=increment,
        cycle=False,
    )
    driver: Any = SimpleNamespace(execute_query=AsyncMock(return_value=[SimpleNamespace(cells=values)]))
    result = (await SequenceHealthCalc(driver).sequence_danger_check()).summary
    assert "100.0% used" in result
    assert "0 advances remaining" in result


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("start", "minimum", "maximum", "increment", "last"),
    [(90, 1, 100, 1, 2), (10, 1, 100, -1, 98)],
)
async def test_value_before_start_in_sequence_direction_is_healthy(start, minimum, maximum, increment, last):
    values = dict(
        schema="public",
        sequence="seq",
        table="items",
        column="id",
        last_value=last,
        start_value=start,
        min_value=minimum,
        max_value=maximum,
        increment=increment,
        cycle=False,
    )
    driver: Any = SimpleNamespace(execute_query=AsyncMock(return_value=[SimpleNamespace(cells=values)]))
    result = (await SequenceHealthCalc(driver).sequence_danger_check()).summary
    assert result == "All sequences have healthy usage levels."
