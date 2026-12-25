# pgscope em Go, etapa 5: saúde, consultas caras e `explain_query`

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `analyze_db_health`, `get_top_queries` e `explain_query` em um ou vários bancos, com HypoPG, troca de parâmetros (`$1`) por valores e o caminho próprio do PostgreSQL 15.

**Architecture:** `domain/health` avalia as verificações e monta o relatório; `domain/plan` escolhe valores para parâmetros e escreve o plano em texto; `adapters/postgres` tem o SQL da saúde, de `pg_stat_statements`, das estatísticas de coluna e do HypoPG; `adapters/sqlparse` acha os parâmetros, as comparações e monta a definição do índice hipotético; `app.Health` e `app.Executor.Explain` orquestram por `app.Across`; `adapters/mcpserver` registra as três ferramentas.

**Tech Stack:** Go 1.27, go-sdk v1.9.1, pgx v5.13.0, pg_query_go v18.1.0. Sem dependência nova.

**Spec:** `docs/superpowers/specs/2026-12-23-pgscope-go-design.md`, seções 6 a 9, 11 e 13.

## Global Constraints

- Base e destino dos PRs: `main-go`. Commits em inglês, Conventional Commits, assunto com até 72 caracteres, sem atribuição a IA. Corpo do PR em pt-BR.
- `domain` importa só a biblioteca padrão e `domain`. `app` importa `domain`. Um adaptador não importa outro. Sem estado global mutável.
- Nenhuma mensagem, log ou erro contém URI, senha, token, SQL, valor de argumento ou texto do driver.
- SQL do cliente só roda por `app.Executor` (agora também `Explain`). Consultas do próprio pgscope usam parâmetros do pgx; nomes vindos do catálogo passam por `pgx.Identifier.Sanitize`.
- Prazo por banco: 30 s (`readTimeout`) para saúde, consultas caras e `explain_query`, exceto `analyze=true` no modo `unrestricted`, sem prazo (desenho, seção 8).
- Limite de resposta: `share(MaxResultBytes, databases)` por banco, como no catálogo.
- Referência: tag `v0.12.3` (`src/pgscope/{database_health,top_queries,explain,artifacts.py,application/health_service.py,server.py}`, `src/pgscope/sql/{bind_params,extension_utils,index}.py`) e seus testes. Portar os casos relevantes; códigos e mensagens de erro são os do Python, salvo as diferenças abaixo.
- Não alterar `.releaserc.json`, `Dockerfile`, `docker-entrypoint.sh`, `smithery.yaml`, `scripts/`, `CHANGELOG.md`, `README*` nem workflows de release.

## Review Focus

1. **Escapar do somente leitura pelo `explain_query`:** `analyze=true` no modo `restricted`; texto com `;` e um segundo comando; `analyze=true` com vários bancos; valor de `pg_stats` com `'`, `\`, `$1` ou `*/` virando literal; índice hipotético com `"); DROP ...`, dois `CREATE INDEX` no mesmo texto ou função de `public` na expressão. Todos recusados, e a tabela continua existindo.
2. **Índice hipotético que sobra:** depois de erro no `EXPLAIN`, de cancelamento e de prazo vencido, a próxima sessão na mesma conexão não vê o índice.
3. **Troca de parâmetros:** `$1` dentro de texto, comentário ou nome entre aspas não é trocado; o texto trocado tem os mesmos comandos; fuzzing não acha texto que mude de forma.
4. **Saúde:** uma verificação sem permissão (`42501`) vira `unavailable` sem derrubar as outras do mesmo banco; o sono da réplica respeita o cancelamento.
5. **Tamanho:** plano, relatório e lista de consultas grandes dão `truncated` ou `RESULT_TOO_LARGE`, nunca resposta acima do limite.
6. **Confirmação:** `explain_query` com `analyze=true` e `DELETE` sem `WHERE` pergunta; sem `analyze` não pergunta; texto com dois comandos é recusado antes da pergunta.

## Fatos verificados

Testados em 2026-12-24 com pgx v5.13.0 e as imagens `postgres-hypopg:15` (15.20) e `:18` (18.7):

