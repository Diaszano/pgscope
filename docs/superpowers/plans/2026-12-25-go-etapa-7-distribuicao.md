# pgscope em Go, etapa 7: distribuição e troca

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** instalar o pgscope em Go por Homebrew, Docker, binário do release, `go install` e mise; comparar o Go com o Python 0.12.3; preparar a `main-go` para virar a `main` e soltar o primeiro release em Go.

**Architecture:** o código do servidor não muda, exceto a troca de `localhost` do Docker, que sai do script de entrada e vai para o binário. Linux é compilado em um único `Dockerfile`, que serve à imagem e aos binários; macOS é compilado na máquina macOS do CI. Os workflows de release mantêm a forma atual (semantic-release, `docker.yml` compartilhado, `binaries.yml`, cask no tap), sem nada de Python.

**Tech Stack:** Go 1.27.5, pg_query_go v18.1.0 (CGO), Docker Buildx, `gcr.io/distroless/static-debian13:nonroot`, semantic-release do `Diaszano/workflows@v2`. Sem dependência Go nova.

**Spec:** `docs/superpowers/specs/2026-12-23-pgscope-go-design.md`, seções 4, 10, 11 e 12.

## Global Constraints

- Base e destino dos PRs: `main-go`, com squash. Commits em inglês, Conventional Commits, assunto com até 72 caracteres, sem atribuição a IA. Corpo do PR em pt-BR.
- Nenhum PR desta etapa publica algo. `release.yml` só roda em push na `main`, que continua sendo a do Python até a troca. Nenhum teste ou job de PR faz login em registro, sobe imagem, cria tag ou escreve no tap.
- Os nomes dos arquivos do release não mudam: `pgscope_<versão>_<darwin|linux>_<amd64|arm64>.tar.gz`, com o executável `pgscope` na raiz, e `<arquivo>.sha256` no formato do `sha256sum`. O cask e o mise dependem deles.
- A imagem continua `ghcr.io/diaszano/pgscope`, com as mesmas tags (`X.Y.Z`, `vX.Y.Z`, `X.Y`, `0`, `latest`, `sha-<commit>`).
- Os nomes de verificação exigidos pela regra da `main` (`pr-checks`, `quality`, `Integration (PG 16/17/18)`) não mudam. Jobs novos não entram na regra sem aprovação (lista final).
- Mensagens e logs novos não contêm URI, senha nem token.

## Review Focus

1. **Binário certo para cada alvo:** arquitetura, Linux estático, macOS a partir do 13, `--version` com a versão do release, nada de Python no repositório.
2. **Nada é publicado antes da hora:** só `release.yml` e `retry-publish.yml` têm `contents: write` ou `packages: write`, e só disparam na `main` ou à mão.
3. **Troca de `localhost`:** só com `DATABASE_DOCKER_REMAP_LOCALHOST=true`, só no host `localhost` de URI `postgres://` ou `postgresql://`, sem mexer em usuário, senha, porta ou parâmetros.
4. **Comparação com o Python:** toda diferença encontrada está na lista de diferenças intencionais, com o número do item da seção 11 do desenho.

## Fatos verificados

Testados em 2026-12-25, em macOS 26.6 arm64, com Go 1.27.5 e Docker 28 (buildx v0.33):

