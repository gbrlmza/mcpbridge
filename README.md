# mcpbridge

A single Go binary that turns MCP servers (remote HTTP or local stdio) into
CLI commands. Nothing
about specific servers is compiled in: the list of servers lives in
`servers.json`, the discovered tools live in `manifest.json`, and the CLI builds
its subcommands from the manifest at startup. When a server is added or its
tools change, re-run `sync` (or pull an updated manifest) and keep using the
same binary.

```text
servers.json ──sync──▶ manifest.json ──▶ mcpbridge <server> <tool> --flags
                 │                              │
                 └────── tools/list ── MCP ◀────┘ tools/call
```

## Install

```sh
make install
```

This installs the binary with `go install` and creates `~/.config/mcpbridge/`
(or `$MCPBRIDGE_HOME`). If there is no `servers.json` there yet, it is seeded
from [`servers.example.json`](servers.example.json); an existing one is never
overwritten. `make config` does only the config step; `make build` builds
`./bin/mcpbridge` without installing.

Make sure Go's bin directory is on your `PATH`, e.g. `$(go env GOPATH)/bin`.
Agents often run commands in a non-login `sh` that doesn't load your shell
profile; the skill tells them to fall back to `~/go/bin/mcpbridge`. To avoid
that, `sudo make link` symlinks the binary into `/usr/local/bin` (override
with `LINK_DIR=...`).

## Quick start

```sh
make install
mcpbridge sync                       # fetch tools into ~/.config/mcpbridge/manifest.json
mcpbridge list                       # servers and tool counts
mcpbridge list context7              # tools of one server
mcpbridge describe context7 resolve-library-id
mcpbridge context7 resolve-library-id --library-name "Next.js" --query "app router caching"
mcpbridge call context7 resolve-library-id --json '{"libraryName": "React", "query": "hooks"}'
```

## Agent skill

[`SKILL.md`](SKILL.md) teaches AI coding agents how to use `mcpbridge`:
discovering tools, passing arguments, reading exit codes and handling login.
Copy it into your preferred agent's skills location, inside a folder named
`mcpbridge`, for example:

```sh
mkdir -p ~/.cursor/skills/mcpbridge && cp SKILL.md ~/.cursor/skills/mcpbridge/   # Cursor
mkdir -p ~/.claude/skills/mcpbridge && cp SKILL.md ~/.claude/skills/mcpbridge/   # Claude Code
```

## Servers file

A JSON object mapping server names to servers. Comments and trailing commas
are allowed. A server is either remote (`url`) or a local process that speaks
MCP over stdio (`command`):

```jsonc
{
  "context7": { "url": "https://mcp.context7.com/mcp" },
  "atlassian": { "url": "https://mcp.atlassian.com/v1/mcp/authv2" },  // OAuth
  "internal": { "url": "https://example.com/mcp", "headers": { "X-Api-Key": "${MY_KEY}" } },
  "local": {
    "command": "uvx",
    "args": ["some-mcp-server", "--flag"],
    "env": { "API_TOKEN": "${SOME_TOKEN}" }
  },
  "paused": { "url": "https://example.com/other/mcp", "enabled": false }
}
```

Remote servers:

- `url`: the server's Streamable HTTP endpoint.
- `headers` (optional): extra HTTP headers.

Local (stdio) servers:

- `command`: the executable to launch. Use an absolute path if it isn't on
  your `PATH`.
- `args` (optional): command arguments.
- `env` (optional): extra environment variables, added to mcpbridge's own
  environment.
- The process is started for each `sync` or tool call and stopped when the
  command finishes, so every call includes the server's startup time.
- If the process fails to start, its stderr is included in the error.
- OAuth does not apply to local servers.

Common:

- `enabled` (optional): `false` skips the server.
- `${ENV_VARS}` in `headers`, `command`, `args` and `env` are expanded at run
  time. The manifest stores them unexpanded.

The server name becomes the command name: `mcpbridge <name> <tool>`.

## File locations

