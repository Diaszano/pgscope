# pgscope em Go, etapa 3: vários bancos e catálogo

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** as primeiras ferramentas que consultam vários bancos em paralelo: `list_schemas`, `list_objects` e `get_object_details`, mais os recursos `pgscope://` e o autocompletar.

**Architecture:** `app.Across` autoriza os bancos, roda uma sessão por banco e junta os resultados. `app.Catalog` são os casos de uso; o SQL do catálogo fica em `adapters/postgres`, atrás da porta `CatalogReader`. `adapters/mcpserver` transforma os resultados no envelope de resposta, nos recursos e no autocompletar.

**Tech Stack:** Go 1.27, go-sdk v1.9.1, pgx v5.13.0, `golang.org/x/sync/errgroup` (já está no `go.mod` como dependência indireta).

**Spec:** `docs/superpowers/specs/2026-12-23-pgscope-go-design.md`, seções 6, 7.1, 7.2, 8, 9 (itens 5 e 6) e 11.

## Global Constraints

- Base e destino dos PRs: `main-go`. Commits em inglês, Conventional Commits, assunto com até 72 caracteres, sem atribuição a IA. Corpo do PR em pt-BR.
- `domain` importa só a biblioteca padrão e `domain`. `app` importa `domain`. Um adaptador não importa outro. Sem estado global mutável.
- Nenhuma mensagem, log ou erro contém URI de conexão, senha, token, SQL ou texto do driver. O nome pedido pelo cliente só volta no campo `database` da resposta, nunca em mensagem nem em log.
- Valores do cliente chegam ao banco só como parâmetros do pgx. Toda sessão desta etapa usa `ReadOnly: true` e `Timeout: 30 * time.Second`.
- Comportamento de referência: tag `v0.12.2`. Diferenças intencionais: seção "Diferenças do Python".
- Dependências novas além das listadas exigem aprovação.
- Não alterar `.releaserc.json`, `Dockerfile`, `docker-entrypoint.sh`, `smithery.yaml`, `scripts/`, `CHANGELOG.md`, `README*` nem os workflows de release: são da etapa 7.

## Review Focus

1. **Um banco lento ou fora do ar:** os outros respondem com seus dados, e só ele traz erro. Tarefas 1 e 3.
2. **Mais bancos que `DATABASE_MAX_POOLS`:** todos respondem, sem `POOL_CAPACITY_EXCEEDED` causado pela própria chamada. Tarefas 1 e 3.
3. **Cliente cancela no meio:** nenhuma goroutine nem consulta sobra no servidor. Tarefa 1.
4. **Usuário do banco com poucos privilégios**, que é o recomendado: a resposta não omite restrições sem avisar. Tarefa 2.
5. **Nomes com espaço, acento, aspas, `/` ou `%`:** funcionam nas ferramentas e, codificados, na URI. Tarefas 2 e 4.

## Fatos verificados

Testados em 2026-12-24, com go-sdk v1.9.1 e PostgreSQL 18. A consulta de restrições da tarefa 2 também rodou no 15:

- `information_schema.table_constraints` não mostra nada a um usuário que só tem `SELECT`. O Python devolve `constraints: []` nesse caso. `pg_catalog.pg_constraint` mostra tudo.
- `LIKE 'pg_%'` aceita qualquer caractere no lugar do `_`: o Python marca o schema `pgapp` como `System Schema`.
- No PostgreSQL 18, `NOT NULL` é uma restrição em `pg_constraint` (`contype = 'n'`). Em `information_schema`, aparece como `CHECK`.
- `information_schema` não lista views materializadas.
- Quando o handler devolve `IsError: true`, o SDK ignora a saída tipada. É preciso preencher `StructuredContent` e `Content`; o cliente recebe os dois.
- `*string` vira `["null","string"]` no schema de entrada, e `string` recusa `null`. Em `[]string`, `null` chega como `nil` e `[]` como lista vazia.
- Uma struct embutida no tipo de entrada aparece como campos comuns no schema.
- `omitzero` torna o campo opcional no schema e mantém a lista vazia como `[]`.
- Erro comum devolvido por um handler de recurso chega ao cliente **com o texto original**. Só `*jsonrpc.Error` permite controlar a mensagem e `data`.
- Um modelo de URI aceita só letras, números, `-._~,` e `%XX` em cada segmento. `não` sem codificar, `$`, `?` ou um segmento a mais dão `Resource not found`. Segmento vazio chega ao handler.
- O SDK anuncia `resources.listChanged: true`, a menos que `Capabilities.Resources` seja informado.
- A leitura de recurso sai com `cacheScope: "public"` e `ttlMs: 0`.

