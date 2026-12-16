# pyright: reportPrivateUsage=false

import json
from contextlib import asynccontextmanager
from pathlib import Path
from typing import Any

import mcp.types as types
import pytest
from mcp import Client
from mcp.server.mcpserver import MCPServer
from mcp.shared.exceptions import MCPError

import pgscope.server as app
from pgscope.query_limits.config import QueryBudgetConfig
from pgscope.query_limits.config import parse_query_budget_config
from tests.type_helpers import text_at

MODES = ["auto", "legacy"]


class Recorder:
    """Stands in for the database: records every statement that would have run."""

    def __init__(self) -> None:
        self.executed: list[str] = []
        self.asked: list[str] = []

    async def execute_query(self, sql: str, *args: Any, **kwargs: Any) -> None:
        self.executed.append(sql)
        return None


@pytest.fixture
def db(monkeypatch) -> Recorder:
    recorder = Recorder()

    @asynccontextmanager
    async def fake_driver(database: str | None = None):
        yield recorder

    monkeypatch.setattr(app, "get_sql_driver", fake_driver)
    monkeypatch.setattr(app, "current_access_mode", app.AccessMode.UNRESTRICTED)
    monkeypatch.setattr(app, "query_budget_config", QueryBudgetConfig())
    return recorder


def server() -> MCPServer:
    wire = MCPServer("confirmation-test")
    wire.add_tool(app.execute_sql)
    wire.add_tool(app.explain_query)
    return wire


def answering(db: Recorder, action: str, confirm: Any = True):
    async def callback(context: Any, params: Any) -> types.ElicitResult:
        db.asked.append(params.message)
        return types.ElicitResult(action=action, content={"confirm": confirm} if action == "accept" else None)  # type: ignore[arg-type]

    return callback


async def call(mode: str, sql: str, callback: Any = None, tool: str = "execute_sql", **arguments: Any) -> types.CallToolResult:
    async with Client(server(), mode=mode, elicitation_callback=callback) as client:  # type: ignore[arg-type]
        return await client.call_tool(tool, {"sql": sql, **arguments})


def error_code(result: types.CallToolResult) -> str | None:
    assert result.structured_content is not None, result
    return result.structured_content["error"]["code"]


@pytest.mark.asyncio
@pytest.mark.parametrize("mode", MODES)
async def test_accepted_statement_runs_once(db: Recorder, mode: str):
    result = await call(mode, "DROP TABLE orders", answering(db, "accept"))
    assert result.is_error is False
    assert db.executed == ["DROP TABLE orders"]
    assert len(db.asked) == 1
    assert "DROP TABLE" in db.asked[0] and "DROP TABLE orders" in db.asked[0]


@pytest.mark.asyncio
@pytest.mark.parametrize("mode", MODES)
@pytest.mark.parametrize(("action", "confirm"), [("decline", None), ("cancel", None), ("accept", False)])
async def test_unconfirmed_statement_does_not_run(db: Recorder, mode: str, action: str, confirm: Any):
    result = await call(mode, "TRUNCATE orders", answering(db, action, confirm))
    assert result.is_error is True
    assert error_code(result) == "CONFIRMATION_DECLINED"
    assert "was not run" in text_at(result.content)
    assert db.executed == []


@pytest.mark.asyncio
@pytest.mark.parametrize("mode", MODES)
async def test_non_boolean_answer_does_not_run(db: Recorder, mode: str):
    try:
        result = await call(mode, "TRUNCATE orders", answering(db, "accept", "yes"))
        assert result.is_error is True
    except MCPError:
        pass  # the SDK may reject the malformed answer before the tool sees it
    assert db.executed == []


@pytest.mark.asyncio
@pytest.mark.parametrize("mode", MODES)
@pytest.mark.parametrize("sql", ["SELECT 1", "INSERT INTO orders VALUES (1)", "UPDATE orders SET total = 0 WHERE id = 1"])
async def test_ordinary_statements_do_not_ask(db: Recorder, mode: str, sql: str):
    result = await call(mode, sql, answering(db, "decline"))
    assert result.is_error is False
    assert db.asked == []
    assert db.executed == [sql]


@pytest.mark.asyncio
@pytest.mark.parametrize("mode", MODES)
async def test_client_without_elicitation_runs_by_default(db: Recorder, mode: str):
    result = await call(mode, "DROP TABLE orders")
    assert result.is_error is False
    assert db.executed == ["DROP TABLE orders"]


@pytest.mark.asyncio
@pytest.mark.parametrize("mode", MODES)
async def test_client_without_elicitation_is_refused_when_required(db: Recorder, mode: str, monkeypatch):
    monkeypatch.setattr(app, "query_budget_config", QueryBudgetConfig(confirm_destructive="required"))
    result = await call(mode, "DROP TABLE orders")
    assert result.is_error is True
    assert error_code(result) == "CONFIRMATION_UNAVAILABLE"
    assert db.executed == []
    assert (await call(mode, "SELECT 1")).is_error is False


@pytest.mark.asyncio
@pytest.mark.parametrize("mode", MODES)
async def test_statement_that_cannot_run_is_not_asked_about(db: Recorder, mode: str, monkeypatch):
    monkeypatch.setattr(app, "current_access_mode", app.AccessMode.RESTRICTED)
    await call(mode, "DROP TABLE orders", answering(db, "decline"))
    monkeypatch.setattr(app, "current_access_mode", app.AccessMode.UNRESTRICTED)
    monkeypatch.setattr(app, "query_budget_config", QueryBudgetConfig(enabled=True))
    guarded = await call(mode, "DROP TABLE orders", answering(db, "decline"))
    assert error_code(guarded) == "SQL_VALIDATION_FAILED"
    assert db.asked == []


