# pgscope em Go, etapa 1: esqueleto e `list_databases`

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** um binário Go que lê a configuração atual, atende MCP `2026-07-28` em `stdio` e HTTP autenticado e responde `list_databases`, com CI.

**Architecture:** hexagonal. `internal/domain` tem regras puras, `internal/app` tem o caso de uso e as portas, `internal/adapters` tem configuração, PostgreSQL e MCP. `cmd/pgscope` monta tudo.

**Tech Stack:** Go 1.27, go-sdk v1.9.1, pgx v5.13.0, `golang.org/x/sync`, golangci-lint 2.16.0, govulncheck 1.11.0, mise.

**Spec:** `docs/superpowers/specs/2026-12-23-pgscope-go-design.md`

## Global Constraints

- Módulo `github.com/Diaszano/pgscope`; `go 1.27` no `go.mod`.
- Base e destino dos PRs: `main-go`. Commits em inglês, Conventional Commits, assunto com até 72 caracteres, sem atribuição a IA. Corpo do PR em pt-BR.
- `domain` importa só a biblioteca padrão e `domain`. `app` importa `domain`. Um adaptador não importa outro. Sem estado global mutável.
- Só o protocolo `2026-07-28`. HTTP só sem sessão, no caminho `/mcp`.
- Nenhuma mensagem, log ou erro contém URI, senha, token ou texto do driver.
- `stdout` é só do protocolo no modo `stdio`. Logs vão para `stderr`.
- Comportamento de referência: tag `v0.12.2`. Exemplo: `git show v0.12.2:src/pgscope/database_config.py`.
- Dependências novas além das listadas exigem aprovação.
- Não alterar `.releaserc.json`, `Dockerfile`, `docker-entrypoint.sh`, `smithery.yaml`, `scripts/`, `CHANGELOG.md` nem os workflows de release: são da etapa 7.

## Review Focus

1. **Opção depois da URL** (`pgscope postgres://... --access-mode=restricted`): vale como se viesse antes. Tarefa 2.
2. **URI com opção que só a libpq conhece** (`keepalives=1`, `gssencmode=disable`): conecta. Tarefa 4.
3. **Banco fora do ar ao iniciar:** o servidor sobe, `list_databases` responde erro em até 11 s e nada expõe a senha. Tarefas 3 e 6.
4. **Cliente fecha o `stdin` ou manda SIGTERM:** o processo termina em até 2 s. Tarefa 6.
5. **Cliente com protocolo antigo:** recebe o erro de versão, em `stdio` e HTTP, e nenhuma ferramenta roda. Tarefas 5 e 6.

## Arquivos

| Arquivo | Papel |
|---|---|
| `cmd/pgscope/main.go` | monta as peças, sinais e código de saída |
| `internal/arch_test.go` | falha se uma regra de import for quebrada |
| `internal/domain/fault/fault.go` | erro público: código, mensagem, `retryable` |
| `internal/domain/database/database.go` | filtro de bancos e estado de conexão |
| `internal/app/directory.go` | lista de bancos com cache, e a porta `Discoverer` |
| `internal/adapters/config/config.go` | opções e variáveis de ambiente |
| `internal/adapters/config/http.go` | regras de autenticação e de endereço |
| `internal/adapters/postgres/conn.go` | interpreta a URI |
| `internal/adapters/postgres/discover.go` | consulta `pg_database` |
| `internal/adapters/mcpserver/server.go` | cria o servidor MCP e o formato dos erros |
| `internal/adapters/mcpserver/databases.go` | ferramenta `list_databases` |
| `internal/adapters/mcpserver/http.go` | verificações HTTP e o servidor |
| `test/integration/` | testes com binário real e PostgreSQL real, tag `integration` |

## Entrega

- **PR 1**, branch `refactor/go-skeleton`: tarefa 1.
- **PR 2**, branch `refactor/go-list-databases`: tarefas 2 a 6, depois do merge do PR 1.

---

### Task 1: Remover o Python e criar o esqueleto com CI

**Files:**
- Delete: `src/`, `tests/`, `pyproject.toml`, `uv.lock`, `justfile`, `devenv.nix`, `devenv.yaml`, `devenv.lock`
- Create: `go.mod`, `cmd/pgscope/main.go`, `internal/arch_test.go`, `internal/domain/fault/fault.go`, `internal/domain/fault/fault_test.go`, `.golangci.yml`, `docs/go-port.md`
- Modify: `.gitignore`, `mise.toml`, `.github/workflows/ci.yml`, `.github/workflows/mise-tools.yml`, `.github/dependabot.yml`, `README.md`, `README.pt-BR.md`, `CONTRIBUTING.md`, `CONTRIBUTING.pt-BR.md`

