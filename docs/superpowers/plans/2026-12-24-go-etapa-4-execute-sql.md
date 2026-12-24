# pgscope em Go, etapa 4: `execute_sql`

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `execute_sql` em um ou vários bancos, com limites, paginação (`fetch_query_page`), confirmação de comandos destrutivos e limite de tamanho também nas ferramentas de catálogo.

**Architecture:** `domain/query` resolve limites; `adapters/postgres` lê linhas por cursor e já as codifica em JSON, parando no limite; `app.Executor` escolhe o caminho (script livre, leitura limitada, vários bancos, página); `adapters/sqlparse` diz se o SQL é um `SELECT` único, paginável ou destrutivo; `adapters/mcpserver` monta a resposta e a confirmação.

**Tech Stack:** Go 1.27, go-sdk v1.9.1, pgx v5.13.0, pg_query_go v18.1.0. Sem dependência nova.

**Spec:** `docs/superpowers/specs/2026-12-23-pgscope-go-design.md`, seções 6 a 9 e 11.

## Global Constraints

- Base e destino dos PRs: `main-go`. Commits em inglês, Conventional Commits, assunto com até 72 caracteres, sem atribuição a IA. Corpo do PR em pt-BR.
- `domain` importa só a biblioteca padrão e `domain`. `app` importa `domain`. Um adaptador não importa outro. Sem estado global mutável.
- Nenhuma mensagem, log ou erro contém URI, senha, token, SQL ou texto do driver.
- SQL do cliente só roda por `app.Executor`. Caminho limitado: transação `READ ONLY`, `search_path` fixo, checagem `Session.Untrusted`.
- Referência: tag `v0.12.3` (`src/pgscope/{query_limits,pagination,confirmation.py,application/query_service.py,server.py}`) e seus testes. Portar os casos de teste relevantes; códigos e mensagens de erro são os do Python.
- Configuração já lida em `config.Config.Query` e `.Pagination`; não criar variável nova.
- Não alterar `.releaserc.json`, `Dockerfile`, `docker-entrypoint.sh`, `smithery.yaml`, `scripts/`, `CHANGELOG.md`, `README*` nem workflows de release.

## Review Focus

1. **Resultado enorme** (`SELECT * FROM generate_series(1,1e9)`, linhas de vários MB): a leitura para no limite, sem acumular na memória.
2. **Escapar do somente leitura** com guardrails, paginação ou vários bancos (dois comandos, `COMMIT`, CTE com `DELETE`, `SELECT INTO`, `FOR UPDATE`, função de `public`): recusado em todos.
3. **Comando que trava a conexão** (`COPY ... FROM STDIN`) no modo livre: recusado antes de chegar ao banco.
4. **Estado de confirmação reaproveitado** (outro SQL, outro banco, vencido, adulterado): não executa.
5. **Cursor usado duas vezes ou ao mesmo tempo**: uma só página; falha na página mantém o cursor.

## Fatos verificados

Testados em 2026-12-24 com pgx v5.13.0 e PostgreSQL 18:

- Com `QueryExecModeExec`, `DECLARE c NO SCROLL CURSOR FOR <select com $1, $2 e comentário no fim>` aceita parâmetros, e `FETCH` devolve os valores em formato texto.
- `pgtype.Array[pgtype.Text]` lê `{{1,NULL},{3,4}}` com as dimensões.
- `timestamptz` sai como `2026-12-24 20:28:45.500501+00` com `DateStyle=ISO`.
- `conn.PgConn().Exec` (protocolo simples) roda `VACUUM` sozinho e vários comandos; após `BEGIN; INSERT`, `TxStatus()` é `T`.
- `COPY t FROM STDIN` por esse caminho só termina quando o contexto vence.
- `pg.Deparse` reescreve um `SELECT` preservando aspas e qualificadores; `'%\'` vira `E'%\\'`.
- O SDK repete o JSON de `structuredContent` como texto em `content`: a resposta tem cerca do dobro do JSON.

## Diferenças do Python (acrescentar à seção 11 do desenho, a partir do 24)

