# pgscope em Go, etapa 2: conexões e validação de SQL

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

> **Não publicar antes da correção do Python.** Este plano descreve formas de contornar o modo `restricted` da versão 0.12.2, que está publicada. A branch fica local até a correção sair.

**Goal:** a base que todas as próximas ferramentas usam: pools por banco, sessões somente leitura e a política que recusa SQL perigoso no modo `restricted`.

**Architecture:** o parser (`adapters/sqlparse`) transforma SQL em fatos; a política (`domain/access`) decide a partir deles, sem conhecer o parser. `app` controla os pools e junta política, sessão e verificação no catálogo em uma única função de leitura. `adapters/postgres` abre conexões e traduz erros.

**Tech Stack:** Go 1.27, pgx v5.13.0 com `pgxpool`, `pg_query_go/v18` v18.1.0 (CGO), `google.golang.org/protobuf` (dependência do anterior).

**Spec:** `docs/superpowers/specs/2026-12-23-pgscope-go-design.md`, seções 5, 6, 8 (item 5), 9 e 11.

## Global Constraints

- Base e destino dos PRs: `main-go`. Commits em inglês, Conventional Commits, assunto com até 72 caracteres, sem atribuição a IA. Corpo do PR em pt-BR.
- `domain` importa só a biblioteca padrão e `domain`. `app` importa `domain`. Um adaptador não importa outro. Sem estado global mutável.
- Nenhuma mensagem, log ou erro contém URI, senha, token, SQL do cliente ou texto do driver. Só código, mensagem fixa, SQLSTATE e nome do banco (este, só no log).
- A política é uma lista do que é permitido. Tipo de nó, função ou opção desconhecida é recusada.
- Comportamento de referência: tag `v0.12.2`. Diferenças intencionais: seção "Diferenças do Python".
- Dependências novas além das listadas exigem aprovação.
- Não alterar `.releaserc.json`, `Dockerfile`, `docker-entrypoint.sh`, `smithery.yaml`, `scripts/`, `CHANGELOG.md` nem os workflows de release: são da etapa 7.

## Review Focus

1. **SQL dentro de texto** (`ts_stat('SELECT ...')`): recusado, porque o PostgreSQL executa o texto sem passar pela política. Tarefa 1.
2. **Código do banco chamado sem função visível** (`x.evil`, `BETWEEN`, `JOIN USING` com operador criado em `public`): recusado antes de executar. Tarefas 1 e 4.
3. **Cliente cancela enquanto o banco abre ou responde:** a vaga e a conexão voltam, a consulta para no servidor e os outros clientes não são afetados. Tarefas 3 e 4.
4. **Todos os pools ocupados:** espera até 30 s e responde `POOL_CAPACITY_EXCEEDED`; nunca trava para sempre nem fecha um pool em uso. Tarefa 3.
5. **Banco fora do ar ou senha errada:** o cliente recebe `DATABASE_UNAVAILABLE`; o log diz o motivo (`auth`, `refused`, SQLSTATE), sem senha. Tarefa 4.

## Fatos verificados

Testados em 2026-12-23, com PostgreSQL 16 e pgx v5.13.0:

- `pg_query_go` responde erro, sem derrubar o processo, para até 200 mil níveis de aninhamento. Também recusa UTF-8 inválido.
- Ele **corta o texto no byte zero**: `SELECT 1\x00; DROP TABLE t` é analisado como `SELECT 1`.
- `standard_conforming_strings=on` como parâmetro de conexão vence `ALTER ROLE ... SET`, e `DISCARD ALL` volta para ele.
- Com `QueryExecModeExec` não há comando preparado guardado, então `DISCARD ALL` não quebra o cache do pgx. Uma conexão devolvida com transação aberta é descartada.
- Nesse modo, `Exec` sem argumentos aceita vários comandos no mesmo texto; `Query` não aceita.
- Cancelar o contexto também cancela a consulta no servidor.
- `pgxpool.Pool.Close` espera as conexões emprestadas, sem limite.
- Compilar o parser do zero leva cerca de 14 s nesta máquina, e o dobro com `-race`.

No Python 0.12.2, no modo `restricted`, estes SQLs foram aceitos e executaram uma função fora da lista:

