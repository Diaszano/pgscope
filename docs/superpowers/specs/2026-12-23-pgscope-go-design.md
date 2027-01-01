# pgscope em Go: desenho

Estado: aprovado em 2026-12-23, com duas correções: formas de instalação (seção 10) e só o protocolo MCP novo (seção 7.5).

Legenda: **[Decidido]** foi escolhido por quem mantém o projeto. **[Proposta]** é uma escolha de quem escreveu o documento, aceita na revisão, e ainda pode ser corrigida.

## 1. Intenção

O pgscope é um servidor MCP para PostgreSQL: executa SQL com proteção, inspeciona o catálogo, mede a saúde do banco e recomenda índices. Ele será reescrito de Python para Go.

Motivos:

- **Distribuição mais leve.** O binário em Python tem 33 MB, demora cerca de 1 s para iniciar e usa cerca de 120 MB de memória. Um protótipo mínimo em Go teve cerca de 6 MB, início quase imediato e 17 MB de memória. O produto completo ficará acima disso.
- **Vários bancos ao mesmo tempo.** Hoje cada chamada usa um banco. Em Go, uma chamada consulta vários em paralelo.

A velocidade das consultas não é um motivo: ela depende do PostgreSQL.

## 2. Objetivos

1. Oferecer as 11 ferramentas, os 4 recursos, o autocompletar e os 3 prompts da versão Python.
2. Aceitar vários bancos em toda ferramenta em que isso faz sentido. **[Decidido]**
3. Responder em JSON em todas as ferramentas, inclusive `execute_sql`. **[Decidido]**
4. Atender só a versão mais nova do protocolo MCP, a `2026-07-28`. **[Decidido]**
5. Ser, no mínimo, tão restrito quanto o Python no modo `restricted`.

### Fora do escopo

- Transporte `sse`, que o protocolo já marca como obsoleto. Ficam `stdio` e `streamable-http`. **[Decidido]**
- Clientes com protocolo MCP anterior à `2026-07-28`. **[Decidido]**
- Escrita em vários bancos na mesma chamada. **[Decidido]**
- Bancos em servidores diferentes. Todos continuam vindo da instância de `DATABASE_URI`.
- Junção de dados entre bancos, transação distribuída, interface web e novos tipos de análise.

### O que seria um fracasso

- Uma consulta recusada hoje no modo `restricted` passar a ser aceita.
- Um valor vindo do banco ou do cliente ser executado como SQL.
- Um banco lento ou fora do ar impedir a resposta dos outros.

## 3. Caminhos considerados

| Caminho | Ponto a favor | Ponto contra |
|---|---|---|
| Go por etapas, ao lado do Python, na `main` | Diferenças aparecem cedo | Duas linguagens na `main` |
| Repositório novo | Estrutura livre | Refazer releases, Homebrew e imagem |
| **Do zero, na branch `main-go` deste repositório** **[Decidido]** | Estrutura livre, com histórico, issues e releases preservados | Correções feitas no Python durante a reescrita precisam ser levadas para o Go |

## 4. Branch e troca final

A troca foi feita, e o primeiro release em Go, a 0.13.0, saiu em 2026-12-26. O texto abaixo é o plano da época; a lista de pendências e os testes de comparação saíram do repositório.

- `main-go` nasce da `main` logo depois do PR #88, o último da parte em Python (release 0.12.2). Neste documento, "o Python" é essa versão. O primeiro PR remove o código Python e deixa o esqueleto Go com CI.
- Cada etapa da seção 12 entra por PR com destino `main-go`, com squash, como na `main`.
- Os workflows de CI passam a rodar também para `main-go`. **Nenhum release sai dessa branch** antes da troca.
- A configuração de release atual altera `pyproject.toml` e `uv.lock` e gera pacotes Python. A etapa 7 troca isso pelo equivalente em Go **antes** da troca de branches, porque o primeiro push na `main` nova já dispara um release.
- Enquanto a troca não acontece, a `main` recebe só correções. Cada correção de comportamento ou segurança vira um item na lista de pendências `docs/go-port.md`, em `main-go`, e a troca exige a lista vazia.
- **Troca. [Proposta]**
  1. Juntar a `main` à `main-go` com `git merge -s ours`, para que as tags antigas façam parte do histórico e o semantic-release calcule a próxima versão corretamente.
  2. Renomear `main` para `main-python`.
  3. Renomear `main-go` para `main` e defini-la como padrão.
  4. Conferir as regras da branch padrão e o primeiro release.

  As etapas 2 e 3 mudam configurações do GitHub e só acontecem com confirmação de quem mantém o projeto no momento da troca.
- **Versão. [Proposta]** O primeiro release em Go é a próxima versão minor 0.x, marcada como mudança incompatível.

## 5. Tecnologia

| Item | Escolha |
|---|---|
| Linguagem | Go 1.27 **[Decidido]** |
| MCP | `github.com/modelcontextprotocol/go-sdk` v1.9.1. O código do SDK cobre a `2026-07-28`, confirmação em várias etapas, cache e autocompletar |
| PostgreSQL | `github.com/jackc/pgx/v5` v5.13.0, com `pgxpool` |
| Análise de SQL | `github.com/pganalyze/pg_query_go/v18` v18.1.0, que usa o parser real do PostgreSQL |
| Concorrência | `golang.org/x/sync/errgroup` |
| Opções de linha de comando | `flag`, da biblioteca padrão, com o cuidado da seção 10 |
| Logs | `log/slog`, em stderr |
| Testes | `testing`, da biblioteca padrão, com PostgreSQL em contêiner |

