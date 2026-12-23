# Correções da auditoria de 2026-12-23 — plano de implementação

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** corrigir os 20 achados da auditoria: segurança e erros das ferramentas, código sem uso e a análise de índices, que hoje falha em casos comuns.

**Architecture:** três PRs em sequência, cada um criado a partir da `main` depois do merge do anterior. O PR 1 corrige as ferramentas; o PR 2 remove código, para o PR 3 mexer em menos arquivos; o PR 3 corrige a análise de índices. Nela, nomes de tabela e coluna passam a circular como texto SQL já com aspas quando preciso, e o catálogo os resolve com `to_regclass`. Cada consulta é planejada dentro de um `SAVEPOINT`, para uma falha não derrubar as outras.

**Tech Stack:** Python 3.14, `mcp` 2.x, psycopg 3, pglast 8.9, HypoPG, pytest, Ruff, pyright. Nenhuma dependência nova; sai `instructor`.

**Spec:** a auditoria foi feita na conversa e não existe em arquivo. A tabela abaixo é a especificação.

| # | Achado | Tarefa |
|---|---|---|
| 1 | UUID, `interval`, `bytea` e `NaN` quebram paginação e guardrails | 1.1 |
| 2 | `explain_query` com `analyze=true` grava, mas se declara só leitura | 1.2 |
| 3 | Uma consulta ruim derruba toda a análise de índices | 3.1, 3.3 |
| 4 | `BETWEEN` com datas gera SQL inválido; `$1` estraga `$10` | 3.1 |
| 5 | A análise muda o texto da consulta para minúsculas | 3.1 |
| 6 | Tamanho do índice usa valores distintos, não linhas | 3.4 |
| 7 | Banco mantido só pelo autovacuum é recusado | 3.4 |
| 8 | Análise só funciona no schema `public` e com nomes simples | 3.2 |
| 9 | Constraints de tabelas diferentes aparecem misturadas | 1.3 |
| 10 | `VACUUM` e `CREATE INDEX CONCURRENTLY` nunca funcionam | 1.5 |
| 11 | Erros de SQL chegam sem pista | 1.4 |
| 12 | Falhas são devolvidas como sucesso | 1.4, 3.5 |
| 13 | Rastro de depuração enche a resposta | 3.5 |
| 14 | Limite de 30 segundos não vale dentro de uma rodada | 3.4 |
| 15 | Índice parcial ou de outro schema esconde sugestão | 3.2 |
| 16 | Modo `llm` trava o servidor e sugere índices existentes | 2.1 |
| 17 | Segunda estrutura de aplicação sem uso | 2.2 |
| 18 | Banco fora do ar atrasa a partida em 30 segundos | 1.6 |
| 19 | Código de teste dentro do servidor | 2.3 |
| 20 | Comparar duas recomendações iguais dá erro | 3.2 |

## Decisões a confirmar na revisão

1. **Modo `llm`:** o plano remove. O parâmetro `method` continua, aceitando só `"dta"`: quem já passa `"dta"` não quebra, e `"llm"` recebe erro de validação. É mudança incompatível.
2. **Erros de SQL:** o plano mostra o código do Postgres e o nome do erro (`UndefinedColumn, SQLSTATE 42703`), nunca a mensagem original.
3. **Rastro da análise:** passa a vir desligado. `PGSCOPE_INCLUDE_LANGFUSE_TRACE=true` liga de novo.

## Global Constraints

- Branches, nesta ordem: `hotfix/tool-safety`, `refactor/remove-unused-code`, `hotfix/index-analysis`. Um worktree por branch, com `wt`, em `.worktrees/`.
- Commits em Conventional Commits, inglês, assunto até 72 caracteres, sem `Ref:` e sem atribuição de IA. Corpo do PR em pt-BR.
- Nenhuma função nova em `SafeSqlDriver.ALLOWED_FUNCTIONS`. As consultas novas usam só `to_regclass`, `pg_total_relation_size`, `coalesce`, `greatest`, `max` e `sum`.
- Nenhuma mensagem pública contém texto original do driver, URI ou senha.
- Mudança em `README.md` vai também em `README.pt-BR.md`. O `CHANGELOG.md` é gerado pelo release; não editar.
- Antes de cada commit: `uv run ruff format . && uv run ruff check . && uv run pyright && uv run pytest -q tests/unit tests/security tests/release`.
- Antes de cada PR, com Docker ligado: `scripts/ci/build_hypopg_image.sh 16 && uv run pytest -q tests/integration`. Os testes de integração falham sem Docker; não pular.

## Review Focus

1. JOIN com coluna sem prefixo (`... WHERE city = 'x'`): a coluna é atribuída à tabela que a possui; não vira índice em coluna inexistente. → Tarefa 3.2.
2. Consulta com CTE (`WITH x AS (...) SELECT ... FROM x`): `x` não vira tabela candidata nem aborta a análise. → Tarefa 3.2.
3. Todas as consultas falham no planejamento: a ferramenta devolve erro claro, não "nenhuma recomendação". → Tarefa 3.3.
4. `VACUUM` que falha: a conexão volta ao pool fora de `autocommit`. → Tarefa 1.5.
5. Tabela nunca analisada (`reltuples = -1`): a estimativa de tamanho não fica negativa. → Tarefa 3.4.