| SQL | Precisa de objeto criado em `public`? |
|---|---|
| `ts_stat('SELECT ...')`, `ts_rewrite(q, 'SELECT ...')` | não |
| `pg_input_is_valid('x', 'public.dominio')` (e, pela mesma regra, `pg_input_error_info`) | sim, domínio com `CHECK` |
| `SELECT x.evil FROM t x`, `SELECT (x).evil FROM t x` | sim, função que recebe a linha |
| `SELECT ('a'::varchar).evil` | sim, função de um argumento de qualquer tipo |
| `hypopg_create_index('CREATE INDEX ... WHERE public.evil(1)')`, também por `hypothetical_indexes` | sim, função `IMMUTABLE` |
| operador de `public` ligado a uma função de `pg_catalog` | sim, operador |
| `BETWEEN`, `IN (SELECT ...)`, `= ANY (SELECT ...)`, `CASE x WHEN`, `JOIN USING`, `NATURAL JOIN` | sim, operador |

## Diferenças do Python

Entram na lista de diferenças intencionais da comparação (seção 11 do desenho):

1. Os casos da tabela acima são recusados.
2. Qualquer operador de `public` que não venha de extensão permitida é recusado, mesmo que use uma função de `pg_catalog`.
3. SQL com byte zero é recusado.
4. Pools cheios: espera até 30 s antes do erro.
5. `SQL_ERROR` traz só o SQLSTATE, sem o nome da classe do driver. Erros das classes 38, 39, 2F e HV viram `SQL_ERROR`, e não `DATABASE_UNAVAILABLE`.
6. Cancelar quem abriu o pool não faz os outros abrirem de novo.

## Fora desta etapa

- Nenhuma ferramenta nova: `list_databases` continua sendo a única. O estado `connected` só aparece quando a etapa 3 usar os pools.
- Comandos destrutivos, `requires_autocommit`, commit de transação, limites de linhas e bytes, e o prazo de 15 s do `stdio`: etapa 4, com `execute_sql`.
- Posição de parâmetros, tabelas e colunas nos fatos: etapas 4 a 6, com quem usa.
- Savepoint: etapa 5. Execução em vários bancos: etapa 3.

## Arquivos

| Arquivo | Papel |
|---|---|
| `internal/domain/access/facts.go` | `Facts` e `Names`: o que a política precisa saber de um SQL |
| `internal/domain/access/restricted.go` | política do modo `restricted` |
| `internal/domain/access/lists.go` | nós, funções e extensões permitidos |
| `internal/adapters/sqlparse/inspect.go` | SQL para `Facts` |
| `internal/app/session.go` | portas `Connector`, `Pool`, `Session` |
| `internal/app/pools.go` | vagas, empréstimos, descarte e estado dos pools |
| `internal/app/reader.go` | única entrada para SQL do cliente em modo somente leitura |
| `internal/app/directory.go` | ganha `Authorize` |
| `internal/adapters/postgres/pool.go` | `pgxpool`, transação e limpeza da conexão |
| `internal/adapters/postgres/untrusted.go` | verificação no catálogo |
| `internal/adapters/postgres/errors.go` | erro do driver para código público e motivo no log |
| `test/integration/security_test.go` | ataques contra um PostgreSQL real |

## Entrega

- **PR 1**, branch `feat/go-restricted-sql`: tarefa 1.
- **PR 2**, branch `feat/go-database-pools`: tarefas 2 a 5, depois do merge do PR 1.

---

### Task 1: Política do modo restricted

**Files:**
- Create: `internal/domain/access/{facts,restricted,lists}.go`, `internal/adapters/sqlparse/inspect.go`
- Test: `internal/domain/access/restricted_test.go`, `internal/adapters/sqlparse/{inspect,corpus,fuzz}_test.go`
- Modify: `go.mod`, `.github/workflows/ci.yml` (`cache-paths` dos jobs `quality` e `integration` ganha a linha `~/.cache/go-build`)

**Interfaces:**
- Produces:

