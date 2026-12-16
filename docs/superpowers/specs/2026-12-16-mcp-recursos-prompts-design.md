# Catálogo como resources, prompts de investigação e dicas de cache

Terceiro projeto da sequência "contrato → cobertura do PostgreSQL → recursos do MCP 2.x". Este documento cobre só a parte de leitura. Confirmação antes de escrita (`ctx.elicit`) e progresso na análise de índices ficam para um projeto seguinte.

## Intenção

Hoje o pgscope só expõe ferramentas. Um cliente MCP que queira o esquema de uma tabela precisa que o modelo decida chamar `get_object_details`; o usuário não consegue anexar "a tabela `orders`" ao contexto, nem começar uma investigação por um atalho. O protocolo tem três mecanismos para isso e o SDK instalado (`mcp` 2.3.0) já os implementa:

- **resources**: dados que o usuário ou o cliente anexam ao contexto por URI;
- **prompts**: roteiros que o usuário dispara (em vários clientes, como comando de barra);
- **dicas de cache** (revisão 2026-07-28 do protocolo): por quanto tempo o cliente pode reutilizar listas e leituras.

O objetivo é o pgscope usar os três onde eles servem, sem mudar nada do que já existe.

## Objetivos

1. O catálogo (bancos, schemas, objetos, detalhes de um objeto) pode ser lido como resource.
2. Os parâmetros das URIs têm autocompletar.
3. Três prompts de investigação que encadeiam as ferramentas existentes.
4. Listas e leituras carregam dicas de cache.

## Fora de escopo

- Confirmação antes de SQL destrutivo e progresso em operações longas (projeto seguinte).
- Assinaturas de mudança de resource (`resources/subscribe`, `subscriptions/listen`): o catálogo muda pouco e o servidor não sabe quando mudou sem ficar consultando o banco.
- Esquema de saída para as outras ferramentas.
- Resources para extensões, saúde do banco ou consultas mais lentas.

## O que tornaria isto um fracasso

- Um resource ler um banco que as ferramentas não deixariam ler. Os filtros de banco e o modo restrito valem igual.
- Um resource devolver linhas de tabelas. Só metadados de catálogo.
- Qualquer ferramenta existente mudar de nome, descrição, entrada ou saída.
- Uma mensagem de erro de resource vazar texto que `to_public_error` esconderia numa ferramenta.

## Abordagens consideradas

1. **Leitura primeiro (escolhida pelo dono).** Resources, prompts e dicas de cache. Não altera o comportamento de nenhuma ferramenta e cabe num PR.
2. **Interação primeiro.** Confirmação de escrita e progresso. Mais valor de segurança, mas muda `execute_sql` e exige alternativa para clientes sem suporte a confirmação.
3. **Tudo junto.** Mistura mudança sem risco com mudança de comportamento em escrita num PR grande.

A 1 foi escolhida; a 2 vem depois, em PR próprio.

## Desenho

### Resources

Todos devolvem JSON (`application/json`) e reutilizam `DatabaseInspectionService` e o mesmo `get_sql_driver` das ferramentas. Nenhuma consulta SQL nova.

| URI | Conteúdo | Mesma fonte que |
|---|---|---|
| `pgscope://databases` | bancos disponíveis | `list_databases` (sem `refresh`) |
| `pgscope://{database}/schemas` | schemas do banco | `list_schemas` |
| `pgscope://{database}/{schema}/{object_type}` | objetos do tipo no schema | `list_objects` |
| `pgscope://{database}/{schema}/{object_type}/{name}` | colunas, restrições e índices | `get_object_details` |