- **macOS:** `CGO_ENABLED=1 GOOS=darwin GOARCH=amd64 go build` numa máquina arm64 gera o binário x86_64 (o clang da Apple recebe `-arch`); roda pelo Rosetta (`arch -x86_64 pgscope --version`). Sem nada, o binário sai com `minos 26.0` (o SDK da máquina) e não abriria em macOS mais antigo. Com `MACOSX_DEPLOYMENT_TARGET=12.0` o linker avisa que o Go foi compilado para 13.0; com `13.0` sai `minos 13.0` sem aviso. Tamanho: 21 MB (arm64) e 22 MB (amd64); compactado, 7 a 8 MB (o Python tinha 33 MB).
- **Linux:** um estágio `FROM --platform=$BUILDPLATFORM golang:1.27.5-trixie` com `gcc-x86-64-linux-gnu`, `gcc-aarch64-linux-gnu`, `libc6-dev-amd64-cross` e `libc6-dev-arm64-cross` compila os dois alvos sem emulação, com `CC=<triplo>-gcc`, `-tags netgo,osusergo` e `-ldflags "-linkmode external -extldflags -static"`: `file` diz `statically linked`, sem aviso do linker. Os dois em cerca de 60 s, sem cache.
- **Imagem:** sobre `gcr.io/distroless/static-debian13:nonroot` (usuário 65532, sem shell; `--entrypoint sh` falha), com 9 MB. Nas duas arquiteturas (amd64 por emulação), `list_schemas` contra um PostgreSQL 17 por nome de host (DNS do Go) e `execute_sql` no modo `restricted` (parser em C) funcionaram: `SELECT 1; DROP TABLE x` foi recusado e `SELECT 1` respondeu.
- **`go install`:** com caches vazios e `GOPRIVATE=github.com/Diaszano/pgscope` (busca direta no GitHub, sem passar pelo proxy), `go install github.com/Diaszano/pgscope/cmd/pgscope@main-go` compila em cerca de 33 s; `--version` dá `v0.12.2-0.20261225065759-76142d003a36`. O `go.mod` não tem `replace`, que o `go install pacote@versão` recusaria. Sem compilador C, o erro é claro (`cgo: C compiler "..." not found`); com `CGO_ENABLED=0`, é confuso (`undefined: pg.ParseDefault`, `pg.Parse`...).
- **`go install ...@latest` hoje** resolve para `v0.12.3`, que não tem `cmd/pgscope`: só funciona depois da primeira tag em Go.
- **mise:** com diretórios vazios, `mise install github:Diaszano/pgscope@0.12.3` escolheu `pgscope_0.12.3_darwin_arm64.tar.gz` sozinho.
- **Homebrew:** `scripts/release/update_homebrew_tap.py` (só biblioteca padrão) gerou, sem `--push`, o cask com os quatro `sha256` dos arquivos acima. O cask atual do tap (`Casks/pgscope.rb`, 0.12.3) tem o mesmo formato. O binário é assinado só ad hoc pelo linker: `spctl` o rejeita, mas, com o atributo de quarentena posto à mão, ele rodou no terminal.
- **Python publicado:** `ghcr.io/diaszano/pgscope:0.12.3` (amd64 e arm64) responde por `stdio` ao `initialize` antigo e lista as ferramentas, então um teste consegue falar com ele em JSON-RPC cru.
- **Go hoje:** 11 ferramentas, 4 recursos (`databases` e três modelos) e 3 prompts, como o objetivo 1 do desenho.
- **Correções da `main`:** desde o ponto de partida (`bcda6af`) a `main` recebeu só o PR #93 (release 0.12.3). Os 56 SQL dos testes dele estão no corpus Go (`internal/adapters/sqlparse/corpus_test.go`) ou em `test/integration/security_test.go` (o caso `rank() OVER ... version()` foi adaptado). Falta só a linha em `docs/go-port.md`.
- **GitHub (leitura):** a regra `main` vale para `~DEFAULT_BRANCH`, exige histórico linear, squash e as verificações acima, e só o app de release passa por ela. A regra `release tags` impede criar, mudar ou apagar `v*.*.*`, exceto pelo app. O repositório só permite squash.
- **semantic-release:** `refactor!` (PR #91) está em `main-go`, e `.releaserc.json` transforma mudança incompatível em minor: com as tags do Python no histórico, o próximo release é `0.13.0`. O `CHANGELOG.md` de `main-go` não tem as entradas 0.12.2 e 0.12.3.

## Diferenças do Python (acrescentar à seção 11 do desenho, a partir do 65)

- Imagem: executável em `/usr/local/bin/pgscope`, usuário 65532, sem shell, `ping` nem Python. Quem trocava o `--entrypoint` ou rodava comandos dentro do contêiner precisa mudar.
- `DATABASE_DOCKER_REMAP_LOCALHOST=true` troca `localhost` por `host.docker.internal` quando esse nome resolve, e senão por `172.17.0.1`, sem testar se o endereço responde (o Python usava `ping` e deixava o host como estava quando nenhum respondia). Vale para a URL e `DATABASE_URI`, e também fora do Docker.
- Binários de macOS exigem macOS 13 ou mais novo. Os de Linux são estáticos e resolvem nomes pelo resolvedor do Go (`/etc/hosts` e DNS; sem NSS nem mDNS).

## Fora desta etapa

Assinatura e notarização para macOS. Windows. Pacotes `.deb`/`.rpm`. Fórmula no `homebrew/core`. Manutenção da linha 0.12.x depois da troca.

## Entrega

Uma tarefa por agente, com revisão. PR A: tarefas 1 e 2. PR B: tarefas 3 e 4. PR C: tarefa 5. PR D: tarefa 6. PR E: tarefa 7. Cada PR é mesclado em `main-go` com CI verde. Depois do PR E, a lista "Passos que pedem aprovação". A tarefa 8 só roda depois da troca.

---

### Task 1: pendências e desenho

**Files:** Modify `docs/go-port.md`, `docs/superpowers/specs/2026-12-23-pgscope-go-design.md`.

- [ ] `docs/go-port.md`: linha do PR #93 (`fix: tighten the restricted sql policy`, release 0.12.3), apontando para o PR #95 e para o item 1 da seção 11.
- [ ] Desenho: as diferenças acima (itens 65 a 67); a comparação da seção 11.3 passa a usar a imagem `0.12.3`, a última do Python (o item 1 deixa de aparecer na comparação, porque a 0.12.3 também recusa).
- [ ] Commit `docs: record the ported main fixes and stage 7 differences`.

### Task 2: troca de `localhost` no binário e aviso de CGO

**Files:** Modify `internal/adapters/config/{config.go,config_test.go}`, `cmd/pgscope/{main.go,main_test.go}`, `mise.toml`; Create `internal/adapters/sqlparse/cgo_required.go`.

```go
// config.Config ganha DockerRemapLocalhost, de DATABASE_DOCKER_REMAP_LOCALHOST (true/false, padrão false).
// Outro valor: "Invalid DATABASE_DOCKER_REMAP_LOCALHOST value; expected true or false."
// RemapLocalhost returns uri with the host "localhost" (any case) replaced by host, for postgres:// and
// postgresql:// URIs only; everything else in uri, and any other uri, is returned unchanged.
func RemapLocalhost(uri, host string) string
```

- Porte de `remap_uri` do `docker-entrypoint.sh`: troca por posição no texto, sem `url.Parse` e nova codificação, para não mudar a senha.
- Em `cmd/pgscope`, com a opção ligada: `net.DefaultResolver.LookupHost` de `host.docker.internal` com prazo de 1 s; achou, usa o nome; senão, `172.17.0.1`. Aplica a `DatabaseURI` antes de montar os pools. Log `info` sem a URI.
- `cgo_required.go`, com `//go:build !cgo`: um identificador indefinido cujo nome diz `pgscope_requires_cgo_set_CGO_ENABLED_1_and_install_a_C_compiler`. O nome do arquivo vem antes dos outros, para o erro sair primeiro.
- `mise.toml`, tarefa `lint`: falha se `go mod edit -json` tiver `Replace` (quebraria o `go install`).

- [ ] Testes de `RemapLocalhost`: com usuário, senha, porta e parâmetros; `LOCALHOST`; `postgresql://localhost`; sem porta; senha que contém `localhost`; `localhost.example`, `127.0.0.1`, `mysql://localhost` e texto que não é URI ficam iguais.
- [ ] Testes de `config`: padrão falso, `true`, `false`, valor inválido com a mensagem fixa. Teste de `run` com um resolvedor falso (nome resolve e não resolve).
- [ ] `CGO_ENABLED=0 go build ./cmd/pgscope` falha com a mensagem do identificador entre as primeiras linhas.
- [ ] Commit `feat: remap localhost to the docker host in the binary`.

### Task 3: imagem Docker

**Files:** Modify `Dockerfile`, `.dockerignore`, `smithery.yaml`; Delete `docker-entrypoint.sh`.

- Três estágios, como provado em "Fatos verificados": `build` (`FROM --platform=$BUILDPLATFORM golang:1.27.5-trixie`, compiladores cruzados, `go mod download` antes de copiar `cmd` e `internal`, `ARG VERSION`, `-trimpath -tags netgo,osusergo -ldflags "-s -w -X main.version=$VERSION -linkmode external -extldflags -static"`), `binary` (`FROM scratch`, só `/pgscope`, para os binários de Linux) e o final (`gcr.io/distroless/static-debian13:nonroot`, `COPY` para `/usr/local/bin/pgscope`, `EXPOSE 8000`, `ENTRYPOINT ["/usr/local/bin/pgscope"]`). `TARGETARCH` fora de `amd64`/`arm64` falha.
- Os `LABEL` atuais continuam, com `VERSION` e `REVISION` vindos do `docker.yml`; a descrição perde "SSE".
- `.dockerignore`: só o que o Go não precisa (`.git`, `.worktrees`, `dist`, `docs`, `test`, `*.md`).
- `smithery.yaml`: `command: '/usr/local/bin/pgscope'`, `args: ['--access-mode', config.accessMode]`.
- A versão do Go no `Dockerfile` precisa ser a do `mise.toml`: a tarefa `lint` compara as duas.

- [ ] `docker buildx build --platform linux/amd64,linux/arm64 --target binary --output type=local,dest=dist/linux .` e `file` nos dois: estático, arquitetura certa.
- [ ] Imagem de cada plataforma com `--load`: `--version`, `User` 65532, `--entrypoint sh` falha, `list_schemas` contra um PostgreSQL em contêiner na mesma rede, por nome de host.
- [ ] `DATABASE_DOCKER_REMAP_LOCALHOST=true` com `postgres://...@localhost:<porta>/...` no Docker Desktop alcança um PostgreSQL do host.
- [ ] Commit `build!: ship the go binary in a distroless image`.

### Task 4: binários e verificação no CI

**Files:** Modify `scripts/release/build_binary.sh`, `.github/workflows/{binaries.yml,ci.yml}`, `.github/actionlint.yaml` (se precisar); Delete `scripts/release/build.sh`, `scripts/ci/{__init__.py,check_version.py,validate_release.py,validate_release_ref.py}`.

- `build_binary.sh <os> <arch> <dist>` mantém a forma de chamar e a saída (tarball e `.sha256`). `VERSION` vem do ambiente, com `0.0.0-dev` como padrão (sem `pyproject.toml`). `darwin`: só em macOS, `MACOSX_DEPLOYMENT_TARGET=13.0 CGO_ENABLED=1 GOOS=darwin GOARCH=<arch> go build -trimpath -ldflags "-s -w -X main.version=$VERSION"`. `linux`: `docker buildx build --platform linux/<arch> --build-arg VERSION --target binary --output type=local`. Depois, confere com `file` a arquitetura (e `statically linked` no Linux) e, quando a máquina consegue, roda `--version` e compara com `VERSION`.
- `binaries.yml`: mesma estrutura (reutilizável, `build-binaries` e `update-tap`), mas a matriz vira dois jobs: `macos-latest` (darwin arm64 e amd64) e `ubuntu-latest` com Buildx (linux amd64 e arm64). Sai `uv`, Python e o `workflow_dispatch`, cujo papel passa para `retry-publish.yml` (tarefa 5). `update-tap` continua com `python3` do runner.
- `ci.yml`: job `distribution`, em PR e push, com permissão só de leitura, nos mesmos dois runners: roda `build_binary.sh` para os quatro alvos e, no Linux, monta a imagem das duas plataformas (QEMU para o arm64) e roda `--version`. Sem login, sem push. Não entra na regra da `main`.

- [ ] `bash scripts/release/build_binary.sh darwin arm64 dist`, `... darwin amd64 dist`, `... linux amd64 dist` e `... linux arm64 dist` na máquina local; `python3 -I scripts/release/update_homebrew_tap.py --version 0.0.0-dev --dist-dir dist` (sem `--push`) gera o cask.
- [ ] `mise run lint` (actionlint) passa; o job `distribution` fica verde no PR.
- [ ] Commit `build: build the go release binaries`.

### Task 5: release

**Files:** Modify `.releaserc.json`, `.github/workflows/{release.yml,retry-publish.yml}`, `.github/CODEOWNERS`; Create `.github/workflows/verify-install.yml`, `scripts/release/verify_install.sh`.

- `.releaserc.json`: sai `@semantic-release/exec` (não há arquivo de versão); `@semantic-release/git` leva só `CHANGELOG.md`. `branches` continua `["main"]`.
- `release.yml`: `release` com `install: go mod download` e `verify: mise run ci`; sai `publish-dist` (wheel e sdist); `publish-image` igual; `binaries` igual; job novo `verify-install`, depois dos dois, que chama `verify-install.yml`.
- `verify_install.sh <versão>` testa as cinco formas e compara `--version` com a versão (o `go install` dá `v` na frente): tarball do release com `sha256 -c`; `mise exec github:Diaszano/pgscope@<versão> -- pgscope --version` com diretórios temporários; `go install github.com/Diaszano/pgscope/cmd/pgscope@v<versão>` com `GOBIN` temporário (o mise do runner troca o `GOBIN`); `brew install --cask diaszano/tap/pgscope` só no macOS; `docker run --rm ghcr.io/diaszano/pgscope:<versão> --version` só no Linux. Só lê o que já foi publicado.
- `verify-install.yml`: reutilizável e `workflow_dispatch` com `tag`; matriz `macos-latest` e `ubuntu-latest`; só leitura. Falha avisa, não desfaz nada.
- `retry-publish.yml`: a validação de `validate_release_ref.py` vira bash (`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$` e o commit da tag igual ao `HEAD`); além da imagem, chama `binaries.yml` e `verify-install.yml` para a tag.
- `CODEOWNERS`: `pyproject.toml` vira `go.mod` e `go.sum`; entra `scripts/release/`.

- [ ] `actionlint` passa; nenhum job com escrita roda em `pull_request` ou em push que não seja na `main` (conferir com `grep -n "write" .github/workflows/*.yml`).
- [ ] `bash scripts/release/verify_install.sh 0.12.3` na máquina local: tarball, mise, brew e Docker instalam, e cada um falha só na comparação de versão (o Python não tem `--version`); o `go install` falha por não haver `cmd/pgscope` na tag. Isso prova os caminhos de download; a prova completa é o `verify-install` do passo 6.
- [ ] Commit `ci: release the go binaries, image and cask`.

### Task 6: comparação com o Python (seção 11.3)

**Files:** Create `test/integration/compare_test.go` (`//go:build integration && compare`), `test/integration/compare_differences_test.go`, `internal/sqlcorpus/corpus.go`; Modify `internal/adapters/sqlparse/corpus_test.go`, `mise.toml`, `.github/workflows/ci.yml`.

- O corpus de `corpus_test.go` (`accepted` e `rejected`) muda para `internal/sqlcorpus` (`Accepted`, `Rejected`), importado só por testes; o teste de arquitetura continua passando.
- O Python roda com `docker run -i --rm --network container:<id do PostgreSQL>` a imagem de `PGSCOPE_PYTHON_IMAGE` (padrão `ghcr.io/diaszano/pgscope:0.12.3`), falando JSON-RPC cru por `stdio` com o `initialize` antigo. O Go roda pelo cliente que os testes de integração já usam. Os dois contra o mesmo banco, nos modos `restricted` e `unrestricted`.
- Compara: aceitar ou recusar cada SQL do corpus no `execute_sql` do modo `restricted` (recusa = `SQL_VALIDATION_FAILED` nos dois; o resto é "não recusado"); `list_databases` (nomes e padrão); `analyze_db_health` com `all` (verificações, severidade e quantidade de itens; sem textos e horários); `analyze_query_indexes` com a carga dos testes de índices (tabelas e colunas recomendadas, em qualquer ordem, e custos com diferença até 1%).
- `compare_differences_test.go` lista cada diferença esperada com o número do item da seção 11. Diferença fora da lista falha o teste; item da lista que não aparece também falha, para a lista não envelhecer.
- `mise.toml`: tarefa `test-compare`. `ci.yml`: job `compare` (PostgreSQL 16), só em PR e push da `main-go`. Não entra na regra da `main`. Sai na tarefa 8.

- [ ] `mise run test-compare` verde, com a lista revisada item por item.
- [ ] Commit `test: compare the go server with python 0.12.3`.

### Task 7: README e documentação

**Files:** Modify `README.md`, `README.pt-BR.md`, `examples/mcp-clients.md`, `examples/mcp-clients.pt-BR.md`, `docs/{ci-cd,release-checklist,github-settings}.md` e as versões `.pt-BR.md`.

- README, nos dois idiomas, com a mesma estrutura: as cinco formas de instalar (tabela da seção 10 do desenho, com macOS 13+ e o compilador C do `go install`); configuração de cliente MCP para binário, Docker e `go install`; versão do protocolo `2026-07-28` e a 0.12.x (`ghcr.io/diaszano/pgscope:0.12.3` ou o tarball da 0.12.3) para clientes antigos; `streamable-http` no Docker com `--streamable-http-host=0.0.0.0` e autenticação.
- Guia de migração da 0.12: `uvx`, `pipx` e `uv` deixam de funcionar; `sse` sai; `PGSCOPE_INCLUDE_LANGFUSE_TRACE` vira `PGSCOPE_INCLUDE_TRACE`; respostas em envelope JSON; `databases`; códigos novos (`EXTENSION_NOT_INSTALLED`, `OBJECT_NOT_FOUND`, `STATISTICS_MISSING`); mudanças da imagem; link para a seção 11 do desenho.
- `docs/ci-cd`, `release-checklist` e `github-settings` descrevem o fluxo em Go (`mise run ci`, `distribution`, `compare`, `verify-install`, desfazer um release). `docs/project-readiness*` fica como registro histórico do Python.

- [ ] Todo comando do README roda como escrito, exceto os que dependem do primeiro release (marcados).
- [ ] Commit `docs: document the go install and the migration from 0.12`.

### Task 8: limpeza depois da troca (PR na nova `main`)

**Files:** Modify `.github/workflows/ci.yml`, `mise.toml`, `docs/superpowers/specs/2026-12-23-pgscope-go-design.md`, `README.md`, `README.pt-BR.md`; Delete `test/integration/compare_*.go`, `docs/go-port.md`.

- Sai `main-go` dos gatilhos de `ci.yml`, a comparação (job, tarefa e testes) e a lista de pendências. O desenho registra a data da troca e o primeiro release.
- Sai dos dois READMEs o aviso de que as formas de instalar dão a 0.12.3 até existir a 0.13.0 (só depois do primeiro release).
- Tipo `chore`/`test`, para o merge não gerar release.
- [ ] Commit `chore: remove the go port scaffolding`.

## Decisões de quem mantém o projeto

Respondidas antes do PR A, porque mudam as tarefas 1, 4, 5 e 6:

1. **Versão:** `0.13.0` (o que `.releaserc.json` calcula, e o desenho propõe) ou `1.0.0` (pede um commit com `BREAKING CHANGE` e mudança da regra `breaking → minor`). Recomendado: `0.13.0`.
2. **Homebrew:** manter o cask (recomendado: mesmo nome, `brew upgrade` continua funcionando, sem assinatura como hoje) ou trocar por uma fórmula, que não recebe quarentena, mas exige `brew uninstall --cask pgscope` de quem já tem.
3. **Referência da comparação:** `0.12.3` (recomendado, última do Python) no lugar da `0.12.2` do desenho.
4. **Linha do Python:** `main-python` congelada, sem releases 0.12.x depois da troca (recomendado), ou mantida para correções de segurança, o que pede um `release.yml` próprio nela.

## Passos que pedem aprovação

Nada aqui roda sem a aprovação de quem mantém o projeto, na ordem abaixo, depois do PR E. Antes do passo 1: CI verde em `main-go`, `compare` verde e `docs/go-port.md` sem pendência aberta (conferir `git log v0.12.3..origin/main` de novo).

| # | Passo | O que faz | Como desfazer |
|---|---|---|---|
| 1 | Merge da `main` na `main-go`: `git merge -s ours --no-commit origin/main`, `git checkout origin/main -- CHANGELOG.md`, commit e **push direto** na `main-go` | Põe as tags 0.12.x no histórico, para o semantic-release calcular 0.13.0, e traz as entradas 0.12.2 e 0.12.3 do changelog. Precisa ser push direto: o squash perderia o segundo pai, e depois da troca a regra exige histórico linear | `git push --force-with-lease origin <sha anterior>:main-go` (exige `--force`, que também pede aprovação) |
| 2 | Renomear `main` para `main-python` (`gh api -X POST repos/Diaszano/pgscope/branches/main/rename -f new_name=main-python`) | Guarda o Python. Ela continua padrão até o passo 4; PRs abertos para `main` passam a apontar para ela | Renomear de volta |
| 3 | Renomear `main-go` para `main` | O Go assume o nome. Renomear não é push: nenhum workflow roda | Renomear de volta para `main-go` |
| 4 | Definir `main` como padrão (`gh repo edit --default-branch main`) | A regra `main` (`~DEFAULT_BRANCH`) passa a valer para o Go; Dependabot, mise-tools e auto-merge passam a agir no Go. Fazer 2, 3 e 4 juntos: entre eles, a branch nova fica sem regra | `gh repo edit --default-branch main-python` e passos 3 e 2 ao contrário (enquanto não houver release) |
| 5 | Fechar ou reapontar PRs abertos para `main-python` (Dependabot do Python) | Evita merge no Python por engano | Reabrir |
| 6 | Primeiro release: `gh workflow run release.yml --ref main` | Commit `chore(release): 0.13.0` e tag `v0.13.0` (pelo app), GitHub Release, imagem com `0.13.0`, `v0.13.0`, `0.13`, `0` e `latest`, binários anexados, cask do tap em 0.13.0 e `verify-install`. O `go install` do `verify-install` pode falhar enquanto o proxy do Go ainda não lista a `v0.13.0`: rodar `verify-install.yml` de novo à mão com a tag | **Não se desfaz por inteiro.** A tag é protegida e o proxy do Go guarda a `v0.13.0` para sempre (corrigir com 0.13.1 e `retract` no `go.mod`). Tap: commit no `Diaszano/homebrew-tap` voltando o cask 0.12.3. Imagem: `docker buildx imagetools create -t ghcr.io/diaszano/pgscope:latest ghcr.io/diaszano/pgscope:0.12.3` (e `:0`). Release no GitHub: marcar como pré-release ou apagar (a tag fica) |
| 7 | (Opcional) Exigir `Integration (PG 15)` na regra `main` | Torna a versão 15 obrigatória, como o desenho sugere | Tirar da regra |
| 8 | Merge do PR da tarefa 8 | Limpeza; não gera release | Reverter o PR |

## Limites conhecidos

- Binários de macOS não são assinados nem notarizados, como os do Python; o Gatekeeper pode bloqueá-los fora do terminal.
- A versão do Go fica em dois lugares (`mise.toml` e `Dockerfile`); a tarefa `lint` pega a diferença, mas o mise-tools e o Dependabot abrem PRs separados.
- `verify-install` roda depois de publicar: acha o problema, não o evita.
- Antes do primeiro release, `go install ...@latest` falha; só `@main-go` funciona, com versão `v0.12.2-0.<data>-<commit>`.
- Os testes de `verify_install.sh` com Homebrew no Linux ficam de fora (só macOS).