**Interfaces:**
- Produces: `fault.Error{Code, Message string; Retryable bool}` com `func (e *Error) Error() string`, que devolve `Code + ": " + Message`; `func New(code, message string, retryable bool) *Error`.

- [ ] **Step 1: Apagar os arquivos Python** listados acima, com `git rm -r`. O código continua disponível na tag `v0.12.2`.

- [ ] **Step 2: Trocar o `.gitignore`** por: `/pgscope`, `/dist/`, `*.test`, `*.out`, `.env`, `.worktrees/`. O atual ignora `lib/`, `build/` e `*.sql`, o que esconderia arquivos do projeto novo.

- [ ] **Step 3: Escrever os testes**

```go
// internal/domain/fault/fault_test.go
func TestErrorIsFoundThroughWrapping(t *testing.T) {
	err := fmt.Errorf("listing: %w", fault.New("DATABASE_UNAVAILABLE", "The database is unavailable.", true))
	var got *fault.Error
	if !errors.As(err, &got) || got.Code != "DATABASE_UNAVAILABLE" || !got.Retryable {
		t.Fatalf("got %#v", got)
	}
}
```

`internal/arch_test.go`, `TestImportRules`: roda `go list -json ./...` na raiz do módulo, com `Imports` e `TestImports`, e aplica as regras de Global Constraints. `TestImportRulesRejectViolations` chama a mesma função de verificação, `checkImport(pkg, imported string) error`, com estes casos:

| pacote | importa | resultado |
|---|---|---|
| `internal/domain/fault` | `fmt` | aceito |
| `internal/domain/database` | `internal/domain/fault` | aceito |
| `internal/domain/database` | `internal/app` | erro |
| `internal/domain/database` | `github.com/jackc/pgx/v5` | erro |
| `internal/app` | `internal/domain/fault` | aceito |
| `internal/app` | `internal/adapters/config` | erro |
| `internal/app` | `github.com/modelcontextprotocol/go-sdk/mcp` | erro |
| `internal/app` | `golang.org/x/sync/singleflight` | aceito |
| `internal/adapters/mcpserver` | `internal/adapters/postgres` | erro |
| `cmd/pgscope` | `internal/adapters/postgres` | aceito |

- [ ] **Step 4: Rodar e ver falhar.** `go test ./...` → FAIL, pacote `fault` sem `New`.

- [ ] **Step 5: Implementar** `fault.go`, `checkImport` e um `main.go` que imprime a versão com `--version`. A versão vem de `var version = ""`, preenchida por `-ldflags "-X main.version=..."`; vazia, usa `debug.ReadBuildInfo().Main.Version`.

- [ ] **Step 6: Rodar e ver passar.** `go test -race ./...` → `ok`.

- [ ] **Step 7: Ferramentas.** Em `mise.toml`: `go = "1.27.5"`, `golangci-lint = "2.16.0"`, `"go:golang.org/x/vuln/cmd/govulncheck" = "1.11.0"`, mantendo `actionlint` e `shellcheck`; remover Python e uv. Tarefas:

| Tarefa | Comando |
|---|---|
| `fmt-check` | `golangci-lint fmt --diff` |
| `lint` | `go mod tidy -diff`, `golangci-lint run`, `actionlint` |
| `vuln` | `govulncheck ./...` |
| `test` | `go test -race ./...` |
| `test-integration` | `go test -race -tags integration ./test/integration/...` |
| `build` | `go build -trimpath -o dist/pgscope ./cmd/pgscope` |
| `ci` | depende de `fmt-check`, `lint`, `vuln`, `test`, `build` |

`.golangci.yml`: versão 2, conjunto `standard` mais `bodyclose`, `errorlint`, `gosec`, `noctx`, `sqlclosecheck`; formatadores `gofumpt` e `goimports`; `run.build-tags: [integration]`.

