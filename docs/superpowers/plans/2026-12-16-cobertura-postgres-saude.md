# Cobertura do PostgreSQL nos diagnósticos de saúde — plano de implementação

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `analyze_db_health` funciona em modo restrito, ganha o estado `critical` e cinco verificações novas (transações longas, quem segura o `xmin`, tuplas mortas, atividade do banco, pressão de checkpoint).

**Architecture:** Parte A libera três funções de leitura na lista do modo restrito e remove código morto. Parte B estende `findings.py` (`critical`, entradas novas em `CHECKS`), acrescenta um arquivo de cálculo por tipo novo em `database_health/`, no padrão de `lock_health_calc.py`, e liga os tipos em `HealthType`, `DatabaseHealthTool.health` e na descrição da ferramenta.

**Tech Stack:** Python 3.14, `mcp` 2.3.0, pydantic, psycopg 3, pytest, Ruff, pyright. Nenhuma dependência nova.

**Spec:** `docs/superpowers/specs/2026-12-16-cobertura-postgres-saude-design.md`

## Global Constraints

- Nenhuma função nova em `SafeSqlDriver.ALLOWED_FUNCTIONS` além de `pg_last_wal_receive_lsn`, `pg_last_wal_replay_lsn`, `pg_last_xact_replay_timestamp`. Se uma consulta precisar de outra, parar e perguntar ao dono do projeto.
- Toda consulta nova passa na validação do modo restrito e roda em PostgreSQL 12, 15, 16, 17 e 18.
- O texto das verificações existentes não muda. Linhas novas entram ao final do relatório de `all`.
- Valores escalares JSON, `items` até 100, texto derivado do achado (regras do contrato existente).
- Gravidade: `critical` > `warning` > `unavailable` > `ok`.
- Parte A na branch `hotfix/restricted-replication-health`. Parte B na branch local `feat/postgres-health-coverage`, criada sobre a parte A e publicada como `feature/postgres-health-coverage`.
- Commits em Conventional Commits, inglês, assunto até 72 caracteres, sem `Ref:` e sem atribuição de IA.

## Review Focus

1. Papel sem `pg_read_all_stats`: `transactions.long_running` não pode dizer `ok` sem ter visto as sessões. → Tarefa B2.
2. `pg_stat_database.stats_reset` nulo (contadores nunca zerados): `seconds_since_reset` é `null` e o texto não quebra. → Tarefa B4.
3. Zero checkpoints registrados: `requested_percent` é `null`, sem divisão por zero. → Tarefa B4.
4. Tabela com `n_live_tup = 0` e muitas tuplas mortas: proporção 100%, sem divisão por zero. → Tarefa B3.
5. Réplica só por arquivo com lag alto: estado não vira `critical`. → Tarefa B1.

---

## Parte A — `hotfix/restricted-replication-health`

### Task A1: Replicação em modo restrito

**Files:**
- Modify: `src/pgscope/sql/safe_sql.py` (bloco "Recovery Information Functions", junto de `pg_is_in_recovery`)
- Modify: `tests/integration/test_mcp_result_wire.py` (`test_health_report_is_structured_on_wire`)

- [ ] **Step 1:** em `test_health_report_is_structured_on_wire`, trocar `AccessMode.UNRESTRICTED` por `AccessMode.RESTRICTED` e remover o comentário que explica o desvio.
- [ ] **Step 2:** `uv run pytest -q tests/integration/test_mcp_result_wire.py` → FAIL com `is_error` verdadeiro ("The SQL statement is not allowed.").
- [ ] **Step 3:** acrescentar as três funções à lista.
- [ ] **Step 4:** repetir o Step 2 → PASS. Rodar também `uv run pytest -q tests/unit/sql tests/security tests/integration/test_restricted_security.py` → PASS.
- [ ] **Step 5:** commit `fix: allow replication lag functions in restricted mode`.

### Task A2: Remover código morto

**Files:**
- Modify: `src/pgscope/database_health/sequence_health_calc.py` (remover `_parse_sequence_name` e o `import re` se ficar sem uso)
- Modify: `src/pgscope/database_health/vacuum_health_calc.py` (remover `_get_vacuum_stats`)
- Delete: `tests/unit/database_health/test_sequence_health_calc.py`

- [ ] **Step 1:** confirmar que não há chamador em `src/` nem em outros testes.
- [ ] **Step 2:** remover os dois métodos e o arquivo de teste.
- [ ] **Step 3:** `uv run ruff check . && uv run pyright && uv run pytest -q tests/unit tests/release` → tudo verde.
- [ ] **Step 4:** commit `refactor: remove unused health helpers`.

---

## Parte B — `feat/postgres-health-coverage`

### Task B1: Estado `critical`