- `sql` é obrigatório (o Python tinha o padrão `all`).
- `DATABASE_QUERY_MAX_RESULT_BYTES` vale sempre, inclusive sem guardrails: a resposta sai com `truncated: true` e `limit_reached: "max_result_bytes"`.
- `DATABASE_QUERY_MAX_CONCURRENCY` vale por banco.
- `COPY ... FROM STDIN` e `TO STDOUT` são recusados.
- Paginação por chave continua depois de `NaN` e infinito.
- SQL com mais de 1 MiB dá `INVALID_ARGUMENT`.
- Catálogo: listas acima do limite de tamanho saem com `truncated: true`; `get_object_details` acima do limite dá `RESULT_TOO_LARGE`.
- Valores: intervalos e tipos sem regra própria saem como o texto do PostgreSQL.

## Fora desta etapa

`explain_query`, saúde, consultas caras, índices e prompts (etapas 5 e 6).

## Entrega

Uma tarefa por agente, com revisão. PR A: tarefa 1. PR B: tarefa 2. PR C: tarefa 3. PR D: tarefas 4 e 5. Cada PR é mesclado em `main-go` com CI verde.

---

### Task 1: limites e leitura limitada

**Files:** Create `internal/domain/query/{limits.go,limits_test.go}`, `internal/adapters/postgres/{select.go,values.go,values_test.go}`; Modify `internal/app/session.go`, `internal/adapters/postgres/pool.go`, fakes de `Session` nos testes; Test `test/integration/select_test.go`.

**Interfaces produced:**

```go
// domain/query
type Budget struct{ Enabled bool; DefaultRows, HardRows int; DefaultTimeout, HardTimeout time.Duration }
type Limits struct{ Rows int; Timeout time.Duration }
// pointers are nil when the client omitted the argument; errors: INVALID_QUERY_OPTIONS, LIMIT_EXCEEDED
func Resolve(b Budget, maxRows, timeoutSeconds *int) (Limits, error)

// app
type Bounds struct{ Rows, Bytes int } // Rows 0 = no row limit
type Page struct {
	Columns []string
	Rows    []json.RawMessage // one object per row, keys in column order, duplicates as id, id_2
	Last    []*string         // PostgreSQL text of the last row kept, for keyset cursors
	Limit   string            // "", "max_rows" or "max_result_bytes"
}
// Session gains:
Select(ctx context.Context, sql string, args []any, b Bounds) (Page, error)
// Cost of one row in a response that carries it twice: len(raw) + len(json string of raw).
func Cost(raw []byte) int
```

- `Select` usa `DECLARE ... NO SCROLL CURSOR` + `FETCH FORWARD 100`; para ao passar de `Bounds.Bytes` (soma de `Cost`) ou de `Rows`. Com `Rows > 0`, busca uma linha a mais para saber se truncou. Se a primeira linha já não cabe: `RESULT_TOO_LARGE` "The query result exceeds the response size limit.".
- Valores, a partir do texto: `int2/4/8/oid` número; `bool`; `float4/8` finito número, `NaN`/infinito `null`; `numeric` texto; `date/timestamp/timestamptz` ISO 8601 (`T`, fuso `+00:00`; `infinity` fica como texto); `bytea` hexadecimal sem `\x`; `json/jsonb` embutido sem reinterpretar (mantém os dígitos); arrays desses tipos e de texto como arrays JSON aninhados; `NULL` `null`; o resto, texto.
- A transação da sessão passa a fixar `DateStyle = ISO` e `bytea_output = hex`.

- [ ] Testes de `Resolve` (todos os casos de `tests/unit/query_limits/test_policy.py`).
- [ ] Testes de valores (tabela OID + texto → JSON) e colunas repetidas.
- [ ] Integração: limite de linhas com e sem sobra; limite de bytes; primeira linha grande demais; `generate_series(1,1000000000)` com limite responde rápido; parâmetros; cada tipo acima contra o PostgreSQL real; `DateStyle` e `bytea_output` alterados na role não mudam o JSON.
- [ ] Commit `feat: read query results with row and size limits`.

### Task 2: ferramenta `execute_sql`

