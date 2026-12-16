# Confirmação antes de SQL destrutivo e progresso na análise de índices

Quarto projeto da sequência de integração com o MCP 2.x. O anterior (resources, prompts e dicas de cache) cobriu a leitura; este cobre a interação durante uma chamada de ferramenta.

## Intenção

Em modo irrestrito, `execute_sql` roda qualquer SQL que o modelo mandar. A única proteção é a anotação `destructive_hint`, que depende de o cliente pedir aprovação por conta própria e não distingue um `INSERT` de um `DROP TABLE`. O servidor sabe o que o comando faz e pode perguntar ao usuário antes de rodar os que não têm volta.

A análise de índices pode levar até 30 s sem dar sinal de vida. O protocolo tem notificações de progresso para isso.

## Objetivos

1. `execute_sql` e `explain_query` com `analyze=true` pedem confirmação ao usuário antes de rodar um comando destrutivo, quando o cliente consegue mostrar o pedido.
2. O comportamento para clientes que não conseguem é configurável: rodar como hoje (padrão) ou recusar.
3. `analyze_workload_indexes` e `analyze_query_indexes` informam progresso durante a análise.

## Fora de escopo

- Confirmar toda escrita ou todo DDL (decisão do dono: só destrutivos, para o usuário não passar a aceitar tudo no automático).
- Uma opção para desligar a confirmação em clientes que a suportam.
- Progresso em outras ferramentas, e cancelamento da análise.
- Qualquer mudança no modo restrito, que já recusa escrita.

## O que tornaria isto um fracasso

- Um comando destrutivo rodar depois de o usuário recusar, cancelar ou não responder.
- O comando executado ser diferente do que foi mostrado na confirmação.
- A confirmação ser apresentada como barreira de segurança. Ela é uma proteção contra engano do modelo, não contra um chamador mal-intencionado; a barreira continua sendo o modo restrito e os privilégios do papel no PostgreSQL.
- O esquema de entrada de `execute_sql` ou `explain_query` mudar, ou as ferramentas passarem a falhar para clientes antigos na configuração padrão.
- O usuário ser perguntado sobre um comando que seria recusado de qualquer forma.

## Abordagens consideradas

1. **`Resolve` do SDK (escolhida).** Um parâmetro de `execute_sql` anotado com `Annotated[ElicitationResult[...], Resolve(fn)]`. O resolvedor recebe os argumentos da ferramenta, decide se precisa perguntar e devolve um pedido `Elicit` ou um valor sentinela simples (o SDK embrulha qualquer outro retorno como "aceito", então o resolvedor nunca devolve um resultado de elicitation pronto; o corpo da ferramenta decide olhando o dado). O SDK escolhe o transporte pela revisão negociada: até 2025-11-25 envia `elicitation/create` no meio da chamada; a partir de 2026-07-28 devolve `InputRequiredResult` e o cliente repete a chamada com a resposta. O parâmetro não aparece no esquema da ferramenta. Verificado por sonda nos dois modos.
2. **`ctx.elicit` direto.** Mais simples de ler, mas falha na revisão 2026-07-28 ("no back-channel"). Descartada.
3. **Ferramenta separada de confirmação** (`execute_sql` devolve um código e o modelo chama `confirm_sql`). Não usa o protocolo, e quem confirma é o modelo, não o usuário. Descartada.

## Desenho

### O que é destrutivo

O SQL é analisado com `pglast` (o mesmo analisador que o modo restrito já usa). É destrutivo se, em qualquer ponto da árvore de qualquer comando, houver:

- um `DROP` de qualquer tipo (tabela, índice, schema, banco, papel, função e os demais nós `Drop*`);
- `TRUNCATE`;
- `DELETE` ou `UPDATE` sem `WHERE`;
- `ALTER TABLE ... DROP COLUMN` (decisão minha: é um `DROP`, embora o nó seja de `ALTER`).

"Em qualquer ponto da árvore" cobre um `DELETE` dentro de uma CTE, de `COPY (...)`, de `EXPLAIN ANALYZE`, e o segundo comando de `SELECT 1; DROP TABLE t` (o caminho sem limites de consulta aceita vários comandos).

Para não perguntar sobre o que não executa, a busca não entra em `EXPLAIN` sem `ANALYZE` nem em corpos de `CREATE FUNCTION`/`CREATE PROCEDURE`. `PREPARE` e `CREATE RULE` com comando destrutivo perguntam (correção da revisão final: `PREPARE ...; EXECUTE ...` na mesma chamada rodava sem pergunta).