O `pg_query_go` exige CGO, ou seja, um compilador C na hora de compilar. Quem usa o binário pronto não precisa dele.

Módulo: `github.com/Diaszano/pgscope`.

## 6. Arquitetura

Hexagonal com DDD. **[Decidido]** O domínio não conhece banco, protocolo nem parser.

```text
cmd/pgscope/            main: lê a configuração, monta as peças e inicia
internal/
  domain/
    access/             modo de acesso, política do SQL permitido, comandos destrutivos
    query/              limites, resultado limitado, paginação e cursores
    catalog/            schemas, objetos, nomes SQL
    plan/               plano de execução e comparação de planos
    indexing/           candidatos, busca gulosa, custo-benefício
    health/             verificações, limiares e severidade
    workload/           consultas mais caras
  app/                  casos de uso, um por ferramenta, e a execução em vários bancos
  adapters/
    postgres/           pools, descoberta de bancos, sessões, SQL do catálogo, HypoPG
    sqlparse/           pg_query: transforma SQL em fatos para o domínio
    mcpserver/          ferramentas, recursos, prompts, transportes, autenticação
    config/             variáveis de ambiente e opções
```

Regras:

- `domain` importa só a biblioteca padrão e outros pacotes de `domain`.
- `app` importa `domain`. As interfaces (portas) ficam em `app`, junto de quem as usa.
- `adapters` importam `app` e `domain`, nunca uns aos outros. Só `cmd/pgscope` conhece todos.
- Um teste lê a lista de imports de cada pacote e falha se uma regra for quebrada.
- Não há estado global mutável. Tudo é criado em `main` e passado adiante.

Portas principais:

| Porta | Papel |
|---|---|
| `Databases` | lista bancos permitidos e empresta uma sessão de um deles |
| `Session` | executa SQL, com transação e savepoint, em uma única conexão |
| `SQLInspector` | transforma um texto SQL em fatos: tipos de comando, todos os tipos de nó, funções, tabelas, colunas, parâmetros e posições |
| `Clock` | hora atual, para cursores e tempo de vida |

A política de acesso recebe os fatos do `SQLInspector` e decide. Ela é uma lista do que é permitido: um tipo de nó ou função desconhecido é recusado.

## 7. Contrato das ferramentas

Nomes, descrições, dicas (`readOnlyHint`, `destructiveHint`), limites e códigos de erro são os da versão Python, exceto pelo que está nesta seção.

### 7.1 Escolha dos bancos

As ferramentas ganham o argumento opcional `databases`, uma lista de nomes, ao lado de `database`.

- Sem nenhum dos dois, vale o banco padrão.
- Os dois juntos, lista vazia ou nome vazio dão `INVALID_ARGUMENT`. Nomes repetidos contam uma vez.
- `databases` aceita até 100 nomes, contando os repetidos. Mais que isso dá `INVALID_ARGUMENT` para a chamada inteira.
- Sem `DATABASE_AUTO_DISCOVER=true`, só o banco de `DATABASE_URI` é aceito.

| Ferramenta | Vários bancos |
|---|---|
| `list_schemas`, `list_objects`, `get_object_details` | sim |
| `get_top_queries`, `analyze_db_health` | sim |
| `analyze_workload_indexes`, `analyze_query_indexes` | sim |
| `execute_sql` | sim, só leitura; com um banco, segue o modo de acesso **[Decidido]** |
| `explain_query` | sim com `analyze=false`; um banco com `analyze=true` **[Decidido]** |
| `fetch_query_page` | não recebe banco: o cursor já sabe qual é **[Decidido]** |
| `list_databases` | não se aplica |

Recursos, autocompletar e prompts continuam com um banco.

### 7.2 Formato da resposta **[Proposta]**

Toda ferramenta que recebe banco responde com o mesmo envelope, com um ou vários bancos:

```json
{
  "results": [
    {"database": "app", "ok": true, "data": {"...": "..."}},
    {"database": "analytics", "ok": false,
     "error": {"code": "DATABASE_UNAVAILABLE", "message": "...", "retryable": true}}
  ]
}
```

- A ordem é a do pedido, não a de chegada.
- `isError` é verdadeiro só quando todos os bancos falham.
- O JSON vai em `structuredContent`, com `outputSchema` declarado, e também como texto, para clientes que só leem texto.
- `list_databases` e `fetch_query_page` respondem sem envelope.
- `data` de cada ferramenta:
  - catálogo: os mesmos campos da versão Python;
  - consultas caras: `{"queries": [...]}`, com os nomes de coluna atuais, no lugar do texto;
  - índices: `recommendations` é sempre uma lista, vazia quando não há sugestão. Custos e tamanhos são números, em unidades de custo e em bytes, e não textos formatados;
  - saúde: o relatório estruturado da versão Python. O relatório em texto deixa de existir;
  - `explain_query`: `{"plan": <JSON do EXPLAIN>, "text": "<plano legível>"}`;
  - `execute_sql`: `rows`, `returned_rows`, `truncated`, `limit_reached` e `execution_time_ms`. Comando sem linhas devolve `rows` vazio e `command`, como `UPDATE 3`.