```go
package access

// Names are the unqualified names that PostgreSQL resolves through search_path, sorted and without repeats.
type Names struct {
	Functions, Operators, Types []string
	RowFields   []string // b in a.b: PostgreSQL may call it as a function of the row
	ValueFields []string // b in (a).b: PostgreSQL may call it as a function of any value
}

// Facts describe one SQL text. The zero value has no statement and is refused.
type Facts struct {
	Statements       []string // node type of each statement
	Nodes            []string // every node type found, at any depth
	Functions, Operators, Types [][]string // name parts as written, qualified or not
	Names            Names
	LikeNotConstant  bool
	ExplainAnalyze   bool
}

// CheckRestricted returns nil or a *fault.Error with code SQL_VALIDATION_FAILED.
func CheckRestricted(f Facts) error

func AllowedExtensions() []string // copy, sorted

package sqlparse

// Inspect parses sql. Every failure is the same *fault.Error with code SQL_VALIDATION_FAILED.
func Inspect(sql string) (access.Facts, error)
```

Erro sempre igual, para não repetir o SQL: `SQL_VALIDATION_FAILED`, `The SQL statement is not allowed.`, `retryable: false`.

- [ ] **Step 1: Escrever os testes da política** (`restricted_test.go`, sem parser)

Partindo de fatos válidos de `SELECT 1`, cada mudança isolada é recusada: sem comando; comando `DeleteStmt`; nó `LockingClause`; nó `NoSuchNode`; função `{"public","lower"}`; `{"PG_CATALOG","lower"}`; `{"pg_sleep"}`; `{"pg_catalog","pg_sleep"}`; `{"x","pg_catalog","lower"}`; operador `{"public","+"}`; tipo `{"public","d"}`; `LikeNotConstant`; `ExplainAnalyze`. São aceitos: `{"lower"}`, `{"pg_catalog","lower"}`, operador `{"pg_catalog","="}`, comandos `ExplainStmt` e `VariableShowStmt`, e dois `SelectStmt`.

```go
func TestFunctionsThatRunTextAreNotAllowed(t *testing.T) {
	for _, name := range []string{"ts_stat", "ts_rewrite", "pg_input_is_valid", "pg_input_error_info"} {
		f := selectOne()
		f.Functions = [][]string{{name}}
		if access.CheckRestricted(f) == nil {
			t.Errorf("%s is allowed", name)
		}
	}
}
```

- [ ] **Step 2: Escrever os testes do parser** (`inspect_test.go`)

| SQL | Fato esperado |
|---|---|
| `SELECT x BETWEEN 1 AND 2`, também `NOT BETWEEN` e `BETWEEN SYMMETRIC` | `Names.Operators` contém `<`, `<=`, `>` e `>=` |
| `x IN (SELECT 1)`, `CASE x WHEN 1 THEN 2 END`, `a JOIN b USING (c)`, `a NATURAL JOIN b` | `Names.Operators` contém `=` |
| `x OPERATOR(public.=#) ANY (SELECT 1)` | `Operators` contém `{"public","=#"}` |
| `ORDER BY x USING OPERATOR(public.<)` | `Operators` contém `{"public","<"}` |
| `SELECT t.evil, (t).evil2, s.t.evil3 FROM s.t` | `Names.RowFields` = `evil, evil3`; `Names.ValueFields` = `evil2` |
| `SELECT evil FROM t`, `SELECT t.* FROM t` | os dois vazios |
| `hypopg_create_index('CREATE INDEX ON t (f(a)) WHERE g(b)')` | `Functions` contém `f` e `g` |
| `hypopg_create_index` com texto não constante, com SQL inválido ou com outro comando | erro |
| `SELECT * FROM ROWS FROM (generate_series(1,2), pg_read_file('x'))` | `Functions` contém as duas |
| `SELECT (SELECT 1 FROM t FOR UPDATE)` | `Nodes` contém `LockingClause` |
| `SELECT pg_catalog.lower('x')` | `Names.Functions` vazio |
| `EXPLAIN (FORMAT JSON, ANALYZE false) SELECT 1` | `ExplainAnalyze` verdadeiro |
| `"SELECT 1\x00; DROP TABLE t"`, `"SELECT '\xe9'"`, `SELECT FROM WHERE` | erro |
| `""`, `-- só comentário` | sem erro e `Statements` vazio |
| `SELECT ` + 20 000 `NOT ` + `true` | erro, sem `panic` |

- [ ] **Step 3: Portar o corpus** (`corpus_test.go`)