- PG 15 não tem `GENERIC_PLAN`: `EXPLAIN (GENERIC_PLAN) ... $1` falha ("there is no parameter $1"). Esse é o caminho próprio do 15: sempre trocar os parâmetros.
- PG 18: `EXPLAIN (ANALYZE, GENERIC_PLAN)` dá "EXPLAIN options ANALYZE and GENERIC_PLAN cannot be used together". É o erro do Python com `analyze=true` e parâmetros.
- PG 18: `GENERIC_PLAN` aceita `name LIKE $1` (sai `Filter: (name ~~ $1)`) e números com lacuna (`$2` e `$3` sem `$1`). A regra do `LIKE` no Python é de qualidade do plano, não de erro.
- `pg_stat_statements` grava `interval '1 day'` como `interval $1` e `LIMIT 10` como `LIMIT $3`. `interval $1` é erro de sintaxe para o servidor (e para o parser).
- `EXPLAIN UPDATE`, `EXPLAIN INSERT` e `EXPLAIN CREATE TABLE AS`, sem `ANALYZE`, rodam em transação `READ ONLY` no 15 e no 18.
- `hypopg_create_index` funciona em transação `READ ONLY`; o índice sobrevive a `ROLLBACK`; `DISCARD ALL` o remove. O nome dado é ignorado (`<13622>btree_t_name`). Um texto com dois `CREATE INDEX` cria dois; um texto que não é `CREATE INDEX` dá só `WARNING` e nenhuma linha.
- Depois de um erro na transação, `hypopg_reset()` falha (`25P02`); com `ROLLBACK TO SAVEPOINT`, funciona.
- `PgConn().Prepare(ctx, "", sql, nil)` em transação `READ ONLY` (com `QueryExecModeExec`) descreve sem executar: `lower(name) = $1` → `text`, `id > $2` → `int4`, `LIMIT $4` → `int8`, `IN ($1,$2)` e `BETWEEN` → `int4`, `SELECT $1` → `text`, `UPDATE ... SET v = $1` → `numeric`. `created > now() - $3` falha com `42883` e aborta a transação; dois comandos dão `42601`.
- A troca do Python para `lower(name) = $1` (`lower(name) = 44`) falha com `42883`.
- `pg_stats.most_common_vals::text::text[]` é lido pelo pgx como `[]string`; `histogram_bounds` de `numeric`, como `[]*string`.
- `server_version_num` não vem em `ParameterStatus`; `current_setting('server_version_num')::int` dá `150020` e `180007`.
- `pg_stat_checkpointer` não existe no 15; `pg_stat_bgwriter.checkpoints_timed` não existe no 18. `current_setting('reserved_connections', true)` é `NULL` no 15.
- `EXTRACT(EPOCH FROM ...)` e `100.0 * a / b` são `numeric`, que a regra de valores escreve como texto: o SQL converte para `float8`.
- O SQL de saúde e de `pg_stat_statements` do Python roda no 15 e no 18 dentro de `BEGIN READ ONLY` com `search_path = pg_catalog, public, pg_temp`.
- A imagem de teste aceita `-c shared_preload_libraries=pg_stat_statements` e `CREATE EXTENSION pg_stat_statements`.

## Diferenças do Python (acrescentar à seção 11 do desenho, a partir do 41)