## Diferenças do Python

Entram na seção 11 do desenho, na continuação da lista:

13. Restrições vêm de `pg_catalog.pg_constraint`: um usuário só com `SELECT` também as vê. `NOT NULL` não aparece como restrição, porque `is_nullable` já diz isso, `EXCLUDE` passa a aparecer (sem coluna, se usar só expressões), e `CHECK` traz suas colunas.
14. Só nomes que começam com `pg_`, com o sublinhado, são `System Schema`.
15. `get_object_details` de objeto que não existe, ou que o usuário não pode ver, dá `OBJECT_NOT_FOUND`. O Python respondia com listas vazias ou `{}`.
16. Índices saem em ordem de nome.
17. `database` vazio dá `INVALID_ARGUMENT`.

## Fora desta etapa

- SQL do cliente: `app.Reader` continua sem uso até `execute_sql`, na etapa 4. As consultas desta etapa são do próprio pgscope.
- Limite de tamanho da resposta e o prazo de 15 s do `stdio` depois do fim da entrada: etapa 4. Hoje um catálogo muito grande sai inteiro, como no Python.
- Prompts e o autocompletar dos argumentos deles: etapa 6.
- Views materializadas e tabelas externas em `list_objects`: o Python também não lista.

## Arquivos

| Arquivo | Papel |
|---|---|
| `internal/app/errors.go` | erros públicos usados por `app` e `adapters/postgres`, hoje escritos duas vezes |
| `internal/app/directory.go` | ganha `AuthorizeAll` |
| `internal/app/across.go` | execução em vários bancos |
| `internal/domain/catalog/catalog.go` | tipos do catálogo |
| `internal/app/catalog.go` | porta `CatalogReader` e os casos de uso |
| `internal/adapters/postgres/catalog.go` | SQL do catálogo |
| `internal/adapters/mcpserver/envelope.go` | escolha dos bancos e envelope da resposta |
| `internal/adapters/mcpserver/catalog.go` | as três ferramentas |
| `internal/adapters/mcpserver/resources.go` | recursos e autocompletar |

## Entrega

- **PR 1**, branch `feat/go-catalog-tools`: tarefas 1 a 3.
- **PR 2**, branch `feat/go-catalog-resources`: tarefa 4, depois do merge do PR 1.

---

### Task 1: Execução em vários bancos

**Files:**
- Create: `internal/app/{errors,across}.go`
- Modify: `internal/app/{directory,pools}.go`, `internal/adapters/postgres/{errors,pool}.go`, `go.mod`
- Test: `internal/app/{across,directory}_test.go`

**Interfaces:**
- Consumes: `Directory.List`, `Pools.WithSession`, `SessionOptions`.
- Produces:

```go
// errors.go: the only place with these codes and messages. The texts do not change.
func ErrDatabaseUnavailable() *fault.Error
func ErrPoolCapacity() *fault.Error

// AuthorizeAll resolves each name (empty means the default). errs has one entry per name.
// It lists the databases once, and refreshes at most once if a name is missing.
func (d *Directory) AuthorizeAll(ctx context.Context, requested []string) (names []string, eligible []string, errs []error)

// Outcome is the result of one database.
type Outcome[T any] struct {
	Database string // the resolved name; empty when the URI does not name the database
	Data     T      // the zero value when Err is not nil
	Err      error
}

// Across runs fn in one session per database, at most MaxPools at a time, and returns the outcomes in
// the order of databases, without repeats. No database means the default one. The error of one database
// does not stop the others. It returns an error only when ctx ends, and only after every fn returned.
func Across[T any](ctx context.Context, p *Pools, databases []string, o SessionOptions, fn func(context.Context, Session) (T, error)) ([]Outcome[T], error)
```