Tabela com o SQL e o resultado `accept` ou `reject`, passando por `Inspect` e `CheckRestricted`. Origem, sem deixar caso de fora: `git show v0.12.2:tests/unit/sql/test_safe_sql.py` e `v0.12.2:tests/unit/security/test_sql_policy.py`. Os dois SQLs de `test_sql_driver_parameter_format` e `test_multiple_queries` entram já montados. Acrescentar como `reject` todos os SQLs da tabela "No Python 0.12.2" que não dependem do catálogo.

- [ ] **Step 4: Rodar e ver falhar**

Run: `go test ./internal/domain/access/ ./internal/adapters/sqlparse/`
Expected: FAIL, pacotes sem as funções.

- [ ] **Step 5: Escrever `lists.go`**

- Nós: `SelectStmt ExplainStmt VariableShowStmt ResTarget ColumnRef A_Star A_Const A_Expr BoolExpr BooleanTest NullTest RangeVar JoinExpr WithClause CommonTableExpr SubLink MinMaxExpr RowExpr DefElem SortBy Integer Float String BitString Boolean List ParamRef SQLValueFunction FuncCall TypeCast TypeName Alias CaseExpr CaseWhen RangeSubselect CoalesceExpr NamedArgExpr RangeFunction A_ArrayExpr WindowDef RangeTableFunc RangeTableFuncCol A_Indirection A_Indices GroupingSet GroupingFunc RangeTableSample CollateClause`. Não entram `VacuumStmt`, `VacuumRelation` e `NotifyStmt`, que o Python lista e nunca aceita, nem os nós que só existem no executor.
- Funções: `ALLOWED_FUNCTIONS` de `v0.12.2:src/pgscope/sql/safe_sql.py`, sem as quatro do Step 1, com um comentário dizendo por que elas ficam de fora.
- Extensões: `ALLOWED_EXTENSIONS`, igual.

- [ ] **Step 6: Implementar `CheckRestricted` e `Inspect`**

`Inspect` recusa byte zero antes de chamar o parser. O percurso usa `protoreflect.Message.Range` em toda mensagem, sem lista de campos, e ignora só os invólucros `ParseResult`, `RawStmt` e `Node`. Operadores implícitos vêm de `A_Expr` do tipo `BETWEEN`, de `SubLink` do tipo `ANY` sem `oper_name`, de `CaseExpr` com `arg` e de `JoinExpr` com `using_clause` ou `is_natural`. A palavra `BETWEEN` não entra como operador. `SubLink.oper_name` e `SortBy.use_op` contam como operadores escritos. O texto dado a `hypopg_create_index` também é analisado: precisa ser uma constante só com `CREATE INDEX`, e as expressões e o `WHERE` entram nos fatos.

- [ ] **Step 7: Rodar e ver passar**, com `-race`, e com um teste que chama `Inspect` em 32 goroutines.

- [ ] **Step 8: Fuzz**

```go
func FuzzRestricted(f *testing.F) // sementes: todo o corpus
```

Propriedades: `Inspect` nunca dá `panic`; se `CheckRestricted` aceita `sql`, então recusa `sql + "\n;DELETE FROM t"`.
Run: `go test -fuzz FuzzRestricted -fuzztime 60s ./internal/adapters/sqlparse/`
Expected: sem falhas. A CI roda só as sementes.

- [ ] **Step 9: Verificar e commitar**

Run: `mise run ci`
Expected: tudo verde, inclusive `TestImportRules`.
Commit: `feat: validate sql for the restricted mode`

---

### Task 2: Autorização de bancos

**Files:**
- Modify: `internal/app/directory.go`
- Test: `internal/app/directory_test.go`

**Interfaces:**
- Consumes: `Directory.List`.
- Produces: `func (d *Directory) Authorize(ctx context.Context, requested string) (name string, eligible []string, err error)`

- [ ] **Step 1: Escrever os testes**