- `analyze_db_health`: tipo inválido dá `INVALID_HEALTH_TYPE` com mensagem fixa, sem repetir o valor. Só o relatório estruturado (`summary` de cada achado continua).
- `get_top_queries`: `sort_by` inválido e `limit` menor que 1 dão `INVALID_ARGUMENT` (o Python dava `INTERNAL_ERROR` ou `SQL_ERROR`). Frações e tempos saem como número. A lista é cortada pelo limite de bytes, com `truncated: true`. `pg_stat_statements` e `hypopg` funcionam em qualquer schema: as chamadas são qualificadas pelo schema da extensão.
- `explain_query` aceita um único comando; texto com mais de um, ou que o parser não lê, dá `SQL_VALIDATION_FAILED`. O Python executava os comandos depois do `;`.
- `explain_query` sem `analyze`, no modo `unrestricted`, roda em transação desfeita no fim e com prazo de 30 s; o Python confirmava a transação e não tinha prazo.
- `analyze=true` com índices hipotéticos dá `INVALID_ARGUMENT` (o Python dava `INTERNAL_ERROR` com o mesmo texto). Com vários bancos, também `INVALID_ARGUMENT`.
- Parâmetros: com `analyze=true` são sempre trocados por valores (o Python falhava no 16 ou mais novo). `interval $n` é sempre trocado, mesmo com `GENERIC_PLAN`. `LIKE` é achado pelo parser, não por expressão regular.
- O tipo de cada parâmetro vem do PostgreSQL: `lower(name) = $1` recebe texto. Valores de amostra são lidos como arrays de verdade.
- Índice hipotético: cada definição precisa ser um único `CREATE INDEX`; `columns` precisa ter ao menos um item; o nome não é enviado (o HypoPG cria o seu). Definição inválida dá `INVALID_ARGUMENT`.
- Plano: `data = {"plan": <primeiro item do EXPLAIN em JSON>, "text": "<plano legível>"}`.

## Fora desta etapa

`analyze_workload_indexes`, `analyze_query_indexes`, comparação de planos (`create_plan_diff`), prompts (etapa 6). Comparação automática com o Python (seção 11.3), que cobre as etapas 5 e 6 juntas.

## Entrega

Uma tarefa por agente, com revisão. PR A: tarefas 1 e 2 (saúde). PR B: tarefa 3 (consultas caras). PR C: tarefas 4 e 5 (texto do plano e análise de parâmetros, sem ferramenta). PR D: tarefas 6 e 7 (`explain_query`). Cada PR é mesclado em `main-go` com CI verde nas versões 15 a 18.

---

### Task 1: domínio da saúde

**Files:** Create `internal/domain/health/{report.go,checks.go}` (+ testes).

**Interfaces produced:**

```go
type Status string // "ok", "unavailable", "warning", "critical", nessa ordem de gravidade
type Finding struct {
	Check, HealthType, Scope string // "index.invalid", "index", "database" ou "instance"
	Status                   Status
	Summary                  string
	Metrics                  map[string]any   // só int64, float64 finito, string, bool ou nil
	Items                    []map[string]any // no máximo 100; acima disso Truncated
	Truncated                bool
}
type Report struct{ Database string; Status Status; Findings []Finding }
// Types lê "index, buffer" ou "all"; devolve os tipos na ordem de execução do Python. Erro: INVALID_HEALTH_TYPE.
func Types(spec string) ([]string, error)
func NewReport(database string, findings []Finding) Report // status = o mais grave
```

- Tabela `CHECKS` de `findings.py` (id → rótulo, escopo) e os limiares padrão de cada classe Python como constantes.
- Uma função pura por verificação, com entrada tipada (structs com os campos das consultas): índices inválidos, duplicados, inchados, pouco usados; conexões; wraparound; sequências; replicação (recebe a defasagem confirmada); buffer de índices e de tabelas; bloqueios (recebe até 21 pares); restrições inválidas; transações longas; segurando `xmin`; tuplas mortas; contadores do banco; checkpoints. Resumo, métricas, itens e status idênticos aos do Python, inclusive os textos (`MAX_TEXT_TABLES`, `MAX_SESSIONS`, "Additional ... omitted").
- `float` não finito vira `nil`; os `Decimal` inteiros do Python já chegam como `int64`.
- Mensagem de `INVALID_HEALTH_TYPE`: `Invalid health types provided. Valid values are: <lista ordenada>. Please try again with a comma-separated list of valid health types.`

- [ ] Portar os casos puros de `tests/unit/database_health/{test_findings,test_structured_findings,test_new_checks,test_review_improvements,test_sequence_regressions,test_replication_regressions}.py`.
- [ ] Testes de `Types`: espaços, repetidos, `all` com outros, vazio, desconhecido.
- [ ] Commit `feat: evaluate database health findings`.

### Task 2: `analyze_db_health`