Extensão ausente (`pg_stat_statements` ou `hypopg`) é erro daquele banco: `ok: false`, código novo `EXTENSION_NOT_INSTALLED`, `retryable: false` e o comando de instalação na mensagem. Hoje ela volta como sucesso. **[Proposta]**

Objeto que não existe, ou que o usuário do banco não pode ver, também é erro daquele banco: código novo `OBJECT_NOT_FOUND`, `retryable: false`.

Valores em JSON: inteiros, booleanos e `float` finito como número ou booleano; `numeric` como texto, para não perder precisão; `NaN` e infinito como `null`; datas em ISO 8601; `bytea` em hexadecimal; `json` e arrays como JSON; outros tipos como o texto do PostgreSQL. Colunas de mesmo nome ganham sufixo: `id`, `id_2`.

### 7.3 `execute_sql` em vários bancos

- Aceita um único `SELECT`, validado pela **política completa do modo `restricted`**, mesmo no modo `unrestricted`. As regras dos guardrails não bastam: `READ ONLY` não impede funções como `pg_terminate_backend`, e uma chamada teria efeito em todos os bancos. O custo é recusar funções criadas pelo usuário; para elas, usa-se um banco por chamada. **[Proposta]**
- Roda em transação `READ ONLY` em cada banco.
- Usa sempre os limites de linhas, tempo, bytes e concorrência, mesmo com os guardrails desligados, como a paginação já faz.
- `max_rows` vale por banco. O limite de bytes vale para a resposta inteira e é dividido em partes iguais. **[Proposta]**
- Paginação com vários bancos é recusada com `INVALID_QUERY_OPTIONS`.

### 7.4 Confirmação de comandos destrutivos

O comportamento é o do Python, inclusive `CONFIRMATION_UNAVAILABLE` e `CONFIRMATION_DECLINED`.

No protocolo `2026-07-28` não há sessão: o servidor devolve o pedido de confirmação, e o cliente repete a chamada com a resposta. Para o SDK, o estado que vai e volta é um texto qualquer, então o pgscope o assina com HMAC, com chave criada ao iniciar. A assinatura cobre a ferramenta, todos os argumentos, a credencial HTTP e o vencimento, de 10 minutos como hoje. Qualquer diferença invalida a confirmação.

### 7.5 Versão do protocolo **[Decidido]**

O servidor aceita só a `2026-07-28`, em `stdio` e em HTTP, com `SupportedProtocolVersions` do SDK. Em HTTP, usa só o modo sem sessão.

Um cliente antigo recebe o erro de versão não suportada, com a lista de versões aceitas, e nenhuma ferramenta roda. Há teste para isso nos dois transportes. O README diz qual versão o cliente precisa falar e indica a 0.12.x para quem ainda não pode atualizar.

## 8. Execução em vários bancos

Um único componente em `app` faz isso para todas as ferramentas:

1. Resolve e autoriza todos os nomes antes de abrir conexão. Nome não permitido vira erro só daquele banco.
2. Abre uma goroutine por banco, com no máximo `DATABASE_MAX_POOLS` ao mesmo tempo. As demais esperam.
3. Cada banco tem sua sessão, transação e prazo. Erro ou `panic` em um não cancela os outros.
4. Cancelamento ou prazo da chamada cancela todos, e nenhuma goroutine sobra depois da resposta.
5. Se o limite de pools estiver ocupado por outra chamada, espera uma vaga pelo tempo da tabela abaixo e só então responde `POOL_CAPACITY_EXCEEDED`. **[Proposta]** O Python falha na hora.

Prazos **[Proposta]**:

| Operação | Prazo por banco | Hoje |
|---|---|---|
| Catálogo, saúde, consultas caras, `explain_query` sem `analyze` | 30 s | sem prazo no modo `unrestricted` |
| `execute_sql` em vários bancos ou com limites | o limite de tempo da consulta | igual, com um banco |
| Análise de índices | 30 s de busca | igual |
| `execute_sql` sem limites e `analyze=true`, em um banco, no modo `unrestricted` | nenhum | igual |

- No modo `restricted`, o limite de 30 s por comando continua valendo.
- O prazo do banco começa quando ele recebe a vaga.
- A espera por uma vaga ocupada por **outra** chamada tem limite próprio de 30 s. Esperar uma conexão do pool já aberto tem outro limite de 30 s, e abrir o pool, um de 10 s: no pior caso, o erro chega depois de cerca de 70 s. A espera pelos bancos da mesma chamada não conta.
- Esse limite de cerca de 70 s é por banco e não inclui a descoberta, que pode somar até 10 s cada vez que roda. Uma chamada com muitos bancos não tem limite total, e o cliente pode cancelá-la.
- Cada `SELECT` limitado usa uma vaga de `DATABASE_QUERY_MAX_CONCURRENCY`, por banco.

Uma sessão nunca é usada por duas goroutines ao mesmo tempo.

## 9. Segurança

As regras do Python valem todas. As mais importantes, com os erros que a auditoria encontrou:

1. **Lista de permissão completa.** Todo nó da árvore é visitado, em qualquer profundidade. O percurso usa a descrição do protobuf, para que um tipo novo não seja esquecido.
2. **Mesmo texto para o validador e o servidor.** `standard_conforming_strings = on` em cada conexão nova e no início de cada transação que executa SQL do cliente.
3. **Parâmetros só de tokens reais.** As posições de `$n` vêm do scanner do parser, em bytes. Um `$1` em texto, comentário ou nome entre aspas não é parâmetro. Depois da troca, o número de comandos precisa ser o mesmo.
4. **Somente leitura no servidor.** O modo `restricted` usa transação `READ ONLY`, `search_path` fixo e limite de 30 s, além da validação.
5. **Consultas do próprio pgscope** usam parâmetros do pgx. Nomes de objetos passam por uma única função de aspas.
6. **Erros públicos.** Texto do driver, URI e senha nunca chegam ao cliente. Só código, mensagem fixa e SQLSTATE.
7. **HTTP.** Fora de `localhost`, exige token, hosts e origens, com as mesmas variáveis e respostas (401, 421, 403). A comparação do token leva tempo constante. O SDK responde 403 para host inválido, então a verificação de host é do pgscope.
8. **Cursores** continuam ligados à credencial e guardados em memória, com uso único.
9. **Funções que executam texto como SQL** (`ts_stat`, `ts_rewrite` e parentes) ficam fora da lista: o PostgreSQL executaria o texto sem passar pela política. Operadores implícitos (`BETWEEN`, `JOIN USING`) e a forma `t.funcao` passam pela verificação do catálogo.

O parser é da versão 18, e os servidores vão da 15 à 18. Sintaxe que só um lado conhece resulta em recusa ou erro do servidor, nunca em aceitação sem validação.

No modo `unrestricted`, um cliente pode desligar `standard_conforming_strings` na conexão. Em Go, a conexão tem as configurações restauradas ao voltar para o pool. O `DISCARD ALL` também apaga os comandos preparados que o pgx guarda, então o cache do pgx precisa ser limpo junto ou desligado. **[Proposta]**

## 10. Configuração e distribuição

- Todas as variáveis `DATABASE_*` e `MCP_HTTP_*` mantêm nome, padrão e validação.
- Opções: `database_url` posicional, `--access-mode`, `--transport`, `--streamable-http-host` e `--streamable-http-port`. As duas formas, `--opcao=valor` e `--opcao valor`, funcionam.
- **As opções valem antes e depois da URL.** O pacote `flag` para no primeiro argumento posicional: sem tratamento, `pgscope postgres://... --access-mode=restricted` ignoraria a opção e iniciaria sem restrição. Argumento que sobrar impede o início. Há teste para isso.
- `--transport=sse`, `--sse-host` e `--sse-port` param o início com uma mensagem que indica `streamable-http`.
- `PGSCOPE_INCLUDE_LANGFUSE_TRACE` passa a se chamar `PGSCOPE_INCLUDE_TRACE`. O nome antigo não é aceito. **[Proposta]**
- **Binários** para macOS e Linux, amd64 e arm64, com os nomes de arquivo atuais, para que o Homebrew continue funcionando. O binário de Linux é estático. **[Proposta]**
- **Imagem Docker** com o mesmo nome e as mesmas tags, sem shell e com usuário sem privilégios. A troca de `localhost` pelo host do Docker passa do script para o binário e continua dependendo de `DATABASE_DOCKER_REMAP_LOCALHOST=true`. **[Proposta]**
- **Formas de instalar. [Decidido]**

  | Forma | Comando ou origem |
  |---|---|
  | Homebrew | o tap atual |
  | Docker | a imagem atual no GHCR |
  | Binário | os arquivos do release no GitHub |
  | mise | `mise use -g github:Diaszano/pgscope`, que baixa o binário do release |
  | Go | `go install github.com/Diaszano/pgscope/cmd/pgscope@latest`, que exige um compilador C |

  O release testa as cinco. O mise depende dos nomes atuais dos arquivos, mais um motivo para mantê-los.
- **`uvx`, `pipx` e `uv` deixam de funcionar.** O README traz um guia de migração.

## 11. Testes

1. **Domínio:** testes de tabela, sem banco. O corpus de SQL aceito e recusado do Python (`test_safe_sql.py`, `test_sql_policy.py`, `test_restricted_security.py`) é portado inteiro.
2. **Integração:** PostgreSQL 15, 16, 17 e 18 em contêiner com HypoPG. As ferramentas são chamadas por um cliente MCP real, em `stdio` e em HTTP.
3. **Comparação com o Python:** um conjunto de testes roda o mesmo pedido no binário Go e na imagem publicada do Python 0.12.3, a última, contra o mesmo banco. Compara a decisão de aceitar ou recusar SQL, o relatório de saúde, a lista de bancos e as recomendações de índices. Diferença intencional precisa estar em uma lista, com motivo. Esses testes saem na troca.
4. **Segurança:** os ataques da auditoria viram testes que confirmam que a tabela alvo continua existindo. Fuzzing nativo do Go cobre a substituição de parâmetros e a política de acesso.
5. **Concorrência:** tudo roda com `-race`. Casos: um banco fora do ar, um lento, cancelamento no meio, mais bancos que pools, e nenhuma goroutine ou conexão sobrando.

### Diferenças intencionais em relação ao Python