- `requested == ""` devolve o banco padrão. Sem descoberta e sem nome na URI, devolve `""` e nenhum erro.
- Sem descoberta: o nome do banco da URI é aceito; qualquer outro dá `DATABASE_NOT_ALLOWED`, sem chamar o `Discoverer`.
- Com descoberta: nome presente é aceito com uma descoberta só; nome ausente força uma atualização e, se aparecer, é aceito; se não, dá `DATABASE_NOT_ALLOWED`.
- Dez pedidos seguidos de um nome ausente dentro de 5 s fazem no máximo duas descobertas.
- `App` não vale por `app`.
- A mensagem é `The requested database is not available.`, `retryable: false`, sem o nome pedido.

- [ ] **Step 2: Rodar e ver falhar.** Run: `go test ./internal/app/ -run TestAuthorize`
- [ ] **Step 3: Implementar `Authorize`** sobre `List(ctx, false)` e `List(ctx, true)`. O limite de 5 s já existe em `List`.
- [ ] **Step 4: Rodar e ver passar**, com `-race`.
- [ ] **Step 5: Commit** `feat: authorize the requested database`

---

### Task 3: Pools por banco

**Files:**
- Create: `internal/app/session.go`, `internal/app/pools.go`
- Test: `internal/app/pools_test.go`, com `Connector` falso e `testing/synctest` para o tempo

**Interfaces:**
- Consumes: `Directory.Authorize`, `Directory.List`.
- Produces:

```go
type Result struct {
	Columns []string
	Rows    [][]any
}

// Session is one transaction on one connection. It is not safe for concurrent use.
type Session interface {
	Query(ctx context.Context, sql string, args ...any) (Result, error)
	// Untrusted reports whether a name could reach code that is neither built in nor from an allowed extension.
	Untrusted(ctx context.Context, n access.Names, extensions []string) (bool, error)
}

type SessionOptions struct {
	ReadOnly bool
	Timeout  time.Duration // for the whole session; 0 means none
}

type Pool interface {
	// WithSession runs fn in a transaction that always ends in rollback.
	WithSession(ctx context.Context, o SessionOptions, fn func(context.Context, Session) error) error
	Close()
}

type Connector interface {
	Open(ctx context.Context, database string) (Pool, error)
}

type PoolsConfig struct {
	MaxPools int
	Idle     time.Duration
}

func NewPools(c PoolsConfig, d *Directory, conn Connector, now func() time.Time) *Pools
func (p *Pools) WithSession(ctx context.Context, database string, o SessionOptions, fn func(context.Context, Session) error) error
func (p *Pools) List(ctx context.Context, refresh bool) ([]DatabaseInfo, error) // satisfaz mcpserver.DatabaseLister
func (p *Pools) Close(ctx context.Context)
```

Constantes: abrir um pool leva no máximo 10 s; esperar uma vaga, no máximo 30 s.

Regras:

- Um mutex protege o mapa e nunca fica preso durante `Open`, `Close` ou `fn`.
- A abertura roda solta de quem pediu, como em `Directory`: um cancelamento não afeta os outros. Quem espera e desiste devolve o empréstimo.
- Um pool em abertura, aberto ou fechando ocupa vaga. Só um pool aberto e sem empréstimos pode ser fechado; o usado há mais tempo sai primeiro.
- Pool ocioso além de `Idle`, ou de banco que deixou de ser permitido, é fechado na próxima chamada. Com empréstimo ativo, fecha quando o último termina.
- Falha ao abrir marca o banco como `unavailable`; a próxima chamada tenta de novo, e o sucesso limpa a marca.
- `Close` recusa pedidos novos, espera os ativos até o fim do contexto e fecha o resto sem esperar.

Erros: `POOL_CAPACITY_EXCEEDED` (`The database connection pool is at capacity.`, `retryable: true`) e `DATABASE_UNAVAILABLE` (`The database is temporarily unavailable.`, `retryable: true`), também depois de `Close`.

- [ ] **Step 1: Escrever os testes**

Portar cada caso de `git show v0.12.2:tests/unit/sql/test_database_registry.py`, exceto `test_registry_takes_its_config_from_a_lone_catalog`, `test_cancelled_opener_lets_waiter_retry` e `test_start_validates_default_and_degrades_on_outage`, que não se aplicam. Mudam ou entram:

- `TestCancelledOpenerDoesNotFailTheOthers`: quem abriu cancela; os outros recebem o mesmo pool, com uma abertura.
- `TestWaitsForASlot`: com `MaxPools=1` ocupado, o segundo banco espera e continua quando o primeiro termina.
- `TestSlotWaitHasALimit`: sem ninguém liberar, o erro vem em exatamente 30 s; cancelado antes, volta o erro do contexto.
- `TestPanicReleasesTheLease`: `fn` dá `panic`, que segue para quem chamou, e a vaga volta.
- `TestOpenThatIgnoresItsContext`: `Open` que nunca responde dá `DATABASE_UNAVAILABLE` em 10 s; o pool que chegar depois é fechado.
- `TestListReportsState`: `not_connected`, `connected` e `unavailable`, com e sem descoberta, e `List` nunca abre um pool.
- `TestManyCallersManyDatabases`: 64 goroutines, 8 bancos, `MaxPools=3`; nunca mais de 3 pools vivos e nenhum pool fechado em uso.

Todos os testes com goroutines rodam em `synctest`, que falha se alguma sobrar.

- [ ] **Step 2: Rodar e ver falhar.** Run: `go test ./internal/app/ -run 'TestPools|TestWaits|TestSlot'`
- [ ] **Step 3: Implementar.**
- [ ] **Step 4: Rodar e ver passar.** Run: `go test -race -count=20 ./internal/app/`
- [ ] **Step 5: Commit** `feat: keep one bounded pool per database`

---

### Task 4: Sessões no PostgreSQL e leitura segura

**Files:**
- Create: `internal/adapters/postgres/{pool,untrusted,errors}.go`, `internal/app/reader.go`
- Modify: `internal/adapters/postgres/discover.go` (recebe um logger)
- Test: `internal/adapters/postgres/errors_test.go`, `internal/app/reader_test.go`, `test/integration/{pool,security}_test.go`

**Interfaces:**
- Consumes: portas da tarefa 3; `access.CheckRestricted`; `sqlparse.Inspect`.
- Produces:

```go
package postgres

type PoolOptions struct {
	MaxConns int32
	Idle     time.Duration
}

func NewConnector(c *pgx.ConnConfig, o PoolOptions, logger *slog.Logger) *Connector // implementa app.Connector
func NewDiscovery(c *pgx.ConnConfig, logger *slog.Logger) *Discovery

package app

type Inspector func(sql string) (access.Facts, error)

// Reader is the only way to run SQL written by the client in a read-only transaction.
type Reader struct{ /* pools, inspect */ }

func NewReader(p *Pools, inspect Inspector) *Reader
func (r *Reader) Query(ctx context.Context, database, sql string) (Result, error)
```

`Reader.Query` valida antes de pedir conexão, abre a sessão com `ReadOnly` e 30 s, chama `Untrusted` e só então executa. Fica com um comentário `shortcut:` dizendo que o resultado não tem limite de linhas até a etapa 4.

Conexão:

- `pgxpool.ParseConfig("")` com `ConnConfig` trocado por uma cópia da configuração, com o banco pedido; nome vazio mantém o da URI. `MinConns` 0, `MaxConnIdleTime` igual a `Idle`, `DefaultQueryExecMode` igual a `QueryExecModeExec`, parâmetro `standard_conforming_strings=on`.
- `Open` faz um `Ping`, para que senha errada apareça ali.
- `AfterRelease` roda `DISCARD ALL` com limite de 1 s; se falhar, a conexão é descartada.
- Esperar uma conexão do pool leva no máximo 30 s e dá `POOL_CAPACITY_EXCEEDED`.
- Início da transação: `BEGIN READ ONLY` (ou `BEGIN`), `SET LOCAL standard_conforming_strings = on` e, em leitura, `SET LOCAL search_path = pg_catalog, public, pg_temp`. Com `Timeout`, também `statement_timeout` e o prazo do contexto.
- `Session.Query` usa sempre `Query` do pgx, nunca `Exec`, para que o servidor recuse dois comandos no mesmo texto.
- O rollback usa um contexto próprio de 1 s, que não depende do cancelamento da chamada.

Consulta de `Untrusted`, com `$1` funções, `$2` operadores, `$3` tipos, `$4` `RowFields`, `$5` extensões e `$6` `ValueFields`, todos `text[]`:

```sql
SELECT EXISTS (
    SELECT 1
    FROM pg_catalog.pg_proc AS p
    JOIN pg_catalog.pg_namespace AS n ON n.oid = p.pronamespace
    WHERE n.nspname = 'public'
      AND (
          p.proname = ANY ($1::pg_catalog.text[])
          OR (
              p.pronargs >= 1 AND p.pronargs - p.pronargdefaults <= 1
              AND (
                  p.proname = ANY ($6::pg_catalog.text[])
                  OR (
                      p.proname = ANY ($4::pg_catalog.text[])
                      AND (  -- only a function that can take a row
                          p.provariadic <> 0
                          OR EXISTS (
                              SELECT 1 FROM pg_catalog.pg_type AS a
                              WHERE a.oid = p.proargtypes[0] AND a.typtype IN ('c', 'p', 'd')
                          )
                          OR EXISTS (
                              SELECT 1 FROM pg_catalog.pg_cast AS c
                              JOIN pg_catalog.pg_type AS s ON s.oid = c.castsource
                              WHERE c.castcontext = 'i' AND s.typtype = 'c'
                          )
                      )
                  )
              )
          )
      )
      AND NOT EXISTS (
          SELECT 1 FROM pg_catalog.pg_depend AS d
          JOIN pg_catalog.pg_extension AS e ON e.oid = d.refobjid
          WHERE d.classid = 'pg_catalog.pg_proc'::pg_catalog.regclass
            AND d.refclassid = 'pg_catalog.pg_extension'::pg_catalog.regclass
            AND d.objid = p.oid AND d.deptype = 'e' AND e.extname = ANY ($5::pg_catalog.text[])
      )
) OR EXISTS (
    SELECT 1
    FROM pg_catalog.pg_operator AS o
    JOIN pg_catalog.pg_namespace AS n ON n.oid = o.oprnamespace
    WHERE n.nspname = 'public'
      AND o.oprname = ANY ($2::pg_catalog.text[])
      AND NOT EXISTS (
          SELECT 1 FROM pg_catalog.pg_depend AS d
          JOIN pg_catalog.pg_extension AS e ON e.oid = d.refobjid
          WHERE d.classid = 'pg_catalog.pg_operator'::pg_catalog.regclass
            AND d.refclassid = 'pg_catalog.pg_extension'::pg_catalog.regclass
            AND d.objid = o.oid AND d.deptype = 'e' AND e.extname = ANY ($5::pg_catalog.text[])
      )
) OR EXISTS (
    SELECT 1
    FROM pg_catalog.unnest($3::pg_catalog.text[]) AS requested(name)
    WHERE NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_type AS t
        JOIN pg_catalog.pg_namespace AS n ON n.oid = t.typnamespace
        WHERE n.nspname = 'pg_catalog' AND t.typname = requested.name AND t.typtype <> 'd'
    )
)
```

Erros do banco, em `errors.go`:

| Causa | Código público |
|---|---|
| prazo da sessão, ou SQLSTATE `57014` | `QUERY_TIMEOUT`, `The query exceeded its time limit.`, `retryable: true` |
| cancelamento de quem chamou | o erro do contexto, sem mudança |
| falha de rede, ou classes 08, 28, 40, 53, 55, 57, 58 | `DATABASE_UNAVAILABLE` |
| outro SQLSTATE | `SQL_ERROR`, `The database rejected the statement (SQLSTATE 42P01).`, `retryable: false` |

Falha ao abrir um pool ou ao descobrir bancos vai para o log em nível `WARN`, com os campos `operation`, `database` (só no pool), `reason` e `sqlstate`. `reason` é um destes: `timeout`, `dns`, `refused`, `tls`, `auth` (classe 28), `server` (outro SQLSTATE), `network`, `other`.

- [ ] **Step 1: Testes sem banco**

- `errors_test.go`: uma linha por caso da tabela e por `reason`. O texto do driver contém `password=s3cret` em todos, e nem o erro público nem o log contêm `s3cret`.
- `reader_test.go`, com portas falsas: SQL recusado não abre sessão; `Untrusted` verdadeiro dá `SQL_VALIDATION_FAILED` e não executa; erro de `Untrusted` não executa; SQL aceito roda uma vez, com `ReadOnly` e 30 s.