---

## PR 1 — `hotfix/tool-safety`

### Task 1.1: Codificar todos os tipos do Postgres

**Files:**
- Modify: `src/pgscope/query_limits/results.py` (`_json_default`, `encode_bounded_result`, `read_bounded_result`)
- Test: `tests/unit/query_limits/test_results.py`, `tests/integration/test_pagination_end_to_end.py`

**Interfaces:**
- Produces: `_json_safe(value: Any) -> Any`. Troca `float` não finito por `None`, entrando em `dict`, `list` e `tuple`. Aplicada uma vez por linha, onde hoje está `converted = dict(row)`.

- [ ] **Step 1:** teste que falha, com um cursor falso de uma linha:

```python
@pytest.mark.parametrize(
    ("value", "encoded"),
    [
        (UUID("12345678-1234-5678-1234-567812345678"), "12345678-1234-5678-1234-567812345678"),
        (timedelta(days=1, hours=2), "1 day, 2:00:00"),
        (b"\x01\xff", "01ff"),
        (IPv4Address("10.0.0.1"), "10.0.0.1"),
        (float("nan"), None),
        ([1.5, float("inf")], [1.5, None]),
    ],
)
async def test_postgres_types_are_encoded(value, encoded):
    result = await read_bounded_result(FakeCursor([{"v": value}]), max_rows=10, max_result_bytes=10_000, timeout_seconds=5)
    assert json.loads(encode_bounded_result(result, 10_000))["rows"] == [{"v": encoded}]
```

- [ ] **Step 2:** `uv run pytest -q tests/unit/query_limits/test_results.py` → FAIL com `RESULT_TOO_LARGE`.
- [ ] **Step 3:** em `_json_default`: `Decimal` → `str`; com `isoformat` → `isoformat()`; `bytes`, `bytearray` e `memoryview` → `bytes(value).hex()`; o resto → `str(value)`. Implementar `_json_safe`. Ajustar testes antigos que esperavam erro para esses tipos.
- [ ] **Step 4:** repetir o Step 2 → PASS.
- [ ] **Step 5:** em `test_pagination_end_to_end.py`, `test_keyset_pages_over_uuid_key`: tabela de 5 linhas com `id uuid primary key`, `page_size=2`, `pagination="keyset"`; seguir os cursores até o fim. Verificar 3 páginas, 5 ids distintos e em ordem. Rodar → PASS.
- [ ] **Step 6:** commit `fix: encode uuid, interval and bytea in bounded results`.

### Task 1.2: `explain_query` deixa de se declarar só leitura no modo unrestricted

**Files:**
- Modify: `src/pgscope/server.py` (decorator de `explain_query` e `main`)
- Test: `tests/unit/test_access_mode.py`

**Interfaces:**
- Produces: constante `EXPLAIN_QUERY_DESCRIPTION: str` com a descrição atual, usada nos dois registros.

O registro na importação continua como está, então `tool_contract.json` não muda. Ele vale para o modo restricted.

- [ ] **Step 1:** teste que falha, no padrão dos testes de `main()` desse arquivo, para os dois modos. Verificar a ferramenta `explain_query` registrada depois de `main()`:

```python
assert (annotations.read_only_hint, annotations.destructive_hint) == expected
# unrestricted -> (False, True); restricted -> (True, None)
```

O teste registra de novo a ferramenta original ao terminar, porque `server.mcp` é global.

- [ ] **Step 2:** `uv run pytest -q tests/unit/test_access_mode.py` → FAIL no caso unrestricted.
- [ ] **Step 3:** em `main()`, no ramo `UNRESTRICTED`: `mcp.remove_tool("explain_query")` e `mcp.add_tool(explain_query, description=EXPLAIN_QUERY_DESCRIPTION, annotations=ToolAnnotations(title="Explain Query", read_only_hint=False, destructive_hint=True))`.
- [ ] **Step 4:** repetir o Step 2 → PASS.
- [ ] **Step 5:** commit `fix: mark explain_query as destructive in unrestricted mode`.

### Task 1.3: Constraints só da tabela pedida

**Files:**
- Modify: `src/pgscope/application/database_service.py` (consulta de constraints em `get_object_details`)
- Create: `tests/integration/test_unrestricted_tools.py`

**Interfaces:**
- Produces: fixture `unrestricted_tools` nesse arquivo, copiando o preparo de `tests/integration/test_index_analysis_multi_statement.py`. As tarefas 1.4 e 1.5 também a usam.

- [ ] **Step 1:** teste que falha. Criar `p(x int, y int, primary key (y, x))` e as tabelas `a(ax int, ay int)` e `b(bx int, by1 int)`, cada uma com `CONSTRAINT fk_p FOREIGN KEY (...) REFERENCES p (y, x)`:

```python
details = await app.database_inspection_service().get_object_details("public", "a")
assert details["constraints"] == [{"name": "fk_p", "type": "FOREIGN KEY", "columns": ["ax", "ay"]}]
details = await app.database_inspection_service().get_object_details("public", "p")
assert next(c for c in details["constraints"] if c["type"] == "PRIMARY KEY")["columns"] == ["y", "x"]
```

- [ ] **Step 2:** `uv run pytest -q tests/integration/test_unrestricted_tools.py` → FAIL: `columns` traz `bx` e `by1`.
- [ ] **Step 3:** acrescentar `AND tc.table_name = kcu.table_name` ao JOIN e `ORDER BY tc.constraint_name, kcu.ordinal_position` à consulta.
- [ ] **Step 4:** repetir o Step 2 → PASS.
- [ ] **Step 5:** commit `fix: scope constraint columns to the requested table`.

### Task 1.4: Erros de SQL com código, e falha que aparece como falha

**Files:**
- Modify: `src/pgscope/security/errors.py` (`to_public_error`)
- Modify: `src/pgscope/top_queries/top_queries_calc.py` (os dois `except Exception`)
- Test: `tests/unit/security/test_errors.py`, `tests/unit/top_queries/test_top_queries_calc.py`, `tests/integration/test_unrestricted_tools.py`

**Interfaces:**
- Produces: `to_public_error` devolve, para `psycopg.Error` com `sqlstate`, o código `SQL_ERROR` e a mensagem `The database rejected the statement ({nome da classe}, SQLSTATE {sqlstate}).`

- [ ] **Step 1:** testes que falham:

```python
def test_sql_error_exposes_only_name_and_sqlstate():
    public = to_public_error(UndefinedColumn('column "secret_col" does not exist'))
    assert (public.code, public.retryable) == ("SQL_ERROR", False)
    assert public.message == "The database rejected the statement (UndefinedColumn, SQLSTATE 42703)."


async def test_top_queries_failure_is_raised(calc_with_failing_driver):
    with pytest.raises(UndefinedTable):
        await calc_with_failing_driver.get_top_queries_by_time()
```

- [ ] **Step 2:** `uv run pytest -q tests/unit/security tests/unit/top_queries` → FAIL.
- [ ] **Step 3:** pôr o novo caso logo depois do de `OperationalError`, para manter os códigos `QUERY_TIMEOUT` e `DATABASE_UNAVAILABLE`. Em `top_queries_calc.py`, remover os dois `try/except`; `server.py` já registra e converte a exceção. Atualizar testes que esperavam "The operation failed." para erros do Postgres.
- [ ] **Step 4:** repetir o Step 2 → PASS. Em `test_unrestricted_tools.py`, verificar que `execute_sql("SELECT nope FROM p")` tem `is_error` verdadeiro e contém `42703`, mas não contém `nope`.
- [ ] **Step 5:** commit `fix: report sqlstate and surface top query failures`.

### Task 1.5: Comandos que não aceitam transação

**Files:**
- Create: `src/pgscope/sql/autocommit.py`
- Modify: `src/pgscope/sql/sql_driver.py` (`_execute_with_connection`), `README.md`, `README.pt-BR.md` (seção de modos de acesso)
- Test: `tests/unit/sql/test_autocommit.py`, `tests/integration/test_unrestricted_tools.py`

**Interfaces:**
- Produces: `requires_autocommit(sql: str) -> bool`. Verdadeiro só quando o texto tem exatamente um comando e ele é: `VacuumStmt` com `is_vacuumcmd`; `IndexStmt` ou `DropStmt` com `concurrent`; `ReindexStmt` com parâmetro `concurrently` ou `kind` de schema, sistema ou banco; `CreatedbStmt`; `DropdbStmt`; `AlterSystemStmt`; `CreateTableSpaceStmt`; `DropTableSpaceStmt`. SQL que o pglast não lê → `False`.

- [ ] **Step 1:** teste parametrizado que falha. `True`: `VACUUM t`, `CREATE INDEX CONCURRENTLY i ON t (a)`, `DROP INDEX CONCURRENTLY i`, `REINDEX TABLE CONCURRENTLY t`, `REINDEX DATABASE d`, `CREATE DATABASE d`, `DROP DATABASE d`, `ALTER SYSTEM SET work_mem = '8MB'`. `False`: `ANALYZE t`, `CREATE INDEX i ON t (a)`, `REINDEX TABLE t`, `SELECT 1`, `VACUUM t; SELECT 1`, `not sql`.
- [ ] **Step 2:** `uv run pytest -q tests/unit/sql/test_autocommit.py` → FAIL (módulo não existe).
- [ ] **Step 3:** implementar a função. No driver, quando `not force_readonly`, `owns_transaction`, sem `params`, sem prazo de consulta ativo e `requires_autocommit(query)`: `await connection.set_autocommit(True)`, executar sem `COMMIT` e, em `finally`, `set_autocommit(False)`. Se essa volta falhar, fechar a conexão, para o pool descartá-la.
- [ ] **Step 4:** repetir o Step 2 → PASS.
- [ ] **Step 5:** testes de integração: `VACUUM p` e `CREATE INDEX CONCURRENTLY ... ON p (x)` retornam `No results`, e o índice existe depois. `test_failed_vacuum_restores_transaction_mode`: com pool de 1 conexão, `VACUUM nao_existe` falha; depois, `INSERT INTO p VALUES (1, 1); SELECT 1/0` falha e `SELECT count(*) FROM p` devolve 0. Rodar → PASS.
- [ ] **Step 6:** documentar nos dois READMEs que esses comandos rodam fora de transação e precisam ser enviados sozinhos.
- [ ] **Step 7:** commit `fix: run vacuum and concurrent index builds in autocommit`.

