# Contrato estruturado para os diagnósticos de saúde

Data: 16 de dezembro de 2026. Base: pgscope em `06cff68` (`mcp` 2.3.0, Python 3.14).

Este é o primeiro de três projetos em sequência. Os outros dois (cobertura de visões do PostgreSQL; resources, prompts, progresso e elicitation do MCP) terão desenho próprio e dependem deste.

## Intenção

Hoje `analyze_db_health` devolve um texto corrido. Cada cálculo em `src/pgscope/database_health/` retorna `str`, `DatabaseHealthTool.health` concatena as strings e o resultado chega ao cliente só como bloco de texto em `content`: no `mcp` 2.x a ferramenta não publica `outputSchema` nem `structuredContent` em caso de sucesso. O modelo que consome a ferramenta precisa reinterpretar frases como "High connection usage: 91/95 clients (95.8%)" para saber o que está errado e quanto.

O dono do projeto quer o pgscope mais integrado ao PostgreSQL e ao formato MCP 2.x, com respostas mais certeiras. O passo que destrava os dois é fazer cada diagnóstico devolver dados tipados, com o texto atual passando a ser apenas a renderização desses dados.

## Objetivos

- Cada verificação de saúde produz um achado tipado com identificador, escopo, estado, números medidos e objetos afetados.
- `analyze_db_health` publica esses achados em `structuredContent`, com `outputSchema` declarado em `tools/list`.
- O texto que o cliente recebe em `content` continua igual, byte a byte.
- As verificações novas do projeto 2 passam a ser escritas direto nesse contrato.

## Fora de escopo

- Verificações novas ou visões novas do PostgreSQL (projeto 2).
- Resources, prompts, progresso, elicitation, dicas de cache (projeto 3).
- `get_top_queries`, `explain_query` e as ferramentas de índice. Ficam em texto por enquanto.
- Mudar limiares, textos ou a regra de propagação de erros definida na revisão de 2 de dezembro (falha operacional de uma verificação continua falhando a chamada inteira).
- Campo de recomendação por achado. O resumo em texto já carrega a orientação que existe hoje.

## O que tornaria isto um fracasso

- Texto e dados calculados por caminhos separados, podendo divergir. O texto precisa ser derivado do achado.
- Um cliente atual quebrar porque o texto em `content` mudou.
- Números no achado em formato de exibição (`"95.8%"`, `"1.2 GB"`) em vez de valores numéricos.

## Restrições

- Matriz PostgreSQL existente: 12, 15, 16, 17 e 18.
- O caminho de erro (`format_error_response`, que acrescenta `result` ao payload de erro) não muda.
- Hoje nada limita o tamanho da resposta de saúde; `max_result_bytes` vale só para `execute_sql` e paginação. Este projeto não cria um orçamento novo, mas não pode dobrar listas sem limite (ver `items`).
- Reutilizar o que já está instalado (`attrs`, pydantic via `mcp`). Nenhuma dependência nova.

## Abordagens consideradas

1. **Contrato primeiro (escolhida).** Converter os cálculos existentes para achados tipados e só depois acrescentar verificações e recursos de protocolo. Custa mexer nos oito módulos de saúde antes de entregar algo novo, mas todo o trabalho seguinte nasce estruturado.
2. **PostgreSQL primeiro.** Acrescentar as visões que faltam no formato de texto atual. Entrega rápido e aumenta o volume de texto a converter depois.
3. **Protocolo primeiro.** Resources, prompts e progresso sem tocar nos diagnósticos. Visível no cliente, sem ganho na qualidade das respostas.

O dono do projeto escolheu a 1 em 16/12/2026.

## Desenho

As decisões abaixo são propostas deste documento, não pedidos do dono do projeto.

### O achado

Um tipo `HealthFinding` em `src/pgscope/database_health/`:

| Campo | Tipo | Conteúdo |
|---|---|---|
| `check` | str | Identificador estável, `<tipo>.<verificação>`: `index.invalid`, `index.duplicate`, `index.bloat`, `index.unused`, `connection.usage`, `vacuum.wraparound`, `sequence.capacity`, `replication.status`, `buffer.index_hit_rate`, `buffer.table_hit_rate`, `locks.blocking`, `constraint.invalid` |
| `health_type` | `HealthType` | Tipo que o usuário pediu |
| `scope` | `"database"` ou `"instance"` | Substitui os prefixos `[database-scoped: x]` / `[instance-wide]` |
| `status` | `"ok"`, `"warning"` ou `"unavailable"` | `unavailable` cobre o que hoje vira frase de "indisponível": privilégio insuficiente, versão sem o recurso |
| `summary` | str | Exatamente a string que o método devolve hoje |
| `metrics` | dict de escalares | Valores numéricos crus e o limiar aplicado, por exemplo `{"clients": 91, "capacity": 95, "percent": 95.8, "idle_in_transaction": 2, "threshold_percent": 90}` |
| `items` | lista de dicts | Objetos afetados, por exemplo `{"waiting_pid": 1, "blocking_pid": 2, "wait_seconds": 3.4}` ou `{"schema": "public", "index": "idx_a", "duplicate_of": "idx_b"}` |
| `truncated` | bool | Verdadeiro quando `items` foi cortada |

