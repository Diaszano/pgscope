# Contrato estruturado para os diagnósticos de saúde — plano de implementação

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `analyze_db_health` passa a devolver achados tipados em `structuredContent`, com `outputSchema` publicado, mantendo o texto em `content` idêntico ao de hoje.

**Architecture:** Um módulo novo define `HealthFinding`/`HealthReport` (pydantic) e a renderização de texto. Cada cálculo em `database_health/` troca o retorno `str` por `HealthFinding`, cujo `summary` é a string de hoje. `DatabaseHealthTool.health` devolve `HealthReport`; o endpoint MCP devolve `CallToolResult` com o texto renderizado e o relatório serializado.

**Tech Stack:** Python 3.14, `mcp` 2.3.0 (`MCPServer`), pydantic (já vem com `mcp`), psycopg 3, pytest, Ruff. Nenhuma dependência nova.

**Spec:** `docs/superpowers/specs/2026-12-16-contrato-estruturado-saude-design.md`

## Global Constraints

- Texto em `content` igual ao atual, byte a byte. Nenhuma frase, limiar ou consulta SQL muda.
- `status` ∈ `"ok" | "warning" | "unavailable"`. Só reflete julgamentos que o código já faz.
- Valores em `metrics` e `items` são `bool | int | float | str | None`; nunca texto de exibição (`"95.8%"`) nem `Decimal`.
- `items` tem no máximo 100 entradas por achado; acima disso corta e marca `truncated=True`. O `summary` não é cortado.
- Falha operacional de uma verificação continua falhando a chamada inteira (`format_exception_response` não muda).
- Matriz PostgreSQL 12, 15, 16, 17 e 18.
- Commits em Conventional Commits, em inglês, sem trailer de atribuição de IA. O corpo termina com `Ref: <CHAVE-DO-CARD>`; a chave precisa ser pedida ao dono do projeto antes do primeiro commit.

## Review Focus

1. Verificação com mais de 100 objetos afetados: `items` com 100, `truncated=True`, `metrics["count"]` com o total real e `summary` completo. → Tarefa 1.
2. Colunas `numeric` chegam do psycopg como `Decimal`: precisam sair como número JSON, não string. → Tarefa 1.
3. `health_type="index, index,vacuum"` (repetido e com espaços): cada achado aparece uma vez, na ordem fixa. → Tarefa 5.
4. Cliente que valida `structuredContent` contra o `outputSchema`: o relatório de `all` contra um PostgreSQL real precisa validar. → Tarefa 5.
5. Achados `unavailable` e `warning` no mesmo relatório: o estado geral é `warning`. → Tarefa 1.

---

### Task 1: Tipos do achado e renderização

**Files:**
- Create: `src/pgscope/database_health/findings.py`
- Test: `tests/unit/database_health/test_findings.py`

**Interfaces:**
- Produces:
  - `Status = Literal["ok", "warning", "unavailable"]`, `Scope = Literal["database", "instance"]`, `Scalar = bool | int | float | str | None`
  - `class HealthFinding(BaseModel)`: `check: str`, `health_type: str`, `scope: Scope`, `status: Status`, `summary: str`, `metrics: dict[str, Scalar] = {}`, `items: list[dict[str, Scalar]] = []`, `truncated: bool = False`
  - `class HealthReport(BaseModel)`: `database: str`, `status: Status`, `findings: list[HealthFinding]`; método `to_text() -> str`
  - `make_finding(check: str, status: Status, summary: str, *, metrics: Mapping[str, Any] | None = None, items: Sequence[Mapping[str, Any]] = (), truncated: bool = False) -> HealthFinding`
  - `build_report(database: str, findings: list[HealthFinding]) -> HealthReport`
  - `MAX_ITEMS = 100`

- [ ] **Step 1: Escrever os testes que falham**

