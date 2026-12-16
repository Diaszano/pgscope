# Confirmação antes de SQL destrutivo e progresso na análise de índices

Quarto projeto da sequência de integração com o MCP 2.x. O anterior (resources, prompts e dicas de cache) cobriu a leitura; este cobre a interação durante uma chamada de ferramenta.

## Intenção

Em modo irrestrito, `execute_sql` roda qualquer SQL que o modelo mandar. A única proteção é a anotação `destructive_hint`, que depende de o cliente pedir aprovação por conta própria e não distingue um `INSERT` de um `DROP TABLE`. O servidor sabe o que o comando faz e pode perguntar ao usuário antes de rodar os que não têm volta.

A análise de índices pode levar até 30 s sem dar sinal de vida. O protocolo tem notificações de progresso para isso.

## Objetivos

1. `execute_sql` pede confirmação ao usuário antes de rodar um comando destrutivo, quando o cliente consegue mostrar o pedido.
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
- O esquema de entrada de `execute_sql` mudar, ou a ferramenta passar a falhar para clientes antigos na configuração padrão.

## Abordagens consideradas

1. **`Resolve` do SDK (escolhida).** Um parâmetro de `execute_sql` anotado com `Annotated[ElicitationResult[...], Resolve(fn)]`. O resolvedor recebe o `sql`, decide se precisa perguntar e devolve um pedido `Elicit` ou uma resposta pronta. O SDK escolhe o transporte pela revisão negociada: até 2025-11-25 envia `elicitation/create` no meio da chamada; a partir de 2026-07-28 devolve `InputRequiredResult` e o cliente repete a chamada com a resposta. O parâmetro não aparece no esquema da ferramenta. Verificado por sonda nos dois modos.
2. **`ctx.elicit` direto.** Mais simples de ler, mas falha na revisão 2026-07-28 ("no back-channel"). Descartada.
3. **Ferramenta separada de confirmação** (`execute_sql` devolve um código e o modelo chama `confirm_sql`). Não usa o protocolo, e quem confirma é o modelo, não o usuário. Descartada.

## Desenho

### O que é destrutivo

O SQL é analisado com `pglast` (o mesmo analisador que o modo restrito já usa). É destrutivo se, em qualquer ponto da árvore de qualquer comando, houver:

- um `DROP` de qualquer tipo (tabela, índice, schema, banco, papel, função e os demais nós `Drop*`);
- `TRUNCATE`;
- `DELETE` ou `UPDATE` sem `WHERE`;
- `ALTER TABLE ... DROP COLUMN` (decisão minha: é um `DROP`, embora o nó seja de `ALTER`).

"Em qualquer ponto da árvore" cobre um `DELETE` dentro de uma CTE e dentro de `EXPLAIN ANALYZE`.

Limites declarados, que vão para o README:

- Não vê dentro de blocos `DO`, corpos de função, SQL dinâmico nem chamadas de função que apagam dados.
- `DELETE ... WHERE true` não é detectado.
- SQL que o `pglast` não consegue analisar não pede confirmação; o PostgreSQL usa o mesmo analisador e vai recusá-lo.

### A confirmação

- Só existe em modo irrestrito. Em modo restrito o resolvedor responde "aceito" sem perguntar e a validação existente recusa a escrita como hoje.
- Mensagem (em inglês, como o resto da ferramenta): o banco alvo, os motivos (por exemplo "DROP TABLE", "DELETE without WHERE") e o SQL. O SQL entra inteiro até 2.000 caracteres; acima disso, os primeiros 2.000 e os 12 primeiros caracteres do SHA-256 do texto completo, para que a pergunta continue presa ao comando exato.
- Formulário com um campo booleano `confirm`.
- Roda apenas com ação "accept" e `confirm = true`. Recusa, cancelamento ou `confirm = false` devolvem erro `CONFIRMATION_DECLINED` ("The statement was not confirmed and was not run."), sem executar nada.
- Na revisão 2026-07-28 a chamada é repetida pelo cliente. O SDK só reaproveita uma resposta se a pergunta refeita for idêntica; como a pergunta contém o SQL e o banco, mudar qualquer um dos dois na repetição gera uma pergunta nova.

### Cliente sem suporte

Variável de ambiente `DATABASE_CONFIRM_DESTRUCTIVE`:

| Valor | Cliente declara suporte a elicitation | Cliente não declara |
|---|---|---|
| `when_supported` (padrão) | pergunta | roda como hoje |
| `required` | pergunta | erro `CONFIRMATION_UNAVAILABLE`, não executa |

Valor inválido impede o servidor de iniciar, como as outras opções. O suporte é lido das capacidades que o cliente declarou.

### Descrição da ferramenta

A descrição de `execute_sql` em modo irrestrito ganha uma frase dizendo que comandos destrutivos pedem confirmação do usuário. Nome, esquema de entrada e anotações não mudam.

### Progresso

- As duas ferramentas de análise de índices recebem o `Context` (não aparece no esquema) e passam ao consultor um retorno de chamada opcional.
- O algoritmo é limitado por tempo, não por número de passos, então o progresso informado é o tempo decorrido sobre o limite (`max_runtime_seconds`, 30 s por padrão), com uma mensagem do estágio: geração de candidatos, avaliação de N candidatos, rodada K com M índices escolhidos.
- No fim, progresso igual ao total.
- Sem retorno de chamada (método `llm`, testes existentes) nada muda. O SDK só envia notificações quando o cliente pediu progresso.
- Falha ao enviar progresso não interrompe a análise.

### Documentação

Os dois READMEs: a confirmação, a tabela da variável, os limites do detector, e uma linha sobre o progresso.

## Testes

- Detector: tabela de casos destrutivos e não destrutivos, incluindo CTE, `EXPLAIN ANALYZE`, vários comandos numa chamada, `DROP COLUMN`, SQL inválido, e os limites declarados (`DO`, `WHERE true`) fixados como não detectados.
- Confirmação pelo cliente em processo, nos dois modos de protocolo: aceitar roda; recusar, cancelar e `confirm = false` não rodam e devolvem `CONFIRMATION_DECLINED`; `SELECT` e `INSERT` não perguntam; trocar o SQL na repetição pergunta de novo.
- Cliente sem suporte: `when_supported` roda, `required` devolve `CONFIRMATION_UNAVAILABLE`.
- Modo restrito: nunca pergunta, e o `DROP` continua recusado pela validação.
- Integração com PostgreSQL real: um `DROP TABLE` recusado deixa a tabela lá; aceito, ela some.
- O esquema de entrada de `execute_sql` é o mesmo de antes.
- Progresso: o consultor chama o retorno com valores não decrescentes e termina no total; um retorno que lança exceção não derruba a análise; pelo cliente, uma chamada com `progress_callback` recebe ao menos uma notificação.

## Deixado para quem implementa

- Onde a variável de ambiente é lida (junto das outras opções de consulta).
- Textos exatos da mensagem e dos motivos.
- Em quais pontos do consultor o progresso é informado, desde que os três estágios apareçam.