`items` leva no máximo 100 entradas por achado; acima disso corta e marca `truncated`. O corte vale só para `items`: o `summary` continua com o texto completo de hoje. Em locks, o limite de 20 pares já existente continua.

`status` fica em três valores porque hoje cada verificação só distingue saudável de problemático. `critical` entra no projeto 2, junto com os limiares que o justifiquem; acrescentar um valor ao enum é compatível.

Regra geral de `status`: ele reflete apenas julgamentos que o código já faz hoje, sem limiar novo. Casos em que o código atual não separa saudável de problemático:

- **Replicação.** `warning` quando existe slot inativo (o código já os separa em `inactive_slots`); caso contrário `ok`. Lag não gera `warning` neste projeto, porque não há limiar definido.
- **Replicação sem privilégio.** Onde `InsufficientPrivilege` é engolido e vira "No active replicas connected.", o achado sai `unavailable`. Um slot inativo visível continua valendo `warning`, mesmo com privilégio limitado. O `summary` não muda.
- **Buffer sem estatísticas.** "No index cache statistics available." (e o equivalente de tabelas) sai `unavailable`.
- **Sequences.** `warning` se alguma sequence passou do limiar; senão `unavailable` se alguma teve o valor ilegível; senão `ok`.
- **Índices pouco usados.** O estado vem da lista já filtrada: se só sobraram chaves primárias, `ok` com `items` vazio, mesmo que o texto atual imprima o cabeçalho.

### Os cálculos

Cada método público de verificação passa de `-> str` para `-> HealthFinding`, sem manter um método paralelo que devolva `str`. Os testes que hoje comparam o retorno direto (`result == "..."`, `isinstance(result, str)`, mocks com `return_value="r"` em `tests/unit/test_multidb_server.py`) são atualizados para ler `.summary` ou o texto renderizado; as frases esperadas não mudam. A lógica de consulta e os limiares não mudam. Onde o método hoje monta a frase a partir de variáveis locais, essas variáveis vão para `metrics`/`items` e a frase vai para `summary`.

`DatabaseHealthTool.health` passa a montar um `HealthReport` com `database`, `status` (o pior entre os achados, `warning` acima de `unavailable` acima de `ok`) e `findings`. A ordem das verificações é a atual.

A renderização de texto é uma função única sobre o relatório, que reproduz o formato de hoje: `"<rótulo>: <prefixo de escopo> <summary>\n"` por achado. Os rótulos ("Invalid index check", "Buffer health for indexes"...) ficam numa tabela indexada por `check`.

### O limite MCP

`analyze_db_health` devolve um resultado com:

- `content`: o texto renderizado, como hoje;
- `structuredContent`: `{"database": ..., "status": ..., "findings": [...]}`.

O `outputSchema` da ferramenta descreve esses três campos. O texto não é repetido dentro do conteúdo estruturado. Erros continuam passando por `format_exception_response` sem alteração.

Correção pequena incluída: a descrição da ferramenta e a tabela dos READMEs não listam `locks`. A lista de tipos passa a ser derivada de `HealthType`.

### Testes

- Por cálculo, um teste unitário que fixa `status`, `metrics` e `items` para um caso saudável e um problemático.
- Um teste que renderiza o relatório e compara com o texto atual para os casos já cobertos em `tests/unit/database_health/`. As frases esperadas nas asserções existentes continuam as mesmas; muda só de onde o teste as lê.
- Em `tests/integration/test_mcp_result_wire.py`, uma chamada real que confere `content`, `structuredContent.findings`, e o `outputSchema` em `tools/list`.

## Deixado para quem implementar

- `attrs` ou modelo pydantic para `HealthFinding`/`HealthReport`: seguir o que gerar o `outputSchema` com menos código no `MCPServer` 2.3. Verificar no transporte real como o servidor trata um retorno que traz `content` próprio e conteúdo estruturado tipado ao mesmo tempo; o comentário em `server.py` sobre manter a anotação de lista para o schema de saída indica que isso tem uma pegadinha.
- Nomes exatos das chaves de `metrics` e `items` por verificação, desde que numéricos e estáveis.
- Se `HealthInspectionService.check_health` devolve o relatório ou o resultado já formatado.
- Divisão em commits. Sugestão: tipo e renderização primeiro, depois um commit por módulo de cálculo, por fim o limite MCP.
