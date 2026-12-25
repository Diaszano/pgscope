# pgscope em Go, etapa 6: análise de índices e prompts

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `analyze_workload_indexes` e `analyze_query_indexes` em um ou vários bancos, com a busca gulosa do Python (peso do espaço 0,5), e os três prompts.

**Architecture:** `domain/indexing` gera candidatos, estima tamanhos, faz a busca gulosa e calcula os ganhos, sem banco (o custo vem de uma interface); `domain/plan` ganha a comparação de planos; `adapters/sqlparse` acha as colunas das condições; `adapters/postgres` lê o catálogo e o `pg_stat_statements`; `app.Executor.Indexes` orquestra por `app.Across`, reaproveitando `bind`, `explainText` e `Session.WithIndexes`; `adapters/mcpserver` registra as duas ferramentas, o progresso e os prompts.

**Tech Stack:** Go 1.27, go-sdk v1.9.1, pgx v5.13.0, pg_query_go v18.1.0. Sem dependência nova.

**Spec:** `docs/superpowers/specs/2026-12-23-pgscope-go-design.md`, seções 6 a 13.

## Global Constraints

- Base e destino dos PRs: `main-go`. Commits em inglês, Conventional Commits, assunto com até 72 caracteres, sem atribuição a IA. Corpo do PR em pt-BR.
- `domain` importa só a biblioteca padrão e `domain`. `app` importa `domain`. Um adaptador não importa outro. Sem estado global mutável.
- Nenhuma mensagem, log ou erro contém URI, senha, token, SQL, valor de argumento ou texto do driver. O trace só sai na resposta, nunca no log.
- SQL do cliente e do `pg_stat_statements` só roda por `app.Executor`, e só como `EXPLAIN` sem `ANALYZE`. Consultas do próprio pgscope usam parâmetros do pgx; nomes vindos do catálogo ou do parser passam por `pgx.Identifier.Sanitize` ou viram parâmetro de `to_regclass`.
- Prazo por banco: busca de 30 s (como o Python) dentro de uma sessão de 60 s, que cobre também as verificações, os candidatos e o relatório.
- Limite de resposta: `share(MaxResultBytes, databases)` por banco.
- Referência: tag `v0.12.3` (`src/pgscope/index/{dta_calc,index_opt_base,presentation}.py`, `sql/{bind_params,index}.py`, `artifacts.py`, `explain/explain_plan.py`, `mcp_catalog.py`, `server.py`) e os testes `tests/unit/index/*`, `tests/integration/test_index_analysis_*.py`, `tests/integration/dta/*`. Constantes do Python: `alpha = 0,5`, melhora mínima 0,1, largura máxima 3, até 10 consultas por chamada, `pg_stat_statements` com `calls >= 50`, média `>= 5 ms`, as 100 de maior tempo total.
- Não alterar `.releaserc.json`, `Dockerfile`, `docker-entrypoint.sh`, `smithery.yaml`, `scripts/`, `CHANGELOG.md`, `README*` nem workflows de release.

## Review Focus