Regras:

- `Authorize` passa a chamar `AuthorizeAll`, sem mudar o que devolve. Os testes que já existem continuam passando sem alteração.
- Nome recusado aparece em `Outcome.Database` como foi pedido, com `DATABASE_NOT_ALLOWED`, e não ocupa vaga.
- A repetição é retirada depois de resolver os nomes.
- `errgroup.Group` com `SetLimit(MaxPools)`, sem o contexto do grupo: um erro não cancela os outros.
- `panic` em `fn` vira erro só daquele banco. O erro guarda o tipo do valor, nunca o valor: `panic in database call: *errors.errorString`.

- [ ] **Step 1: Escrever os testes de `AuthorizeAll`**

- `["", "app", "missing"]` com descoberta: nomes `main`, `app`, `missing`; só o último com erro; no máximo duas descobertas.
- Cem nomes ausentes: no máximo duas descobertas.
- Descoberta que falha: todos recebem `DATABASE_UNAVAILABLE`, com uma descoberta só.
- Sem descoberta: só o nome da URI passa, sem chamar o `Discoverer`.

- [ ] **Step 2: Escrever os testes de `Across`**, com `Connector` falso e `testing/synctest`

- `TestAcrossKeepsTheOrder`: três bancos que terminam em ordem inversa saem na ordem do pedido.
- `TestAcrossIsolatesFailures`: um banco com erro ao abrir, um com erro em `fn`, um com `panic` e um bom; só o bom tem dados, e a mensagem do `panic` não aparece em nenhum erro.
- `TestAcrossRunsInParallel`: três bancos de 1 s cada, com `MaxPools=3`, terminam em 1 s.
- `TestAcrossMoreDatabasesThanPools`: oito bancos de 40 s cada, com `MaxPools=2`; todos com sucesso, em 160 s, e nunca mais de dois pools vivos.
- `TestAcrossRunsEachDatabaseOnce`: `["app", "app"]` dá um resultado; `["", "main"]`, também.
- `TestAcrossCancelled`: o cancelamento devolve `context.Canceled` só depois que todas as `fn` terminaram; os bancos que esperavam não abrem.
- `TestAcrossUnknownDatabase`: o nome ausente não chama `Connector.Open`, e os outros respondem.

- [ ] **Step 3: Rodar e ver falhar.** Run: `go test ./internal/app/ -run 'TestAcross|TestAuthorizeAll'`
- [ ] **Step 4: Implementar.** Trocar as cópias dos dois erros em `pools.go`, `postgres/errors.go` e `postgres/pool.go` pelas funções de `errors.go`.
- [ ] **Step 5: Rodar e ver passar.** Run: `go test -race -count=20 ./internal/app/ && mise run ci`
- [ ] **Step 6: Commit** `feat: run one operation across several databases`

---

### Task 2: Catálogo

**Files:**
- Create: `internal/domain/catalog/catalog.go`, `internal/app/catalog.go`, `internal/adapters/postgres/catalog.go`
- Test: `internal/app/catalog_test.go`, `test/integration/catalog_test.go`

**Interfaces:**
- Consumes: `Across`, `Session.Query`.
- Produces:

```go
package catalog

type ObjectType string // "table", "view", "sequence", "extension"

// ParseObjectType returns INVALID_OBJECT_TYPE for any other value. Empty means table.
func ParseObjectType(s string) (ObjectType, error)

type Schema struct{ Name, Owner, Type string }

// Object is one line of a list. Only the fields of its type are set.
type Object struct {
	Schema, Name, Type string // Type is "BASE TABLE" or "VIEW"
	DataType           string // sequence
	Version            string // extension
	Relocatable        *bool  // extension
}

type Column struct {
	Name, DataType, IsNullable string // IsNullable is "YES" or "NO"
	Default                    *string
}
type Constraint struct {
	Name, Type string // CHECK, FOREIGN KEY, PRIMARY KEY, UNIQUE or EXCLUDE
	Columns    []string
}
type Index struct{ Name, Definition string }
type Relation struct {
	Columns     []Column
	Constraints []Constraint
	Indexes     []Index
}
type Sequence struct{ DataType, StartValue, Increment string }

// Details has Relation for a table or view, Sequence for a sequence, Extension for an extension.
type Details struct {
	Schema, Name string
	Type         ObjectType
	Relation     *Relation
	Sequence     *Sequence
	Extension    *Object
}

package app

// CatalogReader reads the catalog in a session. Details returns nil when nothing was found.
type CatalogReader interface {
	Schemas(ctx context.Context, s Session) ([]catalog.Schema, error)
	Objects(ctx context.Context, s Session, schema string, t catalog.ObjectType) ([]catalog.Object, error)
	Details(ctx context.Context, s Session, schema, name string, t catalog.ObjectType) (*catalog.Details, error)
}

func NewCatalog(p *Pools, r CatalogReader) *Catalog
func (c *Catalog) Schemas(ctx context.Context, databases []string) ([]Outcome[[]catalog.Schema], error)
func (c *Catalog) Objects(ctx context.Context, databases []string, schema string, t catalog.ObjectType) ([]Outcome[[]catalog.Object], error)
func (c *Catalog) Details(ctx context.Context, databases []string, schema, name string, t catalog.ObjectType) ([]Outcome[catalog.Details], error)

package postgres

type Catalog struct{} // implements app.CatalogReader
```

Erros, todos com `retryable: false`:

| Código | Mensagem |
|---|---|
| `INVALID_OBJECT_TYPE` | `Unsupported object type; use one of: table, view, sequence, extension.` |
| `OBJECT_NOT_FOUND` | `The object was not found, or the database user cannot see it.` |

Consultas: as de `git show v0.12.2:src/pgscope/application/database_service.py`, com estas mudanças:

- Tabelas e views do sistema com `pg_catalog.` ou `information_schema.` na frente. Toda coluna de texto com `::text`, porque o pgx não conhece os domínios de `information_schema`.
- `LIKE 'pg\_%'` em `list_schemas`.
- `ORDER BY indexname` nos índices.
- Restrições:

```sql
SELECT c.conname::text,
       CASE c.contype WHEN 'c' THEN 'CHECK' WHEN 'f' THEN 'FOREIGN KEY' WHEN 'p' THEN 'PRIMARY KEY'
                      WHEN 'u' THEN 'UNIQUE' ELSE 'EXCLUDE' END,
       a.attname::text
FROM pg_catalog.pg_constraint AS c
JOIN pg_catalog.pg_class AS r ON r.oid = c.conrelid
JOIN pg_catalog.pg_namespace AS n ON n.oid = r.relnamespace
LEFT JOIN LATERAL pg_catalog.unnest(c.conkey) WITH ORDINALITY AS k(num, pos) ON true
LEFT JOIN pg_catalog.pg_attribute AS a ON a.attrelid = c.conrelid AND a.attnum = k.num
WHERE n.nspname = $1 AND r.relname = $2 AND c.contype IN ('c', 'f', 'p', 'u', 'x')
ORDER BY c.conname, k.pos
```

`Details` de tabela ou view devolve `nil` quando não há coluna, restrição nem índice. Uma view materializada com índice responde com os índices, como no Python.