- [ ] **Step 8: CI.** Em `ci.yml`, `branches: [main, main-go]` nos dois gatilhos. Em `quality` e `integration`, `install: go mod download`, `cache-paths: ~/go/pkg/mod`, `cache-key-files: go.sum`, e em `integration`, `tools: go`. A matriz passa a `["15", "16", "17", "18"]`, sem `experimental` nem `continue-on-error`. O passo de testes vira `mise run test-integration`, só com `MULTIDB_PG_IMAGE` no ambiente. Manter os nomes `pr-checks`, `quality` e `Integration (PG N)`. Em `mise-tools.yml`, `install: go mod download`. Em `dependabot.yml`, trocar o bloco `uv` por `gomod`, sem os grupos de desenvolvimento.

- [ ] **Step 9: Pacote de integração.** Criar `test/integration/doc.go` com `package integration` e `doc_test.go`, com a tag, contendo só `TestMain` que falha se `docker version` falhar. Sem ele, a tarefa do CI não tem o que rodar.

- [ ] **Step 10: Documentação.** No topo dos dois READMEs, um aviso: esta branch é a versão em Go em desenvolvimento, e a versão publicada está na `main`. Nos dois `CONTRIBUTING`, trocar os comandos de `uv` e `just` pelas tarefas do mise e dizer que é preciso um compilador C a partir da etapa 2. `docs/go-port.md`: título, a regra da seção 4 do desenho e uma tabela vazia com `Correção na main | O que mudou | PR em main-go`.

- [ ] **Step 11: Verificar.** `mise run ci` → sucesso. `git grep -nE '\buv (run|sync)\b' -- ':!docs/superpowers' ':!CHANGELOG.md' ':!scripts' ':!Dockerfile' ':!.github/workflows'` → só resultados do README antigo, que a etapa 7 reescreve.

- [ ] **Step 12: Commits** `refactor!: remove the python implementation` e `build: add the go module, checks and ci`.

---

### Task 2: Configuração

**Files:** Create `internal/adapters/config/config.go`, `http.go`, `config_test.go`, `http_test.go`

**Interfaces:**
- Produces:

```go
type Config struct {
	DatabaseURI                   string // nunca em log: Config implementa slog.LogValuer sem ela
	AccessMode                    string // "restricted" ou "unrestricted"
	Transport                     string // "stdio" ou "streamable-http"
	HTTPHost                      string
	HTTPPort                      int
	AutoDiscover                  bool
	DefaultDatabase               string // só DATABASE_DEFAULT_DATABASE; main completa com o banco da URI
	Allowed, Excluded             []string
	DiscoveryTTL, PoolIdle        time.Duration
	MaxPools, PoolMaxSize         int
	Query                         QueryBudget
	Pagination                    Pagination
	HTTPAuth                      HTTPAuth
	ShowVersion                   bool
}
type HTTPAuth struct { Token string; Hosts, Origins []string } // Token vazio: sem autenticação
func Parse(args []string, getenv func(string) (string, bool), stderr io.Writer) (Config, error)
```

`QueryBudget` e `Pagination` têm um campo por variável de `v0.12.2:src/pgscope/query_limits/config.py` e de `configure_pagination` em `server.py`.

- [ ] **Step 1: Escrever os testes das opções.** `TestParseArgs`, com `DATABASE_URI` ausente salvo indicação:

| Argumentos | Resultado |
|---|---|
| `postgres://h/db --access-mode=restricted` | `restricted` |
| `--access-mode restricted postgres://h/db` | `restricted` |
| `postgres://h/db` | `unrestricted`, `stdio`, `localhost`, `8000` |
| `postgres://h/db extra` | erro que contém `unexpected argument` |
| `postgres://h/db --access-mode=other` | erro |
| `--transport=sse postgres://h/db` | erro que contém `streamable-http` |
| `--sse-host=x postgres://h/db`, `--sse-port=1 postgres://h/db` | erro que contém `streamable-http` |
| `--version` | `ShowVersion`, sem exigir URI |
| nenhum | erro `DATABASE_URI environment variable or a database URL argument is required` |

O erro de argumento sobrando não repete o valor, que pode ser uma URI com senha. `DATABASE_URI` do ambiente vence o argumento.

- [ ] **Step 2: Escrever os testes do ambiente.** Portar os casos de `v0.12.2:tests/unit/test_database_config.py`, `tests/unit/query_limits/test_config.py` e os de paginação, com as mesmas mensagens. Diferenças que precisam ser mantidas: nas variáveis de banco, valor vazio ou só com espaços conta como ausente; nas de limite e paginação, valor vazio é erro. Mais:

```go
func TestAutoDiscoverDefaultsToRestricted(t *testing.T)        // DATABASE_AUTO_DISCOVER=true, sem --access-mode -> "restricted"
func TestConfigNeverLogsSecrets(t *testing.T)                  // slog e fmt %v, %+v de Config não contêm "s3cret" nem o token
```

A checagem do banco padrão contra os filtros, e a exigência de um banco padrão com descoberta, ficam na tarefa 6, porque dependem do banco da URI.

- [ ] **Step 3: Escrever os testes de HTTP.** Portar os casos de configuração de `v0.12.2:tests/unit/test_transport.py` e `tests/unit/security/test_transport_policy.py`. Resumo das regras: token com 32 ou mais caracteres ASCII visíveis; hosts e origens não vazios; origem começa com `https://`; sem curinga; qualquer variável definida exige as três; endereço que não é loopback exige autenticação; `stdio` ignora tudo. Mensagens fixas: `Invalid HTTP authentication configuration.` e `Authenticated HTTP configuration is required for non-loopback binds.`

- [ ] **Step 4: Rodar e ver falhar.** `go test ./internal/adapters/config/` → FAIL, `undefined: config.Parse`.

- [ ] **Step 5: Implementar.** `flag.FlagSet` com `ContinueOnError`. Depois de cada `fs.Parse`, se sobrar argumento, o primeiro é a URL e o resto volta para `fs.Parse`; um segundo argumento posicional é erro.

- [ ] **Step 6: Rodar e ver passar**, com `-race`. **Commit** `feat: parse the server configuration`.

---

### Task 3: Lista de bancos com cache

**Files:** Create `internal/domain/database/database.go`, `database_test.go`, `internal/app/directory.go`, `directory_test.go`

**Interfaces:**
- Consumes: `fault.New`.
- Produces:

```go
// domain/database
type State string // NotConnected = "not_connected", Connected = "connected", Unavailable = "unavailable"
type Filter struct{ Allowed, Excluded []string }
func (f Filter) Eligible(discovered []string) []string // ordenado, sem repetição; Excluded vence Allowed

// app
type Discoverer interface{ Discover(ctx context.Context) ([]string, error) }
type DatabaseInfo struct {
	Name            *string // nil quando a URI não diz o banco
	IsDefault       bool
	ConnectionState database.State
	CatalogStale    bool
}
type DirectoryConfig struct {
	AutoDiscover bool
	Default      string
	Filter       database.Filter
	TTL          time.Duration
}
func NewDirectory(cfg DirectoryConfig, d Discoverer, now func() time.Time) *Directory
func (d *Directory) List(ctx context.Context, refresh bool) ([]DatabaseInfo, error)
```

Nesta etapa não há pools, então `ConnectionState` é sempre `not_connected`. A etapa 2 liga o estado real.

- [ ] **Step 1: Escrever os testes do filtro.** `{a,b,c}` com `Allowed {a,b}` e `Excluded {b}` → `[a]`; sem filtros → todos, ordenados; `App` e `app` são nomes diferentes.

- [ ] **Step 2: Escrever os testes do `Directory`**, com relógio e `Discoverer` falsos, portando `v0.12.2:tests/unit/sql/test_database_catalog.py`. Nomes e asserções obrigatórios:

| Teste | Asserção |
|---|---|
| `TestLegacyModeNeverDiscovers` | sem `AutoDiscover`: um item, `IsDefault`, zero chamadas a `Discover`; `Default` vazio → `Name == nil` |
| `TestListIsCachedUntilTTL` | duas chamadas dentro do TTL → uma descoberta; depois do TTL → duas |
| `TestForcedRefreshRunsAtMostEvery5Seconds` | `refresh=true` duas vezes em 4 s → uma descoberta; aos 5 s → outra |
| `TestConcurrentCallsShareOneDiscovery` | 50 goroutines → uma descoberta |
| `TestCancelledCallerDoesNotCancelTheOthers` | um cancela o contexto e recebe `context.Canceled`; o outro recebe a lista |
| `TestStaleListIsServedDuringGrace` | descoberta falha após o TTL → lista antiga com `CatalogStale`; depois de `min(300 s, 2 × TTL)` além do vencimento → erro |
| `TestDiscoveryTimesOutAfter10Seconds` | com `testing/synctest`, `Discover` que só volta no cancelamento → erro aos 10 s |
| `TestFailureHidesTheCause` | `Discover` falha com `password=s3cret` → `DATABASE_UNAVAILABLE`, `Retryable`, mensagem `Database discovery is unavailable`, sem `s3cret` em `err.Error()` nem ao desembrulhar |
| `TestIneligibleDefaultIsAConfigurationError` | padrão fora da lista → código `DATABASE_NOT_ALLOWED`, `Retryable` falso, mensagem `Default database "x" is not eligible`; a lista antiga não é substituída |