**Files:** Create `internal/app/health.go`, `internal/adapters/postgres/health.go`, `internal/adapters/mcpserver/health.go` (+ testes); Modify `internal/app/session.go` (e fakes), `internal/adapters/postgres/pool.go`, `mcpserver/server.go`, `cmd/pgscope/main.go`; Test `test/integration/health_test.go`.

**Interfaces:**
- Consumes: `health.Types`, `health.NewReport`, as funções da tarefa 1, `app.Across`, `share`.
- Produces:

```go
// app.Session ganha:
// Savepoint runs fn after SAVEPOINT; an error of fn rolls back to it, so the transaction goes on.
Savepoint(ctx context.Context, fn func() error) error

// app
type HealthReader interface {
	Database(ctx context.Context, s Session) (string, error)
	// Check runs the checks of one health type, in the order of the Python version.
	Check(ctx context.Context, s Session, healthType string) ([]health.Finding, error)
}
func NewHealth(p *Pools, r HealthReader, maxBytes int) *Health
func (h *Health) Analyze(ctx context.Context, databases []string, spec string, cost func(health.Report) int) ([]Outcome[health.Report], error)
```

- `Types` roda antes de `Across`: erro é da chamada inteira. Sessão: `ReadOnly`, 30 s (`catalogSession`). Relatório acima da parcela: `RESULT_TOO_LARGE` naquele banco.
- `postgres.Health` tem o SQL do Python, com `::float8` nos segundos e porcentagens e `::int8` nas contagens. Checkpoint: `pg_stat_checkpointer` a partir de `170000`, senão `pg_stat_bgwriter`.
- As consultas que o Python protegia de `InsufficientPrivilege` rodam em `s.Savepoint`; `denied(err)` reconhece o erro público de SQLSTATE `42501` (o texto é do próprio pacote) e a verificação sai `unavailable`. Outro erro falha o banco, como no Python.
- Replicação: segunda leitura depois de `Recheck` (campo, padrão 1 s), com `select` no `ctx`.
- Ferramenta `analyze_db_health` por `addDatabaseTool`: entrada `target` + `health_type` (padrão `all`); descrição, título e `readOnlyHint` de `server.py` v0.12.3 (lista gerada de `health.Types`). `data` = `Report` com os nomes JSON do Python (`check`, `health_type`, `scope`, `status`, `summary`, `metrics`, `items`, `truncated`).

- [ ] Testes de `Health` com fakes: ordem, tipo inválido, dois bancos, um fora do ar, relatório grande.
- [ ] Integração (porte de `tests/integration/test_health_review.py`): índice inválido e duplicado, tuplas mortas, sessão bloqueada, sequência perto do fim, transação longa, role sem permissão em uma visão (`REVOKE`) dando `unavailable` e as outras `ok`; checkpoint no 15 e no 18 pela matriz da CI.
- [ ] Commit `feat: add analyze_db_health for one or several databases`.

### Task 3: `get_top_queries`

**Files:** Create `internal/adapters/postgres/workload.go`, `internal/adapters/mcpserver/workload.go` (+ testes); Modify `internal/app/{health.go,errors.go}`, `mcpserver/envelope.go`, `cmd/pgscope/main.go`, `test/integration/postgres_test.go`; Test `test/integration/top_queries_test.go`.

**Interfaces:**

```go
// app.HealthReader ganha:
// TopQueries reads pg_stat_statements of the current database. sortBy is "resources", "mean_time" or "total_time".
TopQueries(ctx context.Context, s Session, sortBy string, limit int, b Bounds) (Page, error)
func (h *Health) TopQueries(ctx context.Context, databases []string, sortBy string, limit int) ([]Outcome[Page], error)
// app
func ErrExtensionNotInstalled(name string) *fault.Error // EXTENSION_NOT_INSTALLED, retryable false
```

