# MCP bridge for go-pi

Objective: attach Model Context Protocol servers to the Go port through a bridge built on the official Go MCP SDK.
Branch: `feature/mcp-bridge` (from `main` @ ef8d5d2). Delivery strategy: `ask-on-risk`. Test runner: `go test ./...`.

## Specs

- **S1** — "check and explore how is the status for MCP support in this project."
  Acceptance: the exploration answer states that no MCP protocol implementation exists in this repo, that the only MCP-adjacent code is compat shims (`coding/session.go:175-205` tool-pattern matching, `env/process.go:35` stdio helpers, `ai/types.go:293-299` namespace plumbing), and that upstream scope row 21 (`docs/UPSTREAM.md:1323`) is OPENED and not started. Recorded in `## Log`.

- **S2** — "what if for now, we make a bridge and use the official golang MCP to attach it to the current go-pi project?"
  Acceptance: a Go package connects to MCP servers over stdio, exposes each server tool to the model as a pi tool, and the CLI loads the servers at session start.

- **S3** — "Official go-sdk"
  Constraint: the client implementation is `github.com/modelcontextprotocol/go-sdk/mcp` (`mcp.NewClient` → `Connect` → `ListTools` / `CallTool`). This is go-pi's first external runtime dependency; it is an accepted, recorded divergence from upstream scope row 21's "no dependency" plan (`docs/UPSTREAM.md:1323`).

- **S4** — "stdio only"
  Constraint: transport is stdio only. Streamable HTTP and OAuth are out of scope for v1; an `mcp.json` server entry that carries a `url` is reported as a diagnostic and skipped, not silently ignored.

- **S5** — "mcp.json file"
  Constraint: servers are configured by an `mcp.json` file with the shape `{ "mcpServers": { "<name>": { "command": "...", "args": [...] } } }`. A global file and a project file are both read; the project file is read only when the project is trusted.

- **S6** — "Tools only"
  Constraint: only MCP tools are exposed. Resources and prompts are out of scope for v1.

## Tasks

- **T1** — `mcp` package: `mcp.json` config loading, validation, merge and diagnostics. Links S5, S4. Route: parent (inline). Status: done. Commit: `3a77595`.
- **T2** — `mcp` package: stdio bridge — connect, list tools, expose them as pi tools named `mcp__<server>__<tool>`, call a tool and map its result. Links S2, S3, S4, S6. Route: parent (inline). Status: done. Commit: `75ae722`.
- **T3** — Wire the bridge into go-pi: session construction and the `pi` CLI (enable/disable, project trust). Links S2, S5. Route: parent (inline). Status: done. Commit: `b015134`.
- **T4** — Docs: `docs/mcp.md` and the README feature list. Links S1, S2. Route: parent (inline). Status: pending. Commit: —
- **T5** — Verification: focused tests, full suite, `go vet`, and an independent verifier pass. Links S2. Route: parent + `gentle-ai-verify`. Status: pending. Commit: —

## Log

- **L1** (2026-09-29) — "check and explore how is the status for MCP support in this project."
- **L2** (2026-09-29) — "what if for now, we make a bridge and use the official golang MCP to attach it to the current go-pi project?"
- **L3** (2026-09-29) — User decisions recorded verbatim from the scope questionnaire: "Official go-sdk", "stdio only", "mcp.json file", "Tools only". S3–S6 carry them.
- **L4** — Status findings (S1): the repo has **no** MCP implementation; `go.mod` requires only `golang.org/x/image` and `golang.org/x/text`; there is no `mcp/` package, no `mcp.json` reader, no `pi mcp` CLI and no `docs/mcp.md`. MCP-adjacent code is compat-only: the tool-pattern matcher ported from upstream `core/mcp-servers.ts` (`coding/session.go:175-205`), the stdio process helpers that upstream's MCP runtime would sit on (`env/process.go:35`, `env/daemon/process.go:12`), and the OpenAI Responses `namespace` plumbing (`ai/types.go:293-299`). `mcp__…` and `mcp_math` strings elsewhere are test fixtures. Upstream scope row 21 (`docs/UPSTREAM.md:1323`) is OPENED and unstarted, sequenced after row 20; `docs/UPSTREAM.md:318-374` records the 2026-09-29 ruling that MCP is IN for the port, mirroring `packages/mcp` file for file with `cross-spawn` → `os/exec` and **no dependency**.
- **L5** — Divergence recorded: S3 adds `github.com/modelcontextprotocol/go-sdk` (and its `google/jsonschema-go` dependency) where upstream row 21 planned a dependency-free port. Accepted by the user in the questionnaire; the bridge is a deliberate architectural choice, so the eventual row-21 port must either replace the bridge or reconcile with it.
- **L6** — Assumptions (not user-specified, flagged as assumptions): global config path `~/.pi/agent/mcp.json`; project config path `<cwd>/.pi/mcp.json`, falling back to `<cwd>/.mcp.json` when the former is absent; the project file is read only when the project is trusted; project entries override global entries with the same server name; MCP servers load by default when a config file exists, and `--no-mcp` disables them; `--trust-project` is the CLI's explicit trust signal; tool names are `mcp__<server>__<tool>` (the convention upstream's tool matcher already assumes).
- **L7** — Risk line: `Risk: item 5 (a new external runtime dependency and a new CLI/config surface reach beyond the change; a mistake is hard to detect from the port's own tests alone)`. Verification rule: independent `gentle-ai-verify` pass over the bridge's public surface before closing, in addition to the focused and full test suites.
- **L8** — Work units (branch `feature/mcp-bridge`, base `ef8d5d2`): `3a77595` config loader (471 lines), `75ae722` stdio bridge + the SDK dependency (621 lines), `b015134` CLI and session wiring (267 lines). Slice boundary: the feature crosses the ~400-line review size at `3a77595`; the delivery shape is chosen when the user asks to publish.
- **L9** — T1–T3 verified: `go test ./mcp/` and `go test ./cmd/pi/` pass. The bridge's protocol path is covered by a helper MCP server that the test binary serves over stdio (the real transport, not a fake), so tool listing, schema carry-over, text and image results, a failing tool and a server that cannot start are all exercised end to end.
- **L10** — Design note: the SDK ties a session to the context it was connected with, so the bridge gives each server its own cancellable context and never cancels the handshake context after connecting; the connect timeout is enforced by racing the handshake and killing the process on expiry.