| File       | Flag         | Env var              | Default                             |
|------------|--------------|----------------------|-------------------------------------|
| servers    | `--servers`  | `MCPBRIDGE_SERVERS`  | `~/.config/mcpbridge/servers.json`  |
| manifest   | `--manifest` | `MCPBRIDGE_MANIFEST` | `~/.config/mcpbridge/manifest.json` |
| tokens     |              | `MCPBRIDGE_HOME`     | `~/.config/mcpbridge/tokens/`       |

`MCPBRIDGE_HOME` moves all three defaults.

### Sharing config

`servers.json` and `manifest.json` are plain JSON and can live in a git repo.
Point `MCPBRIDGE_SERVERS` / `MCPBRIDGE_MANIFEST` at the checkout; after a
`git pull` the new or updated tools are available immediately, with no rebuild
and no re-sync needed. Tokens are per-user and never go in the repo.

## Running tools

Each top-level property of a tool's input schema becomes a flag (kebab-cased):

| Schema type                         | Flag                                        |
|-------------------------------------|---------------------------------------------|
| `string` (with `enum`, validated)   | `--name value`                              |
| `integer` / `number`                | `--limit 5`                                 |
| `boolean`                           | `--dry-run`                                 |
| array of scalars                    | repeatable: `--id 1 --id 2` (numbers also `--id 1,2`) |
| object / union / anything else      | JSON: `--filter '{"k":"v"}'` (bare strings accepted) |
| nullable (`anyOf [T, null]`)        | treated as `T`                              |

- `--json '{...}'`, `--json @args.json` or `--json @-` (stdin) pass raw
  arguments; explicit flags override them.
- String and JSON flags accept `@path` (file) or `@-` (stdin) too, e.g.
  `--query @- <<'EOF' ... EOF`, which avoids shell escaping. One trailing
  newline is dropped, only one flag per call may read stdin, and `@@text`
  sends a literal `@text`.
- Only flags you set are sent; server-side defaults apply otherwise.
- Required properties are enforced before calling.
- Output: text content is printed as-is; structured-only results as JSON.
  `--raw` prints the full `CallToolResult`.
- `--jq '<expr>'` filters JSON output with a built-in jq (gojq). Strings print
  raw, other values as compact JSON lines. Error results print unfiltered.
- Output larger than `MCPBRIDGE_SPILL_BYTES` (default 20000, `0` disables)
  that goes straight to a terminal or socket (e.g. an agent's shell tool) is
  saved under `$TMPDIR/mcpbridge/`, and a notice with the path, JSON shape and
  a 2 KB preview is printed instead. Pipes and redirected files always get the
  full output. `--no-spill` turns this off for one call.

## Authentication

Servers that answer `401` with OAuth metadata (e.g. Atlassian) are handled
with the MCP authorization flow: discovery, dynamic client registration and
authorization code + PKCE, using a loopback redirect on `127.0.0.1`.

- **Token storage:** `~/.config/mcpbridge/tokens/<server>.json` (mode 0600)
  holds the access token, refresh token, expiry, client registration and token
  endpoint.
- **Reuse and renewal:** stored tokens are sent on every request. Expired
  tokens are refreshed automatically and the refreshed token is written back
  to the file.
- **Triggering auth from the caller:**
  - `mcpbridge login <server>` discards the stored token and always runs the
    browser login. Use it when a token is expired, revoked or rejected.
  - `--login` (or `MCPBRIDGE_LOGIN=1`) on any command runs the browser login
    only if the server rejects or lacks a token, then continues the command.
  - Without either, commands never open a browser. They fail with exit code
    **4** and a message saying to log in, so scripts and agents can detect
    this and re-run with `--login`.
- `mcpbridge auth status` shows token state, expiry and whether a refresh
  token is available. `mcpbridge logout <server>` deletes the token.

## Exit codes

| Code | Meaning                                              |
|------|------------------------------------------------------|
| 0    | success                                              |
| 1    | error, or the tool returned `isError` (output still printed) |
| 2    | usage error (unknown flag, missing required argument) |
| 4    | login required: run `mcpbridge login <server>` or add `--login` |

## Development

```sh
make test   # unit tests + in-process fake MCP servers (JSON and SSE, OAuth refresh)
make lint
```