- [ ] **Step 3: Rodar e ver falhar.** `go test ./internal/domain/... ./internal/app/...` → FAIL.

- [ ] **Step 4: Implementar.** Um ponteiro para a descoberta em andamento, protegido por um `sync.Mutex`, com contexto de `context.WithoutCancel` e prazo de 10 s; quem chama espera o fim dela ou o próprio contexto. O mutex nunca fica preso durante a descoberta. Não usar `singleflight`: com ele, conferir o cache e iniciar a descoberta não são um passo só.

- [ ] **Step 5: Rodar e ver passar**, com `-race -count=20`. **Commit** `feat: list authorized databases with a cached catalog`.

---

### Task 4: Descoberta no PostgreSQL

**Files:** Create `internal/adapters/postgres/conn.go`, `conn_test.go`, `discover.go`, `test/integration/postgres_test.go`, `discover_test.go`

**Interfaces:**
- Consumes: a porta `app.Discoverer`.
- Produces: `func ParseURI(uri string) (*pgx.ConnConfig, error)`; `func DatabaseName(c *pgx.ConnConfig) string`, vazio quando não informado; `type Discovery struct`, com `func NewDiscovery(c *pgx.ConnConfig) *Discovery` e `Discover`.

- [ ] **Step 1: Escrever os testes de `ParseURI`**

| URI | Resultado |
|---|---|
| `postgresql://u:p@h:5433/app?sslmode=disable` | banco `app`, porta 5433 |
| `host=h dbname=app user=u` | banco `app` |
| `postgresql://u:p@h:5432` | banco vazio |
| `...?keepalives=1&keepalives_idle=30&gssencmode=disable&application_name=x` | `RuntimeParams` só com `application_name` |
| `...?channel_binding=require` | aceito, `ChannelBinding` preservado |
| `...?sslcrl=/x` | erro que cita `sslcrl`: ignorá-lo enfraqueceria o TLS |
| `postgresql://u:s3cret@h:bad/app` | erro exato `DATABASE_URI is not a valid PostgreSQL connection URI`, sem `s3cret` ao desembrulhar |

Descartar de `RuntimeParams`, porque o servidor recusaria: `gssencmode`, `gsslib`, `gssdelegation`, `keepalives`, `keepalives_idle`, `keepalives_interval`, `keepalives_count`, `tcp_user_timeout`, `sslcompression`, `load_balance_hosts`, `fallback_application_name`. Recusar: `sslcrl`, `sslcrldir`, `requirepeer`, `hostaddr`.

- [ ] **Step 2: Rodar, ver falhar, implementar e ver passar.** `go test ./internal/adapters/postgres/`.

- [ ] **Step 3: Escrever o PostgreSQL de teste** em `test/integration/postgres_test.go`: `func startPostgres(t *testing.T) *testServer`, um contêiner por execução, criado com `docker run -d --rm -p 127.0.0.1::5432` e a imagem de `MULTIDB_PG_IMAGE` (padrão `postgres-hypopg:16`). Imagem ausente é falha, com o comando `scripts/ci/build_hypopg_image.sh 16` na mensagem. Espera conexão por até 60 s e remove o contêiner no fim, mesmo com falha. Cria os papéis e bancos de `_prepare` em `v0.12.2:tests/integration/conftest.py`.

- [ ] **Step 4: Escrever os testes de integração**

```go
func TestDiscoverReturnsOnlyConnectableDatabases(t *testing.T) // papel mcp_test_role -> [analytics app_development app_testing postgres]; sem blocked_db e sem template0/1
func TestDiscoverClosesItsConnection(t *testing.T)             // pg_stat_activity sem conexões de mcp_test_role depois da chamada
func TestLibpqOnlyOptionsStillConnect(t *testing.T)            // URI com keepalives=1&gssencmode=disable -> sem erro
```

