# Plano de implementação da revisão do pgscope

> Para execução com Superpowers, usar `superpowers:executing-plans` na execução direta ou `superpowers:subagent-driven-development` na execução delegada. Marcar os passos à medida que os testes passarem.

**Objetivo.** Tornar os diagnósticos confiáveis, reduzir o custo de coleta de resultados SQL e acrescentar investigação de bloqueios e paginação decrescente às ferramentas MCP existentes.

**Especificação de referência.** Revisão de 2 de dezembro de 2026 sobre [pgscope 0.6.2, commit 4434c43](https://github.com/Diaszano/pgscope/tree/4434c43226e699d61f262c77157c06a36306d6c1). Os nove itens da revisão correspondem às nove tarefas abaixo. Os limites numéricos das tarefas 4 e 6 são propostas deste plano.

**Arquitetura.** Manter consultas de diagnóstico em `src/pgscope/database_health/`, a tradução de exceções no limite MCP e o orçamento de resultados em `query_limits/`. A elegibilidade da paginação valida a ordenação uma vez e o planejador usa essa informação nas continuações. Reutilizar Python 3.12+, psycopg, pglast, FastMCP, pytest e Ruff.

**Ordem de entrega.** Fazer 1–4 primeiro. A tarefa 5 é independente dos diagnósticos. Fazer 6 depois de 1 e 7 depois de 5, para testar as novas funcionalidades sobre os contratos corrigidos. Fazer 8 e 9 ao final para manter as mudanças mecânicas fáceis de revisar. Cada tarefa cabe em um commit verificável.

## Restrições e foco da revisão

- Exercitar a matriz PostgreSQL existente (12, 15, 16, 17 e 18), observando diferenças de catálogo e configuração entre versões.
- Preservar clientes MCP que leem o conteúdo textual e conferir o resultado estruturado no transporte real. Validar papéis com visibilidade limitada.
- Em replicação, cobrir um nó que recebe e envia WAL simultaneamente. Em sequences, cobrir valor indisponível, incremento negativo e identificadores com pontos.
- Testar o orçamento em bytes com UTF-8 e escapes, inclusive quando a última linha cabe exatamente. Preservar o prazo de execução e o orçamento do envelope MCP.
- Com bloqueios concorrentes e páginas descendentes, testar o que o cliente realmente recebe, incluindo relatório truncado e continuação com cursor.

## 1. Propagar erros de diagnóstico pelo MCP

**Arquivos.** `src/pgscope/database_health/database_health.py`, `src/pgscope/server.py`, `tests/unit/test_error_contract.py`, `tests/integration/test_mcp_result_wire.py`.

- [ ] Adicionar casos que chamem `analyze_db_health` pelo cliente MCP. Tipo desconhecido deve retornar `isError == True` e código proposto `INVALID_HEALTH_TYPE`. Simular cancelamento da consulta e indisponibilidade na aquisição do driver e dentro do diagnóstico. Exigir `QUERY_TIMEOUT` ou `DATABASE_UNAVAILABLE`, `retryable == True` e mensagem sanitizada. Um diagnóstico válido mantém o conteúdo textual.
- [ ] Rodar `uv run pytest -q tests/unit/test_error_contract.py tests/integration/test_mcp_result_wire.py` e confirmar quais casos falham no contrato atual.
- [ ] Em `DatabaseHealthTool.health(health_type: str) -> str`, lançar `PublicToolError` para entrada inválida e deixar falhas operacionais chegarem ao endpoint. Em `format_exception_response`, passar o erro público completo ao formatador compartilhado. Hoje a reconstrução só com código e mensagem perde `retryable`. Preservar o campo de compatibilidade `result` do envelope e os demais chamadores.
- [ ] Repetir os testes acima e `uv run pytest -q tests/unit/test_mcp_response.py`. Commit sugerido — `fix: preserve health errors on the MCP wire`.

## 2. Distinguir recepção e envio de WAL

**Arquivos.** `src/pgscope/database_health/replication_calc.py`, novo `tests/unit/database_health/test_replication_calc.py`, `tests/unit/database_health/test_database_health_tool.py`.

- [ ] Construir casos de primária com e sem emissor, réplica com receptor em streaming e zero emissores, réplica em cascata, receptor ausente e papel com visibilidade limitada. A cascata deve informar separadamente a recepção e o envio. Ausência de receptor não basta para declarar falha geral de recuperação, pois existe recuperação por arquivo.
- [ ] Rodar `uv run pytest -q tests/unit/database_health/test_replication_calc.py`. Confirmar o falso alerta na réplica com receptor ativo.
- [ ] Preservar `replication_health_check() -> str`. Consultar o papel uma vez via `pg_is_in_recovery()`, obter o estado de recepção de `pg_stat_wal_receiver` na réplica e informar emissores via `pg_stat_replication`. Separar ausência de linha, estado observado e informação indisponível. Propagar falhas operacionais conforme a tarefa 1. Preservar lag e slots disponíveis.
- [ ] Repetir o teste dedicado e o de `test_database_health_tool.py`. Commit — `fix: distinguish WAL receivers from senders`.

## 3. Medir sequences por suas propriedades reais

**Arquivos.** `src/pgscope/database_health/sequence_health_calc.py`, `tests/unit/database_health/test_sequence_health_calc.py`, novo `tests/integration/test_sequence_health.py`.

- [ ] Substituir testes exclusivos do parser por casos observáveis. Uma sequence com início 1, incremento 1, máximo 10.000 e valor 9.900 deve alertar e mostrar 100 avanços restantes. Testar também IDENTITY, SMALLSERIAL, incremento −2, CYCLE, nome com ponto, falta de privilégio, sequence nunca usada e default explícito que aponta para uma sequence sem OWNED BY.
- [ ] Rodar `uv run pytest -q tests/unit/database_health/test_sequence_health_calc.py tests/integration/test_sequence_health.py` e registrar as divergências.
- [ ] Manter `sequence_danger_check() -> str`. Resolver por OID os vínculos de ownership/identity e as dependências de defaults no catálogo, deduplicando a associação coluna–sequence. Buscar configuração e último valor visível em lote com `pg_sequence` e `pg_sequences`; substituir regex e consultas por linha. Usar o limite mais próximo na direção do incremento, contar avanços inteiros restantes e aplicar o limiar existente de 90% ao percurso desde o início. Identificar sequences cíclicas e indicar quando o valor é indisponível. Descrever a estimativa quando o cache da sequence antecipa o valor persistido.
- [ ] Repetir os testes em PostgreSQL real e verificar que o número de consultas de coleta permanece constante para 1 e 100 sequences. Commit — `fix: derive sequence capacity from PostgreSQL catalogs`.

## 4. Calcular ocupação das conexões da instância

**Arquivos.** `src/pgscope/database_health/connection_health_calc.py`, novo `tests/unit/database_health/test_connection_health_calc.py`, `tests/unit/database_health/test_database_health_tool.py`.

- [ ] Fixar exemplos com `max_connections=100`, três vagas de superusuário e duas reservadas. Exigir denominador 95, alerta a partir de 86 clientes (90%), separação de workers e contagem de sessões idle in transaction. Em versões sem `reserved_connections`, esperar denominador 97. Cobrir divisão por zero e o override do teto absoluto aceito pelo construtor.
- [ ] Rodar `uv run pytest -q tests/unit/database_health/test_connection_health_calc.py` e observar falha no denominador e na quantidade de consultas.
- [ ] Em `connection_health_check() -> str`, usar uma consulta com contagens filtradas em `pg_stat_activity`, incluindo somente client backends na ocupação. Obter vagas por `current_setting`, com `missing_ok` para configuração opcional. Exibir clientes observados / capacidade ordinária, percentual e sessões idle in transaction. Contar inclusive clientes privilegiados e permitir percentual acima de 100% quando usam a reserva. Manter o limiar idle existente e o teto explícito quando fornecido.
- [ ] Repetir os testes e validar o SQL nas versões 12 e 16+, onde a reserva difere. Commit — `fix: report connection pressure against usable slots`.

## 5. Tornar linear a coleta de resultados

**Arquivos.** `src/pgscope/query_limits/results.py`, `tests/unit/query_limits/test_results.py`, `tests/performance/test_query_budget_benchmark.py`. Verificar consumidores em `pagination/service.py` e `tests/integration/test_large_results.py`.

- [ ] Testar `read_bounded_result` com cursor em lotes, linha que cabe por um byte, excesso de um byte, Unicode, caracteres escapados, Decimal, datas, resultado vazio e primeira linha grande demais. Comparar linhas, flags e JSON final com o contrato existente. Exercitar limite de linhas com e sem leitura antecipada permitida.
- [ ] Antes da mudança, medir o **coletor** com 100, 1.000 e 5.000 linhas de carga fixa e orçamento suficiente. Registrar mediana de cinco execuções e pico de memória por `tracemalloc.get_traced_memory()`. Usar um teste determinístico para contar o trabalho de codificação das linhas. Evitar limite absoluto de tempo em CI.
- [ ] Manter as assinaturas de `read_bounded_result` e `encode_bounded_result`. Codificar cada nova linha uma vez para contabilizar bytes de dados, vírgulas e envelope com os mesmos parâmetros de JSON. Incluir mudanças de largura dos contadores e metadados finais. Acumular as linhas por append. Ajustar o prefixo final pelo tamanho já conhecido e conferir a codificação completa antes de entregar. Preservar os checks de tamanho da resposta MCP e o comportamento da paginação.
- [ ] Rodar `uv run pytest -q tests/unit/query_limits/test_results.py tests/performance/test_query_budget_benchmark.py tests/integration/test_large_results.py tests/integration/test_mcp_result_wire.py`. Repetir a medição nas mesmas condições e registrar tempo, memória e contagem antes/depois. Aceite de complexidade — dobrar as linhas dobra aproximadamente as codificações de linha, com número constante de codificações completas. Commit — `perf: account for query result bytes incrementally`.

## 6. Acrescentar diagnóstico de bloqueios

**Arquivos.** Novo `src/pgscope/database_health/lock_health_calc.py`, `src/pgscope/database_health/database_health.py`, `src/pgscope/server.py`, novo `tests/integration/test_lock_health.py`, `README.md` e `README.pt-BR.md`.

- [ ] Em PostgreSQL de teste, usar duas conexões e uma transação sobre uma linha de fixture. Esperar o bloqueio aparecer com prazo limitado, chamar `analyze_db_health("locks")` por uma terceira conexão e verificar os PIDs bloqueado/bloqueador e a idade informada. Liberar as transações em `finally`. Testar também zero bloqueios, vários bloqueadores e seleção de outro banco.
- [ ] Rodar `uv run pytest -q tests/integration/test_lock_health.py` e confirmar a rejeição do novo tipo.
- [ ] Adicionar `HealthType.LOCKS` e `LockHealthCalc.lock_health_check() -> str`. Selecionar as sessões em espera no banco solicitado e usar `pg_blocking_pids()` para identificar os bloqueadores, inclusive se detalhes destes forem invisíveis. Usar `pg_locks.waitstart` onde disponível; em versões anteriores rotular a duração como indisponível. Ordenar por espera mais antiga e PID, retornar até 20 pares e ler um par extra para sinalizar truncamento. Incluir o check em `all` e omitir texto SQL e credenciais.
- [ ] Testar o limite com 21 pares por fixture unitária, rodar o teste de integração e atualizar exemplos EN/PT-BR indicando escopo e limite. Commit — `feat: report blocking sessions in database health`.

## 7. Suportar paginação decrescente

**Arquivos.** `src/pgscope/pagination/eligibility.py`, `src/pgscope/pagination/planner.py`, `tests/unit/pagination/test_eligibility.py`, `tests/unit/pagination/test_planner.py`, `tests/integration/test_pagination_end_to_end.py`, `README.md` e `README.pt-BR.md`.

- [ ] Para IDs 1 a 5 e página de tamanho 2, exigir páginas `[5,4]`, `[3,2]`, `[1]` em DESC, tanto em keyset quanto offset. Em keyset, verificar parâmetro ligado, filtro WHERE existente e ausência de cursor final. Repetir em ASC, inclusive direção implícita. Continuar rejeitando chave não única, anulável e ordenação múltipla.
- [ ] Rodar `uv run pytest -q tests/unit/pagination/test_eligibility.py tests/unit/pagination/test_planner.py tests/integration/test_pagination_end_to_end.py`; confirmar a falha de elegibilidade DESC.
- [ ] Adicionar `direction: Literal["asc", "desc"] = "asc"` a `PageableQuery`. Preencher durante a análise. `CursorState.query` já transporta a consulta entre páginas. Em `build_page_query`, usar o operador qualificado de catálogo correspondente, `<` para DESC e `>` para ASC. Manter validações de catálogo, parâmetros, limites, TTL e consistência best effort.
- [ ] Repetir os testes, rodar `uv run pytest -q tests/integration/test_pagination_sql.py tests/integration/test_pagination_security.py` e atualizar o exemplo de ordenação nas duas línguas. Commit — `feat: paginate descending unique keys`.

## 8. Remover os dois elementos sem uso

**Arquivos.** `src/pgscope/database_health/connection_health_calc.py` e `src/pgscope/database_health/buffer_health_calc.py`.

- [ ] Executar `rg -n 'ConnectionHealthMetrics|_cached_indexes' src tests` após a tarefa 4. Conferir também os exports do pacote. O cache de `IndexHealthCalc` tem consumidores.
- [ ] Remover a classe `ConnectionHealthMetrics`, o atributo `BufferHealthCalc._cached_indexes` e os imports que ficarem sem uso. Preservar o cache de índices efetivamente utilizado.
- [ ] Repetir a busca, executar `uv run pytest -q tests/unit/database_health` e `just lint`. Commit — `refactor: remove unused health declarations`.

## 9. Padronizar anotações com Ruff

**Arquivos.** `pyproject.toml` e módulos apontados pelo Ruff sob suas regras atuais de inclusão.

- [ ] Inventariar ocorrências com `uv run ruff check . --select UP006,UP035,UP045 --ignore ''`. Guardar o total por regra e arquivo. Verificar usos em anotações avaliadas em runtime pelo FastMCP.
- [ ] Migrar por módulo para coleções nativas, imports de `collections.abc` quando aplicável e união com `None`. Comparar schemas de entrada/saída das ferramentas MCP antes/depois desta tarefa. Manter os nomes e defaults públicos.
- [ ] Remover UP006, UP035 e UP045 da lista global de ignores ao zerar as ocorrências. Rodar `just lint`, `just typecheck` e `uv run pytest -q tests/unit/test_mcp_response.py tests/integration/test_mcp_result_wire.py`. Commit — `refactor: enforce modern Python type annotations`.

## Aceite da entrega

- [ ] Em ambiente com as dependências do lock e PostgreSQL/HypoPG conforme `tests/README.md`, rodar `just lock-check`, `just lint`, `just typecheck`, `just test-unit`, `just test-integration` e `uv run pytest -q tests/performance`. Registrar versões, comandos e eventuais skips na revisão da mudança.
- [ ] Conferir no cliente MCP um erro estruturado, um relatório de locks e uma continuação DESC. Anexar a comparação de desempenho da tarefa 5 com a mesma carga nas duas revisões.