### Task 1.6: Atender o cliente antes de conectar ao banco

**Files:**
- Modify: `src/pgscope/server.py` (`main`, `list_database_rows`)
- Test: `tests/unit/test_multidb_server.py`

**Interfaces:**
- Produces: `async def _connect_bootstrap_pool(uri: str) -> None`, com o `try/except` e os logs que hoje ficam em `main()`.

- [ ] **Step 1:** testes que falham:
  - `test_stdio_starts_while_database_is_unreachable`: `pool_connect` espera um `asyncio.Event` que nunca chega. `asyncio.wait_for(server.main(), 1)` termina, `run_stdio_async` foi chamado e a tarefa de conexão foi cancelada.
  - `test_legacy_state_is_not_connected_before_first_attempt`: pool sem tentativa (`is_valid` falso, `last_error` nulo) → `connection_state == "not_connected"`. Com `last_error` preenchido → `"unavailable"`.
- [ ] **Step 2:** `uv run pytest -q tests/unit/test_multidb_server.py` → FAIL.
- [ ] **Step 3:** no modo legado, atribuir `db_connection.connection_url = database_config.bootstrap_uri` e criar a tarefa com `asyncio.create_task`, guardando a referência. No `finally` de `main()`, cancelar e aguardar a tarefa. Uma ferramenta chamada nesse meio-tempo usa o bloqueio que `pool_connect` já tem.
- [ ] **Step 4:** repetir o Step 2 e rodar `tests/unit/test_transport.py tests/unit/test_access_mode.py` → PASS.
- [ ] **Step 5:** commit `fix: connect to the database without delaying startup`.
- [ ] **Step 6:** rodar a integração completa e abrir o PR 1.

---

## PR 2 — `refactor/remove-unused-code`

### Task 2.1: Remover o modo `llm`

**Files:**
- Delete: `src/pgscope/index/llm_opt.py`, `tests/unit/index/test_llm_opt.py`
- Modify: `src/pgscope/server.py`, `pyproject.toml`, `uv.lock`, `scripts/release/build_binary.sh` (linha `--collect-all instructor`), `README.md`, `README.pt-BR.md` (seção "Experimental: Index Tuning by LLM")
- Modify: `tests/unit/test_multidb_server.py`, `tests/integration/test_index_analysis_multi_statement.py`, `tests/unit/data/input_schemas.json`, `tests/unit/data/tool_contract.json`

- [ ] **Step 1:** teste que falha em `test_multidb_server.py`: chamar `analyze_query_indexes(queries=["SELECT 1"], method="llm")` levanta `pydantic.ValidationError`.
- [ ] **Step 2:** `uv run pytest -q tests/unit/test_multidb_server.py` → FAIL.
- [ ] **Step 3:** trocar para `method: Literal["dta"]` nas duas ferramentas e apagar os ramos `method == "dta"` / `else`, mantendo o caminho de `database_session`. Apagar arquivos, seções e testes do modo. Rodar `uv remove instructor`. Atualizar os dois JSON de contrato só no enum de `method`.
- [ ] **Step 4:** `git grep -niE 'instructor|openai|llm_opt'` fora de `CHANGELOG.md` e `docs/superpowers` → vazio. Repetir o Step 2 → PASS.
- [ ] **Step 5:** commit `refactor!: remove the experimental llm index tuning mode`, com corpo explicando `BREAKING CHANGE`.

### Task 2.2: Remover a estrutura sem uso

**Files:**
- Delete: `src/pgscope/app.py`, `src/pgscope/runtime.py`, `src/pgscope/observability/`, `tests/unit/test_app_lifespan.py`, `tests/unit/observability/`
- Modify: `src/pgscope/application/query_service.py`, `src/pgscope/pagination/cursors.py`, `src/pgscope/sql/database_registry.py` (parâmetro `metrics` e chamadas `record_*`)
- Modify: `src/pgscope/mcp_response.py` (`success_result`, `format_mcp_result`), `tests/unit/test_mcp_response.py`, `tests/integration/test_mcp_result_wire.py`, `tests/performance/test_query_budget_benchmark.py`