```python
from decimal import Decimal
from pgscope.database_health.findings import MAX_ITEMS, build_report, make_finding


def test_make_finding_fills_type_and_scope_from_check():
    f = make_finding("connection.usage", "ok", "s")
    assert (f.health_type, f.scope) == ("connection", "instance")
    assert make_finding("index.bloat", "ok", "s").scope == "database"


def test_items_are_capped_and_count_stays_real():
    f = make_finding("index.unused", "warning", "long text", metrics={"count": 250}, items=[{"index": f"i{n}"} for n in range(250)])
    assert len(f.items) == MAX_ITEMS and f.truncated is True
    assert f.metrics["count"] == 250 and f.summary == "long text"


def test_decimal_becomes_json_number():
    f = make_finding("buffer.index_hit_rate", "ok", "s", metrics={"hit_rate_percent": Decimal("99.5")}, items=[{"n": Decimal("3")}])
    dumped = f.model_dump(mode="json")
    assert dumped["metrics"]["hit_rate_percent"] == 99.5 and dumped["items"][0]["n"] == 3


def test_report_status_is_worst_finding():
    r = build_report(
        "db",
        [
            make_finding("buffer.index_hit_rate", "unavailable", "a"),
            make_finding("locks.blocking", "warning", "b"),
            make_finding("index.invalid", "ok", "c"),
        ],
    )
    assert r.status == "warning"
    assert (
        build_report("db", [make_finding("index.invalid", "ok", "c"), make_finding("buffer.index_hit_rate", "unavailable", "a")]).status
        == "unavailable"
    )


def test_to_text_matches_current_format():
    r = build_report("app", [make_finding("index.invalid", "ok", "No invalid indexes found."), make_finding("replication.status", "ok", "r")])
    assert r.to_text() == "Invalid index check: [database-scoped: app] No invalid indexes found.\nReplication health: [instance-wide] r\n"


def test_empty_report_text():
    assert build_report("app", []).to_text() == "No health checks were performed."


def test_unknown_check_is_rejected():
    import pytest

    with pytest.raises(KeyError):
        make_finding("nope.nope", "ok", "s")
```

- [ ] **Step 2:** `uv run pytest -q tests/unit/database_health/test_findings.py` → FAIL (módulo inexistente).

- [ ] **Step 3: Implementar `findings.py`.** Uma tabela única decide rótulo, tipo e escopo por `check`:

| `check` | Rótulo | Escopo |
|---|---|---|
| `index.invalid` | Invalid index check | database |
| `index.duplicate` | Duplicate index check | database |
| `index.bloat` | Index bloat | database |
| `index.unused` | Unused index check | database |
| `connection.usage` | Connection health | instance |
| `vacuum.wraparound` | Vacuum health | database |
| `sequence.capacity` | Sequence health | database |
| `replication.status` | Replication health | instance |
| `buffer.index_hit_rate` | Buffer health for indexes | database |
| `buffer.table_hit_rate` | Buffer health for tables | database |
| `locks.blocking` | Lock health | database |
| `constraint.invalid` | Constraint health | database |

`health_type` é o trecho antes do ponto. `make_finding` converte `Decimal` em `int` quando inteiro e em `float` caso contrário, e corta `items` em `MAX_ITEMS`. `to_text` emite `f"{rótulo}: {prefixo}{summary}\n"` por achado, com prefixo `"[database-scoped: {database}] "` ou `"[instance-wide] "`. Ordem de gravidade: `warning` > `unavailable` > `ok`.

- [ ] **Step 4:** repetir o comando do Step 2 → PASS.
- [ ] **Step 5:** commit `feat: add typed health findings and text rendering`.

---

### Task 2: Índices devolvem achados

**Files:**
- Modify: `src/pgscope/database_health/index_health_calc.py` (`invalid_index_check`, `duplicate_index_check`, `index_bloat`, `unused_indexes`)
- Modify: `src/pgscope/database_health/database_health.py` (bloco `HealthType.INDEX`: ler `.summary`)
- Test: `tests/unit/database_health/test_structured_findings.py` (novo)

**Interfaces:**
- Consumes: `make_finding` (Tarefa 1).
- Produces: os quatro métodos com retorno `HealthFinding`.

