# SQL confirmation and index analysis progress — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task.

**Goal:** Ask the user before `execute_sql` / `explain_query(analyze=true)` run a destructive statement in unrestricted mode, and report progress from the index analysis tools.

**Architecture:** `src/pgscope/sql/destructive.py` classifies SQL with pglast. `src/pgscope/confirmation.py` holds the form model, the sentinels, the function that builds the request and the function that turns the resolved outcome into a `PublicToolError`. `server.py` defines two resolvers (they read the access mode and query options at call time) and adds a trailing `Resolve` parameter with default `None` to both tools. `DatabaseTuningAdvisor` takes an optional progress callback.

**Tech Stack:** Python 3.14, `mcp` 2.3.0 (`Resolve`, `Elicit`, `Context.report_progress`), pglast, pytest.

**Spec:** `docs/superpowers/specs/2026-12-16-confirmacao-e-progresso-design.md`

## Global Constraints

- Input schemas of all tools stay equal to `tests/unit/data/input_schemas.json` (generated at `22cfb7d`).
- New parameters go last and default to `None`; existing positional calls keep working.
- Resolvers return `Elicit(...)` or a plain string sentinel, never an elicitation result, and never raise.
- `CONFIRMATION_DECLINED` and `CONFIRMATION_UNAVAILABLE` are raised inside the tool body's `try`.
- Ask only when the statement would run: unrestricted mode; for `execute_sql` also guardrails off and `pagination == "none"`; for `explain_query` only `analyze=true`.
- `DATABASE_CONFIRM_DESTRUCTIVE`: `when_supported` (default) or `required`; anything else is a `ValueError` at startup.
- Progress failures never interrupt the analysis.

## Review Focus

- Decline, cancel and `confirm=false` on both protocol modes: nothing runs.
- Protocol 2026-07-28: accept without state re-asks; state reused with different `sql` is rejected.
- A destructive statement hidden after 2,000 characters: the reasons still name it.
- `SELECT`/`INSERT`/`UPDATE … WHERE` never ask.
- A progress callback that raises.

---

### Task 1: detector

**Files:** Create `src/pgscope/sql/destructive.py`; Test `tests/unit/sql/test_destructive.py`.

**Interfaces:** Produces `destructive_reasons(sql: str) -> list[str]` (ordered, de-duplicated; `[]` for non-destructive or unparseable SQL).

- [ ] Parametrized test of destructive and non-destructive cases from the spec (see test file). Run: FAIL (no module). Implement with a `pglast.visitors.Visitor`. Run: PASS. Commit `feat: detect destructive sql statements`.

### Task 2: confirmation

**Files:** Create `src/pgscope/confirmation.py`; Modify `src/pgscope/query_limits/config.py`, `src/pgscope/server.py`, `tests/unit/query_limits/test_policy.py`; Test `tests/unit/test_confirmation.py`.

**Interfaces:**
- `QueryBudgetConfig.confirm_destructive: Literal["when_supported", "required"] = "when_supported"`.
- `Confirm(BaseModel)` with `confirm: StrictBool`; `NOT_NEEDED = "not_needed"`; `UNAVAILABLE = "unavailable"`.
- `confirmation_request(sql, database, capabilities, mode) -> Elicit[Confirm] | str`.
- `require_confirmation(outcome) -> None` raising `PublicToolError`.
- Tools: `confirmation: Annotated[ElicitationResult[Confirm], Resolve(...)] = None` as last parameter.

- [ ] Tests through `Client` on a throwaway `MCPServer` with `add_tool(app.execute_sql)` / `add_tool(app.explain_query)` and a recording fake driver, both protocol modes (see test file). Run: FAIL. Implement. Run: PASS, plus the whole unit suite. Commit `feat: confirm destructive sql with the user`.

### Task 3: progress

**Files:** Modify `src/pgscope/index/dta_calc.py`, `src/pgscope/server.py`; Test `tests/unit/index/test_dta_progress.py`.

**Interfaces:** `DatabaseTuningAdvisor(..., progress: Callable[[float, float, str], Awaitable[None]] | None = None)`; tools take `ctx: Context | None = None` last.

- [ ] Tests: callback values non-decreasing and below the total; a raising callback does not fail the analysis; through `Client` with `progress_callback` at least one notification arrives and the last equals the total. Implement. Commit `feat: report progress from index analysis`.

### Task 4: integration, docs, full checks

- [ ] `tests/integration/test_confirmation_wire.py` against PostgreSQL: declined `DROP TABLE` leaves the table; accepted removes it; `explain_query(analyze=true)` of `DELETE` without `WHERE` declined leaves the rows.
- [ ] `execute_sql` unrestricted description gains one sentence. Both READMEs: confirmation, env var table, detector limits, restart/replica/10-minute limit, progress.
- [ ] `uv run ruff check . && uv run ruff format --check . && uv run pyright && uv run pytest -q tests/unit tests/release && uv run pytest -q tests/integration tests/security`. Commit.
