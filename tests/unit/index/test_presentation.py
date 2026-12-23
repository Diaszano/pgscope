# pyright: reportPrivateUsage=false
from unittest.mock import AsyncMock
from unittest.mock import MagicMock
from unittest.mock import patch

import pytest

from pgscope.index.dta_calc import DatabaseTuningAdvisor
from pgscope.index.presentation import TextPresentation

pytestmark = pytest.mark.asyncio

QUERY = "SELECT * FROM users WHERE a = 1"
STATUS = "pgscope.index.index_opt_base.check_hypopg_installation_status"


@pytest.fixture
def presentation():
    driver = MagicMock()
    driver.execute_query = AsyncMock(return_value=[MagicMock(cells={"analyzed_at": "2024-01-01"})])
    advisor = DatabaseTuningAdvisor(driver)
    advisor.get_explain_plan_with_indexes = AsyncMock(return_value={"Plan": {"Total Cost": 1.0}})
    advisor._generate_recommendations = AsyncMock(return_value=(set(), 1.0))
    with patch(STATUS, AsyncMock(return_value=(True, ""))):
        yield TextPresentation(driver, advisor)


async def test_trace_is_off_by_default(presentation, monkeypatch):
    monkeypatch.delenv("PGSCOPE_INCLUDE_LANGFUSE_TRACE", raising=False)
    assert await presentation.analyze_queries([QUERY]) == {"recommendations": "No index recommendations found."}
    monkeypatch.setenv("PGSCOPE_INCLUDE_LANGFUSE_TRACE", "true")
    assert "_langfuse_trace" in await presentation.analyze_queries([QUERY])


async def test_analysis_failure_propagates(presentation):
    advisor = presentation.index_tuning
    advisor._generate_recommendations = AsyncMock(side_effect=RuntimeError("private detail"))
    with pytest.raises(RuntimeError, match="private detail"):
        await presentation.analyze_queries([QUERY])
    # The hypothetical indexes are still cleaned up
    assert advisor.sql_driver.execute_query.call_args.args[0] == "SELECT hypopg_reset();"


async def test_missing_hypopg_is_still_guidance(presentation, monkeypatch):
    monkeypatch.delenv("PGSCOPE_INCLUDE_LANGFUSE_TRACE", raising=False)
    with patch(STATUS, AsyncMock(return_value=(False, "Install hypopg first."))):
        assert await presentation.analyze_queries([QUERY]) == {"error": "Install hypopg first."}
