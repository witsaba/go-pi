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
- **T4** — Docs: `docs/mcp.md` and the README feature list. Links S1, S2. Route: parent (inline). Status: done. Commit: `b67f474`.
- **T5** — Verification: focused tests, full suite, `go vet`, and an independent verifier pass. Links S2. Route: parent + `gentle-ai-verify`. Status: done. Commits: `1037d0d` (dependency ruling + policy allowlist), `6c7a0be` (resolution follow-up), `62e0799` (review corrections), `886797f` (verifier defects), `4af8d27` (second-review corrections).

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
- **L11** — The repo's own dependency gate (`internal/policy/deps_test.go`) failed the first full-suite run on the new MCP SDK: adding a third-party module is an E2 owner consult. Ruled and recorded in `docs/UPSTREAM.md` (which modules — nine, ~37.5k linked lines of which the SDK is ~20.6k, what it buys, whether hand-rolling is credible) and the allowlist names them with reasons (`1037d0d`).
- **L12** — Full suite after the dependency ruling: 15 packages ok; `./coding` has 3 pre-existing failures that reproduce on `main` unchanged (`TestLookupMacOSVariants` unicode normalization, `TestReadAbortEndsABlockedStream`, `TestLoadSkillsAndFormat` depends on the machine's HOME skills). They are not this change's.
- **L13** — Native review (lineage `review-3f1ba6e06aaa7af7`, tier high, 1529 changed lines): three lenses ran (risk, resilience, reliability). Two CRITICAL findings, both resilience: `R4-mcp-call-no-deadline` (tool calls had no bridge-level deadline) and `R4-mcp-pagination-loop` (a repeated pagination cursor looped forever). Corrected in `62e0799` (151 diff lines of the frozen 200-line budget): `Options.CallTimeout` (default `DefaultCallTimeout`) bounds a call, and `listAllTools` stops on a repeated cursor. The targeted validator confirmed the correction and the review was acknowledged: **approved**, authority burned.
- **L14** — Independent verifier (`gentle-ai-verify`): S2–S6 met, with four defects, all fixed in `886797f` — D1 (HIGH) server tool names were not validated against the provider's character set and limit (now sanitized, bounded to 64 chars, duplicates skipped with a diagnostic); D2/D3 input schemas that are not object schemas or carry an unreadable `type` (now rejected with a diagnostic instead of being declared invalid); D4 MCP servers were orphaned when the CLI exited through `fatal` (now closed via the CLI's exit hooks). Advisory and still open: the server's process tree is not killed (only the direct child), no output-size cap on tool results, and `docs/UPSTREAM.md` row 21 still carries the pre-ruling "no dependency" wording alongside the E2 ruling.
- **L15** — Honest check note: the tests for L11's allowlist and for L13/L14's fixes were written after the implementation (the correction and the defect fixes were applied, then pinned). The RED phase was observed for T1, T2, T3 and for the two review corrections' behaviour tests only.

- **L16** — Second native review (lineage `review-26a71811d6116a6e`, tier high, 1869 changed lines): two CRITICAL findings, both the same gap — tool discovery had no deadline, so a server that completed the handshake and never answered `tools/list` blocked startup forever (`R3-mcp-list-tools-unbounded`, `R4-mcp-list-tools-no-deadline`). Corrected in `4af8d27` (72 of the frozen 200-line budget): discovery runs under its own deadline and `listAllTools` stops after `maxToolPages`. Validator confirmed; review acknowledged: **approved**, authority burned. Advisory findings left as follow-ups: process-tree descendants are not killed on shutdown, no output-size cap on tool results, raw server stderr is not sanitized, a malformed trusted project config drops the global servers, servers connect serially, and a non-fatal-but-loud `fatal` path note.