Nós do `pglast`: `DropStmt`, `DropdbStmt`, `DropRoleStmt`, `DropOwnedStmt`, `DropTableSpaceStmt`, `DropSubscriptionStmt`, `DropUserMappingStmt`, `TruncateStmt`, `DeleteStmt`/`UpdateStmt` com `whereClause` ausente, e `AlterTableCmd` com subtipo `AT_DropColumn` (que também cobre `ALTER TYPE ... DROP ATTRIBUTE`).

Limites declarados, que vão para o README:

- Não vê dentro de blocos `DO`, corpos de função, SQL dinâmico nem chamadas de função que apagam dados.
- `DELETE`/`UPDATE` com `WHERE` que não filtra (`WHERE true`, `WHERE 1=1`) não é detectado.
- Não são tratados como destrutivos: `MERGE` com `DELETE`, `ALTER TABLE ... ALTER COLUMN TYPE`, `DROP CONSTRAINT`, `DETACH PARTITION`, `REINDEX`, `VACUUM FULL`, `CLUSTER`, `CREATE OR REPLACE`, `COPY ... FROM`, `REVOKE`, `ALTER ROLE/DATABASE/SYSTEM`, `REASSIGN OWNED`.
- SQL que o `pglast` não consegue analisar (erro de sintaxe, comando do psql) não pede confirmação e segue para o banco, que normalmente o recusa. O `pglast` embute a gramática de uma versão específica do PostgreSQL, então sintaxe que só um servidor mais novo aceita roda sem confirmação.

### A confirmação

- Só pergunta quando o comando realmente seria executado: modo irrestrito e, em `execute_sql`, limites de consulta desligados e `pagination="none"` (com limites ou paginação a ferramenta só aceita um `SELECT`, e o `DROP` é recusado pela validação existente). Nos outros casos o resolvedor devolve o sentinela "não precisa" sem perguntar.
- `explain_query` usa o mesmo detector. Com `analyze=true` vale o SQL inteiro; sem `analyze`, o primeiro comando só é planejado, mas os comandos depois de um ponto e vírgula executam de verdade, então a pergunta considera do segundo em diante (correção da revisão final). A combinação `analyze=true` com índices hipotéticos é recusada pela ferramenta e não pergunta.
- Em `execute_sql`, `page_size`, `max_rows` ou `timeout_seconds` informados sem limites de consulta fazem a chamada ser recusada, então também não perguntam. Um banco inexistente ou bloqueado ainda gera a pergunta antes da recusa: conferir isso exigiria consultar o catálogo antes de perguntar (limite aceito).
- O texto original era: só pergunta com `analyze=true`. Hoje, em modo irrestrito, `explain_query(sql="DELETE FROM t", analyze=true)` executa e confirma o `DELETE` sem validação, apesar da anotação de somente leitura; sem isto o modelo teria um caminho sem pergunta para os mesmos comandos. A anotação de `explain_query` não muda neste projeto.
- Mensagem (em inglês, como o resto da ferramenta): o banco alvo, os motivos (por exemplo "DROP TABLE", "DELETE without WHERE") e o SQL. Os motivos são calculados sobre o SQL inteiro e vêm antes dele, para que um `DROP` no fim de um texto longo não fique escondido. O SQL entra até 2.000 caracteres; acima disso, os primeiros 2.000 e a contagem do que foi omitido.
- Formulário com um campo booleano estrito `confirm` (o SDK aceitaria `"yes"` como verdadeiro num booleano comum).
- Roda apenas com ação "accept" e `confirm = true`. Recusa, cancelamento ou `confirm = false` devolvem erro `CONFIRMATION_DECLINED` ("The statement was not confirmed and was not run."), sem executar nada.
- Os dois erros novos são levantados dentro do `try` do corpo da ferramenta, a partir do valor resolvido, para saírem no contrato de erro existente (`structured_content.error.code`). Levantados no resolvedor, virariam um erro genérico do SDK.
- Na revisão 2026-07-28 a chamada é repetida pelo cliente com um `request_state` selado pelo SDK (AES-GCM, chave efêmera por processo, 600 s de validade), preso ao nome da ferramenta e a todos os argumentos. Verificado por sonda: resposta "accept" sem estado faz o servidor perguntar de novo; estado forjado, ou reutilizado com `sql`, `database` ou qualquer outro argumento diferente, é rejeitado com erro de protocolo. Nenhuma configuração é necessária.
- Limites aceitos (decisão minha), que vão para o README:
  - A repetição falha, sem executar nada, se o servidor reiniciou, se caiu em outra réplica ou se o usuário levou mais de 10 minutos; o comando precisa ser pedido de novo. Uma chave compartilhada entre réplicas fica fora deste projeto.
  - O cliente pode repetir a mesma chamada aceita, com os mesmos argumentos, durante esses 10 minutos. O modelo não controla esse estado; quem controla é o programa cliente, que já é quem responde à confirmação.