- [ ] **Step 1: Escrever os testes de `app.Catalog`** com `CatalogReader` falso: `Details` com `nil` vira `OBJECT_NOT_FOUND` só naquele banco; toda sessão usa `ReadOnly` e 30 s; `ParseObjectType` aceita os quatro tipos e o vazio, e o erro não repete o valor recusado.
- [ ] **Step 2: Escrever os testes de integração**, chamando `app.Catalog` com `postgres.Catalog` e um usuário que só tem `SELECT`

- Schemas: `public` e `pgapp` são `User Schema`, `pg_catalog` é `System Schema` e `information_schema` é `System Information Schema`; ordem por tipo e nome.
- Objetos de cada tipo, com os campos do Python. Schema que não existe dá lista vazia.
- Tabela com chave primária de duas colunas fora da ordem de criação, `UNIQUE`, `CHECK`, `EXCLUDE` e chave estrangeira: as cinco restrições aparecem, com as colunas na ordem da definição. Nenhuma é `NOT NULL`, nas versões 15 e 18.
- Duas tabelas com restrições de mesmo nome não se misturam.
- Objeto chamado `We "ird" ação/%`: aparece na lista, e os detalhes o encontram. O mesmo vale para o schema.
- `schema_name` igual a `'; DROP TABLE victim; --`: lista vazia, e a tabela continua existindo.
- Sequência e extensão com os valores do Python; `start_value` e `increment` são texto.
- Objeto ausente de cada um dos quatro tipos: `OBJECT_NOT_FOUND`.

- [ ] **Step 3: Rodar e ver falhar.** Run: `go test ./internal/app/ -run TestCatalog && mise run test-integration`
- [ ] **Step 4: Implementar.**
- [ ] **Step 5: Rodar e ver passar**, com `MULTIDB_PG_IMAGE=postgres-hypopg:15` e `:18`, e `mise run ci`.
- [ ] **Step 6: Commit** `feat: read schemas and objects from the catalog`

---

### Task 3: Ferramentas de catálogo

**Files:**
- Create: `internal/adapters/mcpserver/{envelope,catalog}.go`
- Modify: `internal/adapters/mcpserver/server.go`, `cmd/pgscope/main.go`, `docs/superpowers/specs/2026-12-23-pgscope-go-design.md`
- Test: `internal/adapters/mcpserver/catalog_test.go`, `test/integration/server_test.go`

**Interfaces:**
- Consumes: `app.Outcome`, `app.Catalog`.
- Produces:

```go
// Catalog is the port to app.Catalog, with its three methods.
type Catalog interface { /* Schemas, Objects, Details as in app.Catalog */ }

func New(version string, databases DatabaseLister, catalog Catalog, logger *slog.Logger) *mcp.Server

// target is embedded in the input of every tool that takes databases.
type target struct {
	Database  *string  `json:"database,omitempty" jsonschema:"Database to use; omit for the default database"`
	Databases []string `json:"databases,omitempty" jsonschema:"Databases to use at the same time, instead of database"`
}

func (t target) names() ([]string, error) // nil means the default database

type envelope[T any] struct {
	Results []databaseResult[T] `json:"results"`
}

type databaseResult[T any] struct {
	Database *string      `json:"database"` // null when the URI does not name it
	OK       bool         `json:"ok"`
	Data     *T           `json:"data,omitempty"`
	Error    *errorDetail `json:"error,omitempty"`
}

// addDatabaseTool registers a tool that answers with the envelope. convert turns app data into its wire form.
func addDatabaseTool[In, A, T any](t toolSet, tool *mcp.Tool, handler func(context.Context, In) ([]app.Outcome[A], error), convert func(A) T)
```

`INVALID_ARGUMENT`, para a chamada inteira:

| Caso | Mensagem |
|---|---|
| `database` e `databases` juntos | `Use either database or databases, not both.` |
| `databases` vazio | `databases must have at least one name.` |
| nome vazio | `Database names must not be empty.` |

`null` em um dos dois vale como ausente. `INVALID_OBJECT_TYPE` também vale para a chamada inteira, antes de qualquer conexão. Esses erros usam o formato de `publicError`, sem envelope.