- [ ] **Step 5: Rodar, ver falhar, implementar `Discover` e ver passar.** Uma conexão temporária, com a consulta `_DISCOVERY_SQL` de `v0.12.2:src/pgscope/sql/database_catalog.py`, sempre fechada. `mise run test-integration` → PASS.

- [ ] **Step 6: Commit** `feat: discover databases on the bootstrap server`.

---

### Task 5: Servidor MCP e HTTP

**Files:** Create `internal/adapters/mcpserver/server.go`, `databases.go`, `http.go`, `server_test.go`, `http_test.go`

**Interfaces:**
- Consumes: `app.DatabaseInfo`, `fault.Error`.
- Produces:

```go
type DatabaseLister interface{ List(ctx context.Context, refresh bool) ([]app.DatabaseInfo, error) }
func New(version string, databases DatabaseLister, logger *slog.Logger) *mcp.Server
type HTTPOptions struct{ Token string; Hosts, Origins []string }
func Handler(s *mcp.Server, o HTTPOptions, logger *slog.Logger) http.Handler
func errorResult(err error, operation string, logger *slog.Logger) *mcp.CallToolResult
```

`main` converte `config.HTTPAuth` em `HTTPOptions`, porque um adaptador não importa outro.

- [ ] **Step 1: Escrever os testes do servidor**, com cliente do SDK e `mcp.NewInMemoryTransports()`:

| Teste | Asserção |
|---|---|
| `TestListDatabasesTool` | dica `ReadOnlyHint`, título `List Databases`, descrição igual à do Python; `structuredContent` = `{"databases":[{"name":"app","is_default":true,"connection_state":"not_connected","catalog_stale":false}]}`; o texto é o mesmo JSON |
| `TestUnnamedDatabaseIsNull` | `Name == nil` → `"name":null`, aceito pelo `outputSchema` |
| `TestRefreshReachesTheCatalog` | `{"refresh":true}` → `List` recebe `true`; sem argumento → `false` |
| `TestPublicErrorShape` | `fault.New("DATABASE_UNAVAILABLE","m",true)` → `isError`, texto `Error: m`, `structuredContent` = `{"error":{"code":"DATABASE_UNAVAILABLE","message":"m","retryable":true}}` |
| `TestUnknownErrorIsHidden` | `errors.New("password=s3cret")` → `INTERNAL_ERROR`, `The operation failed.`; nem a resposta nem o log têm `s3cret`; o log tem a operação e o tipo do erro |
| `TestPanicBecomesAnError` | `List` entra em pânico → `INTERNAL_ERROR`, e a chamada seguinte funciona |
| `TestToolListIsCacheable` | `tools/list` com `ttlMs` 300000 e `cacheScope` `public` |
| `TestOldProtocolIsRejected` | cliente com `ProtocolVersion: "2025-11-25"` → erro que contém `2026-07-28`; `List` nunca chamado |

- [ ] **Step 2: Escrever os testes de HTTP**, com `httptest` e token de 32 caracteres:

| Pedido | Resposta |
|---|---|
| sem token, ou token errado | 401 |
| token certo, `Host` fora da lista | 421 |
| token certo, `Origin` fora da lista | 403 |
| token errado e `Host` errado | 401 |
| token e `Host` certos, sem `Origin` | 200 em `tools/call` de `list_databases` |
| `GET /mcp` com token | 405 |
| outro caminho, com token | 404 |
| protocolo `2025-11-25` | erro com `2026-07-28`; `List` nunca chamado |
| sem autenticação, `Origin: https://evil.example` | 403 |
| sem autenticação, `Origin: http://localhost:3000` | 200 |
| cliente desconecta no meio | o contexto de `List` é cancelado |

- [ ] **Step 3: Rodar e ver falhar.** `go test ./internal/adapters/mcpserver/` → FAIL.

- [ ] **Step 4: Implementar.** `ServerOptions` com `SupportedProtocolVersions: []string{"2026-07-28"}` e `SetCacheable` para as listas. `mcp.AddTool` tipado; em erro, devolver `errorResult` e erro nulo, porque o SDK preserva o `StructuredContent` quando `IsError` é verdadeiro. Um middleware de recebimento trata `panic`. HTTP: `NewStreamableHTTPHandler` com `Stateless`, `JSONResponse` e `PropagateRequestCancellation` verdadeiros. Com token: `auth.RequireBearerToken` com `AllowMissingExpiration`, comparação por `subtle.ConstantTimeCompare` sobre SHA-256, `UserID` `configured-http-client`, depois `Host`, depois `Origin`, e `DisableLocalhostProtection`, já que a lista de hosts substitui essa proteção. Sem token: a proteção do SDK e só `Origin` de loopback.

