> **Note:** this branch (`main-go`) is the Go version under development. The published version is on [`main`](https://github.com/Diaszano/pgscope/tree/main).

<div align="center">

[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![CI](https://github.com/Diaszano/pgscope/actions/workflows/ci.yml/badge.svg)](https://github.com/Diaszano/pgscope/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/Diaszano/pgscope)](https://github.com/Diaszano/pgscope/releases)
[![Based on postgres-mcp](https://img.shields.io/badge/based%20on-crystaldba%2Fpostgres--mcp-lightgrey)](https://github.com/crystaldba/postgres-mcp)

<h3>A Postgres MCP server with index tuning, explain plans, health checks, and safe sql execution.</h3>

<div class="toc">
  <a href="#overview">Overview</a> •
  <a href="#quick-start">Quick Start</a> •
  <a href="#technical-notes">Technical Notes</a> •
  <a href="#mcp-server-api">MCP API</a> •
  <a href="#related-projects">Related Projects</a> •
  <a href="#frequently-asked-questions">FAQ</a>
</div>

</div>

> **English** | [Português (Brasil)](README.pt-BR.md)

## Overview

**pgscope** is an open source Model Context Protocol (MCP) server built to support you and your AI agents throughout the **entire development process**—from initial coding, through testing and deployment, and to production tuning and maintenance.

> [!NOTE]
> pgscope started as a fork of [crystaldba/postgres-mcp](https://github.com/crystaldba/postgres-mcp) (MIT), created by [Crystal DBA](https://www.crystaldba.ai), and is now an independent project maintained by [Diaszano](https://github.com/Diaszano). It keeps the original's core tools and adds multi-database discovery, query guardrails, query pagination, and authenticated HTTP transports. Releases, issues, and support for pgscope live in this repository, not upstream. See [NOTICE.md](NOTICE.md) for the full attribution.

pgscope does much more than wrap a database connection.

Features include:

- **🔍 Database Health** - analyze index health, connection utilization, buffer cache, vacuum health, sequence limits, replication lag, and more.
- **⚡ Index Tuning** - explore thousands of possible indexes to find the best solution for your workload, using industrial-strength algorithms.
- **📈 Query Plans** - validate and optimize performance by reviewing EXPLAIN plans and simulating the impact of hypothetical indexes.
- **🧠 Schema Intelligence** - context-aware SQL generation based on detailed understanding of the database schema.
- **🛡️ Safe SQL Execution** - configurable access control, including support for read-only mode and safe SQL parsing, making it usable for both development and production.

pgscope supports both the [Standard Input/Output (stdio)](https://modelcontextprotocol.io/docs/concepts/transports#standard-input%2Foutput-stdio) and [Streamable HTTP](#streamable-http-transport) transports, for flexibility in different environments. It is a single binary, written in Go.

For the original project and its background, see [crystaldba/postgres-mcp](https://github.com/crystaldba/postgres-mcp).

## Quick Start

### Prerequisites

Before getting started, ensure you have:
1. Access credentials for your database. You can confirm they are valid by using `psql` or a GUI tool such as [pgAdmin](https://www.pgadmin.org/).
2. A machine that runs one of the install methods below. The binaries run on macOS 13 or newer and on Linux, on amd64 and arm64. Windows users can use the Docker image.
3. An MCP client that speaks protocol revision `2026-07-28`; see [older MCP clients](#older-mcp-clients).


### Installation

> [!IMPORTANT]
> The Go version is published starting with release **0.13.0**. Until that release exists, the Homebrew, Docker, binary and mise commands below install the Python version 0.12.3, and `go install ...@latest` fails. To try the Go version before 0.13.0, run `GOPRIVATE=github.com/Diaszano/pgscope go install github.com/Diaszano/pgscope/cmd/pgscope@main-go` (`GOPRIVATE` fetches straight from GitHub: the Go checksum database has no entry for the Python tag 0.12.3, and the build stops without it) or [build from source](#pgscope-development).

| Method | Command or source |
|--------|-------------------|
| Homebrew (macOS and Linux) | `brew install --cask diaszano/tap/pgscope` |
| Docker | `docker pull ghcr.io/diaszano/pgscope:latest` |
| Binary | `pgscope_<version>_<darwin\|linux>_<amd64\|arm64>.tar.gz` from [Releases](https://github.com/Diaszano/pgscope/releases) |
| mise | `mise use -g github:Diaszano/pgscope` |
| Go | `go install github.com/Diaszano/pgscope/cmd/pgscope@latest` |

Check the installation with `pgscope --version`, or `docker run --rm ghcr.io/diaszano/pgscope:latest --version`.

**Binary.** Each tarball holds only the `pgscope` executable, and has a `.sha256` file next to it. For example, for Linux on amd64 (from release 0.13.0):

```bash
VERSION=0.13.0
FILE=pgscope_${VERSION}_linux_amd64.tar.gz
curl -fsSLO "https://github.com/Diaszano/pgscope/releases/download/v${VERSION}/${FILE}"
curl -fsSLO "https://github.com/Diaszano/pgscope/releases/download/v${VERSION}/${FILE}.sha256"
sha256sum -c "${FILE}.sha256"   # on macOS: shasum -a 256 -c "${FILE}.sha256"
tar -xzf "${FILE}"
sudo install pgscope /usr/local/bin/
```

The Linux binaries are static and resolve host names with Go's own resolver: `/etc/hosts` and DNS, without NSS or mDNS. The macOS binaries are not signed or notarized, as before: Gatekeeper may block them outside a terminal.

**Go.** `go install` compiles the PostgreSQL parser, which is C code: it needs a C compiler (Xcode Command Line Tools on macOS, `gcc` on Linux) and `CGO_ENABLED=1`, the default when a compiler is found. Without one, the build stops with an error that names `pgscope_requires_cgo_set_CGO_ENABLED_1_and_install_a_C_compiler`. The binary goes to `$(go env GOPATH)/bin`, or to `GOBIN` when it is set.


### Configure Your AI Assistant

We provide full instructions for configuring pgscope with Claude Desktop.
Many MCP clients have similar configuration files, you can adapt these steps to work with the client of your choice.

#### Claude Desktop Configuration

You will need to edit the Claude Desktop configuration file to add pgscope.
The location of this file depends on your operating system:
- MacOS: `~/Library/Application Support/Claude/claude_desktop_config.json`
- Windows: `%APPDATA%/Claude/claude_desktop_config.json`

You can also use `Settings` menu item in Claude Desktop to locate the configuration file.

You will now edit the `mcpServers` section of the configuration file.

##### If you installed the binary (Homebrew, mise or a release tarball)

```json
{
  "mcpServers": {
    "postgres": {
      "command": "pgscope",
      "args": [
        "--access-mode=unrestricted"
      ],
      "env": {
        "DATABASE_URI": "postgresql://username:password@localhost:5432/dbname"
      }
    }
  }
}
```

If the client does not find `pgscope` on its `PATH`, put the full path in `command`; `command -v pgscope` prints it.

##### If you installed with `go install`

The same configuration, with the full path of the binary, because clients usually do not have `$(go env GOPATH)/bin` on their `PATH`:

```json
{
  "mcpServers": {
    "postgres": {
      "command": "/Users/you/go/bin/pgscope",
      "args": [
        "--access-mode=unrestricted"
      ],
      "env": {
        "DATABASE_URI": "postgresql://username:password@localhost:5432/dbname"
      }
    }
  }
}
```

##### If you are using Docker

```json
{
  "mcpServers": {
    "postgres": {
      "command": "docker",
      "args": [
        "run",
        "-i",
        "--rm",
        "-e",
        "DATABASE_URI",
        "-e",
        "DATABASE_DOCKER_REMAP_LOCALHOST",
        "ghcr.io/diaszano/pgscope:latest",
        "--access-mode=unrestricted"
      ],
      "env": {
        "DATABASE_URI": "postgresql://username:password@localhost:5432/dbname",
        "DATABASE_DOCKER_REMAP_LOCALHOST": "true"
      }
    }
  }
}
```

Inside a container, `localhost` is the container itself. With `DATABASE_DOCKER_REMAP_LOCALHOST=true`, pgscope replaces the host `localhost` of a `postgres://` or `postgresql://` URI with `host.docker.internal` when that name resolves (Docker Desktop, or `--add-host=host.docker.internal:host-gateway` on Linux), and with `172.17.0.1` otherwise, without checking that the address answers. User, password, port and parameters stay as written. The variable is off by default, accepts only `true` or `false`, and also works outside Docker.

The image runs `/usr/local/bin/pgscope` as user 65532 on a distroless base, without a shell.


##### Connection URI

Replace `postgresql://...` with your [Postgres database connection URI](https://www.postgresql.org/docs/current/libpq-connect.html#LIBPQ-CONNSTRING-URIS).


##### Access Mode

pgscope supports multiple *access modes* to give you control over the operations that the AI agent can perform on the database:
- **Unrestricted Mode**: Allows full read/write access to modify data and schema when query guardrails are disabled. It is suitable for development environments.
- **Restricted Mode**: Limits operations to read-only transactions, validates SQL, and limits execution time. With query guardrails disabled, `execute_sql` accepts `SELECT`, `EXPLAIN` (without `ANALYZE`), and `SHOW`; standalone `ANALYZE` and `VACUUM` are rejected. Enabling query guardrails further limits `execute_sql` to one safe read-only row-producing query in either access mode; see the migration note below.

In unrestricted mode with query guardrails disabled, these statements, and only these, run outside a transaction, because PostgreSQL refuses them inside one: `VACUUM`, `CREATE INDEX CONCURRENTLY`, `DROP INDEX CONCURRENTLY`, `REINDEX` with `CONCURRENTLY` or on a schema, system or database, `CREATE`/`DROP DATABASE`, `CREATE`/`DROP TABLESPACE` and `ALTER SYSTEM`. Send each one alone: combined with other statements in the same `execute_sql` call, it fails.

To use restricted mode, replace `--access-mode=unrestricted` with `--access-mode=restricted` in the configuration examples above.


#### Other MCP Clients

Many MCP clients have similar configuration files to Claude Desktop, and you can adapt the examples above to work with the client of your choice.

- If you are using Cursor, you can use navigate from the `Command Palette` to `Cursor Settings`, then open the `MCP` tab to access the configuration file.
- If you are using Windsurf, you can navigate to from the `Command Palette` to `Open Windsurf Settings Page` to access the configuration file.
- If you are using Goose run `goose configure`, then select `Add Extension`.
- If you are using Qodo Gen, open the Chat panel, click `Connect more tools`, click `+ Add new MCP`, then add the new configuration.

#### Older MCP Clients

pgscope speaks only MCP protocol revision `2026-07-28`, over stdio and HTTP. A client that starts with the older `initialize` handshake gets an error that lists the supported revision, and no tool runs. Until your client supports `2026-07-28`, keep the Python version 0.12.x: the image `ghcr.io/diaszano/pgscope:0.12.3`, or the 0.12.3 tarballs from [its release](https://github.com/Diaszano/pgscope/releases/tag/v0.12.3).

## Streamable HTTP Transport

pgscope supports the [Streamable HTTP transport](https://modelcontextprotocol.io/specification/2025-06-18/basic/transports#streamable-http), which allows multiple MCP clients to share one server, possibly a remote server.
Start the server with `--transport=streamable-http`. It listens on `localhost:8000` (`--streamable-http-host`, `--streamable-http-port`) and serves MCP at `/mcp`. The server keeps no session: each request stands alone.

For a local client, run the server on the same host:

```bash
DATABASE_URI='postgresql://username:password@localhost:5432/dbname' \
  pgscope --access-mode=restricted --transport=streamable-http
```

Then point your MCP client at the server. For example, in Cursor's `mcp.json`:

```json
{
    "mcpServers": {
        "postgres": {
            "url": "http://localhost:8000/mcp"
        }
    }
}
```

**In Docker**, the server must listen on the container's own interfaces, which is a non-loopback bind and therefore requires the [authentication variables](#authenticated-http-deployment). Publish the port only to the host's loopback, or to your proxy:

```bash
docker run --rm -p 127.0.0.1:8000:8000 \
  -e DATABASE_URI -e MCP_HTTP_AUTH_TOKEN -e MCP_HTTP_ALLOWED_HOSTS -e MCP_HTTP_ALLOWED_ORIGINS \
  ghcr.io/diaszano/pgscope:latest \
  --access-mode=restricted --transport=streamable-http --streamable-http-host=0.0.0.0
```

With `MCP_HTTP_ALLOWED_HOSTS='localhost:8000'`, a client on the host connects to `http://localhost:8000/mcp` and sends `Authorization: Bearer <secret>`. Unlike the old entrypoint script, the image adds no host option by itself.

## Authenticated HTTP deployment

Streamable HTTP binds to `localhost` by default. Non-loopback binds, including `0.0.0.0`, `::`, private IPs and hostnames other than `localhost`, fail before database connections or HTTP startup unless all three variables below are valid. Stdio ignores HTTP settings and requires no HTTP credentials.

| Variable | Required value for authenticated HTTP |
| --- | --- |
| `MCP_HTTP_AUTH_TOKEN` | A randomly generated bearer secret of at least 32 printable ASCII characters, without spaces. Keep it out of command arguments and source control. |
| `MCP_HTTP_ALLOWED_HOSTS` | Comma-separated exact Host headers, including ports when clients send them, such as `mcp.example.com` or `mcp.example.com:8443`. Wildcards and URLs are rejected. |
| `MCP_HTTP_ALLOWED_ORIGINS` | Comma-separated exact HTTPS origins, such as `https://client.example.com`. Paths, credentials and wildcards are rejected. |

Configure the secret through your service's secret store or environment, then run behind a TLS-terminating HTTPS proxy:

```bash
export MCP_HTTP_ALLOWED_HOSTS='mcp.example.com'
export MCP_HTTP_ALLOWED_ORIGINS='https://client.example.com'
# MCP_HTTP_AUTH_TOKEN and DATABASE_URI are supplied securely by the service environment.
pgscope --access-mode=restricted --transport=streamable-http
```

Clients must send `Authorization: Bearer <secret>` on every HTTP request to `/mcp`. Anonymous or invalid-token requests receive 401. Authenticated requests with an unlisted Host receive 421, and those with an unlisted Origin receive 403. Native clients may omit Origin. Every holder of the shared secret is the same principal, `configured-http-client`, with the same database access. This is a pre-provisioned bearer credential, without an OAuth login or per-user authorization service. Rotate it by changing the secret and restarting the process.

The proxy must preserve Authorization, the public Host and any Origin header. Terminate TLS at the proxy, expose only its HTTPS listener, rate-limit connections and requests, and prevent direct access to the backend with loopback binding or firewall rules. Do not log Authorization headers, secrets or database payloads at the proxy. For a private container or backend bind, pass `--streamable-http-host=0.0.0.0` **with the same authentication variables** and restrict its network access to the ingress. Publishing a container port alone does not expose a process bound to the container's loopback interface.

TLS termination, proxy isolation and rate limits are deployment responsibilities; no proxy deployment is installed or verified by this repository.

## Migrating from 0.12

Version 0.13.0 replaces the Python server with a Go binary. Tool names, arguments, `DATABASE_*` and `MCP_HTTP_*` variables keep their meaning, with these exceptions:

- **Installation.** There is no Python package: `uvx`, `pipx` and `uv` no longer install or run pgscope. Use one of the [five install methods](#installation) and change the client's `command` to `pgscope` or to the Docker image.
- **Protocol.** Only MCP revision `2026-07-28` is accepted. Clients that use the older handshake stay on [0.12.x](#older-mcp-clients).
- **SSE removed.** `--transport=sse`, `--sse-host` and `--sse-port` stop the server at startup with a message that points to `streamable-http`, served at `/mcp`.
- **Renamed variable.** `PGSCOPE_INCLUDE_LANGFUSE_TRACE` is now `PGSCOPE_INCLUDE_TRACE`; the old name is ignored. The trace comes in `_trace`, not `_langfuse_trace`.
- **Responses.** Every tool that takes a database answers with a JSON envelope, in `structuredContent` and as text: `{"results": [{"database": "app", "ok": true, "data": {...}}]}`, or `"ok": false` with `"error": {"code", "message", "retryable"}` for that database. `list_databases` and `fetch_query_page` answer without the envelope. Numbers are numbers (costs, sizes in bytes), not formatted text, and the health check returns only the structured report.
- **Several databases.** With `DATABASE_AUTO_DISCOVER=true`, tools also accept `databases`, a list of up to 100 names, instead of `database`.
- **New error codes.** `EXTENSION_NOT_INSTALLED` (missing `pg_stat_statements` or `hypopg`; before, a success with an error text), `OBJECT_NOT_FOUND` (an object that does not exist or is not visible; before, empty lists) and `STATISTICS_MISSING` (a database never analyzed).
- **Docker image.** The executable is `/usr/local/bin/pgscope`, run as user 65532, with no shell, `ping` or Python: overriding `--entrypoint` or running commands inside the container no longer works. `DATABASE_DOCKER_REMAP_LOCALHOST=true` now picks `host.docker.internal` when the name resolves and `172.17.0.1` otherwise, without checking that it answers; the old script used `ping` and left the host unchanged when neither answered.
- **Binaries.** macOS 13 or newer. Linux binaries are static and resolve names without NSS or mDNS.

The full list of intentional differences, with the reason for each, is in [section 11 of the design](docs/superpowers/specs/2026-12-23-pgscope-go-design.md#diferenças-intencionais-em-relação-ao-python) (in Portuguese).

## Multiple Databases (Optional)

By default pgscope talks to the single database named in `DATABASE_URI`, exactly as before.
Set `DATABASE_AUTO_DISCOVER=true` to let the agent discover and choose among the databases of the same PostgreSQL instance.
Every tool accepts an optional `database` argument; when it is omitted the default database is used, never the one used by a previous call.

### Legacy mode (default)

```bash
DATABASE_URI='postgresql://user:password@localhost:5432/app_development' pgscope
```

- One connection pool, to the database in the URI (a URI passed as a command-line argument still works).
- Default access mode stays `unrestricted`.
- `database` is accepted only when it equals the URI database; any other name is rejected with an error (no discovery, no fallback).
- `list_databases` returns only that database. If the URI has no database name, `name` is `null`.
- `DATABASE_ALLOWED_DATABASES`, `DATABASE_EXCLUDED_DATABASES` and discovery/pool settings below have no effect. Query guardrails apply in both legacy and discovery modes.

### Discovery mode

```bash
DATABASE_URI='postgresql://dev:password@localhost:5432/postgres'
DATABASE_AUTO_DISCOVER=true
DATABASE_DEFAULT_DATABASE=app_development
DATABASE_ALLOWED_DATABASES=app_development,app_testing,analytics
DATABASE_EXCLUDED_DATABASES=postgres

pgscope
```

| Variable | Default | Meaning |
|----------|---------|---------|
| `DATABASE_URI` | required | Bootstrap URI. It is used to query `pg_database`, and its host, port, user, password, TLS and other options are reused for every database; only `dbname` changes. |
| `DATABASE_AUTO_DISCOVER` | `false` | `true`/`false`, `1`/`0` or `yes`/`no`. Enables discovery and the `database` argument. |
| `DATABASE_DEFAULT_DATABASE` | `dbname` of `DATABASE_URI` | Database used when `database` is omitted. Required if the URI has no `dbname`. |
| `DATABASE_ALLOWED_DATABASES` | empty (all eligible) | Allowlist of exact, case-sensitive names. |
| `DATABASE_EXCLUDED_DATABASES` | empty | Denylist of exact names. It wins over the allowlist. |
| `DATABASE_DISCOVERY_TTL_SECONDS` | `60` | How long the discovered list is cached. |
| `DATABASE_MAX_POOLS` | `4` | Maximum number of database pools open at the same time. |
| `DATABASE_POOL_MAX_SIZE` | `2` | Maximum connections per database pool. |
| `DATABASE_POOL_IDLE_SECONDS` | `600` | Idle time after which an unused pool may be closed. |
| `DATABASE_QUERY_GUARDRAILS_ENABLED` | `false` | Enables query budgets and limits `execute_sql` to one safe read-only row-producing query in either access mode. See migration guidance below. Remote transports warn at startup while disabled. |
| `DATABASE_QUERY_DEFAULT_MAX_ROWS` | `200` | Default maximum rows returned by one query. |
| `DATABASE_QUERY_HARD_MAX_ROWS` | `5000` | Maximum row limit a tool call may request. |
| `DATABASE_QUERY_DEFAULT_TIMEOUT_SECONDS` | `15` | Default query timeout in seconds. |
| `DATABASE_QUERY_HARD_TIMEOUT_SECONDS` | `60` | Maximum timeout a tool call may request. |
| `DATABASE_QUERY_MAX_RESULT_BYTES` | `2097152` | Maximum UTF-8 JSON size of the MCP `CallToolResult`, including escaped text, structured output and metadata; excludes the JSON-RPC envelope and transport framing. Maximum configurable value is 64 MiB. |
| `DATABASE_QUERY_MAX_CONCURRENCY` | `4` | Maximum concurrent budgeted SQL executions; maximum configurable value is 256. |
| `DATABASE_PAGINATION_ENABLED` | `true` | Allows explicitly requested query pagination. |
| `DATABASE_PAGINATION_DEFAULT_PAGE_SIZE` | `100` | Default rows per page; cannot exceed the maximum page size. |
| `DATABASE_PAGINATION_MAX_PAGE_SIZE` | `1000` | Maximum requested page size. Pages also respect the remaining logical row budget and response byte limit. |
| `DATABASE_PAGINATION_CURSOR_TTL_SECONDS` | `300` | Cursor lifetime in seconds after each successful page. |
| `DATABASE_PAGINATION_MAX_ACTIVE_CURSORS` | `100` | Maximum stored cursors; new queries may evict the oldest unreserved cursor. |

Both list variables accept a comma-separated list (`app,testing`, spaces around names are trimmed) or, when the value starts with `[`, a JSON array of strings (`["app", "name,with,comma"]`).
Use the JSON form for names that contain commas. Names are never lower-cased or otherwise normalized.
Numeric variables must be integers of at least 1; invalid values stop the server at startup with an error that never includes the URI or password. Query guardrail settings are strict positive integers; default row and timeout values cannot exceed their hard limits. Row limits are capped at 10,000,000 and timeout limits at 3,600 seconds. Guardrails default to disabled during migration.

**Migrating `execute_sql` to query guardrails.** Before setting `DATABASE_QUERY_GUARDRAILS_ENABLED=true`, migrate callers: enabled mode accepts only one safe read-only row-producing query, including with `--access-mode=unrestricted`. Writes/DDL, multiple statements, `SHOW`, `EXPLAIN`, `SELECT INTO`, modifying CTEs, and row-locking clauses are rejected. Split read-only batches into separate calls, use `explain_query` for plans, and move writes or other unsupported statements to a separate authorized database client before enabling the flag. With the flag disabled and budget arguments omitted, `execute_sql` keeps its legacy statement behavior and result shape. Explicit pagination uses the same row, time, byte and concurrency budgets even when the guardrails flag is disabled.

**Query pagination.** Existing `execute_sql(sql, database)` calls keep `pagination="none"`. A `page_size` without an explicit mode is rejected. To page a query, call:

```python
execute_sql("SELECT id, name FROM users ORDER BY id", "app", max_rows=250, page_size=100, pagination="keyset")
fetch_query_page(cursor="<next_cursor from the previous response>", page_size=100)
```

`offset` and `keyset` support a conservative single-table SELECT with one ascending or descending, projected ordering column verified as unique and non-null. Joins, aggregates, aliases on projected columns, existing LIMIT/OFFSET, and unsupported expressions are rejected. Pagination is read-only in either access mode. `max_rows` caps the whole chain; omitted row/time limits use the query defaults. Default page size is 100, capped by the remaining rows and response bytes. Numeric pagination settings must be positive integers; the default page size cannot exceed its maximum. Invalid settings stop startup.

Pages return JSON in the text content, including `rows`, `returned_rows`, `total_returned_rows`, `max_rows`, `page_size`, `truncated`, `has_more`, `next_cursor`, and `expires_in_seconds`. Continue while `next_cursor` is present; `has_more` may be null when the byte limit prevents determining whether more rows exist. The final page has no cursor. Reaching `max_rows` ends the chain even if the table contains more rows.

Continuation accepts only the cursor and optional page size, which must remain within the configured maximum. SQL, database, mode and logical budgets cannot change. Each page rechecks database authorization and gets a fresh timeout; no database connection or transaction is held between pages. The response reports `consistency="best_effort"`: pages do not share a snapshot. Concurrent inserts or deletes can make offset pagination duplicate or skip rows. Keyset pagination requires a verified unique, non-null ordering key that remains stable throughout the chain; it avoids offset shifts but still sees later writes, and inserts before its last key are not revisited.

Cursors are opaque, bound to the principal of the authenticated HTTP credential (or to the stdio process), and stored only in the server process. Continuations have at-most-once consumption: a completed page consumes its token and issues a fresh one when needed. A failure before commit leaves the original cursor and expiry unchanged, so it can be retried while valid. If a response is lost after commit, replay fails with `CURSOR_INVALID`; restart the query if the next cursor was lost. Cursors expire after 300 seconds by default (`CURSOR_EXPIRED`) and may be evicted when capacity is reached. Restart, shutdown, eviction, a different server process or a different authenticated credential invalidates continuation (`CURSOR_INVALID`). Refreshing or rotating the bearer token also invalidates its cursors. Do not share cursors or assume portability across workers.

**What is discoverable.** A database is listed only if it is not a template, accepts connections, the role has `CONNECT` on it, and it passes the allow and deny lists.
The database in `DATABASE_URI` is only the bootstrap connection: it is not special.
It is usable by the tools only if it is also eligible, so the URI may point at `postgres` while `postgres` is excluded.
The default database must itself be eligible: if the filters exclude it, or it does not exist or is not connectable, the server fails with a configuration error instead of silently picking another database.

**Access mode.** With `DATABASE_AUTO_DISCOVER=true` and no `--access-mode`, the server runs in `restricted` mode.
Writes are enabled only by an explicit `--access-mode=unrestricted`, which logs a warning at startup and is still limited by the real privileges of the PostgreSQL role.
Without discovery the default remains `unrestricted`.
The mode is global to the server process, not per database.
`restricted` is an extra layer, not a substitute for a least-privilege PostgreSQL role.

**Lazy pools, limits and idle cleanup.**
- No pool is opened at startup and `list_databases` never opens one; a pool is created on the first tool call that targets a database (`min_size=0`, up to `DATABASE_POOL_MAX_SIZE` connections).
- At most `DATABASE_MAX_POOLS` pools are open. Reaching the limit closes the least recently used pool that has no call in progress. If every pool is in use, the call fails with an explicit capacity error and nothing is closed.
- A pool is held for the whole duration of a tool call, so it is never closed under a running call.
- Idle pools older than `DATABASE_POOL_IDLE_SECONDS` are closed opportunistically on later calls and catalog refreshes; there is no background timer.
- Databases that disappear from the catalog stop accepting new calls and their pool is closed when running calls finish.
- A connection failure on one database is reported for that database only; other databases and the pool of the failing one keep working after the problem is fixed. Ordinary SQL errors do not invalidate a pool.
- Calls that wait for a pool that is being opened share that open's result. If the open fails, they get the same error instead of each retrying the connection in turn.

**Refresh.** The list is cached for `DATABASE_DISCOVERY_TTL_SECONDS`. A database created later is picked up by `list_databases` with `refresh=true`, or by the first call after the TTL expires, without restarting the server.
Asking for an unknown name forces a refresh before the call is rejected.
Forced refreshes (`refresh=true` or an unknown name) run at most once every 5 seconds; inside that window the cached list is used, and concurrent requests share one in-flight discovery.
A discovery query that does not finish within 10 seconds counts as a failed refresh.
If a refresh fails, the previous list is served for a short grace period (at most 300 seconds), without admitting new names, and `list_databases` reports `catalog_stale: true`.
If there is no valid list yet, the call fails with a "discovery is unavailable" error.
If the bootstrap database is unreachable at startup the server still starts, in a degraded state.

**Same-instance restriction.** All databases come from the instance addressed by `DATABASE_URI`. The `database` argument takes only a database name, never a DSN, host or schema, so there is no way to reach another server, and a name is never spliced into SQL. Nothing connects to a database that was not discovered and authorized.
Databases are separate connections: there is no cross-database SQL.

**Instance-wide metrics.**
- `get_top_queries` and the index tuning tools read `pg_stat_statements` only for the selected database (filtered by `dbid`). The extension must be installed in each database you query; a missing extension is reported for that database.
- `analyze_db_health`: the `connection` and `replication` checks describe the whole instance and are labelled `[instance-wide]` in the output; the other checks run against the selected database.

### Choosing a database

`list_databases` takes an optional `refresh` argument and returns JSON like:

```json
[
  {"name": "analytics", "is_default": false, "connection_state": "not_connected", "catalog_stale": false},
  {"name": "app_development", "is_default": true, "connection_state": "connected", "catalog_stale": false}
]
```

`connection_state` is `connected` (pool open), `not_connected` (no pool yet) or `unavailable` (the last attempt to open a pool failed).
Example prompts:

> Which databases can you see? Refresh the list first.

> List the tables of the `public` schema in `app_testing`, then compare them with `analytics`.

> Run `SELECT current_database()` on `analytics`.

The same call, as tool arguments: `{"sql": "SELECT current_database()", "database": "analytics"}`.

## Postgres Extension Installation (Optional)

To enable index tuning and comprehensive performance analysis you need to load the `pg_stat_statements` and `hypopg` extensions on your database.

- The `pg_stat_statements` extension allows pgscope to analyze query execution statistics.
For example, this allows it to understand which queries are running slow or consuming significant resources.
- The `hypopg` extension allows pgscope to simulate the behavior of the Postgres query planner after adding indexes.

### Installing extensions on AWS RDS, Azure SQL, or Google Cloud SQL

If your Postgres database is running on a cloud provider managed service, the `pg_stat_statements` and `hypopg` extensions should already be available on the system.
In this case, you can just run `CREATE EXTENSION` commands using a role with sufficient privileges:

```sql
CREATE EXTENSION IF NOT EXISTS pg_stat_statements;
CREATE EXTENSION IF NOT EXISTS hypopg;
```

### Installing extensions on self-managed Postgres

If you are managing your own Postgres installation, you may need to do additional work.
Before loading the `pg_stat_statements` extension you must ensure that it is listed in the `shared_preload_libraries` in the Postgres configuration file.
The `hypopg` extension may also require additional system-level installation (e.g., via your package manager) because it does not always ship with Postgres.

## Usage Examples

### Get Database Health Overview

Ask:
> Check the health of my database and identify any issues.

### Analyze Slow Queries

Ask:
> What are the slowest queries in my database? And how can I speed them up?

### Get Recommendations On How To Speed Things Up

Ask:
> My app is slow. How can I make it faster?

### Generate Index Recommendations

Ask:
> Analyze my database workload and suggest indexes to improve performance.

### Optimize a Specific Query

Ask:
> Help me optimize this query: SELECT \* FROM orders JOIN customers ON orders.customer_id = customers.id WHERE orders.created_at > '2023-01-01';

## MCP Server API

The [MCP standard](https://modelcontextprotocol.io/) defines various types of endpoints: Tools, Resources, Prompts, and others.

pgscope provides its functionality mainly via [MCP tools](https://modelcontextprotocol.io/docs/concepts/tools).
We chose this approach because the [MCP client ecosystem](https://modelcontextprotocol.io/clients) has widespread support for MCP tools.
This contrasts with the approach of other Postgres MCP servers, including the [Reference Postgres MCP Server](https://github.com/modelcontextprotocol/servers-archived/tree/main/src/postgres), which use [MCP resources](https://modelcontextprotocol.io/docs/concepts/resources) to expose schema information.


pgscope Tools (all except `list_databases` and `fetch_query_page` accept an optional `database` argument, see [Multiple Databases](#multiple-databases-optional)):

| Tool Name | Description |
|-----------|-------------|
| `list_databases` | Lists the databases the server can use, the default, connection state and whether the list is stale (`refresh` forces a new query). Never opens connections. |
| `list_schemas` | Lists all database schemas available in the PostgreSQL instance. |
| `list_objects` | Lists database objects (tables, views, sequences, extensions) within a specified schema. |
| `get_object_details` | Provides information about a specific database object, for example, a table's columns, constraints, and indexes. |
| `execute_sql` | Executes SQL statements, with optional read-only `offset` or `keyset` pagination. |
| `fetch_query_page` | Continues a paginated query using only its cursor and optional page size. |
| `explain_query` | Gets the execution plan for a SQL query describing how PostgreSQL will process it and exposing the query planner's cost model. Can be invoked with hypothetical indexes to simulate the behavior after adding indexes. |
| `get_top_queries` | Reports the slowest SQL queries based on total execution time using `pg_stat_statements` data. |
| `analyze_workload_indexes` | Analyzes the database workload to identify resource-intensive queries, then recommends optimal indexes for them. |
| `analyze_query_indexes` | Analyzes a list of specific SQL queries (up to 10) and recommends optimal indexes for them. |
| `analyze_db_health` | Performs comprehensive health checks including: buffer cache hit rates, connection health, constraint validation, index health (duplicate/unused/invalid), sequence limits, vacuum health, replication, blocked sessions (`locks`), long transactions and xmin holders (`transactions`), dead tuples (`bloat`), database counters (`database`), and checkpoint pressure (`checkpoint`). The result is a structured report: an overall `status` (`ok`, `warning`, `critical` or `unavailable`) and one typed finding per check (`status`, `metrics`, affected `items`). |


### Resources and Prompts

Besides tools, the server publishes the catalog as MCP resources, so a client can attach a schema or a table to the conversation by URI. All of them return JSON and follow the same database filters and access mode as the tools; they expose catalog metadata only, never table rows.

| URI | Content |
|-----|---------|
| `pgscope://databases` | Databases this server can use |
| `pgscope://{database}/schemas` | Schemas of a database |
| `pgscope://{database}/{schema}/{object_type}` | Tables, views or sequences of a schema (`object_type`: `table`, `view` or `sequence`) |
| `pgscope://{database}/{schema}/{object_type}/{name}` | Columns, constraints and indexes of one object |

Clients that support argument completion get suggestions for `database`, `schema`, `object_type` and `name`.

Three prompts start common investigations with the existing tools: `health_review`, `diagnose_slow_database` and `tune_query` (takes the `sql` to tune). Each accepts an optional `database`.

Limits:

- In legacy (single-database) mode the `{database}` segment must be the database named in `DATABASE_URI`. If the URI names no database, only `pgscope://databases` can be read.
- Percent-encode special characters in names. A few unusual identifiers are refused: names starting with `/` or `\`, names shaped like `x:...`, and `..`.
- The database name sits in the host position of the URI; a client that lowercases hosts cannot address a database with uppercase letters in its name.

The server sends cache hints: lists of tools, prompts and resources may be reused for 5 minutes; resource reads are not cached.

## Related Projects

**Postgres MCP Servers**
- [Query MCP](https://github.com/alexander-zuev/supabase-mcp-server). An MCP server for Supabase Postgres with a three-tier safety architecture and Supabase management API support.
- [PG-MCP](https://github.com/stuzero/pg-mcp-server). An MCP server for PostgreSQL with flexible connection options, explain plans, extension context, and more.
- [Reference PostgreSQL MCP Server](https://github.com/modelcontextprotocol/servers-archived/tree/main/src/postgres). A simple MCP Server implementation exposing schema information as MCP resources and executing read-only queries.
- [Supabase Postgres MCP Server](https://github.com/supabase-community/supabase-mcp). This MCP Server provides Supabase management features and is actively maintained by the Supabase community.
- [Nile MCP Server](https://github.com/niledatabase/nile-mcp-server). An MCP server providing access to the management API for the Nile's multi-tenant Postgres service.
- [Neon MCP Server](https://github.com/neondatabase-labs/mcp-server-neon). An MCP server providing access to the management API for Neon's serverless Postgres service.
- [Wren MCP Server](https://github.com/Canner/wren-engine). Provides a semantic engine powering business intelligence for Postgres and other databases.

**DBA Tools (including commercial offerings)**
- [Aiven Database Optimizer](https://aiven.io/solutions/aiven-ai-database-optimizer). A tool that provides holistic database workload analysis, query optimizations, and other performance improvements.
- [dba.ai](https://www.dba.ai/). An AI-powered database administration assistant that integrates with GitHub to resolve code issues.
- [pgAnalyze](https://pganalyze.com/). A comprehensive monitoring and analytics platform for identifying performance bottlenecks, optimizing queries, and real-time alerting.
- [Postgres.ai](https://postgres.ai/). An interactive chat experience combining an extensive Postgres knowledge base and GPT-4.
- [Xata Agent](https://github.com/xataio/agent). An open-source AI agent that automatically monitors database health, diagnoses issues, and provides recommendations using LLM-powered reasoning and playbooks.

**Postgres Utilities**
- [Dexter](https://github.com/DexterDB/dexter). A tool for generating and testing hypothetical indexes on PostgreSQL.
- [PgHero](https://github.com/ankane/pghero). A performance dashboard for Postgres, with recommendations.
pgscope incorporates health checks from PgHero.
- [PgTune](https://github.com/le0pard/pgtune?tab=readme-ov-file). Heuristics for tuning Postgres configuration.

## Frequently Asked Questions

*How is pgscope different from other Postgres MCP servers?*
There are many MCP servers allow an AI agent to run queries against a Postgres database.
pgscope does that too, but also adds tools for understanding and improving the performance of your Postgres database.
For example, it implements a version of the [Anytime Algorithm of Database Tuning Advisor for Microsoft SQL Server](https://www.microsoft.com/en-us/research/wp-content/uploads/2020/06/Anytime-Algorithm-of-Database-Tuning-Advisor-for-Microsoft-SQL-Server.pdf), a modern industrial-strength algorithm for automatic index tuning.

| pgscope | Other Postgres MCP Servers |
|--------------|----------------------------|
| ✅ Deterministic database health checks | ❌ Unrepeatable LLM-generated health queries |
| ✅ Principled indexing search strategies | ❌ Gen-AI guesses at indexing improvements |
| ✅ Workload analysis to find top problems | ❌ Inconsistent problem analysis |
| ✅ Simulates performance improvements | ❌ Try it yourself and see if it works |

pgscope complements generative AI by adding deterministic tools and classical optimization algorithms
The combination is both reliable and flexible.


*Why are MCP tools needed when the LLM can reason, generate SQL, etc?*
LLMs are invaluable for tasks that involve ambiguity, reasoning, or natural language.
When compared to procedural code, however, they can be slow, expensive, non-deterministic, and sometimes produce unreliable results.
In the case of database tuning, we have well established algorithms, developed over decades, that are proven to work.
pgscope lets you combine the best of both worlds by pairing LLMs with classical optimization algorithms and other procedural tools.

*How do you test pgscope?*
Testing is critical to ensuring that pgscope is reliable and accurate.
We are building out a suite of AI-generated adversarial workloads designed to challenge pgscope and ensure it performs under a broad variety of scenarios.

*What Postgres versions are supported?*
Every change is tested against Postgres 15, 16, 17 and 18.

*Who created this project?*
pgscope is maintained by [Diaszano](https://github.com/Diaszano). It is based on [postgres-mcp](https://github.com/crystaldba/postgres-mcp), created by [Crystal DBA](https://www.crystaldba.ai) and released under the MIT license. See [NOTICE.md](NOTICE.md).

## Roadmap

*TBD*

You and your needs are a critical driver for what we build.
Tell us what you want to see by opening an [issue](https://github.com/Diaszano/pgscope/issues) or a [pull request](https://github.com/Diaszano/pgscope/pulls).
Questions about the original project can go to the [upstream repository](https://github.com/crystaldba/postgres-mcp).

## Technical Notes

This section includes a high-level overview technical considerations that influenced the design of pgscope.

### Index Tuning

Developers know that missing indexes are one of the most common causes of database performance issues.
Indexes provide access methods that allow Postgres to quickly locate data that is required to execute a query.
When tables are small, indexes make little difference, but as the size of the data grows, the difference in algorithmic complexity between a table scan and an index lookup becomes significant (typically *O*(*n*) vs *O*(*log* *n*), potentially more if joins on multiple tables are involved).

Generating suggested indexes in pgscope proceeds in several stages:

1. *Identify SQL queries in need of tuning*.
    If you know you are having a problem with a specific SQL query you can provide it.
    pgscope can also analyze the workload to identify index tuning targets.
    To do this, it relies on the `pg_stat_statements` extension, which records the runtime and resource consumption of each query.

    A query is a candidate for index tuning if it is a top resource consumer, either on a per-execution basis or in aggregate.
    At present, we use execution time as a proxy for cumulative resource consumption, but it may also make sense to look at specifics resources, e.g., the number of blocks accessed or the number of blocks read from disk.
    The `analyze_workload_indexes` tool focuses on slow queries, using the mean time per execution with thresholds for execution count and mean execution time.
    Agents may also call `get_top_queries`, which accepts a parameter for mean vs. total execution time, then pass these queries `analyze_query_indexes` to get index recommendations.

    Sophisticated index tuning systems use "workload compression" to produce a representative subset of queries that reflects the characteristics of the workload as a whole, reducing the problem for downstream algorithms.
    pgscope performs a limited form of workload compression by normalizing queries so that those generated from the same template appear as one.
    It weights each query equally, a simplification that works when the benefits to indexing are large.

2. *Generate candidate indexes*
    Once we have a list of SQL queries that we want to improve through indexing, we generate a list of indexes that we might want to add.
    To do this, we parse the SQL and identify any columns used in filters, joins, grouping, or sorting.

    To generate all possible indexes we need to consider combinations of these columns, because Postgres supports [multicolumn indexes](https://www.postgresql.org/docs/current/indexes-multicolumn.html).
    In the present implementation, we include only one permutation of each possible multicolumn index: its columns follow the order in which they appear in the conditions.
    We make this simplification to reduce the search space because permutations often have equivalent performance.
    However, we hope to improve in this area.

3. *Search for the optimal index configuration*.
    Our objective is to find the combination of indexes that optimally balances the performance benefits against the costs of storing and maintaining those indexes.
    We estimate the performance improvement by using the "what if?" capabilities provided by the `hypopg` extension.
    This simulates how the Postgres query optimizer will execute a query after the addition of indexes, and reports changes based on the actual Postgres cost model.

    One challenge is that generating query plans generally requires knowledge of the specific parameter values used in the query.
    Query normalization, which is necessary to reduce the queries under consideration, removes parameter constants.
    Parameter values provided via bind variables are similarly not available to us.

    To address this problem, we produce realistic constants that we can provide as parameters by sampling from the table statistics.
    In version 16, Postgres added [generic explain plan functionality](https://www.postgresql.org/docs/current/sql-explain.html), but it has limitations, for example around `LIKE` clauses, which our implementation does not have.

    Search strategy is critical because evaluating all possible index combinations feasible only in simple situations.
    This is what most sets apart various indexing approaches.
    Adapting the approach of Microsoft's Anytime algorithm, we employ a greedy search strategy, i.e., find the best one-index solution, then find the best index to add to that to produce a two-index solution.
    Our search terminates when the time budget is exhausted or when a round of exploration fails to produce any gains above the minimum improvement threshold of 10%.

4. *Cost-benefit analysis*.
    When posed with two indexing alternatives, one which produces better performance and one which requires more space, how do we decide which to choose?
    Traditionally, index advisors ask for a storage budget and optimize performance with respect to that storage budget.
    We also take a storage budget, but perform a cost-benefit analysis throughout the optimization.

    We frame this as the problem of selecting a point along the [Pareto front](https://en.wikipedia.org/wiki/Pareto_front)—the set of choices for which improving one quality metric necessarily worsens another.
    In an ideal world, we might want to assess the cost of the storage and the benefit of improved performance in monetary terms.
    However, there is a simpler and more practical approach: to look at the changes in relative terms.
    Most people would agree that a 100x performance improvement is worth it, even if the storage cost is 2x.
    In our implementation, we use a configurable parameter to set this threshold.
    By default, we require the change in the log of the performance improvement to be larger than half the difference in the log of the space cost.
    This works out to allowing a maximum 100x increase in space for a 10x performance improvement.

Our implementation is most closely related to the [Anytime Algorithm](https://www.microsoft.com/en-us/research/wp-content/uploads/2020/06/Anytime-Algorithm-of-Database-Tuning-Advisor-for-Microsoft-SQL-Server.pdf) found in Microsoft SQL Server.
Compared to [Dexter](https://github.com/ankane/dexter/), an automatic indexing tool for Postgres, we search a larger space and use different heuristics.
This allows us to generate better solutions at the cost of longer runtime.

The response compares the query plans before and after the recommended indexes, which gives the LLM additional context when responding to the recommendations.
To also receive the work done in each round of the search, in `_trace`, set the environment variable `PGSCOPE_INCLUDE_TRACE=true`. It is off by default because the trace is long.

Queries that PostgreSQL cannot plan do not stop the analysis. They are listed in `skipped_queries`, each with the start of the query text and the reason.
If none of the queries can be planned, the tool returns an error with the first reason.

### Database Health

Database health checks identify tuning opportunities and maintenance needs before they lead to critical issues.
In the present release, pgscope adapts the database health checks directly from [PgHero](https://github.com/ankane/pghero).
We are working to fully validate these checks and may extend them in the future.

- *Index Health*. Looks for unused indexes, duplicate indexes, and indexes that are bloated. Bloated indexes make inefficient use of database pages.
  Postgres autovacuum cleans up index entries pointing to dead tuples, and marks the entries as reusable. However, it does not compact the index pages and, eventually, index pages may contain few live tuple references.
- *Buffer Cache Hit Rate*. Measures the proportion of database reads that are served from the buffer cache instead of disk.
  A low buffer cache hit rate must be investigated as it is often not cost-optimal and leads to degraded application performance.
- *Connection Health*. Checks the number of connections to the database and reports on their utilization.
  The biggest risk is running out of connections, but a high number of idle or blocked connections can also indicate issues.
- *Vacuum Health*. Vacuum is important for many reasons.
  A critical one is preventing transaction id wraparound, which can cause the database to stop accepting writes.
  The Postgres multi-version concurrency control (MVCC) mechanism requires a unique transaction id for each transaction.
  However, because Postgres uses a 32-bit signed integer for transaction ids, it needs to reuse transaction ids after after a maximum of 2 billion transactions.
  To do this it "freezes" the transaction ids of historical transactions, setting them all to a special value that indicates distant past.
  When records first go to disk, they are written visibility for a range of transaction ids.
  Before re-using these transaction ids, Postgres must update any on-disk records, "freezing" them to remove the references to the transaction ids to be reused.
  This check looks for tables that require vacuuming to prevent transaction id wraparound.
- *Replication Health*. Checks replication health by monitoring lag between primary and replicas, verifying replication status, and tracking usage of replication slots.
- *Constraint Health*. During normal operation, Postgres rejects any transactions that would cause a constraint violation.
  However, invalid constraints may occur after loading data or in recovery scenarios. This check looks for any invalid constraints.
- *Sequence Health*. Looks for sequences that are at risk of exceeding their maximum value.


### Postgres Client Library

pgscope uses [pgx](https://github.com/jackc/pgx), a pure Go driver and connection pool for PostgreSQL, so the binary needs no `libpq`.
The only C code is the PostgreSQL parser, compiled into the binary.


### Connection Configuration

Like the [Reference PostgreSQL MCP Server](https://github.com/modelcontextprotocol/servers-archived/tree/main/src/postgres), pgscope takes Postgres connection information at startup.
This is convenient for users who always connect to the same database but can be cumbersome when users switch databases.

An alternative approach, taken by [PG-MCP](https://github.com/stuzero/pg-mcp-server), is provide connection details via MCP tool calls at the time of use.
This is more convenient for users who switch databases, and allows a single MCP server to simultaneously support multiple end-users.

There must be a better approach than either of these.
Both have security weaknesses—few MCP clients store the MCP server configuration securely (an exception is Goose), and credentials provided via MCP tools are passed through the LLM and stored in the chat history.
Both also have usability issues in some scenarios.


### Schema Information

The purpose of the schema information tool is to provide the calling AI agent with the information it needs to generate correct and performant SQL.
For example, suppose a user asks, "How many flights took off from San Francisco and landed in Paris during the past year?"
The AI agent needs to find the table that stores the flights, the columns that store the origin and destinations, and perhaps a table that maps between airport codes and airport locations.


*Why provide schema information tools when LLMs are generally capable of generating the SQL to retrieve this information from Postgres directly?*

Our experience using Claude indicates that the calling LLM is very good at generating SQL to explore the Postgres schema by querying the [Postgres system catalog](https://www.postgresql.org/docs/current/catalogs.html) and the [information schema](https://www.postgresql.org/docs/current/information-schema.html) (an ANSI-standardized database metadata view).
However, we do not know whether other LLMs do so as reliably and capably.

*Would it be better to provide schema information using [MCP resources](https://modelcontextprotocol.io/docs/concepts/resources) rather than [MCP tools](https://modelcontextprotocol.io/docs/concepts/tools)?*

The [Reference PostgreSQL MCP Server](https://github.com/modelcontextprotocol/servers-archived/tree/main/src/postgres) uses resources to expose schema information rather than tools.
Navigating resources is similar to navigating a file system, so this approach is natural in many ways.
However, resource support is less widespread than tool support in the MCP client ecosystem (see [example clients](https://modelcontextprotocol.io/clients)).
In addition, while the MCP standard says that resources can be accessed by either AI agents or end-user humans, some clients only support human navigation of the resource tree.


### Protected SQL Execution

AI amplifies longstanding challenges of protecting databases from a range of threats, ranging from simple mistakes to sophisticated attacks by malicious actors.
Whether the threat is accidental or malicious, a similar security framework applies, with aims that fall into three categories: confidentiality, integrity, and availability.
The familiar tension between convenience and safety is also evident and pronounced.

pgscope's protected SQL execution mode focuses on integrity.
In the context of MCP, we are most concerned with LLM-generated SQL causing damage—for example, unintended data modification or deletion, or other changes that might circumvent an organization's change management process.

The simplest way to provide integrity is to ensure that all SQL executed against the database is read-only.
One way to do this is by creating a database user with read-only access permissions.
While this is a good approach, many find this cumbersome in practice.
Postgres does not provide a way to place a connection or session into read-only mode, so pgscope uses a more complex approach to ensure read-only SQL execution on top of a read-write connection.

pgscope provides a read-only transaction mode that prevents data and schema modifications.
Like the [Reference PostgreSQL MCP Server](https://github.com/modelcontextprotocol/servers-archived/tree/main/src/postgres), we use read-only transactions to provide protected SQL execution.

To make this mechanism robust, we need to ensure that the SQL does not somehow circumvent the read-only transaction mode, say by issuing a `COMMIT` or `ROLLBACK` statement and then beginning a new transaction.

For example, the LLM can circumvent the read-only transaction mode by issuing a `ROLLBACK` statement and then beginning a new transaction.
For example:
```sql
ROLLBACK; DROP TABLE users;
```

To prevent cases like this, we parse the SQL before execution with PostgreSQL's own parser, through [pg_query_go](https://github.com/pganalyze/pg_query_go).
We reject any SQL that contains `commit` or `rollback` statements.
Helpfully, the popular Postgres stored procedure languages, including PL/pgSQL and PL/Python, do not allow for `COMMIT` or `ROLLBACK` statements.
If you have unsafe stored procedure languages enabled on your database, then our read-only protections could be circumvented.

At present, pgscope provides two levels of protection for the database, one at either extreme of the convenience/safety spectrum.
- "Unrestricted" provides maximum flexibility.
It is suitable for development environments where speed and flexibility are paramount, and where there is no need to protect valuable or sensitive data.
- "Restricted" provides a balance between flexibility and safety.
It is suitable for production environments where the database is exposed to untrusted users, and where it is important to protect valuable or sensitive data.

Unrestricted mode aligns with the approach of [Cursor's auto-run mode](https://docs.cursor.com/chat/tools#auto-run), where the AI agent operates with limited human oversight or approvals.
We expect auto-run to be deployed in development environments where the consequences of mistakes are low, where databases do not contain valuable or sensitive data, and where they can be recreated or restored from backups when needed.

We designed restricted mode to be conservative, erring on the side of safety even though it may be inconvenient.
Restricted mode is limited to read-only operations, and we limit query execution time to prevent long-running queries from impacting system performance.
We may add measures in the future to make sure that restricted mode is safe to use with production databases.


### Confirmation Before Destructive SQL

In unrestricted mode, `execute_sql` and `explain_query` with `analyze=true` ask the user for confirmation before running a statement that cannot be undone, when the client supports MCP elicitation. The question names the reason and shows the statement; anything other than an explicit yes returns `CONFIRMATION_DECLINED` and nothing runs.

A statement asks when it contains a `DROP` of any kind, `TRUNCATE`, `DELETE` or `UPDATE` without `WHERE`, or `ALTER TABLE ... DROP COLUMN`, including inside a CTE, `COPY (...)`, `EXPLAIN ANALYZE`, or a later statement of a multi-statement call.

`DATABASE_CONFIRM_DESTRUCTIVE` decides what happens when the client cannot show the question:

| Value | Client supports elicitation | Client does not |
|-------|-----------------------------|-----------------|
| `when_supported` (default) | asks | runs, as before |
| `required` | asks | refuses with `CONFIRMATION_UNAVAILABLE` |

This protects against a model's mistake; it is not a security boundary. Use restricted mode and a least-privilege PostgreSQL role for that. Known limits:

- Not inspected: `DO` blocks, function bodies, dynamic SQL, and functions that delete data.
- A plain `explain_query` only plans its first statement, so it asks only about statements after a semicolon, which do run.
- The question shows the first 2,000 characters of the statement; the reasons always cover all of it.
- Not treated as destructive: `DELETE`/`UPDATE` with a `WHERE` that filters nothing (`WHERE true`), `MERGE`, `ALTER COLUMN TYPE`, `DROP CONSTRAINT`, `DETACH PARTITION`, `REINDEX`, `VACUUM FULL`, `CLUSTER`, `CREATE OR REPLACE`, `COPY ... FROM`, `REVOKE`, `ALTER ROLE/DATABASE/SYSTEM`, `REASSIGN OWNED`.
- SQL the built-in parser cannot read is sent to the database without a question.
- With query guardrails or pagination enabled, `execute_sql` only accepts a single `SELECT`, so there is nothing to confirm.
- On protocol revision 2026-07-28 the answer is tied to the exact call for 10 minutes. If the server restarts, the retry reaches another replica, or the user takes longer, the confirmation fails without running anything and the statement must be requested again. Within those 10 minutes the client application can repeat an accepted call with the same arguments.

The index analysis tools (`analyze_workload_indexes`, `analyze_query_indexes`) send progress notifications while they run: elapsed time over the 30-second budget, with the current stage.

## pgscope Development

The instructions below are for developers who want to work on pgscope, or users who prefer to build pgscope from source.

### Local Development Setup

1. **Install [mise](https://mise.jdx.dev/getting-started.html) and a C compiler** (Xcode Command Line Tools on macOS, `gcc` on Linux). mise installs the Go version and the tools pinned in `mise.toml`.

2. **Clone the repository**:

   ```bash
   git clone https://github.com/Diaszano/pgscope.git
   cd pgscope
   ```

3. **Install the tools**:

   ```bash
   mise install
   ```

4. **Build and run the server**:
   ```bash
   mise run build
   ./dist/pgscope "postgres://user:password@localhost:5432/dbname"
   ```

5. **Run the checks**: `mise run ci` runs formatting, lint, the vulnerability check, the tests and the build, as the `quality` CI job does. The integration tests need Docker and a PostgreSQL image with HypoPG:

   ```bash
   bash scripts/ci/build_hypopg_image.sh 18
   MULTIDB_PG_IMAGE=postgres-hypopg:18 mise run test-integration
   ```

6. **Build the Docker image**: `docker build -t pgscope:dev .` The same `Dockerfile` exports the static Linux binaries; see `scripts/release/build_binary.sh`.

Database health accepts `locks` to report up to 20 waiting and blocking process pairs in the selected database.
