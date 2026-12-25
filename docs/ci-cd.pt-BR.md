# Guia de arquitetura de CI/CD e release automatizado

> [English](ci-cd.md) | **Português (Brasil)**

Este documento descreve a integração e a entrega contínuas do servidor **pgscope** em Go.

## 1. Visão geral do pipeline

```
[Pull request ou push na main / main-go]
       │
       ▼
[.github/workflows/ci.yml]  (só leitura; sem login, sem push)
       ├── pr-checks        nome da branch, título do PR e Conventional Commits (só em pull requests)
       ├── quality          mise run ci: fmt-check, lint (golangci-lint, actionlint, conferência do
       │                    go.mod e do Dockerfile), govulncheck, go test -race, go build
       ├── Integration (PG 15/16/17/18)
       │                    mise run test-integration contra PostgreSQL com HypoPG
       ├── distribution     scripts/release/build_binary.sh para darwin e linux, amd64 e arm64,
       │                    e a imagem das duas plataformas, conferindo o --version
       └── compare          o servidor Go contra a imagem Python 0.12.3 (só na main-go; sai depois da troca)
       │
       ▼ (push na main)
[.github/workflows/release.yml]
       ├── release          Diaszano/workflows release.yml@v2, como o app de release:
       │                    go mod download, mise run ci e então o semantic-release faz o commit
       │                    "chore(release): X.Y.Z [skip ci]" com o CHANGELOG.md, cria a tag vX.Y.Z
       │                    e o GitHub Release
       ├── publish-image    Diaszano/workflows docker.yml@v2: linux/amd64 e linux/arm64,
       │                    SBOM e proveniência, varredura Trivy (falha fechada) e as tags
       │                    X.Y.Z, vX.Y.Z, X.Y, 0, latest e sha-<commit>
       ├── binaries         .github/workflows/binaries.yml: tarballs e .sha256 de darwin
       │                    (macos-latest) e linux (ubuntu-latest, Buildx), enviados ao
       │                    release; depois o Casks/pgscope.rb no Diaszano/homebrew-tap
       └── verify-install   .github/workflows/verify-install.yml, depois dos dois acima
```

O `release.yml` só roda em push na `main` ou à mão, e o semantic-release só lança versões a partir da `main` (`.releaserc.json`). Só `release.yml`, `binaries.yml` (chamado pelos workflows de release) e `retry-publish.yml` têm `contents: write` ou `packages: write`.

## 2. Artefatos

| Artefato | Nome | Gerado por |
|----------|------|------------|
| Binários | `pgscope_<versão>_<darwin\|linux>_<amd64\|arm64>.tar.gz`, com o executável `pgscope` na raiz, e `<arquivo>.sha256` no formato do `sha256sum` | `scripts/release/build_binary.sh <os> <arch> <dist>`, com `VERSION` do ambiente (padrão `0.0.0-dev`) |
| Imagem | `ghcr.io/diaszano/pgscope` | `Dockerfile` |
| Cask | `Casks/pgscope.rb` no `Diaszano/homebrew-tap` | `scripts/release/update_homebrew_tap.py` (só envia com `--push`) |

- Os binários de **macOS** são compilados no macOS com `MACOSX_DEPLOYMENT_TARGET=13.0 CGO_ENABLED=1 GOOS=darwin GOARCH=<arch>`: rodam no macOS 13 ou mais novo. Não são assinados nem notarizados.
- Os binários de **Linux** vêm do estágio `binary` do `Dockerfile`, que compila as duas arquiteturas na plataforma da própria máquina, sem emulação, com ligação estática.
- A **imagem** copia esse binário para `/usr/local/bin/pgscope` sobre `gcr.io/distroless/static-debian13:nonroot` (usuário 65532, sem shell).
- A versão do Go fica no `mise.toml` e no `Dockerfile`; `mise run lint` falha quando elas diferem, e quando o `go.mod` tem `replace`, que o `go install` recusa.
- O mise (`github:Diaszano/pgscope`) e o cask dependem dos nomes acima: não os mude.

## 3. Versionamento