Descrição, título e textos dos argumentos: os de `v0.12.2:src/pgscope/server.py`. `object_type` é opcional, com `table` como padrão.

Campos de `data`, com `omitzero` nos que dependem do tipo e lista vazia sempre como `[]`:

- `list_schemas`: `schema_name`, `schema_owner`, `schema_type`.
- `list_objects`: `schema`, `name`, `type`; sequência: `schema`, `name`, `data_type`; extensão: `name`, `version`, `relocatable`.
- `get_object_details`: `basic` (`schema`, `name`, `type`), `columns` (`column`, `data_type`, `is_nullable`, `default`), `constraints` (`name`, `type`, `columns`) e `indexes` (`name`, `definition`); sequência: `schema`, `name`, `data_type`, `start_value`, `increment`; extensão: `name`, `version`, `relocatable`.

Erro de um banco: `fault.Error` vai como está; qualquer outro vira `INTERNAL_ERROR`. Cada um vai para o log com `logFailure`. Se todos falharem, `isError` é verdadeiro e o envelope continua em `StructuredContent` e no texto.

- [ ] **Step 1: Escrever os testes sem banco**, com um cliente MCP em memória e `Catalog` falso

- Os três casos de `INVALID_ARGUMENT` e o tipo inválido não chamam `Catalog`.
- `{"database": null}` e `{"databases": null}` usam o banco padrão.
- Um banco com sucesso e um com erro: `isError` falso, `error` só no segundo e nenhum campo `data` nele.
- Todos com erro: `isError` verdadeiro, e o texto tem o mesmo JSON de `structuredContent`.
- Erro comum com `password=s3cret`: nem a resposta nem o log têm `s3cret`.
- `tools/list`: as quatro ferramentas têm `readOnlyHint`, descrição igual à do Python e `outputSchema`. A resposta de cada caso acima com sucesso é válida nesse schema.
- Banco sem nome na URI: `"database": null`.

- [ ] **Step 2: Escrever os testes de integração com o binário**, em `stdio` e em HTTP

- `list_schemas` com `databases` de dois bancos: dois resultados, na ordem do pedido.
- `DATABASE_MAX_POOLS=1` e três bancos: os três respondem.
- Um banco com `ALLOW_CONNECTIONS false` depois da descoberta, junto de um bom: o bom responde, e o outro dá `DATABASE_UNAVAILABLE`.
- Sem `DATABASE_AUTO_DISCOVER`: outro banco dá `DATABASE_NOT_ALLOWED`.
- Uma transação com `LOCK TABLE pg_catalog.pg_extension IN ACCESS EXCLUSIVE MODE` em um banco, e `list_objects` com `object_type="extension"` em dois: o outro responde, e o travado dá `QUERY_TIMEOUT` depois de 30 s. A trava não impede conexões novas. Rodar em paralelo com os testes lentos que já existem.
- Depois de uma chamada, `list_databases` mostra `connected`.
- Sinal durante uma chamada em dois bancos: o processo termina no limite que já existe, e `pg_stat_activity` não mostra conexão do pgscope.

- [ ] **Step 3: Rodar e ver falhar.** Run: `go test ./internal/adapters/mcpserver/ && mise run test-integration`
- [ ] **Step 4: Implementar** e ligar `app.NewCatalog(pools, postgres.Catalog{})` em `main`.
- [ ] **Step 5: Atualizar o desenho:** copiar "Diferenças do Python" para a seção 11 e pôr `OBJECT_NOT_FOUND` na seção 7.2, junto de `EXTENSION_NOT_INSTALLED`.
- [ ] **Step 6: Rodar tudo**, com PostgreSQL 15 e 18. Run: `mise run ci && mise run test-integration`
- [ ] **Step 7: Commit** `feat: add the catalog tools for several databases`

---

### Task 4: Recursos e autocompletar

**Files:**
- Create: `internal/adapters/mcpserver/resources.go`
- Modify: `internal/adapters/mcpserver/server.go`
- Test: `internal/adapters/mcpserver/resources_test.go`, `test/integration/server_test.go`