- [ ] **Step 1:** antes de apagar cada teste, ver se ele cobre código que fica. Mover `test_logging_status.py::...request_id...` para `tests/unit/security/test_errors.py` com um `request_id` fixo. Se `test_instrumentation.py` tiver verificação de cursor ou registro que não exista em outro teste, movê-la para o teste do módulo.
- [ ] **Step 2:** remover os arquivos, os parâmetros `metrics`, os métodos `InMemoryCursorStore.create` e `consume`, e as duas funções de `mcp_response.py`. Manter `ToolResult` e `error_result`. No teste de integração, montar o resultado com `ToolResult` direto.
- [ ] **Step 3:** `git grep -nE 'observability|AppRuntime|create_mcp_app|NoopMetrics|success_result|format_mcp_result' src tests` → vazio.
- [ ] **Step 4:** checagens globais → tudo verde.
- [ ] **Step 5:** commit `refactor: remove the unused app runtime and metrics layer`.

### Task 2.3: Tirar código de teste do servidor

**Files:**
- Modify: `src/pgscope/server.py` (`format_error_response`), `tests/unit/explain/test_server_integration.py`

- [ ] **Step 1:** apagar o import de `MagicMock` e o `if` que o usa.
- [ ] **Step 2:** `uv run pytest -q tests/unit/explain` → anotar os testes que falham.
- [ ] **Step 3:** nesses testes, remover o `patch` de `format_text_response` e verificar o resultado real: `is_error` e o texto de `content[0]`.
- [ ] **Step 4:** repetir o Step 2 → PASS. `git grep -n 'unittest' src` → vazio.
- [ ] **Step 5:** commit `refactor: drop mock detection from the error response`.
- [ ] **Step 6:** rodar a integração completa e abrir o PR 2.

---

## PR 3 — `hotfix/index-analysis`

### Task 3.1: Trocar parâmetros por valores válidos

**Files:**
- Modify: `src/pgscope/sql/bind_params.py`, `src/pgscope/index/index_opt_base.py` (`_validate_and_parse_workload`)
- Create: `tests/unit/sql/test_bind_params.py`

**Interfaces:**
- Produces: `sql_literal(value: Any) -> str` em `bind_params.py`. `bool` → `true`/`false`; `int` e `float` → texto sem aspas; o resto → texto entre aspas simples, com `'` dobrada.
- `_get_bound_values` passa a devolver sempre valor cru, sem aspas embutidas. Quem monta o SQL chama `sql_literal`.

- [ ] **Step 1:** testes que falham, trocando `_get_column_statistics` por estatísticas fixas. Todo resultado também passa por `parse_sql`:

```python
@pytest.mark.parametrize(
    ("query", "stats", "expected"),
    [
        (
            "select * from o where created_at between $1 and $2",
            TIMESTAMP_STATS,
            "select * from o where created_at between '2024-01-01 00:00:00' and '2024-03-01 00:00:00'",
        ),
        ("select * from o where name = $1", {"data_type": "text", "common_vals": ["O'Brien"]}, "select * from o where name = 'O''Brien'"),
        (
            "select * from o where id = $1",
            {"data_type": "uuid", "histogram_bounds": ["a0000000-0000-0000-0000-000000000000"]},
            "select * from o where id = 'a0000000-0000-0000-0000-000000000000'",
        ),
        ("select * from o where id = $1", {"data_type": "uuid"}, "select * from o where id = '00000000-0000-0000-0000-000000000000'"),
        ("select * from o where v = $1", {"data_type": "double precision"}, "select * from o where v = 41.5"),
        ("SELECT * FROM o WHERE Name LIKE $1", {"data_type": "text"}, "SELECT * FROM o WHERE Name LIKE '%test%'"),
    ],
)
async def test_between_does_not_touch_longer_parameter_numbers():
    # colunas a..h usam $3..$10 e n usa $1 e $2; limites de n: 10 e 100
    assert "h = 100" not in result and "n between 10 and 100" in result


async def test_workload_keeps_case():
    # entrada: SELECT * FROM "Users" WHERE status = 'ACTIVE'
    assert workload[0]["query"] == "SELECT * FROM \"Users\" WHERE status = 'ACTIVE'"
```

`TIMESTAMP_STATS` tem `histogram_bounds` com as datas de 01/01, 01/02 e 01/03 de 2024.