1. **Nada além de `EXPLAIN`:** consulta com `;` e um segundo comando, `SELECT ... FOR UPDATE` no modo `restricted`, função de `public` com dois bancos, valor de `pg_stats` com `'`, `\`, `$1` ou `*/`, nome de coluna `"x); DROP TABLE t; --"`. Todos viram `skipped_queries` ou erro, e a tabela continua existindo.
2. **Índice hipotético que sobra:** depois de erro no `EXPLAIN`, de `54000` no `hypopg_create_index`, de cancelamento e de prazo vencido, a próxima sessão na mesma conexão não vê índice (só `Session.WithIndexes` cria índices).
3. **Prazo:** a busca para em 30 s, a sessão em 60 s; o cancelamento para entre dois `EXPLAIN`; nenhuma goroutine sobra; o progresso nunca volta atrás com vários bancos.
4. **Contas iguais às do Python:** objetivo `log(custo) + 0,5 · log(espaço)`, melhora mínima, orçamento de tamanho, tabela estreita com várias consultas recebendo índice (PR #88).
5. **Tamanho:** resposta acima da parcela perde o trace, depois itens de `query_impact`, com `truncated: true`; nunca passa do limite.

## Fatos verificados

Testados em 2026-12-25 com as imagens `postgres-hypopg:15` (15.20) e `:18` (18.7), e com pg_query_go v18.1.0:

- `hypopg_create_index` de btree em `json` ou `point` falha com `42704` ("no default operator class"), também em `READ ONLY`.
- Coluna larga: `hypopg_create_index` (e não o `EXPLAIN`) falha com `54000` ("estimated index row size 3524 exceeds maximum 2712"), calculado pelo `avg_width` de `pg_stats`, e aborta a transação (`25P02` depois). O mesmo índice `USING hash` é aceito.
- `avg_width` mede o valor guardado: texto comprimido ou em TOAST tem largura pequena (18 bytes para valores de 3.800). O filtro de texto longo pelo tipo continua necessário.
- View materializada: `information_schema.columns` não tem as colunas dela (zero linhas), por isso o Python nunca a recomendava; `pg_stats` tem as colunas depois do `ANALYZE`; `pg_stat_user_tables` a lista; o índice hipotético nela é usado pelo plano (`Index Scan using "<13622>btree_mv_s" on mv`).
- Tabela particionada: o índice hipotético no pai é aceito e usado na partição (`Index Scan using "<13622>btree_pt_k" on pt1 pt`); `pg_total_relation_size` do pai é 0; `reltuples` do pai tem o total depois do `ANALYZE`.
- `format_type(COALESCE(NULLIF(typbasetype, 0), atttypid), NULL)` dá o mesmo texto que `information_schema.columns.data_type` (`integer`, `character varying`, `timestamp with time zone`, domínio sobre `text` → `text`), exceto arrays (`integer[]` no lugar de `ARRAY`), enum (`mood` no lugar de `USER-DEFINED`) e domínio de domínio; `plan.Literal` trata os três como "outro tipo", igual a antes.
- `pg_index`: `indnkeyatts` deixa de fora o `INCLUDE`; índice de expressão tem `indexprs` e `attnum` 0; índice parcial tem `indpred`.
- `pg.Deparse` de `CREATE INDEX ON "public"."orders" USING btree ("customer_id", "userId", "select", "UPPER", "a b", "user")` dá `CREATE INDEX ON public.orders USING btree (customer_id, "userId", "select", "UPPER", "a b", "user")`: aspas só quando precisa.
- `pg.Scan` dá o tipo de palavra-chave de um nome: `select`, `user`, `order` reservadas; `between`, `int` de nome de coluna; `left` de tipo ou função; `name`, `type`, `value` não reservadas; `abc`, `a$b` nenhuma. São os conjuntos que o `sql_name` do Python põe entre aspas.
- PG 18 grava `IN (1, 2, 3, 4, 5)` em `pg_stat_statements` como `IN ($1 /*, ... */)`; `= ANY('{1,2}'::int[])` como `= ANY($1::int[])`; `LIKE` e `LIMIT` como `$n`.
- SDK v1.9.1 (código-fonte): `AddPrompt` recusa um `prompts/get` sem argumento `Required` antes do handler; com `Capabilities` explícitas, `Prompts` nulo vira `{listChanged: true}`; o `CompletionHandler` recebe também referências de prompt.
- O peso 0,5 (commit `bcda6af`, PR #88) está nas tags `v0.12.2` e `v0.12.3`; a `v0.12.3` só acrescenta o PR #93 (política do modo `restricted`), já coberto em Go.

## Diferenças do Python (acrescentar à seção 11 do desenho, a partir do 46; os limites da busca e o `warning` já estão no 44 e no 45)

- `data` de cada banco: `summary`, `recommendations` (sempre lista), `query_impact` e `skipped_queries` (sempre lista). Sem recomendação, `summary` e `query_impact` somem e `recommendations` é `[]` (o Python dava o texto `No index recommendations found.`).
- Custos e multiplicadores são números arredondados a uma casa (o Python dava textos com uma casa); tamanhos são bytes inteiros: `total_size_bytes` e `index_estimated_size_bytes` (no lugar de `index_estimated_size`, que era texto como `8.2 kB`). O multiplicador segue `calculate_improvement_multiple` em todo lugar, inclusive em `query_impact`: custo novo zero dá `1000000`, e não `"∞"`.
- `index_definition` não tem nome (`CREATE INDEX ON orders USING btree (customer_id)`): o PostgreSQL escolhe um livre ao criar, e `"userId"` e `userid` não colidem mais. Nomes saem com aspas só quando precisam, como no Python.
- Ordem determinística: as colunas de um candidato seguem a ordem em que aparecem nas condições, o empate na busca fica com o primeiro candidato nessa ordem, e `index_apply_order` é a ordem em que a busca escolheu os índices. No Python as três dependiam da ordem de um `set`.
- Views materializadas recebem sugestões, e as estatísticas delas valem para a troca de parâmetros também em `explain_query`.
- O alias de uma subconsulta, função ou CTE no `FROM` não encobre mais o alias de fora (afeta também a troca de parâmetros do `explain_query`).
- `skipped_queries` também lista, com motivo fixo, texto vazio, texto com mais de um comando e comando que não é `SELECT`; o Python os pulava sem aviso. Consultas só de tabelas `pg_`/`aurora_` continuam puladas sem aviso. `NO_ANALYZABLE_QUERIES` continua só quando nada sobra e alguma consulta falhou ao ser planejada.
- `hypopg` ausente dá `EXTENSION_NOT_INSTALLED`, e banco nunca analisado dá o código novo `STATISTICS_MISSING` (mesma mensagem), como erro daquele banco; o Python respondia sucesso com `{"error": ...}`. Sem `pg_stat_statements`, `analyze_workload_indexes` dá `EXTENSION_NOT_INSTALLED`, que funciona em qualquer schema.
- `queries` vazia ou com mais de 10 itens, item com mais de 1 MiB e `method` diferente de `dta` dão `INVALID_ARGUMENT` com mensagem fixa (o Python dava `INTERNAL_ERROR` nos dois primeiros).
- Com dois ou mais bancos, ou no modo `restricted`, cada consulta passa pela política do modo `restricted`; a recusada vai para `skipped_queries` com a mensagem da política.
- Erros que o Go já trata como `DATABASE_UNAVAILABLE` (classes 08, 28, 40, 53, 55, 57, 58), `QUERY_TIMEOUT` e o fim do contexto param o banco; o Python só parava em 08 e 57P e pulava a consulta nos outros.
- Planos em `query_impact` saem sem as cercas `` ``` ``.
- Trace: `PGSCOPE_INCLUDE_TRACE=true` acrescenta `_trace` (lista de textos), no lugar de `_langfuse_trace`. O texto das linhas não é o do Python.
- Resposta acima da parcela do banco perde o `_trace`, depois os últimos itens de `query_impact`, com `truncated: true`; se nem as recomendações cabem, `RESULT_TOO_LARGE`.
- Prompts: o nome do banco no texto é citado como em Go (`strconv.Quote`), como na confirmação.