- Validação antes de `Across`: `sort_by` (padrão `resources`) fora dos três e `limit` (padrão 10) menor que 1 dão `INVALID_ARGUMENT` com mensagem fixa.
- Extensão: `extensionSchema(ctx, s, name)` no adaptador (`pg_extension` + `pg_namespace`), reutilizado na tarefa 6. Ausente: `EXTENSION_NOT_INSTALLED`, mensagem `The pg_stat_statements extension is not installed in this database. Install it with CREATE EXTENSION pg_stat_statements; the server also needs shared_preload_libraries = 'pg_stat_statements'.`
- SQL: o do Python só para PG ≥ 13 (colunas `*_exec_time`, `wal_bytes`), `FROM <schema>.pg_stat_statements`, frações `::float8`, `LIMIT $1` só na ordenação por tempo; `resources` ignora `limit` e usa o limiar 0,05, como no Python. Lido por `s.Select` com `Bounds{Bytes: parcela}`.
- `data = {"queries": [...]}`, linhas cruas na ordem das colunas; `Page.Limit != ""` vira `truncated: true`. `addRawDatabaseTool` passa a receber `convert func(A) (T, bool)` (o `execute_sql` usa `whole`).
- O contêiner de teste sobe com `-c shared_preload_libraries=pg_stat_statements`.

- [ ] Portar `tests/unit/top_queries/test_top_queries_calc.py` e `tests/integration/test_top_queries_integration.py`; casos: extensão ausente, extensão em outro schema, cada `sort_by`, `limit` inválido, corte por bytes, dois bancos.
- [ ] Commit `feat: add get_top_queries for one or several databases`.

### Task 4: plano em texto

**Files:** Create `internal/domain/plan/{text.go,text_test.go}`.

```go
// Text writes the plan the way ExplainPlanArtifact.to_text does. plan is one item of EXPLAIN (FORMAT JSON).
func Text(plan []byte) (string, error) // error when "Plan" is missing or malformed
```

- Porte de `PlanNode.from_json_data` e `_format_plan_node`: `Planning Time`/`Execution Time` com 3 casas, `→ Tipo (Cost: a..b)`, ` on relação`, `[Rows: n]`, `[Actual: ...]`, `Filter` cortado em 100 caracteres, `Buffers`, recuo de dois espaços por nível.
- [ ] Portar os casos de formatação de `tests/unit/explain/test_explain_plan.py`.
- [ ] Commit `feat: render explain plans as text`.

### Task 5: parâmetros e índices hipotéticos no parser

**Files:** Create `internal/domain/plan/{params.go,params_test.go}`, `internal/adapters/sqlparse/{bind.go,bind_test.go,hypothetical.go,hypothetical_test.go}`; Modify `sqlparse/fuzz_test.go`.

**Interfaces:**

```go
// domain/plan
type Parameter struct {
	Number, Start, End int    // bytes in the text, from the scanner
	Keyword            string // "LIMIT", "OFFSET", "INTERVAL" or "": the token before it
	Tables             []string // SQL names the compared column may belong to
	Column             string   // SQL name of the column compared directly with it, or ""
	Comparison         string   // "=", "<>", "<", ">", "<=", ">=", "lower", "upper", "like", "any" or ""
}
type ColumnStats struct {
	DataType                      string
	CommonValues, HistogramBounds []*string
	CommonFreqs                   []float64
}
// Literal chooses the SQL constant for p: keyword value, then statistics, then the server type, then the text around it.
func Literal(p Parameter, serverType string, stats *ColumnStats, before, after string) string

// app (implemented by sqlparse)
type Binder interface {
	Parameters(sql string) (params []plan.Parameter, like bool, err error) // only of a single statement
	Replace(sql string, literals []string) (string, error) // SQL_VALIDATION_FAILED if the statements change
	// HypotheticalIndex builds "CREATE INDEX ON t USING m (cols)" and the facts of SELECT hypopg_create_index('<it>').
	HypotheticalIndex(table string, columns []string, using string) (definition string, facts access.Facts, err error)
}
```