- `object_type` aceita `table`, `view` e `sequence`. Outro valor é erro; o serviço também aceita `extension`, então a recusa é feita na camada de resource.
- Um parâmetro vazio (por exemplo, `pgscope://db/public/table/`) é erro.
- Um objeto inexistente devolve o mesmo que a ferramenta (listas vazias ou `{}`), não um erro.
- O primeiro é um resource fixo (aparece em `resources/list`); os outros três são modelos (aparecem em `resources/templates/list`).
- `database` é sempre explícito na URI. No modo de banco único, o nome válido é o que `list_databases` devolve.
- **Limite aceito (decisão minha):** no modo de banco único com `DATABASE_URI` sem nome de banco, `list_databases` devolve `name: null` e as ferramentas já recusam qualquer nome explícito. Nesse caso os três modelos não podem ser lidos; o README diz que eles exigem o nome do banco na URI de conexão. Resolver o nome com `current_database()` mudaria a saída de `list_databases`, o que este projeto proíbe.
- Erros: o corpo de cada resource captura qualquer exceção, chama `log_public_error` e levanta `MCPError` com a mensagem pública e `data={"code", "retryable"}` de `to_public_error`. Sem isso o SDK registraria o texto original da exceção no log e devolveria uma mensagem genérica.
- A verificação de segurança padrão do SDK para parâmetros de modelo (`ResourceSecurity`) fica ligada. Ela recusa alguns identificadores legais e raros (nome começando com `/` ou `\`, nome no formato `x:...`, `..`); o README registra isso. Os valores vão para o SQL como parâmetros, como já acontece nas ferramentas.
- O nome do banco fica na posição de "host" da URI. Um cliente que normalize o host para minúsculas quebraria bancos com maiúsculas no nome; o README registra isso.
- `pgscope://databases` não pode receber `Context` (o SDK recusa em resource fixo) e usa uma função auxiliar nova, extraída do corpo de `list_databases`, que devolve as linhas; a ferramenta passa a chamá-la, com a mesma saída.

### Autocompletar

Um único manipulador `@mcp.completion()` (o SDK só aceita um por servidor), que atende os modelos acima e o argumento `database` dos prompts:

- `database`: nomes de `registry.list_databases()` (não abre pool, mas pode refazer a descoberta e falhar); no modo de banco único, o único nome.
- `schema`: schemas do banco já escolhido.
- `name`: objetos do schema e tipo já escolhidos.
- `object_type`: os três valores fixos.

Filtra por prefixo, sem diferenciar maiúsculas, e devolve no máximo 100 valores, com `has_more` quando cortar. Se faltar um parâmetro anterior ou a consulta falhar, devolve lista vazia; autocompletar nunca gera erro para o cliente, então o manipulador captura toda exceção. `schema` e `name` consultam o banco a cada tecla; isso é aceito.

### Prompts

Três, todos devolvendo uma mensagem de usuário em inglês (como as descrições das ferramentas). Não consultam o banco; só montam o roteiro com os argumentos.

| Nome | Argumentos | Roteiro |
|---|---|---|
| `health_review` | `database` (opcional) | `analyze_db_health` com `all`; tratar os achados do mais grave para o menos grave, sem citar nomes de estado; dizer o que não pôde ser verificado e por quê |
| `diagnose_slow_database` | `database` (opcional) | `get_top_queries`, `explain_query` nas piores, `analyze_db_health` (`connection`, `buffer`, `vacuum`, `locks`), `analyze_workload_indexes` |
| `tune_query` | `sql` (obrigatório), `database` (opcional) | `explain_query`, `analyze_query_indexes`, `get_object_details` das tabelas envolvidas; propor mudança e reexplicar |

Os roteiros citam só nomes de ferramentas e de `health_type` que existem no `main` (o estado `critical` só existe depois do PR #70, por isso não é citado). Todo nome citado vai entre crases, e um teste extrai esses nomes e confere contra as ferramentas registradas e o enum `HealthType`.

Cada roteiro manda seguir adiante quando `pg_stat_statements` ou `hypopg` não estiver instalado, e passar `database=` só quando o argumento foi dado.

### Dicas de cache

Passadas no construtor, `MCPServer("pgscope", cache_hints=...)`:

| Método | TTL | Escopo |
|---|---|---|
| `tools/list`, `prompts/list`, `resources/list`, `resources/templates/list` | 5 min | `public` |
| `resources/read` | 60 s | `private` |

As listas são iguais para qualquer chamador e só mudam ao reiniciar o servidor. As leituras dependem das credenciais do banco, por isso `private`. `server/discover` fica sem dica.

Clientes em revisões antigas do protocolo não recebem esses campos; isso é esperado.

### Onde fica o código

Um módulo novo, `src/pgscope/mcp_catalog.py`, com uma função que registra resources, autocompletar e prompts num `MCPServer`, chamada por `server.py`. `server.py` já tem 800 linhas; o módulo novo não importa dele, para não criar importação circular. Como `registry`, `database_config` e `get_sql_driver` são globais definidos em `main()` e substituídos nos testes, a função recebe **funções** que os resolvem na hora da chamada (por exemplo `inspection=lambda: database_inspection_service()`), nunca os valores.

### Documentação

READMEs ganham uma seção curta com as URIs e os prompts.

## Testes

- Unidade: cada resource devolve, em JSON, o valor que `DatabaseInspectionService` devolve (as ferramentas de schema e objeto respondem com `str()` do objeto Python, não JSON, então a comparação não é com o texto da ferramenta); `object_type` inválido falha com mensagem pública; autocompletar filtra, corta em 100 e devolve vazio em falha; cada prompt cita só nomes existentes.
- Transporte (junto de `tests/integration/test_mcp_result_wire.py`): `resources/list`, `resources/templates/list`, `resources/read` de uma tabela real, `prompts/list`, `prompts/get`, `completion/complete`, e presença de `ttlMs`/`cacheScope`. O `Client` dos testes já negocia 2026-07-28; com `mode="legacy"` os campos ficam ausentes. O cliente do SDK respeita as dicas, então testes que releem a mesma URI usam `cache_mode="bypass"`.
- Um banco bloqueado pelos filtros não pode ser lido por resource.
- A lista de ferramentas e seus esquemas não mudam: um JSON de referência gerado no commit base (`22cfb7d`) é versionado e comparado.
- Os dois READMEs mudam juntos (`test_english_portuguese_parity`).

## Deixado para quem implementa

- Nomes internos, forma exata dos textos dos prompts e títulos legíveis de cada resource.
- Como montar o cliente de teste na revisão nova do protocolo, seguindo o que os testes de transporte já fazem.