## Fora desta etapa

Comparação automática com o Python (seção 11.3), que pede as etapas 5 e 6 prontas: fica para antes da troca. Índices de outros métodos, de expressão ou parciais como candidatos (o Python só gera btree de colunas). Tamanho das partições somado ao do pai.

## Entrega

Uma tarefa por agente, com revisão. PR A: tarefas 1, 2 e 3 (parser e domínio, sem ferramenta). PR B: tarefa 4 (catálogo). PR C: tarefas 5 e 6 (as duas ferramentas). PR D: tarefa 7 (prompts). Cada PR é mesclado em `main-go` com CI verde nas versões 15 a 18.

---

### Task 1: colunas das condições no parser

**Files:** Modify `internal/adapters/sqlparse/{bind.go,bind_test.go,hypothetical.go,hypothetical_test.go,fuzz_test.go}`, `internal/app/bind.go` (e fakes); Create `internal/adapters/sqlparse/{conditions.go,conditions_test.go}`.

**Interfaces:**

```go
// domain/indexing (criado aqui só com este tipo)
type Usage struct {
	Table   string   // SQL name as written in the query
	Columns []string // SQL names used in its conditions, in order of first appearance
}

// app.Binder ganha:
// Conditions returns the columns of each table used in WHERE, JOIN ... ON, HAVING and ORDER BY of a single SELECT,
// subqueries and CTEs included. system reports a statement that reads no table outside pg_ and aurora_.
// SQL_VALIDATION_FAILED when the text is not one SELECT.
Conditions(sql string) (usages []indexing.Usage, system bool, err error)
```