- `Parameters`: posições pelo `pg.Scan` (como `find_parameters`), comparações pelo porte de `ColumnCollector`/`TableAliasVisitor`/`cte_references` só para `SelectStmt`; texto que não analisa dá `SQL_VALIDATION_FAILED`. `like` = há `A_Expr` de `LIKE` ou `ILIKE`.
- `Literal`: porte de `_KEYWORD_VALUES`, `_get_literal`, `_get_bound_values`, `_get_sample_value`, `_get_generic_replacement`/`_guess_literal`. Sem estatística, o tipo do servidor escolhe (`int*` 41, `numeric`/`float*` 41.5, data/hora `'2023-01-01'`, `bool` true, `uuid` zeros, texto `'sample_value'` ou `'%test%'` em `like`). Tipo vazio (descrição falhou): heurística de texto do Python.
- Constante sempre fechada: `'...'` com `''` (as sessões fixam `standard_conforming_strings = on`); número só se finito; nunca byte zero.
- `Replace` troca de trás para frente e compara número e tipo de comando antes e depois.
- `HypotheticalIndex`: `columns` não vazio, `using` padrão `btree`; o texto montado precisa analisar como um único `IndexStmt`, senão `INVALID_ARGUMENT` (`Each hypothetical index must be a single CREATE INDEX definition.`). Os fatos vêm de `Inspect` sobre a chamada, que já visita o texto do índice.

- [ ] Portar `tests/unit/sql/test_bind_params.py` (casos de parser e de valor; `lower(name) = $1` passa a ser texto).
- [ ] Testes: `$1` em texto, comentário, nome entre aspas, `$$...$$`; `interval $1`; CTE com nome de tabela; valor com `'`, `\`, `$1`, `*/`; dois `CREATE INDEX`; `"x); DROP TABLE t; --"`.
- [ ] Fuzz: para qualquer texto e valores, `Replace` devolve erro ou o mesmo número e tipo de comandos.
- [ ] Commit `feat: find bind parameters and build hypothetical indexes`.

### Task 6: troca de parâmetros e HypoPG na sessão

**Files:** Create `internal/adapters/postgres/{bind.go,hypopg.go}`, `internal/app/bind.go` (+ testes); Modify `internal/app/session.go` (e fakes).

**Interfaces:**

```go
// app.Session ganha:
Describe(ctx context.Context, sql string) ([]string, error) // type name of each $n, without running sql
ColumnStats(ctx context.Context, table, column string) (*plan.ColumnStats, error) // nil when unknown
// WithIndexes creates hypothetical indexes, runs fn, and removes them whatever happens. EXTENSION_NOT_INSTALLED without hypopg.
WithIndexes(ctx context.Context, definitions []string, fn func(context.Context) error) error

