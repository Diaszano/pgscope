# Checklist de release e procedimento de reversão do pgscope

> [English](release-checklist.md) | **Português (Brasil)**

Origem da versão: semantic-release, a partir dos Conventional Commits (só o `CHANGELOG.md`)
Registro principal da imagem: `ghcr.io/diaszano/pgscope`
Automação do release: `.github/workflows/release.yml` (workflow reutilizável do `Diaszano/workflows`), em push na `main`

## Antes do merge na `main`

O CI do pull request cobre estes itens; rode-os na máquina quando mudar o que eles tocam:

- [ ] **Formatação, lint, vulnerabilidades, testes e compilação**: `mise run ci`.
- [ ] **Integração**: `MULTIDB_PG_IMAGE=postgres-hypopg:<15|16|17|18> mise run test-integration`, com a imagem de `bash scripts/ci/build_hypopg_image.sh <versão>`.
- [ ] **Binários** (ao mudar o `Dockerfile`, o `build_binary.sh` ou a versão do Go): `bash scripts/release/build_binary.sh <darwin|linux> <amd64|arm64> dist` para os quatro alvos; confira o `file`, e o `--version` onde a máquina consegue rodá-lo. O job `distribution` do CI faz o mesmo.
- [ ] **Imagem**: `docker buildx build --platform linux/amd64,linux/arm64 .`, e `docker run --rm <imagem> --version` em cada plataforma.
- [ ] **Cask** (ao mudar os nomes dos arquivos): `python3 -I scripts/release/update_homebrew_tap.py --version <versão> --dist-dir dist`, sem `--push`, gera o cask com os quatro `sha256`.
- [ ] **Workflows**: `actionlint` (parte do `mise run lint`). Nenhum job com permissão de escrita pode rodar em pull request.

## O que o release faz

1. Um push na `main` com um commit `feat`, `fix` ou incompatível faz o semantic-release criar o commit `chore(release): X.Y.Z [skip ci]` com o `CHANGELOG.md`, como o app de release, e depois a tag `vX.Y.Z` e o GitHub Release. Antes da 1.0, mudanças incompatíveis sobem a minor.
2. O `publish-image` compila `linux/amd64` e `linux/arm64`, faz a varredura com o Trivy (falha fechada em HIGH/CRITICAL) e publica `X.Y.Z`, `vX.Y.Z`, `X.Y`, `0`, `latest` e `sha-<commit>`.
3. O `binaries` envia os quatro tarballs e seus `.sha256` ao release e atualiza o `Casks/pgscope.rb` no `Diaszano/homebrew-tap`, a não ser que o tap já tenha uma versão mais nova. Falha se faltar o `HOMEBREW_TAP_TOKEN` ou um checksum, ou se o envio ao tap falhar.
4. O `verify-install` instala o release pelo tarball, mise, `go install`, Homebrew e imagem, e confere o `--version`.

## Depois do release

- [ ] O `verify-install` está verde no macOS e no Linux. Se não, veja abaixo; nada foi desfeito.
- [ ] O GitHub Release tem os quatro tarballs e os quatro arquivos `.sha256`.
- [ ] `go install github.com/Diaszano/pgscope/cmd/pgscope@latest` resolve a nova versão (o proxy do Go pode levar alguns minutos).

## Reversão e recuo de emergência

Se surgirem regressões, recusas inesperadas de consultas ou incompatibilidades de clientes em produção:

1. **Desligue os limites de consulta**: defina `DATABASE_QUERY_GUARDRAILS_ENABLED=false` no ambiente do servidor.
2. **Desligue a paginação por cursor**: defina `DATABASE_PAGINATION_ENABLED=false` se os clientes tiverem problemas com os tokens de continuação. Os cursores ficam só na memória do processo: reiniciá-lo os apaga.
3. **Reversão do binário ou do contêiner**: implante de novo uma imagem já verificada pelo digest (`ghcr.io/diaszano/pgscope@sha256:<digest-verificado>`; só um marcador), ou um tarball de um release anterior, conferido com o `.sha256`. Clientes que não falam MCP `2026-07-28` podem ficar na `0.12.3`.
4. **Recuperação só da publicação**: se a imagem, os binários ou o cask falharam depois da tag, rode `.github/workflows/retry-publish.yml` com a tag do release. Sem versão nova, ele só publica a imagem se `X.Y.Z` não existe (senão, só completa os aliases que faltam ou estão mais antigos), refaz os binários, atualiza o cask a não ser que o tap tenha uma versão mais nova, e roda o `verify-install` quando a imagem e os binários existem.
5. **Desfazer um release**: não se desfaz por inteiro; veja [desfazer um release](ci-cd.pt-BR.md#6-desfazer-um-release).