- Esperar a resposta não segura conexão, vaga de admissão nem prazo de consulta: o resolvedor termina antes de o corpo da ferramenta começar.
- Chamadas diretas da função (testes existentes) não passam pelo resolvedor: o parâmetro tem padrão `None`, que significa "sem MCP, não perguntar".

### Cliente sem suporte

Variável de ambiente `DATABASE_CONFIRM_DESTRUCTIVE`:

| Valor | Cliente declara suporte a elicitation | Cliente não declara |
|---|---|---|
| `when_supported` (padrão) | pergunta | roda como hoje |
| `required` | pergunta | erro `CONFIRMATION_UNAVAILABLE`, não executa |

Valor inválido impede o servidor de iniciar, como as outras opções (campo novo em `QueryBudgetConfig`). O suporte é lido das capacidades que o cliente declarou, com a mesma condição que o SDK usa para elicitation por formulário. O resolvedor sempre confere isso antes de perguntar: pedir a um cliente sem suporte gera erro de protocolo, não resultado de ferramenta.

### Descrição da ferramenta

A descrição de `execute_sql` em modo irrestrito ganha uma frase dizendo que comandos destrutivos pedem confirmação do usuário. Nome, esquema de entrada e anotações não mudam.

### Progresso

- As duas ferramentas de análise de índices recebem o `Context` (não aparece no esquema) e passam ao consultor um retorno de chamada opcional.
- O algoritmo é limitado por tempo, não por número de passos, então o progresso informado é o tempo decorrido sobre o limite (`max_runtime_seconds`, 30 s por padrão), com uma mensagem do estágio: geração de candidatos, avaliação de N candidatos, rodada K com M índices escolhidos.
- Esse limite é frouxo (verificações iniciais e a formatação ficam fora dele), então o valor é travado abaixo do total, envios que não aumentam são pulados, e o "total" final é enviado pela ferramenta quando a análise termina.
- O retorno de chamada é um parâmetro opcional do construtor de `DatabaseTuningAdvisor`; `TextPresentation` não muda.
- Sem retorno de chamada (método `llm`, testes existentes) nada muda. O SDK só envia notificações quando o cliente pediu progresso.
- Falha ao enviar progresso não interrompe a análise.

### Documentação

Os dois READMEs: a confirmação, a tabela da variável, os limites do detector, e uma linha sobre o progresso.

## Testes

- Detector: tabela de casos destrutivos e não destrutivos, incluindo CTE, `EXPLAIN ANALYZE`, vários comandos numa chamada, `DROP COLUMN`, SQL inválido, e os limites declarados (`DO`, `WHERE true`) fixados como não detectados.
- Confirmação pelo cliente em processo, nos dois modos de protocolo: aceitar roda; recusar, cancelar e `confirm = false` não rodam e devolvem `CONFIRMATION_DECLINED`; `SELECT` e `INSERT` não perguntam.
- Na revisão 2026-07-28, pela API de baixo nível do cliente: "accept" sem estado pergunta de novo e não executa; estado válido com `sql` ou `database` trocado é rejeitado e não executa; estado forjado é rejeitado.
- Com limites de consulta ligados ou paginação, um `DROP` não gera pergunta e é recusado como hoje.
- `explain_query`: com `analyze=true` e `DELETE` sem `WHERE` pergunta; sem `analyze` não pergunta.
- `tests/unit/query_limits/test_policy.py` chama as ferramentas com contexto `None`, o que não funciona com um parâmetro resolvido; passa a usar o cliente em processo.
- Cliente sem suporte: `when_supported` roda, `required` devolve `CONFIRMATION_UNAVAILABLE`.
- Modo restrito: nunca pergunta, e o `DROP` continua recusado pela validação.
- Integração com PostgreSQL real: um `DROP TABLE` recusado deixa a tabela lá; aceito, ela some.
- O esquema de entrada de `execute_sql` é o mesmo de antes.
- Progresso: o consultor chama o retorno com valores não decrescentes e termina no total; um retorno que lança exceção não derruba a análise; pelo cliente, uma chamada com `progress_callback` recebe ao menos uma notificação.

## Deixado para quem implementa

- Onde a variável de ambiente é lida (junto das outras opções de consulta).
- Textos exatos da mensagem e dos motivos.
- Em quais pontos do consultor o progresso é informado, desde que os três estágios apareçam.
