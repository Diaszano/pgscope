# Configurações do repositório no GitHub

> [English](github-settings.md) | **Português (Brasil)**

As configurações abaixo foram lidas em 2026-12-25. Mudá-las é decisão de quem mantém o projeto; nenhum workflow as altera.

## Configurações atuais

- **Merges.** O repositório só permite squash.
- **Regra `main`.** Vale para a branch padrão (`~DEFAULT_BRANCH`), exige histórico linear, squash e estas verificações: `pr-checks`, `quality`, `Integration (PG 16)`, `Integration (PG 17)` e `Integration (PG 18)`. Só o app de release passa por ela, para o semantic-release enviar o `chore(release): X.Y.Z [skip ci]`.
- **Regra `release tags`.** Impede criar, mudar ou apagar tags `v*.*.*`, exceto pelo app de release.
- **Aprovações.** Nenhuma é exigida: quem mantém o projeto sozinho não pode aprovar o próprio pull request. O `.github/CODEOWNERS` só encaminha revisões.

## Verificações fora da regra

Estes jobs do CI rodam em todo pull request e push, mas não são exigidos, e só entram na regra com a aprovação de quem mantém o projeto:

- `Integration (PG 15)`: candidata a virar obrigatória depois da troca da `main` para a versão em Go.
- `Distribution (darwin)` e `Distribution (linux)`: compilam os binários do release e a imagem.
- `Compare with Python 0.12.3` (job `compare`): compara o servidor Go com o Python 0.12.3, só na `main-go`, e sai depois da troca.

O `Verify Install` só roda depois de um release, ou à mão.

Os ids dos jobs são também os nomes das verificações: renomear `pr-checks`, `quality` ou os jobs `Integration` muda os nomes que a regra precisa exigir.

## App de release e segredos

- O app de release (variável `RELEASE_APP_ID` e segredo `RELEASE_APP_PRIVATE_KEY`) está instalado com escrita em contents e pull requests, e é o único que passa pelas duas regras.
- `HOMEBREW_TAP_TOKEN` é um token de acesso pessoal com escrita no conteúdo do `Diaszano/homebrew-tap`.
- Mantenha os padrões do Actions no repositório como só leitura. Só `release.yml`, `binaries.yml` e `retry-publish.yml` declaram `contents: write` ou `packages: write`, nos jobs que publicam; nenhum deles roda em pull request. Nenhuma permissão `id-token: write` é usada.

## GHCR

A imagem `ghcr.io/diaszano/pgscope` é publicada pelo `release.yml` e pelo `retry-publish.yml` com o `GITHUB_TOKEN` (`packages: write`). As tags são `X.Y.Z`, `vX.Y.Z`, `X.Y`, `0`, `latest` e `sha-<commit>`.

## Desfazer

Veja [desfazer um release](ci-cd.pt-BR.md#6-desfazer-um-release). Não reescreva tags de versão publicadas.
