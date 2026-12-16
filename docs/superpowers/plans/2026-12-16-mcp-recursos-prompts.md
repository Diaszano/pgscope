# MCP catalog resources, prompts and cache hints — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task.

**Goal:** Expose the catalog as MCP resources with completion, add three investigation prompts and cache hints, without changing any existing tool.

**Architecture:** A new module `src/pgscope/mcp_catalog.py` exposes `register_catalog(mcp, *, inspection, list_databases)`; both arguments are zero-argument callables resolved at call time. `server.py` extracts `list_database_rows()` from the `list_databases` tool, passes `cache_hints` to `MCPServer` and calls `register_catalog`.

**Tech Stack:** Python 3.14, `mcp` 2.3.0 (`MCPServer`, `Client`), pytest.

**Spec:** `docs/superpowers/specs/2026-12-16-mcp-recursos-prompts-design.md`

## Global Constraints

- No tool changes name, description, input or output: `tests/unit/data/tool_contract.json` (generated at `22cfb7d`) must equal the live tool list.
- No new SQL. Resources call `DatabaseInspectionService` only.
- Resource errors: catch everything, `log_public_error`, raise `MCPError(INTERNAL_ERROR, public.message, {"code", "retryable"})`.
- Completion never raises; at most 100 values.
- Prompt text cites tool names and health types only in backticks, and only existing ones.
- Both READMEs change together.

## Review Focus

- A database excluded by the filters read through a resource: must fail with the public "not available" message.
- Identifiers with uppercase, spaces or dots in a URI: must reach the service decoded.
- Empty URI segment: public error, not an empty result.
- Completion while discovery is down: empty list, no error.
- Legacy protocol client: resources and prompts work, cache fields absent.

---

### Task 1: `list_database_rows` and the tool contract

**Files:** Modify `src/pgscope/server.py`; Test `tests/unit/test_mcp_catalog.py`; data `tests/unit/data/tool_contract.json`.

**Interfaces:** Produces `async def list_database_rows(refresh: bool = False) -> list[dict[str, Any]]` in `pgscope.server`; the `list_databases` tool calls it.

- [ ] Test `test_tool_contract_is_unchanged`: dump `app.mcp.list_tools()` with `model_dump(mode="json", by_alias=True, exclude_none=True)` and compare with the JSON file. Run: passes already (it is the guard).
- [ ] Test `test_list_database_rows_legacy`: with `database_config` for `postgresql://u:p@h/appdb`, rows equal `[{"name": "appdb", "is_default": True, "connection_state": ..., "catalog_stale": False}]`. Run: FAIL (no attribute).
- [ ] Extract the helper; tool body becomes `format_text_response(json.dumps(await list_database_rows(refresh)))`. Run: PASS, plus `tests/unit/test_multidb_server.py`.
- [ ] Commit `refactor: extract database rows helper`.

### Task 2: resources

**Files:** Create `src/pgscope/mcp_catalog.py`; Test `tests/unit/test_mcp_catalog.py`.

**Interfaces:** Produces `register_catalog(mcp: MCPServer, *, inspection: Callable[[], DatabaseInspectionService], list_databases: Callable[[], Awaitable[list[dict[str, Any]]]]) -> None` and `OBJECT_TYPES = ("table", "view", "sequence")`.

Tests use a throwaway `MCPServer`, a fake inspection object recording calls, and `Client(server)`:

- [ ] `pgscope://databases` returns the rows as JSON, mime `application/json`; listed in `list_resources`; three templates in `list_resource_templates`.
- [ ] `pgscope://app/schemas`, `pgscope://app/public/table`, `pgscope://app/public/table/orders` return `json.loads(text) ==` the fake's return value and call it with `(…, database="app")`.
- [ ] `pgscope://My%20Db/Sales.EU/view` reaches the fake as `"My Db"`, `"Sales.EU"`.
- [ ] `object_type` `extension` or `bogus`, and an empty `name`, raise `MCPError` whose message is the public message and `data["code"] == "INVALID_OBJECT_TYPE"` / `"INVALID_ARGUMENT"`; the fake is not called.
- [ ] A fake raising `RuntimeError("password=secret")` gives message `"The operation failed."`, and "secret" appears neither in the error nor in `caplog`.
- [ ] Implement, run, commit `feat: expose the catalog as mcp resources`.

### Task 3: completion

- [ ] Tests through `client.complete(...)`: `database` from rows (null names dropped), prefix filter ignoring case; `schema` needs `database` in context; `object_type` fixed; `name` needs the three earlier arguments; 150 candidates give 100 values, `total == 150`, `has_more is True`; a raising fake or raising `list_databases` gives `[]`; prompt reference with `database` completes, with `sql` gives `[]`.
- [ ] Implement one `@mcp.completion()` handler in `register_catalog`. Commit `feat: complete catalog resource arguments`.

### Task 4: prompts

- [ ] Tests: `list_prompts` names are `health_review`, `diagnose_slow_database`, `tune_query`; `sql` required, `database` optional; `get_prompt` returns one user message; with `database="app"` the text contains `"app"`, without it the word `database=` is absent; `tune_query` text contains the SQL; every backticked token in every prompt is in `{tool names} | {HealthType values}` (tool names from `app.mcp.list_tools()` plus `execute_sql`).
- [ ] Implement three `@mcp.prompt` functions returning `str`. Commit `feat: add investigation prompts`.

### Task 5: wiring, cache hints, wire test, docs

**Files:** Modify `src/pgscope/server.py`, `README.md`, `README.pt-BR.md` (or the repo's pt-BR README); Test `tests/integration/test_mcp_catalog_wire.py`.

- [ ] Integration tests against `multidb_postgres` using `Client(app.mcp)`: read `pgscope://app_development/public/table/<development marker table>` and find its columns; reading the excluded database fails with "The requested database is not available."; `complete` for `schema` returns `public`; `list_resources()` has `ttl_ms == 300_000`, `cache_scope == "public"`; `read_resource` has `60_000` / `"private"`; with `Client(app.mcp, mode="legacy")` a read works and `ttl_ms` is not in `model_fields_set`.
- [ ] `MCPServer("pgscope", cache_hints={...})` and `register_catalog(mcp, inspection=lambda: database_inspection_service(), list_databases=lambda: list_database_rows())` after `database_inspection_service` is defined.
- [ ] READMEs: one section with the four URIs, the three prompts, and the three limits from the spec (dbname required in single-database mode, rare identifiers refused, database in host position).
- [ ] Full checks: `uv run ruff check . && uv run ruff format --check . && uv run pyright && uv run pytest -q tests/unit tests/release && uv run pytest -q tests/integration tests/security`. Commit `feat: wire catalog resources, prompts and cache hints`.