**Files:**
- Modify: `src/pgscope/database_health/findings.py` (`Status`, `_SEVERITY`)
- Modify: `src/pgscope/database_health/replication_calc.py`, `vacuum_health_calc.py`
- Test: `tests/unit/database_health/test_findings.py`, `test_structured_findings.py`

**Interfaces:**
- Produces: `Status = Literal["ok", "warning", "critical", "unavailable"]`; `ReplicationCalc(sql_driver, lag_warning_seconds: float = 60, lag_critical_seconds: float = 600)`; `VacuumHealthCalc(..., critical_threshold: int = 5_000_000)`.

- [ ] **Step 1: testes que falham.**
  - `build_report` com `critical` + `warning` + `unavailable` → `critical`.
  - Réplica com receptor em streaming: lag 59 → `ok`; 60 → `warning`; 599 → `warning`; 600 → `critical`; 700 → `critical`.
  - Réplica sem receptor, lag 700 → `ok`, com `metrics["lag_seconds"] == 700`.
  - Primária, lag qualquer → não afeta o estado.
  - Slot inativo + lag 700 com receptor → `critical`.
  - `metrics` de replicação incluem `lag_warning_seconds` e `lag_critical_seconds`.
  - Wraparound: tabela com 6.000.000 restantes → `warning`; com 4.999.999 → `critical`; `metrics["critical_threshold"] == 5_000_000`.
  - O `summary` de cada caso é igual ao de antes da mudança.
- [ ] **Step 2:** rodar → FAIL.
- [ ] **Step 3:** implementar. Precedência em replicação: `critical` (lag com receptor) > `warning` (slot inativo ou lag com receptor) > `unavailable` > `ok`.
- [ ] **Step 4:** `uv run pytest -q tests/unit/database_health` → PASS.
- [ ] **Step 5:** commit `feat: add critical status to health findings`.

### Task B2: Transações

**Files:**
- Create: `src/pgscope/database_health/transaction_health_calc.py`
- Modify: `src/pgscope/database_health/findings.py` (`CHECKS`: `transactions.long_running` → ("Long transactions", database); `transactions.xmin_holders` → ("Xmin holders", instance))
- Test: `tests/unit/database_health/test_new_checks.py` (novo)

**Interfaces:**
- Produces: `TransactionHealthCalc(sql_driver, warning_seconds: float = 300, critical_seconds: float = 3600, prepared_warning_seconds: float = 3600)` com `long_running_check() -> HealthFinding` e `xmin_holders_check() -> HealthFinding`.

`long_running_check`: uma consulta em `pg_stat_activity` para o banco atual, excluindo `pg_backend_pid()`, devolvendo por linha `pid`, `state`, `xact_seconds`, `state_seconds`, `usename`, `application_name` e um indicador de linha oculta (`state IS NULL` em sessão de outro `pid`). Sessões visíveis: só `client backend` com `xact_start` não nulo. Limite de 20 itens acima de `warning_seconds`, lendo 21.

`xmin_holders_check`: duas consultas (`pg_prepared_xacts`; `pg_replication_slots` com `xmin` ou `catalog_xmin` não nulo), cada uma com `InsufficientPrivilege` → `unavailable`.

- [ ] **Step 1: testes que falham.**
  - Sem sessões → `ok`, texto `"No long-running transactions found."`.
  - 299 s → `ok`; 300 s → `warning`; 3599 s → `warning`; 3600 s → `critical`.
  - `items` com as seis chaves, mais antiga primeiro; `metrics` com `count`, `oldest_seconds`, `idle_in_transaction`, `hidden_sessions`, `warning_seconds`, `critical_seconds`.
  - 21 linhas acima do limiar → 20 itens, `truncated`, `count is None`.
  - 2 sessões ocultas e nenhuma visível → `unavailable`, `hidden_sessions == 2`, texto contendo `"2 sessions could not be inspected"`.
  - 1 oculta + visível de 400 s → `warning`.
  - Xmin: nada → `ok`; preparada de 3599 s → `ok`; de 3600 s → `warning`; slot inativo com `xmin` → `warning`; slot ativo com `xmin` → `ok`; `InsufficientPrivilege` → `unavailable`.
- [ ] **Step 2:** rodar → FAIL.
- [ ] **Step 3:** implementar.
- [ ] **Step 4:** rodar → PASS.
- [ ] **Step 5:** commit `feat: report long transactions and xmin holders`.

### Task B3: Tuplas mortas

**Files:**
- Create: `src/pgscope/database_health/bloat_health_calc.py`
- Modify: `findings.py` (`bloat.dead_tuples` → ("Dead tuples", database))
- Test: `tests/unit/database_health/test_new_checks.py`