- [ ] **Step 2: Testes de integração** (`security_test.go`)

Portar `git show v0.12.2:tests/integration/test_restricted_security.py`. Depois, um teste em tabela com os SQLs de "No Python 0.12.2": uma função em `public` pega uma trava consultiva quando roda. Para cada SQL, o teste primeiro roda direto com o administrador e confirma que a trava **é** tomada, para provar que o ataque funciona. Depois roda por `Reader.Query` e exige `SQL_VALIDATION_FAILED` e nenhuma trava.

Também aceitos, para não recusar demais: coluna `p.status` quando existe `public.status(text)`; `similarity('a','b')` com `pg_trgm` em `public`; `x BETWEEN 1 AND 2` com `citext` em `public`.

- [ ] **Step 3: Testes de integração** (`pool_test.go`)

- `INSERT` direto na sessão somente leitura dá SQLSTATE `25006`, e a tabela não muda.
- Role com `standard_conforming_strings=off`: a sessão vê `on`.
- Uma sessão muda `search_path` com `SET`; a próxima, na mesma conexão (`MaxConns=1`), vê o valor original.
- `pg_sleep(30)` cancelado: volta em até 2 s, `pg_stat_activity` não mostra a consulta e a sessão seguinte funciona.
- `Timeout` de 200 ms em `pg_sleep(30)`: `QUERY_TIMEOUT`.
- `SELECT 1; SELECT 2` em `Session.Query`: `SQL_ERROR`.
- Senha errada: `DATABASE_UNAVAILABLE`, e o log tem `reason=auth` e `sqlstate=28P01`, sem a senha.
- Banco sem o schema `public`: `Untrusted` responde sem erro.
- Depois de `Pools.Close`, nenhuma conexão do pgscope em `pg_stat_activity`.

- [ ] **Step 4: Rodar e ver falhar.** Run: `go test ./internal/... && mise run test-integration`
- [ ] **Step 5: Implementar.**
- [ ] **Step 6: Rodar e ver passar**, com `MULTIDB_PG_IMAGE=postgres-hypopg:15` e `:18`.
- [ ] **Step 7: Commit** `feat: run validated sql in read-only sessions`

---

### Task 5: Ligar ao servidor

**Files:**
- Modify: `cmd/pgscope/main.go`, `docs/superpowers/specs/2026-12-23-pgscope-go-design.md`
- Test: `cmd/pgscope/main_test.go`, `test/integration/server_test.go`

**Interfaces:**
- Consumes: `NewPools`, `NewConnector`, `NewDiscovery`, `Config.{MaxPools,PoolIdle,PoolMaxSize}`.

- [ ] **Step 1: Escrever os testes de integração com o binário**

- `list_databases` responde o mesmo de antes, com e sem descoberta, e não abre conexão além da descoberta.
- Banco fora do ar ao iniciar: o `stderr` tem `reason=refused` e não tem a senha.
- Os testes de encerramento que já existem continuam passando sem mudança.

- [ ] **Step 2: Rodar e ver falhar** o teste de `reason=refused`.
- [ ] **Step 3: Implementar.** `main` cria `Pools` e o passa a `mcpserver.New` no lugar do `Directory`. Ao sair, chama `Pools.Close` com 300 ms, para caber no limite de 1,5 s depois do sinal. `Reader` não é criado aqui: a etapa 3 o liga à primeira ferramenta.
- [ ] **Step 4: Atualizar o desenho.** Na seção 9, acrescentar: funções que executam texto como SQL ficam fora da lista; operadores implícitos e a forma `t.funcao` passam pela verificação do catálogo. Na seção 11, copiar "Diferenças do Python".
- [ ] **Step 5: Rodar tudo.** Run: `mise run ci && mise run test-integration`
- [ ] **Step 6: Commit** `feat: report the real connection state`

## Limites conhecidos

- A política confia nas tabelas, views, tipos e índices que já existem. Uma view criada pelo administrador pode chamar qualquer função.
- A verificação do catálogo olha só o schema `public`, o único do `search_path` fixo que aceita objetos de usuário.
- Entre a verificação e a execução, alguém com permissão pode criar uma função em `public`.
- A proteção principal continua sendo um usuário do PostgreSQL com poucos privilégios.