**Interfaces:**
- Consumes: `DatabaseLister`, `Catalog`, os tipos de resposta da tarefa 3.
- Produces: `func addResources(s *mcp.Server, databases DatabaseLister, c Catalog, logger *slog.Logger)` e `func complete(databases DatabaseLister, c Catalog, logger *slog.Logger) func(context.Context, *mcp.CompleteRequest) (*mcp.CompleteResult, error)`.

Recursos, com nomes, títulos e descrições de `v0.12.2:src/pgscope/mcp_catalog.py` e tipo `application/json`:

| URI | Conteúdo |
|---|---|
| `pgscope://databases` | a lista `databases` de `list_databases` |
| `pgscope://{database}/schemas` | a lista de `list_schemas` |
| `pgscope://{database}/{schema}/{object_type}` | a lista de `list_objects` |
| `pgscope://{database}/{schema}/{object_type}/{name}` | os dados de `get_object_details` |

- Sem envelope: cada recurso tem um banco só.
- Os segmentos vêm de `strings.Split` depois de `pgscope://`, com `url.PathUnescape` em cada um. O SDK já recusou o que não casa com o modelo.
- `object_type` aceita `table`, `view` e `sequence`. Extensão dá `INVALID_OBJECT_TYPE`, com a mensagem `Unsupported object type; use one of: table, view, sequence.` Segmento vazio dá `INVALID_ARGUMENT`, com `The resource URI is missing its <segmento>.`
- Todo erro sai como `*jsonrpc.Error` com `CodeInternalError`, a mensagem pública e `data` com `code` e `retryable`. Erro que não é `fault.Error` vira `INTERNAL_ERROR`.
- `cacheLists` passa a marcar a leitura de recurso com `cacheScope: "private"` e `ttlMs: 0`.
- `Capabilities.Resources` é informado, sem `listChanged`.

Autocompletar, como no Python: `database`; `schema`, com `database`; `object_type`; `name`, com `database`, `schema` e `object_type`. Prefixo sem diferença entre maiúsculas e minúsculas, no máximo 100 valores, com `total` e `hasMore`. Qualquer falha dá lista vazia e log em `DEBUG`.

- [ ] **Step 1: Escrever os testes sem banco**

Portar `git show v0.12.2:tests/unit/test_mcp_catalog.py`, exceto os casos de prompts e `test_tool_contract_is_unchanged`. Acrescentar:

- `pgscope://my%20db/a%2Fb/table/n%C3%A3o` chega como `my db`, `a/b`, `table`, `não`.
- `%zz`, `não` sem codificar e um segmento a mais: `Resource not found`, sem chamar `Catalog`.
- Erro comum com `s3cret` em cada recurso: nem o cliente nem o log o recebem.
- `panic` em `Catalog` durante a leitura e durante o autocompletar: o servidor continua respondendo.
- As capacidades são `tools`, `resources` e `completions`, sem `listChanged`.

- [ ] **Step 2: Escrever os testes de integração**, portando `git show v0.12.2:tests/integration/test_mcp_catalog_wire.py`, sem os prompts, em `stdio` e em HTTP.
- [ ] **Step 3: Rodar e ver falhar.** Run: `go test ./internal/adapters/mcpserver/ -run 'TestResource|TestComplet'`
- [ ] **Step 4: Implementar.**
- [ ] **Step 5: Rodar tudo**, com PostgreSQL 15 e 18. Run: `mise run ci && mise run test-integration`
- [ ] **Step 6: Commit** `feat: add catalog resources and completion`

## Limites conhecidos

- Com muitos bancos lentos, a chamada demora: cada grupo de `DATABASE_MAX_POOLS` bancos pode levar 30 s ou mais.
- Um modelo de URI não aceita acentos sem codificar.
- Em uma URI de conexão com vários hosts, um primeiro host que não responde usa todo o prazo de abertura, de 10 s.