**Files:** Create `internal/app/{executor.go,admission.go}` (+ testes), `internal/adapters/postgres/script.go`, `internal/adapters/mcpserver/execute.go`; Modify `internal/domain/access` (`CheckSingleSelect`), `internal/adapters/sqlparse`, `internal/app/{session.go,pools.go}`, `internal/app/reader.go` (remover: `Executor` o substitui), `mcpserver/server.go`, `cmd/pgscope/main.go`; Test `test/integration/execute_test.go`, `security_test.go`.

**Interfaces:**
- Consumes: `query.Resolve`, `Session.Select`, `app.Across`, `access.CheckRestricted`.
- Produces:

```go
// domain/access: one SelectStmt, without IntoClause, LockingClause or any data-modifying node
func CheckSingleSelect(f Facts) error // SQL_VALIDATION_FAILED "Query guardrails require a single read-only SELECT statement."

// app
type Execution struct{ Page; Command string; Elapsed time.Duration }
// Script runs sql outside a transaction of pgscope: several statements, VACUUM, DDL. Added to Pool.
Script(ctx context.Context, sql string, b Bounds) (Page, string /*command tag*/, error)
type ExecuteRequest struct{ SQL string; Databases []string; MaxRows, TimeoutSeconds *int }
func (e *Executor) Execute(ctx, ExecuteRequest) ([]Outcome[Execution], error)
```

Caminhos, nesta ordem:

| Condição | Validação | Como roda |
|---|---|---|
| 2+ bancos | `CheckRestricted` + `CheckSingleSelect` | `READ ONLY` + `Untrusted` + `Select`, limites sempre ligados |
| 1 banco, guardrails | (`CheckRestricted` se `restricted`) + `CheckSingleSelect` | igual |
| 1 banco, `restricted` | `CheckRestricted` | `READ ONLY`, 30 s, `Select` sem limite de linhas |
| 1 banco, `unrestricted` | recusa `CopyStmt` sem arquivo | `Script`, sem prazo |

- `max_rows`/`timeout_seconds` sem guardrails com um banco: `INVALID_QUERY_OPTIONS`. Com vários bancos valem sempre.
- `Script`: protocolo simples; devolve as linhas do último comando e o seu command tag; `TxStatus` `T` → `COMMIT`, `E` → `ROLLBACK`; erro → `publicError`; a conexão passa pelo `DISCARD ALL` como as outras. Lê linha a linha e para de guardar ao atingir `Bytes` (continua consumindo).
- Admissão: semáforo de `Query.MaxConcurrency` por banco, só no caminho com limites, adquirido antes da conexão, com espera limitada ao prazo da consulta (`QUERY_TIMEOUT`).
- Bytes: `(MaxResultBytes - 1024×n) / n` por banco.
- Resposta (envelope): `data = {rows, returned_rows, truncated, limit_reached, execution_time_ms, command?}`; `command` só quando não há colunas (`UPDATE 3`).
- Descrições e dicas por modo, como em `server.py` v0.12.3 (`Execute SQL` destrutiva / `Execute SQL (Read-Only)`).
- A validação do texto acontece uma vez, antes de `Across`; erro dela é da chamada inteira.

- [ ] Testes de `CheckSingleSelect`, do `Executor` com fakes (tabela dos caminhos) e da admissão.
- [ ] Integração por cliente MCP: um e vários bancos, cada modo, um banco fora do ar, `UPDATE 3`, script, `VACUUM`, `BEGIN` sem `COMMIT`, `COPY`, e os ataques do Review Focus 2.
- [ ] Commit `feat: add execute_sql for one or several databases`.

### Task 3: paginação e `fetch_query_page`

**Files:** Create `internal/adapters/sqlparse/pageable.go`, `internal/app/{cursors.go,pagination.go}` (+ testes), `internal/adapters/postgres/pageable.go`; Modify `mcpserver/execute.go`, `cmd/pgscope/main.go`; Test `test/integration/pagination_test.go`.

**Interfaces:**

```go
// app (implemented by sqlparse)
type Pageable struct{ SQL, Schema, Table, Key string; Desc bool; KeyIndex int /* position in the result, -1 with * */ }
type Paginator interface {
	Pageable(sql string) (Pageable, error)                        // PAGINATION_NOT_SUPPORTED
	Page(p Pageable, offset int, after *string) (sql string, args []any, err error) // LIMIT $n; "after" adds key > $1 (< when Desc)
}
// added to Session
UniqueKey(ctx context.Context, schema, table, column string) (bool, error) // the catalog query of eligibility.py
```