| Método | `check` | `metrics` | chaves de `items` | `warning` quando |
|---|---|---|---|---|
| `invalid_index_check` | `index.invalid` | `count` | `index`, `table` | há índice inválido |
| `duplicate_index_check` | `index.duplicate` | `count` | `index`, `table`, `covered_by` | há duplicado |
| `index_bloat` | `index.bloat` | `count`, `min_size_bytes` | `index`, `table`, `bloat_bytes`, `total_bytes` | há índice inchado |
| `unused_indexes` | `index.unused` | `count`, `max_scans` | `index`, `table`, `index_scans`, `size_bytes` | sobra item depois do filtro de chave primária |

- [ ] **Step 1: Testes que falham.** Usar o driver falso e o helper `row(**values)` de `tests/unit/database_health/test_review_improvements.py`. Um teste por método com caso saudável (`status == "ok"`, `items == []`, `summary` igual à frase atual, por exemplo `"No invalid indexes found."`) e um problemático que fixa as chaves e os valores numéricos de `items`. Para `unused_indexes`, um caso em que todas as linhas são chave primária: `status == "ok"`, `items == []` e `summary` igual ao que o método devolve hoje para essa entrada.
- [ ] **Step 2:** `uv run pytest -q tests/unit/database_health/test_structured_findings.py` → FAIL (`str` não tem `.status`).
- [ ] **Step 3: Converter os quatro métodos.** A string que hoje é retornada vai para `summary`; as variáveis locais que a alimentam vão para `metrics`/`items` em bytes e contagens cruas. Em `database_health.py`, acrescentar `.summary` às quatro chamadas para o relatório em texto continuar igual.
- [ ] **Step 4:** `uv run pytest -q tests/unit/database_health` → PASS, incluindo os testes antigos sem alteração.
- [ ] **Step 5:** commit `refactor: return typed findings from index health checks`.

---

### Task 3: Conexões, vacuum, buffer, constraints e locks devolvem achados

**Files:**
- Modify: `connection_health_calc.py`, `vacuum_health_calc.py`, `buffer_health_calc.py`, `constraint_health_calc.py`, `lock_health_calc.py` (todos em `src/pgscope/database_health/`)
- Modify: `src/pgscope/database_health/database_health.py` (ler `.summary` nesses blocos)
- Modify: `tests/unit/database_health/test_review_improvements.py` (asserções sobre o retorno direto passam a ler `.summary`)
- Test: `tests/unit/database_health/test_structured_findings.py`

**Interfaces:**
- Consumes: `make_finding`.
- Produces: retorno `HealthFinding` em:

| Método | `check` | `metrics` | chaves de `items` | Estado |
|---|---|---|---|---|
| `connection_health_check` | `connection.usage` | `clients`, `capacity`, `percent`, `idle_in_transaction`, `threshold_percent` (90), `max_idle_in_transaction` | — | `warning` se `high` ou idle acima do máximo |
| `transaction_id_danger_check` | `vacuum.wraparound` | `count`, `threshold` | `schema`, `table`, `transactions_left` | `warning` se há tabela abaixo do limiar |
| `index_hit_rate` | `buffer.index_hit_rate` | `hit_rate_percent`, `threshold_percent` | — | `unavailable` sem estatísticas; `warning` abaixo do limiar |
| `table_hit_rate` | `buffer.table_hit_rate` | idem | — | idem |
| `invalid_constraints_check` | `constraint.invalid` | `count` | `name`, `schema`, `table`, `referenced_schema`, `referenced_table` | `warning` se há constraint inválida |
| `lock_health_check` | `locks.blocking` | `count` | `waiting_pid`, `blocking_pid`, `wait_seconds` (ou `None`) | `warning` se há par; `truncated=True` quando vêm 21 linhas |

