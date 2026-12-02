---
name: mcpbridge
description: "Call tools on MCP servers (remote HTTP or local stdio) from the shell with the `mcpbridge` CLI. Discover servers and tools, inspect input schemas, run tools with flags or JSON, refresh the tool manifest and handle OAuth login. Use when the user asks to use an MCP server or tool through the command line, mentions mcpbridge, or needs data from a service exposed as a configured MCP server (the configured server names are listed by `mcpbridge list`)."
---

# mcpbridge

`mcpbridge` exposes MCP servers (remote or local stdio) as CLI commands:
`mcpbridge <server> <tool> --flag value`. Commands are generated from a local
manifest of each server's tools, so always discover before calling.

If the shell says `mcpbridge: command not found`, it is usually installed but
not on this shell's `PATH`. Use `~/go/bin/mcpbridge` (or
`"$(go env GOPATH)/bin/mcpbridge"` if `GOPATH` is customized) and keep using
that path for the rest of the session.

## Workflow

1. **Find servers**: `mcpbridge list`, which shows server, tool count, auth and sync status.
2. **Find tools**: `mcpbridge list <server>` (one line per tool) or
   `mcpbridge list <server> --json` (full descriptions and schemas).
3. **Inspect a tool before the first call**: `mcpbridge describe <server> <tool>`
   shows the full description, the generated flags and the raw input schema.
4. **Run it**: `mcpbridge <server> <tool> --flag value ...`
5. **Check the exit code** (see below) before trusting the output.

## Passing arguments

- Schema properties become kebab-case flags: `libraryName` → `--library-name`,
  `max_results` → `--max-results`. A property named like a built-in flag gets
  an `arg-` prefix (e.g. `--arg-json`). `describe` shows the exact names.
- Scalars: `--limit 5`, `--type prometheus`, `--dry-run` (booleans take no value).
- Arrays of scalars: repeat the flag (`--id 1 --id 2`). Numeric arrays also
  accept `--id 1,2`.
- Objects and unions: pass JSON (`--filter '{"k":"v"}'`). Plain strings are
  accepted for unions that allow a string.
- Complex or many arguments: use `--json '{"field": ...}'`, `--json @file.json`
  or `--json @-` with stdin. Explicit flags override `--json` keys. The JSON
  keys use the original schema property names, not the kebab-case flags.
- String and JSON flags also take `@path` (read the value from a file) or
  `@-` (read it from stdin). One trailing newline is dropped. Only one flag
  per call can read stdin. Write `@@text` to send a literal `@text`.
- Only flags you set are sent; omitted ones use server defaults. Missing
  required flags fail before any network call (exit 2).

```sh
mcpbridge context7 resolve-library-id --library-name "Next.js" --query "app router caching"
echo '{"libraryName":"React","query":"hooks"}' | mcpbridge context7 resolve-library-id --json @-
```

Values that contain quotes, backticks or `$` (queries, code, regexes) are
easy to break with shell escaping. Pass them through a quoted heredoc
instead, which the shell leaves untouched:

```sh
mcpbridge grafana query_loki_logs --datasource-uid logs --logql @- <<'EOF'
sum by (m) (count_over_time({env="prod"} | regexp `msg="(?P<m>[^"]*)"` [1h]))
EOF
```

## Output

- Text content is printed as-is; tools often return JSON text.
- `--jq '<expr>'` filters JSON output with a built-in jq (no `jq` binary
  needed). Strings print raw, other values as compact JSON, one per line. Use
  it instead of piping to `python3`/`jq` to keep output small:
  `--jq '.data | sort_by(-.value)[:10][] | "\(.value) \(.labels)"'`.
  Error results (`isError`) are printed unfiltered. If the filter fails or
  prints nothing, the input's JSON shape goes to stderr; use it to fix the
  path instead of rerunning without `--jq`.
- Large output (over 20 KB) printed straight to the agent or a terminal is
  saved to a temp file instead. You get the size and line count, the file
  path, the JSON shape and a 2 KB preview. Thousands of lines from an
  aggregate query usually mean a high-cardinality group key. Query the file with `jq`, or rerun with a `--jq` filter. Pipes
  and redirects (`| ...`, `> file`) always get the full output; `--no-spill`
  forces it everywhere.
- `--raw` prints the full MCP `CallToolResult` (content, structuredContent,
  isError) as JSON. Use it when the output shape matters. `--jq` then runs on
  that object.
- Status and progress messages go to stderr; results go to stdout.

## Exit codes

| Code | Meaning | What to do |
|------|---------|------------|
| 0 | success | use stdout |
| 1 | error, or the tool reported `isError` (output still printed) | read stdout/stderr; fix arguments or report |
| 2 | usage error (unknown flag, missing required, bad enum) | run `describe` and fix the call |
| 4 | login required: no token, or the token expired or was revoked | see Authentication |

## Authentication

Tokens are stored locally and refreshed automatically; most calls need nothing.
On exit code 4:

- Do not retry in a loop. Login needs a human to finish a browser flow.
- Ask the user to run `mcpbridge login <server>`, or, if the user is present
  and agrees, rerun the same command with `--login`. That opens the browser
  only if needed and then continues the command.
- `mcpbridge auth status` shows token state per server. Never read, print or
  edit the token files.

## Missing or outdated tools

- If a server or tool is missing from `list`, or a call fails because the tool
  doesn't exist or its arguments changed, refresh the manifest:
  `mcpbridge sync <server>` (or `mcpbridge sync` for all).
- `mcpbridge call <server> <tool> --json '{...}'` calls a tool by name without
  needing it in the manifest.
- Servers are configured in `~/.config/mcpbridge/servers.json`: name →
  `{"url": ...}` for remote servers, or `{"command": ..., "args": [...], "env": {...}}`
  for local stdio servers. Only edit it when the user asks to add or change a
  server, then run `sync`.
- Local (command) servers start a process per call, so expect a second or two
  of startup per invocation, and they never need `login`.

## Tips

- Treat tool descriptions as the source of truth for semantics; `describe`
  before using an unfamiliar tool.
- `--timeout 2m` raises the per-operation timeout (default 1m) for slow tools.
  A call that hits it fails with `mcpbridge --timeout ... reached`; rerun with
  a larger value or a narrower request.
- Prefer one targeted call over many exploratory ones; respect any pagination
  flags (`--limit`, `--offset`, cursors) the tool exposes.
