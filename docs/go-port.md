# Migração para Go

Enquanto a troca de branches não acontece, a `main` recebe só correções. Cada correção de comportamento ou segurança vira um item na lista de pendências abaixo, em `main-go`, e a troca exige a lista vazia.

| Correção na main | O que mudou | PR em main-go |
|---|---|---|
| [#93](https://github.com/Diaszano/pgscope/pull/93) `fix: tighten the restricted sql policy` (release 0.12.3) | O modo `restricted` recusa as funções e os operadores fora da lista que até a 0.12.2 executavam | [#95](https://github.com/Diaszano/pgscope/pull/95), item 1 da seção 11 do desenho |