- [ ] **Step 1: Testes que falham.** Um saudável e um problemático por método. Fixar: conexões com `total=91, idle=2, capacity=95` → `metrics["percent"] == pytest.approx(95.79, abs=0.01)`, `status == "warning"`; buffer sem linhas → `status == "unavailable"` e `summary == "No index cache statistics available."`; locks com 21 linhas → 20 `items`, `truncated is True`, `summary` terminando em `"Additional blocking pairs omitted."`; lock sem `waitstart` → `wait_seconds is None`.
- [ ] **Step 2:** rodar o arquivo de teste → FAIL.
- [ ] **Step 3: Converter os seis métodos** e as chamadas em `database_health.py`. `idle_connections_check`, `total_connections_check` e os `_get_*` de `connection_health_calc.py` ficam como estão.
- [ ] **Step 4:** `uv run pytest -q tests/unit/database_health` → PASS.
- [ ] **Step 5:** commit `refactor: return typed findings from instance and table health checks`.

---

### Task 4: Sequences e replicação devolvem achados

**Files:**
- Modify: `src/pgscope/database_health/sequence_health_calc.py` (`sequence_danger_check`)
- Modify: `src/pgscope/database_health/replication_calc.py` (`replication_health_check` e os três `except InsufficientPrivilege`)
- Modify: `src/pgscope/database_health/database_health.py` (ler `.summary`)
- Modify: `tests/unit/database_health/test_sequence_regressions.py`, `test_replication_regressions.py`, `test_review_improvements.py` (ler `.summary`)
- Test: `tests/unit/database_health/test_structured_findings.py`

**Interfaces:**
- Consumes: `make_finding`.
- Produces:
  - `sequence_danger_check() -> HealthFinding`, `check="sequence.capacity"`, `metrics`: `count`, `threshold_percent`; `items`: `schema`, `sequence`, `table`, `column`, `percent_used` (`float | None`), `advances_remaining` (`int | None`). Entram em `items` as sequences acima do limiar e as de valor ilegível (com os dois últimos campos `None`).
  - `replication_health_check() -> HealthFinding`, `check="replication.status"`, `metrics`: `is_replica`, `lag_seconds` (`float | None`), `active_slots`, `inactive_slots`; `items`: `slot_name`, `database`, `active`.

- [ ] **Step 1: Testes que falham.**
  - Sequence acima do limiar + outra ilegível → `status == "warning"`.
  - Só sequence ilegível → `status == "unavailable"`.
  - Nenhuma sequence, ou todas saudáveis → `status == "ok"`.
  - Primária com um slot inativo → `status == "warning"`, `metrics["inactive_slots"] == 1`.
  - Réplica em streaming sem slots → `status == "ok"`, `metrics["is_replica"] is True`.
  - Qualquer consulta de replicação levantando `InsufficientPrivilege` → `status == "unavailable"` e `summary` igual ao texto de hoje para esse caso.
  - Lag de 300 s sem slot inativo → `status == "ok"` (não há limiar de lag neste projeto).
- [ ] **Step 2:** rodar → FAIL.
- [ ] **Step 3: Converter.** Em `ReplicationCalc`, cada `except InsufficientPrivilege` marca `self._privilege_limited = True` (inicializado `False` no construtor) além de devolver o valor padrão de hoje; `replication_health_check` usa a marca para decidir `unavailable`. Precedência: `unavailable` (privilégio) > `warning` (slot inativo) > `ok`.
- [ ] **Step 4:** `uv run pytest -q tests/unit/database_health` → PASS.
- [ ] **Step 5:** commit `refactor: return typed findings from sequence and replication checks`.

---

### Task 5: Relatório estruturado no limite MCP

**Files:**
- Modify: `src/pgscope/database_health/database_health.py` (`DatabaseHealthTool.health`)
- Modify: `src/pgscope/database_health/__init__.py` (exportar `HealthFinding`, `HealthReport`)
- Modify: `src/pgscope/server.py` (`analyze_db_health`: descrição, anotação de retorno, corpo)
- Modify: `tests/unit/test_multidb_server.py` (linhas ~700–795), `tests/unit/database_health/test_database_health_tool.py`, `tests/unit/test_application_services.py`, `tests/release/test_smoke.py` se depender do retorno `str`
- Modify: `tests/integration/test_mcp_result_wire.py`
- Modify: `README.md`, `README.pt-BR.md` (linha de `analyze_db_health` na tabela de ferramentas)