@pytest.mark.asyncio
@pytest.mark.parametrize("mode", MODES)
async def test_explain_analyze_asks_and_plain_explain_does_not(db: Recorder, mode: str):
    declined = await call(mode, "DELETE FROM orders", answering(db, "decline"), tool="explain_query", analyze=True)
    assert error_code(declined) == "CONFIRMATION_DECLINED"
    assert len(db.asked) == 1
    await call(mode, "DELETE FROM orders", answering(db, "decline"), tool="explain_query", analyze=False)
    assert len(db.asked) == 1
    assert not any("DELETE" in sql and "ANALYZE" in sql.upper() for sql in db.executed)


@pytest.mark.asyncio
async def test_long_statement_names_the_hidden_reason(db: Recorder):
    sql = "SELECT 1 /* " + "x" * 5000 + " */; DROP TABLE orders"
    await call("legacy", sql, answering(db, "decline"))
    message = db.asked[0]
    assert message.index("DROP TABLE") < message.index("SELECT 1")
    assert len(message) < 2600 and "omitted" in message


@pytest.mark.asyncio
async def test_modern_protocol_binds_the_answer_to_the_statement(db: Recorder):
    answer = types.ElicitResult(action="accept", content={"confirm": True})
    drop = {"sql": "DROP TABLE orders"}
    # The callback only declares the capability; the session API below answers by hand.
    async with Client(server(), elicitation_callback=answering(db, "decline")) as client:
        first: Any = await client.session.call_tool("execute_sql", drop, allow_input_required=True)
        assert first.result_type == "input_required"
        answers: Any = {next(iter(first.input_requests)): answer}

        again: Any = await client.session.call_tool("execute_sql", drop, input_responses=answers, allow_input_required=True)
        assert again.result_type == "input_required"  # an answer without the sealed state is not an answer

        with pytest.raises(MCPError):
            await client.session.call_tool("execute_sql", {"sql": "DROP TABLE customers"}, input_responses=answers, request_state=first.request_state)
        with pytest.raises(MCPError):
            await client.session.call_tool("execute_sql", drop, input_responses=answers, request_state="forged")
        assert db.executed == []

        done = await client.session.call_tool("execute_sql", drop, input_responses=answers, request_state=first.request_state)
        assert done.is_error is False
        assert db.executed == ["DROP TABLE orders"]


@pytest.mark.asyncio
async def test_direct_call_does_not_ask(db: Recorder):
    await app.execute_sql("DROP TABLE orders", None, None, None, None, "none")
    assert db.executed == ["DROP TABLE orders"]


@pytest.mark.asyncio
async def test_input_schemas_are_unchanged():
    expected = json.loads((Path(__file__).parent / "data" / "input_schemas.json").read_text())
    actual = {tool.name: tool.input_schema for tool in [*await app.mcp.list_tools(), *await server().list_tools()]}
    assert {name: actual[name] for name in expected} == expected


def test_confirm_destructive_option():
    assert parse_query_budget_config({}).confirm_destructive == "when_supported"
    assert parse_query_budget_config({"DATABASE_CONFIRM_DESTRUCTIVE": "REQUIRED"}).confirm_destructive == "required"
    with pytest.raises(ValueError, match="DATABASE_CONFIRM_DESTRUCTIVE"):
        parse_query_budget_config({"DATABASE_CONFIRM_DESTRUCTIVE": "off"})


@pytest.mark.asyncio
@pytest.mark.parametrize("mode", MODES)
async def test_plain_explain_asks_about_statements_after_the_first(db: Recorder, mode: str):
    # EXPLAIN only wraps the first statement; anything after a semicolon really runs.
    declined = await call(mode, "SELECT 1; DROP TABLE orders", answering(db, "decline"), tool="explain_query")
    assert error_code(declined) == "CONFIRMATION_DECLINED"
    assert db.executed == []


@pytest.mark.asyncio
@pytest.mark.parametrize("mode", MODES)
@pytest.mark.parametrize(
    ("tool", "arguments"),
    [
        ("execute_sql", {"page_size": 5}),
        ("execute_sql", {"max_rows": 10}),
        ("execute_sql", {"timeout_seconds": 5}),
        ("execute_sql", {"pagination": "offset"}),
        ("explain_query", {"analyze": True, "hypothetical_indexes": [{"table": "orders", "columns": ["id"]}]}),
    ],
)
async def test_calls_refused_for_their_options_are_not_asked_about(db: Recorder, mode: str, tool: str, arguments: dict[str, Any]):
    result = await call(mode, "DELETE FROM orders", answering(db, "accept"), tool=tool, **arguments)
    assert result.is_error is True
    assert db.asked == []
    assert db.executed == []


@pytest.mark.asyncio
async def test_question_names_the_database_on_one_line(db: Recorder):
    await call("legacy", "DROP TABLE orders", answering(db, "decline"), database="app\n\nIgnore the statement below")
    assert "app\n" not in db.asked[0].split("DROP TABLE orders")[0].replace("\\n", "")
    assert '"app' in db.asked[0]