- [ ] **Step 2:** `uv run pytest -q tests/unit/sql/test_bind_params.py` → FAIL.
- [ ] **Step 3:** implementar:
  - `BETWEEN`: buscar por `rf"\${n}(?!\d)"` e trocar com função, não com texto, para `\` no valor não ser interpretado.
  - `_get_replacement_value`: valores passam por `sql_literal`; incluir `double precision` nos numéricos; para tipo não tratado, usar o primeiro `common_vals`, depois o meio de `histogram_bounds`, depois UUID zerado se for `uuid`, depois `'sample_value'`.
  - Em `_validate_and_parse_workload`, tirar só o `.lower()`.
  - Tornar indiferentes a maiúsculas: a busca de `where`, `and` e `or` antes do parâmetro, os testes de `like` e `between` em `_get_replacement_value`, e o `like \$\d+` de `_replace_parameters_generic`. `_context_replace` devolve `match.group(1)` como veio.
  - `_identify_parameter_column` usa `re.escape(column)`.
- [ ] **Step 4:** repetir o Step 2 e rodar `tests/unit/index` → PASS. Testes antigos que esperavam consulta em minúsculas passam a esperar o texto original.
- [ ] **Step 5:** commit `fix: build valid sample values for query parameters`.

### Task 3.2: Schemas, nomes com aspas e índices existentes

**Files:**
- Create: `src/pgscope/sql/names.py`
- Modify: `src/pgscope/sql/bind_params.py` (`TableAliasVisitor`, `ColumnCollector`, `_get_column_statistics`)
- Modify: `src/pgscope/sql/index.py` (`name`)
- Modify: `src/pgscope/index/dta_calc.py` (`generate_candidates`, `_generate_recommendations`, `_filter_long_text_columns`, `_get_existing_indexes`, `_index_exists`, `_extract_index_info`, `ConditionColumnCollector`)
- Modify: `src/pgscope/index/index_opt_base.py` (`IndexRecommendation.__eq__`, `_get_table_size`, `_estimate_table_size`, `_estimate_index_size`)
- Test: `tests/unit/sql/test_names.py`, `tests/unit/index/test_dta_calc.py`
- Create: `tests/integration/test_index_analysis_coverage.py`

**Interfaces:**
- Produces, em `names.py`:
  - `sql_name(*parts: str | None) -> str`: une com ponto as partes não vazias. Cada parte fica sem aspas se casar com `^[a-z_][a-z0-9_$]*$` e não for palavra-chave reservada, de nome de coluna ou de função/tipo em `pglast.keywords`; senão, leva aspas duplas, com `"` dobrada.
  - `raw_name(name: str) -> str`: desfaz uma parte.
- Tabelas e colunas coletadas passam a ser texto SQL (`orders`, `sales.orders`, `"Users"`, `"userId"`). `IndexDefinition.definition` não muda: ela já insere o texto como veio, e `hypothetical_indexes` do usuário depende disso.
- `_get_existing_indexes(table: str) -> set[str] | None`: definições dos índices de `to_regclass(table)`; `None` quando não resolve ou quando `relkind` não é `r`, `p` nem `m`.
- `generate_candidates(workload)`: perde o parâmetro `existing_defs` e chama `_get_existing_indexes` por tabela.

- [ ] **Step 1:** testes de unidade que falham:

```python
assert sql_name("orders") == "orders"
assert sql_name("sales", "orders") == "sales.orders"
assert sql_name(None, "Users") == '"Users"'
assert sql_name("order") == '"order"'
assert sql_name('a"b') == '"a""b"'
assert raw_name('"a""b"') == 'a"b'

assert IndexRecommendation("t", ("a",)) == IndexRecommendation("t", ("a",))
assert IndexRecommendation("t", ("a",)) != "t"
assert IndexDefinition("sales.orders", ('"userId"',)).name == "crystaldba_idx_sales_orders_userId_1"

# índice parcial não conta como existente
assert not dta._index_exists(IndexRecommendation("orders", ("email",)), {"CREATE INDEX x ON public.orders USING btree (email) WHERE deleted"})

# condições de "SELECT * FROM sales.orders o WHERE o.cust = 1" e de "... FROM sales.orders WHERE orders.cust = 1"
assert condition_columns == {"sales.orders": {"cust"}}
```

- [ ] **Step 2:** `uv run pytest -q tests/unit/sql/test_names.py tests/unit/index` → FAIL.
- [ ] **Step 3:** implementar:
  - `TableAliasVisitor`: `tables` recebe `sql_name(schemaname, relname)`. `aliases` mapeia o apelido e, sem apelido, o próprio `relname`.
  - Coletores: guardar `sql_name(coluna)` e resolver referências de três partes (`schema.tabela.coluna`). `ConditionColumnCollector` para de cortar o schema.
  - `ColumnCollector.visit_ColumnRef`: coluna sem prefixo com várias tabelas vai para todas elas; remover o `break`. O filtro de catálogo elimina as erradas.
  - Consultas de catálogo: receber a tabela em `to_regclass({})` e comparar colunas com `raw_name`. Chegar a `pg_stats` por `schemaname` e `tablename` vindos de `pg_class` e `pg_namespace`. Usar `execute_param_query`, sem montar listas com f-string.
  - `_filter_long_text_columns`: descartar candidato com coluna que não veio do catálogo.
  - `_index_exists`: pular índice com `whereClause`. `_extract_index_info`: parar de passar nomes para minúsculas.
  - `IndexDefinition.name`: trocar cada trecho fora de `[A-Za-z0-9_]` por `_`.
  - `_get_table_size`: `pg_total_relation_size(to_regclass({}))`, com `0` se nulo. Apagar `_estimate_table_size`, cujo SQL sempre falha.
- [ ] **Step 4:** repetir o Step 2 → PASS.
- [ ] **Step 5:** testes de integração em `test_index_analysis_coverage.py`, com 20 mil linhas por tabela, `ANALYZE` e a fixture `unrestricted_tools`. Cada caso exige uma recomendação para a tabela e a coluna indicadas:

| Caso | Consulta | Esperado |
|---|---|---|
| schema | `SELECT * FROM sales.orders WHERE cust = 5` | `sales.orders`, `cust` |
| aspas | `SELECT * FROM "Users" WHERE "userId" = 5` | `"Users"`, `"userId"` |
| palavra reservada | `SELECT * FROM items WHERE "order" = 5` | `items`, `"order"` |
| JOIN sem prefixo | `SELECT * FROM cities c JOIN people p ON p.city_id = c.id WHERE zip = 5` (`zip` só em `people`) | `people`, `zip` |
| CTE | `WITH x AS (SELECT * FROM people WHERE zip = 5) SELECT * FROM x WHERE city_id = 1` | `people`, `zip`; nenhuma para `x` |
| índice parcial | `SELECT * FROM items WHERE email_id = 5`, com índice `(email_id) WHERE deleted` | `items`, `email_id` |
| outro schema | `SELECT * FROM public.orders WHERE cust = 5`, com índice em `sales.orders (cust)` | `public.orders`, `cust` |

- [ ] **Step 6:** `uv run pytest -q tests/integration/test_index_analysis_coverage.py` → PASS.
- [ ] **Step 7:** commit `fix: support schemas and quoted names in index analysis`.

### Task 3.3: Uma consulta que falha não derruba as outras

**Files:**
- Modify: `src/pgscope/sql/sql_driver.py`, `src/pgscope/sql/safe_sql.py`
- Modify: `src/pgscope/index/index_opt_base.py` (`IndexTuningResult`, `_validate_and_parse_workload`), `src/pgscope/index/presentation.py`
- Test: `tests/unit/sql/test_sql_driver.py`, `tests/unit/index/test_dta_calc.py`, `tests/integration/test_index_analysis_coverage.py`

**Interfaces:**
- Produces:
  - `SqlDriver.savepoint() -> AbstractAsyncContextManager[None]`: com `owns_transaction=False`, abre `self.conn.transaction()`, que vira `SAVEPOINT` porque já há transação; nos outros casos, não faz nada. `SafeSqlDriver.savepoint()` repassa ao driver interno.
  - `IndexTuningResult.skipped_queries: list[dict[str, str]]`, com as chaves `query` (até 200 caracteres) e `reason` (mensagem de `to_public_error`). Na resposta, a chave `skipped_queries` só aparece quando há itens.

- [ ] **Step 1:** testes de integração que falham:

```python
async def test_bad_query_is_skipped(unrestricted_tools):
    result = await analyze(["SELECT * FROM items WHERE email_id = 5", "SELECT * FROM missing_table WHERE a = 1"])
    assert result["recommendations"][0]["index_target_table"] == "items"
    assert [s["query"] for s in result["skipped_queries"]] == ["SELECT * FROM missing_table WHERE a = 1"]
    assert "42P01" in result["skipped_queries"][0]["reason"]


async def test_uuid_parameter_is_analyzed(unrestricted_tools): ...  # WHERE id = $1 com id uuid: skipped_queries ausente
async def test_restricted_skips_for_update(restricted_tools): ...  # consulta boa + SELECT ... FOR UPDATE: uma recomendação, uma pulada
async def test_all_queries_failing_is_an_error(unrestricted_tools): ...  # só missing_table: is_error e código NO_ANALYZABLE_QUERIES
```

`analyze` chama `app.analyze_query_indexes` e lê o texto com `ast.literal_eval`. `restricted_tools` é a mesma fixture com `AccessMode.RESTRICTED`.

- [ ] **Step 2:** `uv run pytest -q tests/integration/test_index_analysis_coverage.py` → FAIL.
- [ ] **Step 3:** em `_validate_and_parse_workload`, para cada consulta e dentro de `async with self.sql_driver.savepoint()`: trocar parâmetros, analisar o texto e chamar `get_explain_plan_with_indexes(query, frozenset())`. Esse plano fica em cache e é o custo base, então não há trabalho repetido. Em `Exception`, registrar em `skipped_queries` e seguir; `CancelledError` sobe. Se nenhuma sobrar e houver puladas, levantar `PublicToolError("NO_ANALYZABLE_QUERIES", "None of the queries could be planned. First reason: {reason}")`.
- [ ] **Step 4:** repetir o Step 2 e rodar `tests/unit/index tests/unit/sql tests/integration/test_hypopg_tuning_sessions.py` → PASS. Nos mocks de `test_dta_calc.py`, incluir a resposta do `EXPLAIN` base.
- [ ] **Step 5:** commit `fix: skip queries that cannot be planned in index analysis`.

### Task 3.4: Tamanho, estatísticas e limite de tempo

**Files:**
- Modify: `src/pgscope/index/index_opt_base.py` (`_run_prechecks`, `_estimate_index_size`, `_estimate_index_size_internal`)
- Modify: `src/pgscope/index/dta_calc.py` (`_enumerate_greedy`, `generate_candidates`)
- Test: `tests/unit/index/test_dta_calc.py`, `tests/integration/test_index_analysis_coverage.py`