**Interfaces:**
- Produces: `BloatHealthCalc(sql_driver, min_dead_tuples: int = 10_000, min_dead_percent: float = 20.0)` com `dead_tuples_check() -> HealthFinding`.

- [ ] **Step 1: testes que falham.** Nenhuma tabela → `ok`, `"No tables with significant dead tuples found."`. Tabela com 20.000 mortas e 80.000 vivas (20%) → `warning` com `dead_percent == 20.0`. Tabela com 20.000 mortas e 0 vivas → `dead_percent == 100.0`. `seconds_since_vacuum` nulo quando nunca houve vacuum. O texto de alerta termina com a frase `"Counts are statistics estimates, not page measurements."`. `InsufficientPrivilege` → `unavailable`.
- [ ] **Step 2–4:** RED, implementar (o filtro dos dois limiares fica no SQL, parametrizado como em `index_bloat`), GREEN.
- [ ] **Step 5:** commit `feat: report tables with many dead tuples`.

### Task B4: Atividade do banco e checkpoints

**Files:**
- Create: `src/pgscope/database_health/database_activity_calc.py`, `src/pgscope/database_health/checkpoint_health_calc.py`
- Modify: `findings.py` (`database.activity` → ("Database activity", database); `checkpoint.pressure` → ("Checkpoint pressure", instance))
- Test: `tests/unit/database_health/test_new_checks.py`

**Interfaces:**
- Produces: `DatabaseActivityCalc(sql_driver).activity_check() -> HealthFinding`; `CheckpointHealthCalc(sql_driver, min_checkpoints: int = 10, requested_warning_percent: float = 50.0).pressure_check() -> HealthFinding`.

- [ ] **Step 1: testes que falham.**
  - Banco: tudo zero → `ok`; `deadlocks=1` → `warning`; `checksum_failures=1` → `critical`; `checksum_failures=None` → `ok` com métrica `null`; rollback de 50% em 10.000 transações → `ok` com `rollback_percent == 50.0`; `stats_reset=None` → `seconds_since_reset is None` e texto contendo `"since statistics were last reset (unknown)"`; zero transações → `rollback_percent is None`.
  - Checkpoint: versão 16 consulta `pg_stat_bgwriter`; versão 17 consulta `pg_stat_checkpointer` (conferir pelo SQL recebido pelo driver falso). `timed=6, requested=4` → `ok` (40%); `timed=5, requested=5` → `warning` (50%), texto contendo `"max_wal_size"`; `timed=1, requested=8` (9 no total) → `ok`; zero checkpoints → `requested_percent is None`.
  - `InsufficientPrivilege` em cada um → `unavailable`.
- [ ] **Step 2–4:** RED, implementar (versão via `get_postgres_version`), GREEN.
- [ ] **Step 5:** commit `feat: report database activity and checkpoint pressure`.

### Task B5: Ligar os tipos novos

**Files:**
- Modify: `src/pgscope/database_health/database_health.py` (`HealthType`: `TRANSACTIONS`, `BLOAT`, `DATABASE`, `CHECKPOINT`, antes de `ALL`; blocos em `health`, depois de `constraint`, nesta ordem)
- Modify: `src/pgscope/server.py` (`_HEALTH_TYPE_DESCRIPTIONS`; frase sobre `critical` na descrição)
- Modify: `README.md`, `README.pt-BR.md`
- Modify: `tests/unit/database_health/test_database_health_tool.py`, `tests/integration/test_mcp_result_wire.py`, `tests/integration/test_health_review.py`

- [ ] **Step 1: testes que falham.**
  - `test_database_health_tool.py`: o conjunto de `check` continua igual a `set(CHECKS)` (agora 17) e o texto contém os cinco rótulos novos.
  - Transporte, modo restrito: `all` devolve 17 achados, `is_error is False`, valida com `HealthReport.model_validate`; `health_type="transactions,checkpoint"` devolve exatamente 3 achados.
  - Integração: segunda conexão com transação aberta; `TransactionHealthCalc(driver, warning_seconds=0)` lista o `pid` dela. Tabela com `autovacuum_enabled = false`, 20.000 linhas inseridas e apagadas, `ANALYZE`; `BloatHealthCalc(driver, min_dead_tuples=1000)` lista a tabela.
- [ ] **Step 2:** rodar → FAIL.
- [ ] **Step 3:** implementar e atualizar os READMEs (tipos novos e estado `critical`).
- [ ] **Step 4:** `uv run ruff check . && uv run ruff format --check . && uv run pyright && uv run pytest -q tests/unit tests/release && uv run pytest -q tests/integration` → tudo verde.
- [ ] **Step 5:** commit `feat: add transaction, bloat, database and checkpoint health types`.