- Regras de elegibilidade: exatamente as de `eligibility.py`. O limite de linhas por página vai em `Page(...)` e em `Bounds.Rows`.
- Cursores: `eligibility`, `cursors.py` e `service.py` portados: token de 32 bytes aleatórios em base64url, guardado por SHA-256, uso único, reserva (concorrente dá `CURSOR_BUSY`), devolvido se a página falhar, TTL e capacidade de `Config.Pagination`, preso ao `principal` (`TokenInfo.UserID` ou vazio) e ao banco resolvido. Banco é reautorizado a cada página.
- Resposta sem envelope nas páginas seguintes; a primeira, pedida por `execute_sql`, vem no envelope com um banco. Campos de `PageResult`: os de `service.py`, menos `timeout_seconds`.
- Vários bancos com `pagination` → `INVALID_QUERY_OPTIONS`. Demais erros de argumento como em `server.py` (`page_size` sem modo, modo inválido, desligada, `LIMIT_EXCEEDED`).
- Paginação sempre passa por `CheckRestricted`, mesmo em `unrestricted`.

- [ ] Portar os casos de `tests/unit/pagination/*` e `tests/integration/test_pagination_{sql,security,end_to_end}.py`.
- [ ] Commit `feat: add query pagination with single-use cursors`.

### Task 4: confirmação de comandos destrutivos

**Files:** Create `internal/adapters/sqlparse/destructive.go`, `internal/adapters/mcpserver/confirm.go` (+ testes); Modify `mcpserver/{server.go,execute.go}`, `cmd/pgscope/main.go`; Test `test/integration/confirmation_test.go`.

**Interfaces:** `func Destructive(sql string) []string` (regras de `sql/destructive.py` v0.12.3; texto que não analisa → vazio). `mcpserver.New` recebe a função e `Query.ConfirmDestructive`.

- Só pergunta no caminho `Script` (um banco, `unrestricted`, sem guardrails, sem paginação nem limites).
- Primeira rodada: `InputRequests{"confirm": ElicitParams{form, confirm: boolean}}` com a mensagem de `confirmation.py` e `RequestState`.
- `RequestState` = base64(vencimento) + HMAC-SHA-256 (chave aleatória criada no início) sobre ferramenta, argumentos canônicos, principal e vencimento de 10 minutos.
- Retorno: estado válido **e** `action == "accept"` **e** `confirm == true` (booleano estrito); senão `CONFIRMATION_DECLINED`. Estado inválido ou vencido → `CONFIRMATION_DECLINED`.
- Cliente sem `elicitation` de formulário: `required` → `CONFIRMATION_UNAVAILABLE`; `when_supported` → executa.
- `explain_query` reutilizará isto na etapa 5.

- [ ] Portar `tests/unit/test_confirmation.py` e `tests/integration/test_confirmation_wire.py`; testes do Review Focus 4.
- [ ] Commit `feat: ask before destructive statements run`.

### Task 5: limite de tamanho no catálogo e nos recursos

**Files:** Modify `internal/adapters/mcpserver/{catalog.go,envelope.go,resources.go,server.go}`, `cmd/pgscope/main.go`, desenho (seção 11); Test nos mesmos pacotes.

- Parcela por banco: `MaxResultBytes / n`. A conversão de cada banco acontece dentro da goroutine dele, antes de os outros terminarem, para o excedente não ficar na memória.
- Listas (`list_schemas`, `list_objects`): mantêm itens enquanto couberem (custo `app.Cost`) e marcam `truncated: true` (`omitempty`).
- `get_object_details` e recursos que não couberem: `RESULT_TOO_LARGE`.
- [ ] Testes: lista cortada, detalhe grande, dois bancos dividindo o limite.
- [ ] Commit `feat: limit the size of catalog answers`.

## Limites conhecidos

- Um único valor gigante (centenas de MB) é lido inteiro antes de ser recusado.
- Uma chamada com muitos bancos não tem prazo total; o cliente pode cancelá-la.
- Cursores ficam em memória: reiniciar o servidor os invalida.
