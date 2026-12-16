# Cobertura do PostgreSQL nos diagnósticos de saúde

Data: 16 de dezembro de 2026. Base: branch `feature/structured-health-findings` (PR #67), que introduziu `HealthFinding`/`HealthReport`.

Segundo de três projetos. O primeiro foi o contrato estruturado (`2026-12-16-contrato-estruturado-saude-design.md`). O terceiro (resources, prompts, progresso do MCP) terá desenho próprio.

## Intenção

O dono do projeto quer o pgscope mais integrado ao PostgreSQL e com respostas mais certeiras. Hoje `analyze_db_health` não enxerga quatro causas comuns de problema: transações longas, tabelas com muitas tuplas mortas, sinais de nível de banco (deadlocks, arquivos temporários, rollbacks, falhas de checksum) e pressão de checkpoint. Além disso, a chamada padrão (`all`) falha em modo restrito, e o estado só distingue `ok` de `warning`, sem separar o que é urgente.

## Objetivos

- `analyze_db_health` com `replication` ou `all` funciona em modo restrito.
- Quatro tipos novos de verificação, todos no contrato de achados: `transactions`, `bloat`, `database`, `checkpoint`.
- Estado `critical` para o que exige ação imediata.
- Todas as verificações, antigas e novas, passam pela validação de SQL do modo restrito.
- Remover código morto dos cálculos de saúde.

## Fora de escopo

- `pg_stat_io` (só PG 16+, difícil de transformar em veredito).
- Estimativa de bloat por páginas (`pgstattuple` ou heurística de tamanho). `bloat` usa só contadores de tuplas mortas.
- Recomendações de configuração (`pg_settings`).
- Ferramentas MCP novas. Tudo entra em `analyze_db_health`.
- Resources, prompts, progresso (projeto 3).

## O que tornaria isto um fracasso

- Uma verificação nova que funciona em modo irrestrito e é rejeitada em modo restrito.
- Uma consulta que quebra em alguma versão da matriz (12, 15, 16, 17, 18) e derruba o `all` inteiro.
- Alertas baseados em contadores acumulados sem dizer desde quando acumulam.
- Liberar no modo restrito uma função que escreve, sinaliza processos ou expõe dados fora do que as visões já mostram.

## Restrições

- Matriz PostgreSQL 12, 15, 16, 17 e 18. O CI roda integração em 16, 17 e 18.
- Regras do contrato existente continuam: valores escalares JSON, `items` até 100, texto derivado do achado.
- O texto das verificações antigas não muda. O relatório de `all` ganha linhas novas ao final, na ordem dos tipos novos.
- Papel sem privilégio para uma visão resulta em `unavailable`, não em erro nem em falso `ok`.
- Convenções deste repositório: o hook local de commit aceita `feat`, `fix`, `refactor`, `docs`, `test`, `chore`, `hotfix`; o CI aceita `feature`, `bugfix`, `hotfix`, `docs`, `test`, `ci`, `build`, `perf`, `refactor`, `chore`, `revert`. Correções usam `hotfix/...`, aceito pelos dois. Para funcionalidade, a branch local é `feat/...` e é publicada no remoto como `feature/...`. Sem card do Jira e sem linha `Ref:` nos commits, assunto do commit com até 72 caracteres.

## Abordagens consideradas

1. **Corrigir e depois ampliar (escolhida).** Um PR pequeno para o modo restrito e o código morto; depois um PR com `critical` e os quatro tipos novos.
2. **Só ampliar.** Deixa a chamada padrão quebrada em modo restrito.
3. **Ferramentas separadas por área.** Aumenta a lista de ferramentas e duplica o que o contrato de achados já resolve.

O dono do projeto escolheu a 1 em 16/12/2026, com os quatro tipos listados.

## Desenho

Os limiares e nomes abaixo são propostas deste documento, não pedidos do dono do projeto.

### Parte A — correção (branch `hotfix/restricted-replication-health`)

- Acrescentar a `SafeSqlDriver.ALLOWED_FUNCTIONS`, junto de `pg_is_in_recovery`: `pg_last_wal_receive_lsn`, `pg_last_wal_replay_lsn`, `pg_last_xact_replay_timestamp`. As três só leem o estado de recuperação.
- Teste de transporte: `analyze_db_health` com `all` em modo **restrito** devolve `is_error is False`. O teste de transporte existente, que hoje roda em modo irrestrito por causa do bug, passa a rodar em modo restrito.
- Remover `SequenceHealthCalc._parse_sequence_name` com `tests/unit/database_health/test_sequence_health_calc.py`, e `VacuumHealthCalc._get_vacuum_stats`. Conferir antes que não há outro chamador.

### Parte B — ampliação (branch `feature/postgres-health-coverage`, sobre a parte A)

**Estado.** `Status` ganha `critical`. Ordem de gravidade: `critical` > `warning` > `unavailable` > `ok`.

**Verificações existentes que passam a usar `critical`** (o texto não muda):

| Verificação | `warning` | `critical` |
|---|---|---|
| `replication.status`, só em réplica | lag ≥ 60 s | lag ≥ 600 s |
| `vacuum.wraparound` | como hoje (< 10.000.000 transações restantes) | alguma tabela com < 5.000.000 restantes |

O lag só afeta o estado quando existe receptor de WAL em streaming (`pg_stat_wal_receiver` com linha). Como o valor mede o tempo desde o último commit reproduzido, um lag acima do limiar é medido de novo após 1 s e o estado usa o menor dos dois; assim um commit isolado depois de um período ocioso não vira alerta. Em recuperação só por arquivo o valor cresce enquanto a primária está ociosa, então ele continua aparecendo no texto e em `metrics`, sem alterar o estado. Em replicação, slot inativo continua `warning`; `critical` por lag prevalece. Os limiares entram em `metrics` (`lag_warning_seconds`, `lag_critical_seconds`, `critical_threshold`).

**Tipos novos.** `HealthType` ganha os quatro valores; todos entram em `all`, depois dos atuais, nesta ordem.

| Tipo | `check` | Rótulo no texto | Escopo | Fonte |
|---|---|---|---|---|
| `transactions` | `transactions.long_running` | Long transactions | database | `pg_stat_activity` |
| `transactions` | `transactions.xmin_holders` | Xmin holders | instance | `pg_prepared_xacts`, `pg_replication_slots` |
| `bloat` | `bloat.dead_tuples` | Dead tuples | database | `pg_stat_user_tables` |
| `database` | `database.activity` | Database activity | database | `pg_stat_database` |
| `checkpoint` | `checkpoint.pressure` | Checkpoint pressure | instance | `pg_stat_bgwriter` (≤ 16) ou `pg_stat_checkpointer` (≥ 17) |

`transactions.long_running`
- Sessões `client backend` do banco atual com `xact_start` não nulo, excluindo a própria sessão.
- `warning` se alguma transação tem ≥ 300 s; `critical` se ≥ 3600 s.
- `items`: `pid`, `state`, `xact_seconds`, `state_seconds`, `usename`, `application_name`. Sem texto de SQL. Ordem: transação mais antiga primeiro. Limite de 20, com leitura de uma linha extra para marcar `truncated`, como em locks.
- `metrics`: `count` (acima do limiar de aviso; `null` se truncado), `oldest_seconds`, `idle_in_transaction`, `hidden_sessions`, `warning_seconds`, `critical_seconds`.
- Sem `pg_read_all_stats`, `pg_stat_activity` não dá erro: devolve as sessões de outros usuários com `state`, `xact_start` e `backend_type` nulos. Essas linhas (outro `pid`, mesmo banco, `state` nulo) são contadas em `hidden_sessions`. Se houver sessão oculta e nenhuma sessão visível justificar `warning` ou `critical`, o achado sai `unavailable` e o texto diz quantas sessões não puderam ser avaliadas. O mesmo problema existe em `connection.usage`, que já está no ar; ele fica fora deste projeto e é anotado como pendência.

`transactions.xmin_holders`
- Lista o que segura o horizonte de `xmin` além das sessões: transações preparadas e slots de replicação com `xmin` ou `catalog_xmin`.
- `warning` se existe transação preparada com 3600 s ou mais, ou slot inativo segurando `xmin`. Caso contrário `ok`. Não há limiar em número de XIDs, porque o valor certo depende da carga.
- `items`: `kind` (`prepared` ou `slot`), `name`, `database`, `xmin_age` (em XIDs), `active` (slots) e `age_seconds` (preparadas).
- `metrics`: `prepared_count`, `slot_count`, `oldest_xmin_age`.

`bloat.dead_tuples`
- Tabelas com `n_dead_tup ≥ 10.000` e proporção `n_dead_tup / (n_live_tup + n_dead_tup) ≥ 20%`. Existindo alguma: `warning`.
- `items`: `schema`, `table`, `dead_tuples`, `live_tuples`, `dead_percent`, `seconds_since_vacuum` (o mais recente entre `last_vacuum` e `last_autovacuum`; `null` se nunca). Ordem: mais tuplas mortas primeiro.
- `metrics`: `count`, `min_dead_tuples`, `min_dead_percent`.
- O texto diz que são contadores estimados das estatísticas, não medição de páginas.

`database.activity`
- Uma linha de `pg_stat_database` para o banco atual.
- `critical` se `checksum_failures > 0`. `warning` se `deadlocks > 0`. Senão `ok`. A taxa de rollback aparece em `metrics` e no texto, mas não altera o estado: em modo restrito o próprio pgscope encerra cada consulta com `ROLLBACK`, o que infla o contador em bancos de pouco tráfego.
- `metrics`: `deadlocks`, `temp_files`, `temp_bytes`, `xact_commit`, `xact_rollback`, `rollback_percent`, `conflicts`, `checksum_failures` (`null` quando checksums não estão habilitados), `stats_reset` (texto ISO 8601, ou `null`), `seconds_since_reset`.
- O texto sempre diz desde quando os contadores acumulam.

`checkpoint.pressure`
- Checkpoints por tempo e por demanda, lidos da visão que existir na versão.
- `warning` se os checkpoints por demanda são ≥ 50% do total com pelo menos 10 checkpoints. Senão `ok`.
- `metrics`: `timed`, `requested`, `requested_percent`, `stats_reset`, `seconds_since_reset`, `min_checkpoints`.
- O texto sugere revisar `max_wal_size` quando alerta.

**Privilégios e versões.** Cada cálculo novo trata `InsufficientPrivilege` devolvendo `unavailable` com um texto que diga qual visão não pôde ser lida. A escolha entre `pg_stat_bgwriter` e `pg_stat_checkpointer` usa `get_postgres_version`.

**Ferramenta.** Descrição de `analyze_db_health` e READMEs ganham os quatro tipos e o estado `critical`.

### Testes

- Unitários por cálculo com o driver falso existente: caso `ok`, `warning`, `critical` onde existir, `unavailable` por privilégio, e os limites exatos (299 s e 300 s; 3599 s e 3600 s; 49% e 50%). Em `transactions.long_running`: sessão oculta sozinha dá `unavailable`; sessão oculta mais transação visível de 400 s dá `warning`. Em replicação: lag de 700 s com receptor em streaming dá `critical`; o mesmo lag sem receptor dá `ok`.
- Integração: transação aberta em segunda conexão aparece em `transactions.long_running` (com limiar reduzido pelo construtor, para o teste não esperar 5 minutos); tabela com linhas apagadas e autovacuum desligado aparece em `bloat.dead_tuples` após `ANALYZE`.
- Transporte, em modo restrito: `all` devolve os 17 achados, valida contra o `outputSchema` e não é erro.

## Deixado para quem implementar

- SQL exato de cada verificação, desde que passe na validação do modo restrito sem liberar função nova além das três da parte A. Se alguma consulta precisar de outra função, parar e registrar: liberar função é decisão do dono do projeto.
- Um arquivo por cálculo novo ou agrupamento, seguindo o padrão de `lock_health_calc.py`.
- Nomes dos parâmetros de construtor para os limiares.
- Divisão em commits dentro de cada parte.