**Interfaces:**
- Consumes: `HealthFinding`, `HealthReport`, `build_report` (Tarefa 1); métodos convertidos (Tarefas 2–4).
- Produces:
  - `DatabaseHealthTool.health(health_type: str) -> HealthReport`
  - `analyze_db_health(...) -> Annotated[types.CallToolResult, HealthReport]`

- [ ] **Step 1: Testes que falham.**
  - `test_database_health_tool.py`: trocar `isinstance(result, str)` por `isinstance(result, HealthReport)` e aplicar as asserções de texto existentes a `result.to_text()`. Acrescentar: `{f.check for f in result.findings}` contém os 12 identificadores da Tarefa 1; o achado `index.duplicate` tem um item com `index == "idx_orders_customer_dup"`.
  - `test_multidb_server.py`: mocks de `health` devolvem `build_report("x", [])`; mocks de cálculo devolvem `make_finding(<check>, "ok", "r")`; asserções de texto passam a usar `(await tool.health(...)).to_text()`.
  - Novo teste unitário: `health("index, index,vacuum")` devolve cada `check` uma vez, índices antes de vacuum.
  - `test_mcp_result_wire.py`: registrar `analyze_db_health` no servidor de teste; `tools/list` traz `outputSchema` com `database`, `status` e `findings` em `properties`; a chamada com `health_type="all"` devolve `is_error is False`, texto começando em `"Invalid index check: [database-scoped: "`, e `structured_content` que valida com `HealthReport.model_validate`. Uma chamada com `health_type="nope"` continua `is_error is True` com código `INVALID_HEALTH_TYPE`.
- [ ] **Step 2:** `uv run pytest -q tests/unit/database_health tests/unit/test_multidb_server.py tests/integration/test_mcp_result_wire.py` → FAIL.
- [ ] **Step 3: Implementar.**
  - `health` junta os achados na ordem atual (index ×4, connection, vacuum, sequence, replication, buffer ×2, locks, constraint) e devolve `build_report(await self._database_name(), findings)`. O `try/except Exception: raise` externo sai.
  - `analyze_db_health` devolve `types.CallToolResult(content=[types.TextContent(type="text", text=report.to_text())], structured_content=report.model_dump(mode="json"))`. O `except` continua chamando `format_exception_response`; ajustar o `cast` para o novo tipo de retorno.
  - A anotação `Annotated[CallToolResult, HealthReport]` é o que faz o `MCPServer` 2.3 publicar o schema e validar o conteúdo (ver `mcp/server/mcpserver/utilities/func_metadata.py`, trecho que trata `CallToolResult` anotado). Se o teste de `tools/list` não enxergar o `outputSchema`, conferir ali antes de mudar de abordagem.
  - Descrição da ferramenta: acrescentar a linha `- locks - checks for sessions blocked by other sessions` e gerar a lista de valores válidos a partir de `HealthType`. Mesma inclusão nas tabelas dos dois READMEs, com uma frase dizendo que o resultado também vem estruturado (`status`, `findings`).
- [ ] **Step 4:** `just lint && just typecheck && just test-unit && just test-integration` → tudo verde. Registrar skips, se houver.
- [ ] **Step 5:** commit `feat: publish structured health report with output schema`.

---

## Aceite

- [ ] Em um cliente MCP real (por exemplo `uv run mcp dev` ou o Claude Code apontado para o build local), chamar `analyze_db_health` e conferir: texto igual ao da versão `06cff68` para o mesmo banco, e `structuredContent` com `status` e `findings`.
- [ ] `git diff 06cff68 -- src/pgscope/database_health | grep '^[-+].*SELECT'` vazio: nenhuma consulta mudou.
