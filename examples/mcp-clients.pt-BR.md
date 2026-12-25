# Exemplos de Configuração de Clientes MCP

> [English](mcp-clients.md) | **Português (Brasil)**

Este guia fornece trechos de configuração testados e seguros para conectar diversos clientes LLM ao **pgscope**.

> **Nota de Segurança:** Todas as strings de conexão abaixo usam expansão de variáveis de ambiente (`${DATABASE_URI}`). Nunca coloque senhas de banco de dados em texto puro diretamente nos arquivos de configuração do cliente.

> **Instalação:** o `pgscope` abaixo é o binário de qualquer uma das [formas de instalar](../README.pt-BR.md#installation) (Homebrew, mise, tarball do release ou `go install`, que pede o caminho completo, como `/Users/you/go/bin/pgscope`). Os clientes precisam falar a revisão `2026-07-28` do protocolo MCP.

---

## 1. Claude Desktop (`claude_desktop_config.json`)

```json
{
  "mcpServers": {
    "postgres": {
      "command": "pgscope",
      "env": {
        "DATABASE_URI": "postgresql://${DB_USER}:${DB_PASSWORD}@${DB_HOST}:${DB_PORT}/${DB_NAME}",
        "DATABASE_AUTO_DISCOVER": "true",
        "DATABASE_QUERY_GUARDRAILS_ENABLED": "true"
      }
    }
  }
}
```

---

## 2. Claude Code (`config.json`)

```json
{
  "mcpServers": {
    "postgres": {
      "command": "pgscope",
      "env": {
        "DATABASE_URI": "postgresql://${DB_USER}:${DB_PASSWORD}@127.0.0.1:5432/app_development",
        "DATABASE_QUERY_GUARDRAILS_ENABLED": "true"
      }
    }
  }
}
```

---

## 3. Cursor IDE (`.cursor/mcp.json`)

```json
{
  "mcpServers": {
    "postgres-local": {
      "command": "docker",
      "args": [
        "run",
        "-i",
        "--rm",
        "-e", "DATABASE_URI",
        "-e", "DATABASE_QUERY_GUARDRAILS_ENABLED=true",
        "ghcr.io/diaszano/pgscope:latest"
      ],
      "env": {
        "DATABASE_URI": "postgresql://${DB_USER}:${DB_PASSWORD}@host.docker.internal:5432/${DB_NAME}"
      }
    }
  }
}
```

---

## 4. OpenCode / Codex CLI

```json
{
  "mcp": {
    "servers": {
      "postgres": {
        "type": "stdio",
        "command": "pgscope",
        "env": {
          "DATABASE_URI": "${DATABASE_URI}",
          "DATABASE_AUTO_DISCOVER": "true",
          "DATABASE_PAGINATION_ENABLED": "true"
        }
      }
    }
  }
}
```