- Porte de `ColumnCollector` com as `clauses` de `ConditionColumnCollector`: em cada `SelectStmt`, só `where_clause`, `having_clause`, `sort_clause` (nome solto que é alias do `SELECT` vira a expressão, como `_sort_keys`) e o `quals` de cada `JoinExpr`; `SelectStmt` aninhado tem seu próprio escopo. Coluna sem prefixo vai para todas as tabelas do escopo; `*` e colunas de CTE ou subconsulta não vão para nenhuma.
- **Escopo corrigido** (desenho, seção 13), também para `Parameters`: `scope` lê os `RangeVar` do `FROM` sem entrar em `SelectStmt` aninhado; o alias de `RangeSubselect`, `RangeFunction` e de referência a CTE entra no mapa apontando para nenhuma tabela, para encobrir o de fora.
- `ident` passa a pôr aspas só quando precisa, como `sql_name`: nome que casa `[a-z_][a-z0-9_$]*` e cujo único token de `pg.Scan` tem `KeywordKind` `NO_KEYWORD` ou `UNRESERVED_KEYWORD` sai sem aspas. `postgres.unquote` já aceita os dois.
- `HypotheticalIndex` devolve a definição por `pg.Deparse` da árvore já verificada (aspas só quando precisa); o texto mandado ao HypoPG e mostrado ao usuário é o mesmo.

- [ ] Portar `test_condition_column_collector_*`, `test_extract_condition_columns`, `test_condition_columns_name_the_real_table`, `test_complex_query_with_alias_in_conditions`, `test_condition_collector_with_order_by*` e `test_extract_columns_subquery` de `tests/unit/index/test_dta_calc.py`.
- [ ] Testes: `orders o JOIN (SELECT * FROM users o) s ON ... WHERE o.total > $1` (o `$1` e a coluna são de `orders`); CTE com nome de tabela não é tabela; `SELECT 1` e `SELECT ... FROM pg_class` são `system`; `UPDATE` e dois comandos dão erro; `ident` de `select`, `userId`, `a b`, `name`.
- [ ] Fuzz: `Conditions` nunca entra em pânico e só devolve nomes que analisam como identificador.
- [ ] Commit `feat: find the condition columns of a query`.

### Task 2: domínio da indexação

**Files:** Create `internal/domain/indexing/{indexing.go,candidates.go,search.go,report.go}` (+ testes).

**Interfaces:**

```go
type Index struct{ Table string; Columns []string; Using string } // SQL names; candidates use "btree"
type Column struct {
	Width    int  // avg_width of pg_stats; 0 without statistics
	Measured bool // pg_stats has the column
	Text     bool // text, or varchar/char without limit or over 100 characters
}
type Existing struct{ Method string; Columns []string } // without predicate nor expression; key columns only
type Table struct {
	Size     int64             // pg_total_relation_size
	Rows     float64           // reltuples; -1 before the first ANALYZE
	Columns  map[string]Column // by SQL name; a column missing here does not exist for the role
	Existing []Existing
}
type Candidate struct{ Index; LongText bool }

// Candidates ports generate_candidates: combinations of 1 to 3 condition columns of each table in tables, in
// order of appearance, without those an existing index already has (hash ignores the order), without unknown
// columns, and without text columns over 40 bytes wide or never measured; LongText marks the others.
func Candidates(usages []Usage, tables map[string]Table) []Candidate
// Size ports _estimate_index_size_internal: max(rows, 0) * (sum of widths + 12) / 0.9.
func Size(t Table, columns []string) int64

var ErrTooWide = errors.New("index row exceeds the page limit")
type Evaluator interface {
	// Cost is the weighted average cost of the workload with these indexes; ErrTooWide when one cannot exist.
	Cost(ctx context.Context, indexes []Index) (float64, error)
}
type Search struct {
	Alpha, MinImprovement float64 // 0.5 and 0.1
	Budget                int64   // bytes of all the indexes; <= 0 means no limit
	Expired               func() bool
	Progress              func(message string) // the steps a client may show; may be nil
	Trace                 func(message string) // why each candidate was chosen or skipped; may be nil
}
// Run ports _enumerate_greedy and returns the indexes in the order chosen.
func (s Search) Run(ctx context.Context, candidates []Candidate, tables map[string]Table, e Evaluator) ([]Candidate, error)

type Benefit struct{ Base, New, Multiple float64 }
type Recommendation struct {
	Candidate
	Size                 int64
	Alone, AfterPrevious Benefit
}
// Recommend ports _format_recommendations: costs alone and after the previous ones, within the budget.
func Recommend(ctx context.Context, chosen []Candidate, tables map[string]Table, budget int64, e Evaluator) ([]Recommendation, error)
// Multiple ports calculate_improvement_multiple: 1 when base <= 0, 1e6 when improved <= 0.
func Multiple(base, improved float64) float64
```