- [ ] **Step 5: Rodar e ver passar**, com `-race`. **Commit** `feat: serve list_databases over mcp`.

---

### Task 6: Montagem e testes de ponta a ponta

**Files:** Modify `cmd/pgscope/main.go`. Create `cmd/pgscope/main_test.go`, `test/integration/server_test.go`

**Interfaces:**
- Consumes: tudo das tarefas 2 a 5.
- Produces: `func run(ctx context.Context, args []string, getenv func(string) (string, bool), stdin io.ReadCloser, stdout io.WriteCloser, stderr io.Writer) int`; `func directoryConfig(c config.Config, uriDatabase string) (app.DirectoryConfig, error)`.

- [ ] **Step 1: Escrever os testes de `directoryConfig`** com as mensagens do Python: sem banco padrão com descoberta → `DATABASE_DEFAULT_DATABASE or an explicit dbname in DATABASE_URI is required when DATABASE_AUTO_DISCOVER=true`; padrão excluído → `Default database 'x' is excluded by DATABASE_EXCLUDED_DATABASES`; fora da lista permitida → `Default database 'x' is not in DATABASE_ALLOWED_DATABASES`; sem descoberta, os filtros não têm efeito.

- [ ] **Step 2: Escrever os testes de `run`:** configuração inválida → código 2, mensagem em `stderr` e `stdout` vazio; `--version` → código 0; `streamable-http` sem guardrails, e `unrestricted` explícito com descoberta → os dois avisos de `v0.12.2:src/pgscope/server.py` em `stderr`.

- [ ] **Step 3: Escrever os testes de ponta a ponta**, com o binário compilado uma vez em `TestMain`:

| Teste | Asserção |
|---|---|
| `TestStdioListsDatabases` | descoberta com `DATABASE_ALLOWED_DATABASES=app_development,analytics` → os dois, padrão marcado |
| `TestHTTPListsDatabases` | o mesmo por HTTP com token; sem token, 401 |
| `TestStartsWithDatabaseDown` | porta fechada: `tools/list` responde; `list_databases` dá `DATABASE_UNAVAILABLE` em até 11 s; `stderr` sem a senha |
| `TestIneligibleDefaultStopsStartup` | banco padrão inexistente, servidor no ar → código 2 |
| `TestStdinCloseEndsTheProcess` | fechar `stdin` → código 0 em até 2 s |
| `TestSIGTERMEndsTheProcess` | `stdio` e HTTP → código 143 em até 2 s |
| `TestOldClientGetsAClearError` | `initialize` com `2025-11-25` pelo `stdin` → erro JSON-RPC com `2026-07-28` |
| `TestStdoutHasOnlyProtocol` | cada linha de `stdout` é JSON-RPC válido |

- [ ] **Step 4: Rodar e ver falhar.** `go test ./cmd/... && mise run test-integration` → FAIL.

- [ ] **Step 5: Implementar.** Com descoberta, `main` chama `List` uma vez antes de atender: `DATABASE_NOT_ALLOWED` encerra com código 2, e `DATABASE_UNAVAILABLE` registra aviso e segue. O servidor HTTP usa `ReadHeaderTimeout` de 10 s e encerra com `Shutdown` de até 1 s. Um segundo sinal encerra na hora.

- [ ] **Step 6: Rodar tudo.** `mise run ci` e `mise run test-integration` com `MULTIDB_PG_IMAGE` nas versões 15 a 18 → PASS.

- [ ] **Step 7: Conferir com um cliente real.** Configurar o binário no Claude Code e chamar `list_databases`. Registrar no PR a versão do cliente e o resultado.

- [ ] **Step 8: Commit** `feat: run the server over stdio and http`.

---

## O que fica para a etapa 2

Pools, estado real de conexão, `authorize` com nova busca para nome desconhecido, sessões, validação de SQL e o corpus de segurança. `MaxPools`, `PoolMaxSize`, `PoolIdle`, `Query` e `Pagination` já são lidos e validados aqui, e usados a partir dela.