- O semantic-release calcula a próxima versão pelos Conventional Commits (`feat` sobe a minor, `fix` sobe o patch) e a registra só no `CHANGELOG.md`; não há arquivo de versão. O `--version` vem de `-ldflags "-X main.version=..."` na compilação, ou da versão do módulo no `go install`.
- Enquanto estiver em `0.x.y`, mudanças incompatíveis sobem a minor (`.releaserc.json`).
- As tags de release são `vX.Y.Z` estritas.

## 4. Verificação da instalação

O `verify-install.yml` (chamado pelo release, ou rodado à mão com `tag`) executa `scripts/release/verify_install.sh <versão>` em `macos-latest` e `ubuntu-latest`. O script instala o release publicado de cada forma e compara o `--version`:

- o tarball do release, conferido com o `.sha256`;
- `mise exec github:Diaszano/pgscope@<versão>`, com diretórios do mise vazios;
- `go install github.com/Diaszano/pgscope/cmd/pgscope@v<versão>`, com `GOBIN` próprio (mostra `v<versão>`);
- `brew install --cask diaszano/tap/pgscope`, no macOS;
- `docker run --rm ghcr.io/diaszano/pgscope:<versão> --version`, onde o Docker roda.

Ele só lê o que já foi publicado. Uma falha deixa a execução vermelha e não desfaz nada: acha o problema depois da publicação, não o evita. Na máquina local, o script não mexe num cask que já estava instalado e remove o cask ou a imagem que acrescentou.

## 5. Recuperação de um release incompleto

Se o semantic-release criou a tag e o GitHub Release, mas a imagem, os binários ou o cask falharam:

1. **Não crie uma versão duplicada nem refaça a tag à mão.**
2. Rode **Retry Publish** (`.github/workflows/retry-publish.yml`) com a tag existente (por exemplo, `v0.13.0`).
3. Ele confere que a tag é um `vX.Y.Z` estrito e que o commit obtido é o da tag. Depois:
   - **Imagem.** Se `ghcr.io/diaszano/pgscope:X.Y.Z` não existe, compila, faz a varredura e publica a imagem com o mesmo `docker.yml` compartilhado. Se existe, nunca é refeita: tags de versão não mudam. O job `Promote Missing Aliases` faz nova varredura nesse digest e aponta para ele só as tags que faltam ou estão numa versão mais antiga (`vX.Y.Z`, `X.Y`, `X`, `latest`); um alias que já está num release mais novo fica onde está.
   - **Binários e cask.** O `binaries.yml` refaz os tarballs, os envia com `--clobber` e atualiza o cask. O cask nunca volta: se o tap já tem uma versão mais nova, ela fica.
   - **Verificação.** O `verify-install.yml` roda sempre que os binários deram certo e a imagem da versão existe (publicada antes ou nesta execução), mesmo que só a promoção dos aliases tenha falhado.

## 6. Desfazer um release

Um release não se desfaz por inteiro:

- **Tag.** A regra `release tags` protege `v*.*.*`, e o proxy de módulos do Go guarda toda versão para sempre. Corrija com uma nova versão de patch e acrescente um `retract` no `go.mod` para a versão ruim.
- **Homebrew.** Faça um commit no `Diaszano/homebrew-tap` voltando o `Casks/pgscope.rb` anterior.
- **Imagem.** Aponte as tags móveis de volta: `docker buildx imagetools create -t ghcr.io/diaszano/pgscope:latest ghcr.io/diaszano/pgscope:<anterior>` (e o mesmo para `:0` e `:X.Y`). Implantações devem fixar `ghcr.io/diaszano/pgscope@sha256:<digest-verificado>`.
- **GitHub Release.** Marque-o como pré-release ou apague-o; a tag fica.

## 7. Segredos do release

| Segredo | Usado por | Acesso necessário |
|---------|-----------|-------------------|
| `RELEASE_APP_PRIVATE_KEY` (com a variável `RELEASE_APP_ID`) | `release.yml` (semantic-release) e `mise-tools.yml` | Chave privada do GitHub App de release, instalado neste repositório com escrita em contents e pull requests |
| `HOMEBREW_TAP_TOKEN` | `binaries.yml` (atualização do cask) | Token de acesso pessoal com escrita no conteúdo do `Diaszano/homebrew-tap` |

Usa-se um GitHub App porque um push feito com `GITHUB_TOKEN` não passa pela regra da `main` e não dispara outros workflows. As configurações do repositório estão em [configurações do GitHub](github-settings.pt-BR.md).