// app, unexported
// bind returns the text to explain and whether it needs GENERIC_PLAN.
func (e *Executor) bind(ctx context.Context, s Session, sql string, analyze bool) (string, bool, error)
```

- `bind`: versão por `current_setting('server_version_num')::int`. `GENERIC_PLAN` quando versão ≥ 160000, sem `analyze`, com parâmetros e sem `like`; mesmo assim os `interval $n` são trocados. Senão, todos são trocados: `Describe` dentro de `s.Savepoint` (falha → tipos vazios), `ColumnStats` por (tabela, coluna) com cache da chamada, `plan.Literal`, `Binder.Replace`.
- `Describe`: `PgConn().Prepare(ctx, "", sql, nil)` e nome do tipo pelo `TypeMap` (OID sem nome → vazio).
- `ColumnStats`: SQL de `_get_column_statistics` com `to_regclass($1)` e arrays por `::text::text[]`.
- `WithIndexes`: schema do `hypopg` por `extensionSchema`; `SAVEPOINT`, `<schema>.hypopg_reset()`, `<schema>.hypopg_create_index($1)` por definição (exatamente uma linha), `fn`; erro → `ROLLBACK TO SAVEPOINT`; `hypopg_reset()` sempre no fim, também com `ctx` vencido (contexto de limpeza, como no `ROLLBACK` da sessão). Se mesmo assim falhar, o `DISCARD ALL` da devolução remove os índices.

- [ ] Integração: índice hipotético muda o plano; some depois de erro, cancelamento e prazo; `hypopg` em schema fora do `search_path`; `Describe` dos casos de "Fatos verificados"; estatística com vírgula e aspas no valor.
- [ ] Commit `feat: replace bind parameters with sampled values`.

### Task 7: `explain_query`

**Files:** Create `internal/app/explain.go`, `internal/adapters/mcpserver/explain.go` (+ testes); Modify `internal/app/executor.go`, `mcpserver/{execute.go,server.go}`, `cmd/pgscope/main.go`; Test `test/integration/explain_test.go`, `security_test.go`, `confirmation_test.go`.

**Interfaces:**

```go
type HypotheticalIndex struct{ Table string; Columns []string; Using string }
type ExplainRequest struct {
	SQL       string
	Databases []string
	Analyze   bool
	Indexes   []HypotheticalIndex
}
type Explanation struct {
	Plan json.RawMessage // first item of EXPLAIN (FORMAT JSON)
	Text string
}
func (e *Executor) Explain(ctx context.Context, r ExplainRequest) ([]Outcome[Explanation], error)
// Confirms reports whether Explain runs the statement for real: analyze in one database, unrestricted mode.
func (e *Executor) Confirms(r ExplainRequest) bool
// NewExecutor ganha o Binder.
```

Antes de `Across`, nesta ordem: `Inspect` com um comando só (senão `SQL_VALIDATION_FAILED`); `analyze` com índices ou com 2+ bancos → `INVALID_ARGUMENT`; `analyze` no `restricted` → `SQL_VALIDATION_FAILED` (como o Python); `CheckRestricted` quando `restricted` ou 2+ bancos ("confiável"); `Binder.HypotheticalIndex` de cada índice, com `CheckRestricted` dos fatos quando confiável.

| Caminho | Sessão | Como roda |
|---|---|---|
| confiável | `ReadOnly`, 30 s, `Untrusted` dos nomes do SQL e dos índices | `bind`, `CheckRestricted` do `EXPLAIN` final, `s.Read` (dentro de `WithIndexes` se houver índices) |
| 1 banco, `unrestricted`, sem `analyze` | sem `ReadOnly` (vale o `search_path` da role), 30 s | igual, sem as checagens |
| 1 banco, `unrestricted`, `analyze` | sessão de 30 s só para `bind` | `Pool.Script("EXPLAIN (FORMAT JSON, ANALYZE) " + texto)`, sem prazo, confirmado como no Python |

- Opções: `FORMAT JSON`, mais `GENERIC_PLAN`, `COSTS TRUE` com índices, `ANALYZE`. O plano vem da coluna `QUERY PLAN`; `plan.Text` gera o texto; `Cost(plan) + Cost(texto)` acima da parcela → `RESULT_TOO_LARGE`.
- Ferramenta: entrada `target`, `sql` (até 1 MiB), `analyze`, `hypothetical_indexes` (`table`, `columns`, `using`); descrição e anotações de `server.py` v0.12.3. Quando `Confirms`, `c.check(ctx, sql, banco)` antes de `Explain`, com o `Destructive` do texto do cliente. Resposta por `addDatabaseTool`.

- [ ] Testes do `Executor` com fakes: tabela dos caminhos, ordem das recusas, `GENERIC_PLAN` por versão (150000, 160000), `analyze` sempre troca.
- [ ] Integração (porte de `tests/unit/explain/test_server*.py`, `test_explain_plan_real_db.py`, `test_hypopg_affinity.py`, `tests/integration/test_ci_hypopg_requirement.py`): consulta de `pg_stat_statements` com `$n` e `interval $1` no 15 e no 18; `analyze` com parâmetros; índice hipotético; dois bancos; `hypopg` ausente; Review Focus 1, 2 e 6.
- [ ] Commit `feat: add explain_query with hypothetical indexes`.

## Limites conhecidos

- Índices duplicados comparam as colunas lidas do texto de `pg_get_indexdef` cortado em `, `, como no Python: expressão com vírgula é comparada em pedaços.
- Se o PostgreSQL não descreve os parâmetros (`now() - $1`, sintaxe que só o servidor recusa), os valores vêm da heurística de texto do Python.
- `explain_query` com `analyze=true` no modo `unrestricted` executa e confirma o comando, sem prazo; só o cancelamento o interrompe.
- A segunda leitura da réplica soma 1 s por banco com defasagem alta.
- O plano em JSON é lido inteiro antes de ser medido.