- Busca igual à do Python: espaço base = soma de `Size` das tabelas dos candidatos; objetivo inicial infinito com custo ou espaço zero; `log(max(espaço, 1))` no candidato; aceita só com objetivo menor **e** melhora maior que a melhor da rodada; `ErrTooWide` pula o candidato; `Expired` para no meio da rodada com o melhor até ali, e depois de cada rodada. Outro erro de `Cost` volta como está.
- `Progress` recebe `Evaluating N candidates` e `Round n: k indexes selected`; `Trace` recebe as linhas de trace (escolhido, pulado e por quê, custos). `Generating index candidates` sai de `Executor.Indexes`, antes de `Candidates`. Nenhuma linha leva SQL.
- `Candidates` usa só as 20 primeiras colunas de condição de cada tabela e para em 10.000 candidatos (o Python não tinha limite).

- [ ] Portar `test_index_size_uses_row_count`, `test_greedy_stops_inside_a_round`, `test_greedy_accepts_a_table_without_known_size`, `test_enumerate_greedy_pareto_cost_benefit`, `test_index_exists`, `test_generate_candidates`, `test_filter_long_text_columns`, `test_filter_candidates_by_query_conditions`, `test_candidate_over_the_index_size_limit_is_skipped` e os casos de pareto de `tests/integration/dta/test_dta_calc_integration.py` que dependem só de custos (com avaliador falso).
- [ ] Testes: tabela estreita com três consultas, cada índice cortando um terço do custo, recebe os três (PR #88); orçamento; ordem determinística; `Multiple` nos limites.
- [ ] Commit `feat: search index candidates by cost and size`.

### Task 3: comparação de planos

**Files:** Create `internal/domain/plan/{diff.go,diff_test.go}`.

```go
// Diff ports ExplainPlanArtifact.create_plan_diff. before and after are items of EXPLAIN (FORMAT JSON).
func Diff(before, after []byte) (string, error)
```

- `PLAN CHANGES:`, custo `a → b (Nx improvement)`, `Operation Changes:` com diff unificado das linhas `→ Tipo on relação` (contexto 1, cabeçalhos `--- `, `+++ ` e `@@ -a,b +c,d @@` como `difflib.unified_diff`, pares por maior subsequência comum), `No structural changes detected`, `Major Changes:` com raiz trocada, `Seq Scan` substituídos e `Index Scan` novos. O plano em texto de `query_impact` é `plan.Text`, sem cercas.
- [ ] Portar `test_explain_plan_diff` e casos sem mudança, com nó trocado e com filho a mais.
- [ ] Commit `feat: compare two explain plans`.

### Task 4: catálogo da indexação

**Files:** Create `internal/adapters/postgres/{indexes.go,indexes_test.go}`; Modify `internal/domain/fault/fault.go`, `internal/adapters/postgres/{errors.go,bind.go,workload.go}`, `internal/app/session.go` (só a porta nova); Test `test/integration/indexes_catalog_test.go`.

**Interfaces:**

```go
// fault.Error ganha (fora do JSON; rejected preenche):
SQLState string

// app
type Statement struct{ SQL string; Weight float64 } // weight = calls * mean time, 1 for the client's queries
type IndexReader interface {
	// Statements reads pg_stat_statements of the current database, as _get_query_stats_direct.
	Statements(ctx context.Context, s Session) ([]Statement, error)
	// Analyzed reports whether any user table was ever analyzed, by hand or by autovacuum.
	Analyzed(ctx context.Context, s Session) (bool, error)
	// Table reads what the search needs of a table; nil when the name is not a table, partitioned table or
	// materialized view the role can see.
	Table(ctx context.Context, s Session, table string, columns []string) (*indexing.Table, error)
}
```

- `Statements`: reaproveita `extensionSchema` e a verificação do `shared_preload_libraries` de `Workload`; SQL do Python qualificado pelo schema, com parâmetros pgx; `total_exec_time / calls` como `float8`.
- `Table`: `to_regclass($1)` e `relkind IN ('r','p','m')`; `pg_total_relation_size` e `reltuples`; colunas por `pg_attribute` (não `information_schema`, que esconde as de view materializada) com `attname = ANY($2)`, `format_type` do tipo base e `atttypmod` para o limite de 100; `avg_width` de `pg_stats`; índices por `pg_index` + `pg_am` com `indpred IS NULL AND indexprs IS NULL`, colunas-chave na ordem de `indkey`. Nomes devolvidos como o parser os escreve (`ident` da tarefa 1).
- `columnStatsSQL` (troca de parâmetros) passa para `pg_attribute` + `format_type` pelo mesmo motivo.
- `rejected(sqlstate)` preenche `SQLState`; `denied` continua igual.

- [ ] Integração: tabela, view (nil), view materializada, particionada, tabela em outro schema com índice de mesmo nome de coluna, índice parcial, de expressão, `INCLUDE` e `hash`; coluna `varchar(50)`, `varchar(200)`, `text`, domínio sobre `text`; nome com aspas e maiúscula; tabela nunca analisada (`reltuples` -1); `pg_stat_statements` ausente, sem preload e em outro schema, só do banco atual (`test_dta_workload_filters_current_dbid`); `ColumnStats` de view materializada.
- [ ] Commit `feat: read the catalog facts of index analysis`.

### Task 5: `Executor.Indexes`

**Files:** Create `internal/app/indexes.go`, `internal/app/indexes_test.go`; Modify `internal/app/{executor.go,errors.go,bind.go}` (e fakes).

**Interfaces:**

```go
type IndexRequest struct {
	Databases []string
	Queries   []string // nil means the workload of pg_stat_statements
	BudgetMB  int      // <= 0 means no limit
	Trace     bool
	Progress  func(elapsed, total float64, message string) // may be nil; called from several goroutines
}
type QueryImpact struct {
	SQL                     string // the text that was planned, with values in place of its $n
	Base, New, Multiple     float64
	Before, After, Diff     string
}
type Skipped struct{ Query, Reason string } // Query cut to 200 characters
type IndexAnalysis struct {
	Recommendations []indexing.Recommendation
	Impact          []QueryImpact
	Skipped         []Skipped
	Trace           []string
	Truncated       bool
}
func (e *Executor) Indexes(ctx context.Context, r IndexRequest, cost func(IndexAnalysis) int) ([]Outcome[IndexAnalysis], error)
func ErrStatisticsMissing() *fault.Error           // STATISTICS_MISSING, the message of the Python pre-check
func ErrNoAnalyzableQueries(reason string) *fault.Error // NO_ANALYZABLE_QUERIES: "None of the queries could be planned. First reason: ..."
// NewExecutor ganha o IndexReader; Executor ganha now func() time.Time (time.Now fora dos testes).
```

- Antes de `Across`, para cada consulta do cliente: vazia, mais de um comando (por `inspect`) ou não `SELECT` viram `Skipped` com motivo fixo; com 2+ bancos ou no `restricted` ("confiável"), `CheckRestricted`, e a recusa vira `Skipped`. As do `pg_stat_statements` passam pelo mesmo filtro dentro da sessão.
- Sessão: `ReadOnly` quando confiável (como `Explain`), `Timeout` 60 s. Nesta ordem: `s.WithIndexes(nil, ...)` (só para `EXTENSION_NOT_INSTALLED` do `hypopg`), `Analyzed`, `Statements` quando `Queries == nil`.
- Cada consulta: `Untrusted` dos nomes quando confiável; `bind(..., true)` (sempre troca); `Conditions` (`system` sai sem aviso); `explainText(sql, false, true, false, trusted)`; custo base por `EXPLAIN`. Erro público que não para o banco (ver "Diferenças") vira `Skipped` com a mensagem; nada sobrou e houve erro → `ErrNoAnalyzableQueries`.
- `Table` de cada tabela usada; `indexing.Candidates`; cada par (tabela, coluna) dos candidatos testado por `s.WithIndexes([definição], nada)`: `SQLState` das classes 42, 0A ou 54 descarta a coluna, outro erro para o banco.
- Avaliador: chave = definições ordenadas; cache por chave; um `WithIndexes` por configuração com o `EXPLAIN` de todas as consultas; média ponderada de `Total Cost`; `SQLState` 54000 → `indexing.ErrTooWide`. Definições por `Binder.HypotheticalIndex`.
- `Search{Alpha: 0.5, MinImprovement: 0.1, Budget: BudgetMB MiB, Expired: 30 s desde o início da sessão}`; `Recommend`; `query_impact` com os planos sem índice e com todos os recomendados (`plan.Text`, `plan.Diff`), consultas repetidas uma vez.
- Progresso: `Generating index candidates` antes de `Candidates`, depois o que `Search.Progress` manda; `Search.Trace` enche `Trace`. `elapsed` = tempo desde o início do banco, limitado a 99% de 30 s, `total` = 30; o wrapper guarda o maior valor já enviado (mutex), para vários bancos.
- `cost(análise)` acima da parcela: tira `Trace`, depois itens de `Impact` do fim, com `Truncated`; sem `Impact` e ainda acima → `RESULT_TOO_LARGE`.

- [ ] Testes com fakes: ordem das verificações, `hypopg` ausente, banco não analisado, consulta com dois comandos nunca chega à sessão, `UPDATE` e recusa da política em `Skipped`, `NO_ANALYZABLE_QUERIES`, queda de conexão para o banco (`test_lost_connection_stops_the_workload_validation`), erro de um comando pula só ele, cancelamento não é consulta pulada, `54000` só pula o candidato, coluna recusada só sai dela (`test_only_a_rejected_index_drops_the_candidate`), corte por tamanho, progresso monotônico com dois bancos.
- [ ] Commit `feat: analyze indexes in the executor`.

### Task 6: as duas ferramentas

**Files:** Create `internal/adapters/mcpserver/{indexes.go,indexes_test.go,progress.go}`; Modify `mcpserver/server.go`, `internal/adapters/config/config.go`, `cmd/pgscope/main.go`; Test `test/integration/indexes_test.go`, `security_test.go`.

**Interfaces:**

```go
type Indexes interface {
	Indexes(ctx context.Context, r app.IndexRequest, cost func(app.IndexAnalysis) int) ([]app.Outcome[app.IndexAnalysis], error)
}
// progress returns the reporter of the call in ctx, or nil when the client sent no progressToken.
func progress(ctx context.Context) func(elapsed, total float64, message string)
// config ganha IncludeTrace, de PGSCOPE_INCLUDE_TRACE (true/false, padrão false).
```

- Entradas: `target`, `max_index_size_mb` (padrão 10000), `method` (enum `dta`, padrão `dta`); `analyze_query_indexes` também `queries` (obrigatória, 1 a 10, cada uma até 1 MiB). Descrições, títulos e `readOnlyHint` de `server.py` v0.12.3. Validação antes de `Indexes`, com mensagens fixas.
- `data`: `summary{total_recommendations, base_cost, new_cost, total_size_bytes, improvement_multiple}`; `recommendations[]{index_apply_order, index_target_table, index_target_columns, benefit_of_this_index_only{improvement_multiple, base_cost, new_cost}, benefit_after_previous_indexes{...}, index_estimated_size_bytes, index_definition, warning?}` (texto do aviso de texto longo do Python); `query_impact[]{query, base_cost, new_cost, improvement_multiple, before_explain_plan, after_explain_plan, explain_plan_diff}`; `skipped_queries[]{query, reason}`; `_trace` só com a opção. Números com uma casa. `Truncated` vira o `truncated` do envelope; resposta por `addDatabaseTool`.
- Progresso: `req.Session.NotifyProgress` com o `progressToken` da chamada; falha só vai para o log em nível debug; no fim, `(30, 30, "Analysis complete")`, como o Python.

- [ ] Integração (porte de `tests/integration/test_index_analysis_coverage.py`, `test_index_analysis_multi_statement.py`, `tests/integration/dta/test_dta_calc_integration.py`, `tests/unit/index/test_dta_progress.py`, `test_presentation.py`), nos modos `restricted` e `unrestricted`: recomendação por consulta, tabela estreita (#88), índice em outro schema, índice existente, CTE, consulta inválida pulada, coluna sem btree, texto longo cortado em `skipped_queries`, parâmetros de `pg_stat_statements` no 15 e no 18 (`IN ($1 /*, ... */)`), `FOR UPDATE` no `restricted`, todas falhando, conexão viva depois de uma consulta pulada, orçamento, tabela nunca analisada, valor guardado que nunca vira SQL, índice largo descartado, view materializada, dois bancos com um sem `hypopg`, `pg_stat_statements` com carga real (`calls >= 50`), progresso recebido por um cliente com `progressToken`, trace ligado e desligado.
- [ ] Review Focus 1 e 2 em `security_test.go`.
- [ ] Commit `feat: add analyze_workload_indexes and analyze_query_indexes`.

### Task 7: prompts

**Files:** Create `internal/adapters/mcpserver/{prompts.go,prompts_test.go}`; Modify `mcpserver/server.go`, `mcpserver/stdio_test.go`.

```go
func addPrompts(s *mcp.Server)
```

- `health_review`, `diagnose_slow_database` e `tune_query`, com título, descrição e texto de `mcp_catalog.py` v0.12.3. Argumentos: `database` opcional nos três, `sql` obrigatório (`Required`) no `tune_query`. Com `database` não vazio, o texto ganha `Pass database=<strconv.Quote> to every tool call.`; vazio vale como omitido, como no Python. Resposta: uma mensagem `user` com o texto.
- `Capabilities` ganha `Prompts: &mcp.PromptCapabilities{}` (lista fixa, sem `listChanged`), coberta pelo cache das listas que já existe.
- O autocompletar já atende `database` de prompt pelo nome do argumento; só ganha teste.

- [ ] Testes: `prompts/list` com os três e seus argumentos; `prompts/get` com e sem `database`, com aspas no nome; `tune_query` sem `sql` dá erro de parâmetros; autocompletar de `database` em `ref/prompt`; capacidade anunciada sem `listChanged`; o mesmo por stdio.
- [ ] Commit `feat: add the investigation prompts`.

## Limites conhecidos

- O tamanho de um índice é a estimativa do Python (`reltuples` e `avg_width`), não a do HypoPG; tabela particionada conta com espaço base 0, como no Python.
- A busca testa só btree de 1 a 3 colunas tiradas das condições; colunas de expressões (`lower(email) = $1`) não geram candidato.
- O diff de planos pareia as linhas pela maior subsequência comum; o `difflib` pega o maior bloco contíguo e repete dos dois lados dele (com a heurística de lixo acima de 200 linhas). Quando os critérios divergem, as linhas marcadas como removidas e acrescentadas podem ser outras. Planos com mais de uns 2.000 nós de cada lado saem inteiros como trocados.
- O orçamento de 30 s é verificado entre dois `EXPLAIN`; um `EXPLAIN` lento estende a busca até o prazo de 60 s da sessão.
- Tipo de coluna criado pelo usuário com `char` no nome é tratado como texto ao escolher valores de amostra, como no Python.