1. São recusados, porque até a versão 0.12.2 executavam uma função fora da lista (exemplos no plano da etapa 2, em "Fatos verificados"). A 0.12.3 também os recusa (PR #93), então este item não aparece na comparação:
   - `ts_stat`, `ts_rewrite`, `pg_input_is_valid` e `pg_input_error_info`;
   - `x.funcao` e `(x).funcao`, com função fora da lista, e conversão para domínio de `public`;
   - operador de `public` usado de forma implícita: `BETWEEN`, `IN (SELECT ...)`, `= ANY (SELECT ...)`, `CASE x WHEN`, `JOIN USING` e `NATURAL JOIN`;
   - função fora da lista no texto dado a `hypopg_create_index`.
2. Qualquer operador de `public` que não venha de extensão permitida é recusado, mesmo que use uma função de `pg_catalog`.
3. SQL com byte zero é recusado.
4. Pools cheios: espera até 30 s por uma vaga e até 30 s por uma conexão antes do erro. Entre as duas, abrir o pool leva até 10 s.
5. `SQL_ERROR` traz só o SQLSTATE, sem o nome da classe do driver. Erros das classes 38, 39, 2F e HV viram `SQL_ERROR`, e não `DATABASE_UNAVAILABLE`.
6. Cancelar quem abriu o pool não faz os outros abrirem de novo.
7. Opção de `EXPLAIN` fora de `format verbose costs settings generic_plan buffers summary memory` é recusada.
8. Método de `TABLESAMPLE` fora de `system bernoulli system_rows system_time` é recusado.
9. `hypopg_create_index` com texto vazio, ou dentro do texto de outro índice, é recusado.
10. `hypopg_hide_index` e `hypopg_unhide_index` são recusadas: o índice escondido continua assim depois de `ROLLBACK`, `DISCARD ALL` e `hypopg_reset`, e muda os planos de outros clientes na mesma conexão.
11. `json_populate_record`, `jsonb_populate_record`, `json_populate_recordset`, `jsonb_populate_recordset` e `jsonb_populate_record_valid` são recusadas: levam um valor do cliente até o `CHECK` de uma coluna cujo tipo é um domínio.
12. Números em `json` e `jsonb` mantêm todos os dígitos, sem passar por `float64`: `12345678901234567890` não é arredondado e `1e400` não dá erro.
13. Restrições vêm de `pg_catalog.pg_constraint`: um usuário só com `SELECT` também as vê. `NOT NULL` não aparece como restrição, porque `is_nullable` já diz isso, `EXCLUDE` passa a aparecer (sem coluna, se usar só expressões), e `CHECK` traz suas colunas. Uma tabela ou view é visível quando o usuário tem qualquer privilégio nela, e então é descrita por completo, inclusive com as colunas que ele não pode ler. Views materializadas mostram suas colunas.
14. Só nomes que começam com `pg_`, com o sublinhado, são `System Schema`.
15. `get_object_details` de objeto que não existe, ou que o usuário não pode ver, dá `OBJECT_NOT_FOUND`. O Python respondia com listas vazias ou `{}`.
16. Índices saem em ordem de nome.
17. `database` vazio dá `INVALID_ARGUMENT`.
18. Argumentos inválidos recebem uma mensagem fixa, sem repetir o valor. O padrão `table` de `object_type` não aparece no schema de entrada, embora valha como no Python.
19. A leitura de recurso sai com `ttlMs: 0`, e não 60 s: o cliente não deve reaproveitar a resposta.
20. URI de recurso com `object_type` vazio dá `INVALID_ARGUMENT`, e não `INVALID_OBJECT_TYPE`. URI desconhecida dá `Resource not found`, sem repetir a URI.
21. O autocompletar omite `total` quando é zero e `hasMore` quando é falso: o SDK não envia esses valores.
22. Em uma URI de recurso, só letras sem acento, dígitos e `-._~,` podem aparecer sem codificação. Os outros caracteres precisam de `%XX`: `sys$log` vira `sys%24log`, e `não` vira `n%C3%A3o`. Sem isso, ou com uma sequência `%` inválida, a resposta é `Resource not found`. O Python aceitava esses nomes sem codificar.
23. Segmento de URI com byte zero ou UTF-8 inválido dá `INVALID_ARGUMENT`.
24. `execute_sql`: `sql` é obrigatório. O Python tinha o padrão `all`.
25. `execute_sql`: `DATABASE_QUERY_MAX_RESULT_BYTES` vale sempre, inclusive sem guardrails. A resposta sai com `truncated: true` e `limit_reached: "max_result_bytes"`; se nem a primeira linha cabe, `RESULT_TOO_LARGE`. Sem guardrails, a resposta é o mesmo JSON dos guardrails, e não o texto do Python (`No results` ou a lista em formato Python). `timeout_seconds` não aparece na resposta.
26. `DATABASE_QUERY_MAX_CONCURRENCY` vale por banco.
27. No modo `unrestricted` sem guardrails, `COPY ... FROM STDIN` e `COPY ... TO STDOUT` são recusados com `SQL_VALIDATION_FAILED`: o pgscope não responde ao `COPY`, e a conexão ficaria presa. Pelo mesmo motivo, texto que o parser não lê também é recusado, em vez de chegar ao servidor e voltar como `SQL_ERROR`.
28. No modo `restricted` sem guardrails, `execute_sql` aceita um comando por chamada. Mais de um dá `SQL_ERROR` (SQLSTATE 42601); o Python executava todos e devolvia o último resultado.
29. SQL com mais de 1 MiB dá `INVALID_ARGUMENT`.
30. Valores: intervalos e tipos sem regra própria saem como o texto do PostgreSQL.
31. Paginação: a consulta passa sempre pela política do modo `restricted`, também no modo `unrestricted`, e os nomes que ela resolve pelo `search_path` são conferidos de novo a cada página.
32. Paginação por chave continua depois de `NaN` e infinito: o cursor guarda o texto do PostgreSQL da última chave, e não o valor em JSON. O Python recusava com `PAGINATION_NOT_SUPPORTED`.
33. A primeira página vem no envelope de `execute_sql`; `fetch_query_page` responde sem envelope. Nenhuma das duas traz `timeout_seconds`.
34. A prova de que a chave é única roda na transação da primeira página: chave sem índice único, tabela inexistente ou view dão `PAGINATION_NOT_SUPPORTED` como erro daquele banco (`ok: false`), e não da chamada inteira.
35. O limite de bytes corta a página na leitura, com 4096 bytes reservados para o que envolve as linhas; o cursor segue da última linha devolvida. O Python montava a resposta e tirava linhas do fim.
36. O cursor fica preso ao `UserID` da credencial HTTP (vazio em `stdio`), e não ao SHA-256 do token.
37. Confirmação: o estado assinado vale uma vez. Repetir a chamada confirmada com o mesmo estado, ou mandar um estado adulterado, vencido ou de outra chamada (outro SQL, banco, argumento, ferramenta ou `UserID`), dá `CONFIRMATION_DECLINED`; o Python respondia com erro de protocolo e aceitava o mesmo estado de novo. Resposta `confirm` que não é o booleano `true` também dá `CONFIRMATION_DECLINED`.
38. Confirmação: o nome do banco na pergunta é citado como em Go (`strconv.Quote`), que também escapa `U+0085`, `U+2028` e `U+2029`; o Python usava `json.dumps`. Com `databases` de um só nome, repetido ou não, a pergunta cita esse nome.
39. Catálogo: `DATABASE_QUERY_MAX_RESULT_BYTES` também limita `list_schemas`, `list_objects`, `get_object_details`, os recursos de catálogo e o autocompletar; o Python não limitava o catálogo. Cada banco tem a parcela `limite / n − 1024`, como em `execute_sql`, e o corte acontece na goroutine dele, antes de os outros terminarem. Uma lista mantém os primeiros itens que cabem, e o resultado do banco ganha `truncated: true` ao lado de `data` (o campo some quando nada foi cortado); `get_object_details` que não cabe dá `RESULT_TOO_LARGE` naquele banco. Um recurso não tem como marcar o corte: lista ou detalhe que não cabe dá `RESULT_TOO_LARGE`. O autocompletar sugere só a partir do que coube.
40. Um limite menor que a reserva de 1024 bytes por banco dá parcela zero, nunca negativa: listas saem vazias com `truncated: true`, e detalhes e linhas dão `RESULT_TOO_LARGE`.
41. `analyze_db_health`: tipo inválido dá `INVALID_HEALTH_TYPE` com mensagem fixa, sem repetir o valor, antes de abrir qualquer sessão. Só o relatório estruturado (o `summary` de cada achado continua). Relatório acima da parcela do banco dá `RESULT_TOO_LARGE` naquele banco. `stats_reset` sai em UTC, e não no fuso da sessão. As verificações de um banco rodam em uma só transação, e as idades usam `clock_timestamp()`, e não `now()`. O `summary` lista no máximo 100 linhas, como os itens, e termina com `N more ... omitted.`; o Python listava todas. `health_type` omitido vale `all`; vazio é inválido.
42. `get_top_queries`: `sort_by` inválido e `limit` menor que 1 dão `INVALID_ARGUMENT` (o Python dava `INTERNAL_ERROR` ou `SQL_ERROR`). `data = {"queries": [...]}`, com as linhas na ordem das colunas; frações e tempos saem como número (`wal_bytes`, `numeric`, sai como texto). A lista é cortada pelo limite de bytes, com `truncated: true`. Extensão ausente, ou criada sem `shared_preload_libraries`, dá `EXTENSION_NOT_INSTALLED` naquele banco. `sort_by` omitido vale `resources`; vazio é inválido. `pg_stat_statements` funciona em qualquer schema: a consulta é qualificada pelo schema da extensão. Só PostgreSQL 13 ou mais novo (colunas `*_exec_time`).
43. `explain_query` aceita um único comando; texto com mais de um, ou que o parser não lê, dá `SQL_VALIDATION_FAILED` antes de qualquer pergunta (o Python executava os comandos depois do `;`). Sem `analyze`, no modo `unrestricted`, roda em transação desfeita no fim e com prazo de 30 s; o Python confirmava a transação e não tinha prazo. `analyze=true` com índices hipotéticos, ou com vários bancos, dá `INVALID_ARGUMENT` (o Python dava `INTERNAL_ERROR`); no modo `restricted`, `SQL_VALIDATION_FAILED`. Com `analyze=true` os parâmetros são sempre trocados por valores (o Python falhava no 16 ou mais novo); `interval $n` é sempre trocado, mesmo com `GENERIC_PLAN`; `LIKE` é achado pelo parser. O tipo de cada parâmetro vem do PostgreSQL (`lower(name) = $1` recebe texto), e os valores de amostra são lidos como arrays. Cada índice hipotético precisa ser um único `CREATE INDEX` com ao menos uma coluna, e o nome não é enviado (o HypoPG cria o seu); definição inválida dá `INVALID_ARGUMENT`, e `hypopg` em qualquer schema funciona. `data = {"plan": <primeiro item do EXPLAIN em JSON>, "text": "<plano legível>"}`; plano e texto acima da parcela do banco dão `RESULT_TOO_LARGE`, exceto depois de um `analyze`, que já rodou e talvez confirmou o comando: aí a resposta é sucesso com o que coube (o plano sem o texto, ou `{}` e `""`) e `truncated: true`, para o cliente não repetir o comando. A pergunta de confirmação do `analyze` mostra o texto do cliente; quando ele tem `$n`, ela avisa que cada parâmetro é trocado por um valor de amostra antes de rodar (os valores são escolhidos na sessão, depois da pergunta). `hypothetical_indexes` aceita no máximo 100 índices e 64 KiB de texto somados; acima disso, `INVALID_ARGUMENT` antes de qualquer análise.
44. Análise de índices: a busca considera só as 20 primeiras colunas de condição de cada tabela e os 10.000 primeiros candidatos; o Python não tinha limite, e 300 colunas de uma tabela davam 4,5 milhões de candidatos. Uma consulta cujas colunas de condição somam mais de 1.000.000 de pares (tabela, coluna), contadas as repetições (uma coluna sem prefixo conta uma vez por tabela do `FROM`), dá `SQL_VALIDATION_FAILED` com mensagem fixa e vai para `skipped_queries`.
45. Análise de índices: a recomendação com coluna de texto que só é curta na média traz `warning`, com o texto de `presentation.py`. É saída nova: no Python a marca de texto longo não chegava à resposta.
46. Análise de índices: `data` de cada banco tem `summary`, `recommendations` (sempre lista), `query_impact` e `skipped_queries` (sempre lista). Sem recomendação, `summary` e `query_impact` somem e `recommendations` é `[]` (o Python dava o texto `No index recommendations found.`).
47. Análise de índices: custos e multiplicadores são números arredondados a uma casa (o Python dava textos com uma casa); tamanhos são bytes inteiros, `total_size_bytes` e `index_estimated_size_bytes` (no lugar de `index_estimated_size`, texto como `8.2 kB`). O multiplicador segue `calculate_improvement_multiple` em todo lugar, inclusive em `query_impact`: custo novo zero dá `1000000`, e não `"∞"`.
48. Análise de índices: `index_definition` não tem nome (`CREATE INDEX ON orders USING btree (customer_id)`): o PostgreSQL escolhe um livre ao criar, e `"userId"` e `userid` não colidem mais. Nomes saem com aspas só quando precisam, como no Python.
49. Análise de índices: ordem determinística. As colunas de um candidato seguem a ordem em que aparecem nas condições, o empate na busca fica com o primeiro candidato nessa ordem, e `index_apply_order` é a ordem em que a busca escolheu os índices. No Python as três dependiam da ordem de um `set`.
50. Análise de índices: views materializadas recebem sugestões, e as estatísticas delas valem para a troca de parâmetros também em `explain_query`.
51. O alias de uma subconsulta, função ou CTE no `FROM` não encobre mais o alias de fora (afeta a análise de índices e a troca de parâmetros do `explain_query`).
52. Análise de índices: `skipped_queries` também lista, com motivo fixo, texto vazio, texto com mais de um comando e comando que não é `SELECT`; o Python os pulava sem aviso. Consultas só de tabelas `pg_`/`aurora_` continuam puladas sem aviso. `NO_ANALYZABLE_QUERIES` continua só quando nada sobra e alguma consulta falhou ao ser planejada (recusa da política e erro do parser contam como falha). As consultas recusadas antes de abrir o banco (parser, política, tipo de comando) vêm primeiro em `skipped_queries`, e depois as que falharam no banco, cada grupo na ordem do pedido; o Python seguia só a ordem do pedido.
53. Análise de índices: `hypopg` ausente dá `EXTENSION_NOT_INSTALLED`, e banco nunca analisado dá o código novo `STATISTICS_MISSING` (mesma mensagem), como erro daquele banco; o Python respondia sucesso com `{"error": ...}`. Sem `pg_stat_statements`, `analyze_workload_indexes` dá `EXTENSION_NOT_INSTALLED`, que funciona em qualquer schema.
54. Análise de índices: `queries` vazia ou com mais de 10 itens, item com mais de 1 MiB e `method` diferente de `dta` dão `INVALID_ARGUMENT` com mensagem fixa (o Python dava `INTERNAL_ERROR` nos dois primeiros).
55. Análise de índices: com dois ou mais bancos, ou no modo `restricted`, cada consulta passa pela política do modo `restricted`; a recusada vai para `skipped_queries` com a mensagem da política.
56. Análise de índices: erros que o Go já trata como `DATABASE_UNAVAILABLE` (classes 08, 28, 40, 53, 55, 57, 58), `QUERY_TIMEOUT` e o fim do contexto param o banco; o Python só parava em 08 e 57P e pulava a consulta nos outros.
57. Análise de índices: planos em `query_impact` saem sem as cercas `` ``` ``.
58. Análise de índices: `PGSCOPE_INCLUDE_TRACE=true` acrescenta `_trace` (lista de textos), no lugar de `_langfuse_trace`. O texto das linhas não é o do Python.
59. Análise de índices: resposta acima da parcela do banco perde o `_trace`, depois os últimos itens de `query_impact`, com `truncated: true`; se nem as recomendações cabem, `RESULT_TOO_LARGE`.
60. Análise de índices: o progresso só chega pelo `stdio`. Em HTTP o servidor responde JSON, sem stream, e a notificação é descartada sem erro; o Python, com SSE, a entregava.
61. Análise de índices: a carga de `pg_stat_statements` deixa de fora textos com mais de 1 MiB, o limite de uma consulta do cliente; o Python os analisava.
62. Análise de índices: o relatório depois da busca termina aos 55 s da sessão de 60 s. O que a busca achou e já foi medido fica, com `truncated: true`; perdem-se só as medidas e o `query_impact` que faltavam. O Python perdia tudo no fim da sessão.
63. Análise de índices: o progresso só sobe; um envio que não avança é omitido.
64. Prompts: o nome do banco no texto vai citado como string de Go (`strconv.Quote`), como na confirmação; o Python o escrevia cru, e um nome com aspas ou quebra de linha mudava o texto.
65. Imagem: executável em `/usr/local/bin/pgscope`, usuário 65532, sem shell, `ping` nem Python. Quem trocava o `--entrypoint` ou rodava comandos dentro do contêiner precisa mudar.
66. `DATABASE_DOCKER_REMAP_LOCALHOST=true` troca `localhost` por `host.docker.internal` quando esse nome resolve, e senão por `172.17.0.1`, sem testar se o endereço responde (o Python usava `ping` e deixava o host como estava quando nenhum respondia). Vale para a URL e `DATABASE_URI`, e também fora do Docker.
67. Binários de macOS exigem macOS 13 ou mais novo. Os de Linux são estáticos e resolvem nomes pelo resolvedor do Go (`/etc/hosts` e DNS; sem NSS nem mDNS).

Limites conhecidos de `execute_sql`:

- Um script do modo `unrestricted` que muda configurações de saída (`DateStyle`, `bytea_output`, `IntervalStyle` e parentes) recebe os valores nesse formato: o pgscope fixa essas configurações antes do script, mas não depois de cada comando dele.
- Um script cujas linhas não cabem no limite de bytes, ou não podem ser convertidas, responde com sucesso, `truncated: true`, as linhas que couberam e o command tag: os comandos já rodaram e podem ter sido confirmados.

CI: `golangci-lint`, `govulncheck`, testes com `-race` e integração por versão do PostgreSQL. Os nomes de verificação exigidos hoje (`pr-checks`, `quality`, `Integration (PG 16/17/18)`) são mantidos, e a versão 15 entra como verificação adicional.

## 12. Ordem de entrega

Cada etapa é um ou mais PRs em `main-go`, com testes e utilizável sozinha.

1. **Esqueleto:** remove o Python, cria módulo, CI, configuração, transportes, autenticação HTTP e `list_databases`.
2. **Conexões e validação de SQL:** pools, descoberta, sessões, política de acesso e o corpus de segurança.
3. **Execução em vários bancos e catálogo:** `list_schemas`, `list_objects`, `get_object_details`, recursos, autocompletar.
4. **`execute_sql`:** limites, paginação, `fetch_query_page` e confirmação. O limite de tamanho da resposta também precisa cobrir as ferramentas de catálogo e agir enquanto os resultados são reunidos, não só no fim: o resultado de cada banco fica na memória até o último terminar (medido: 924 MB para 20 bancos com 20.000 views cada).
5. **Saúde, consultas caras e `explain_query`:** inclui HypoPG e a troca de parâmetros por valores, com o caminho próprio do PostgreSQL 15.
6. **Análise de índices:** as duas ferramentas e os prompts.
7. **Distribuição e troca:** binários, imagem, Homebrew, README nos dois idiomas, guia de migração e a troca da seção 4.

A troca acontece quando os objetivos da seção 2 estão cobertos, a comparação com o Python não tem diferença sem justificativa e a lista de pendências está vazia.

## 13. Melhorias que entram na reescrita

Limites conhecidos do Python que não devem ser copiados:

- views materializadas não recebem sugestões de índice;
- nomes de índice podem colidir, como `"userId"` e `userid`;
- o alias de uma subconsulta pode encobrir o de fora;
- comandos que não são `SELECT` somem da análise sem aviso; passam a constar em `skipped_queries`;
- valores de amostra são lidos cortando o array nas vírgulas; o pgx lê o array de verdade;
- `explain_query` com `analyze=true` e parâmetros falha no PostgreSQL 16 ou mais novo;
- parâmetros dentro de expressões, como `lower(name) = $1`, são pulados.

O peso do espaço na escolha de índices é 0,5, como decidido no PR #88.

## 14. O que fica com quem implementa

Nomes internos, divisão de arquivos dentro dos pacotes, estrutura dos testes, forma de compilar o binário estático e ordem dos PRs dentro de cada etapa.