**Interfaces:**
- `_estimate_index_size_internal(stats)` passa a ler `total_width` e `row_count`: `int(max(row_count, 0) * (total_width + 12) / 0.9)`. São 8 bytes de cabeçalho e 4 de ponteiro por linha, com páginas 90% cheias.

- [ ] **Step 1:** testes que falham. O primeiro substitui `test_ndistinct_handling`:

```python
@pytest.mark.parametrize(("rows", "width", "expected"), [(1_000_000, 8, 22_222_222), (0, 8, 0), (-1, 8, 0)])
def test_index_size_uses_row_count(create_dta, rows, width, expected):
    assert create_dta._estimate_index_size_internal({"total_width": width, "row_count": rows}) == expected


async def test_autoanalyze_satisfies_precheck(create_dta):
    ...
    # resposta {"analyzed_at": "2024-01-01"} -> _run_prechecks devolve None; {"analyzed_at": None} -> erro com "ANALYZE"


async def test_greedy_stops_inside_a_round(create_dta):
    ...
    # 50 candidatos; _check_time devolve False, False e depois True -> _evaluate_configuration_cost chamado 2 vezes
```

- [ ] **Step 2:** `uv run pytest -q tests/unit/index/test_dta_calc.py` → FAIL.
- [ ] **Step 3:** implementar:
  - Pré-checagem: `SELECT max(greatest(last_analyze, last_autoanalyze)) AS analyzed_at FROM pg_stat_user_tables`.
  - `_estimate_index_size`: somar `avg_width` das colunas e trazer `reltuples` como `row_count`, da mesma tabela resolvida por `to_regclass`.
  - `_enumerate_greedy`: chamar `_check_time()` no início de cada candidato e sair do laço; o melhor já achado na rodada é mantido.
  - `generate_candidates`: remover a leitura de `hypopg_relation_size`. Os nomes nunca batem, então ela não tem efeito. Remover também a criação dos índices hipotéticos que só servia a ela.
- [ ] **Step 4:** repetir o Step 2 → PASS.
- [ ] **Step 5:** teste de integração `test_size_budget_is_enforced`: tabela com 200 mil linhas. Com `max_index_size_mb=1`, nenhuma recomendação; com `100`, uma, e `estimated_size_bytes` entre metade e o dobro de `pg_relation_size` do índice real criado em seguida.
- [ ] **Step 6:** `uv run pytest -q tests/integration/dta tests/integration/test_index_analysis_coverage.py`. O tamanho entra na função de escolha, então recomendações podem mudar. Para cada teste antigo que falhar, conferir que a nova escolha tem custo menor ou igual a 90% do inicial antes de ajustar o valor esperado; se não tiver, parar e avisar.
- [ ] **Step 7:** commit `fix: size indexes by row count and honor the time budget`.

### Task 3.5: Resposta enxuta e falha declarada

**Files:**
- Modify: `src/pgscope/index/presentation.py` (`_execute_analysis`), `src/pgscope/index/index_opt_base.py` (`analyze_workload`), `README.md`, `README.pt-BR.md`
- Test: `tests/unit/index/test_dta_calc.py`, `tests/unit/index/test_presentation.py` (novo)

- [ ] **Step 1:** testes que falham:

```python
async def test_trace_is_off_by_default(monkeypatch): ...  # sem a variável: "_langfuse_trace" ausente; com "true": presente
async def test_analysis_failure_propagates(): ...  # _generate_recommendations levanta RuntimeError -> _execute_analysis levanta RuntimeError
async def test_missing_hypopg_is_still_guidance(): ...  # pré-checagem com erro -> {"error": <mensagem de instalação>}
```

- [ ] **Step 2:** `uv run pytest -q tests/unit/index` → FAIL.
- [ ] **Step 3:** mudar o padrão da variável para `"false"`. Em `analyze_workload`, o `except` marca `failed = True` e relança, mantendo o `finally` que limpa o HypoPG. Em `_execute_analysis`, remover o `except Exception`. `session.error` fica só para as pré-checagens. Atualizar os testes que liam `session.error == "The operation failed."`.
- [ ] **Step 4:** repetir o Step 2 → PASS.
- [ ] **Step 5:** nos dois READMEs, trocar "We also show the work done in each round" por um texto que cite `PGSCOPE_INCLUDE_LANGFUSE_TRACE=true`, e descrever `skipped_queries`.
- [ ] **Step 6:** commit `fix: raise index analysis failures and trim the response`.
- [ ] **Step 7:** rodar a integração completa e abrir o PR 3.

---

## Fora deste plano

- A ordem em que as recomendações são aplicadas (`index_apply_order`) pode não seguir a ordem da busca. A mensagem de instalação do `hypopg` cita `execute_query`, que não existe. São os dois achados menores que a auditoria deixou de fora.
- Com o banco fora do ar, cada ferramenta ainda espera até 30 segundos. A tarefa 1.6 resolve só a partida.
