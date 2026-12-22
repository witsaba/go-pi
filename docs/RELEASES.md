# Release tracker

Release-level view of the pi Go port **as this fork publishes it**: each tag
the fork releases, mapped to the upstream pi pin it syncs to and the
`@earendil-works/pi-ai` npm catalog the byte-goldens were captured from. The
commit-by-commit triage/port ledger lives in [`UPSTREAM.md`](UPSTREAM.md).

The fork's history starts here. It began as a clean copy of the port at
upstream pin `9a1e8eb23`, with the Go module paths renamed to the fork's own.
The port's earlier releases (`v0.1.0` … `v1.10.38`) belong to `sky-valley/pi`
and are tracked in that repository's `docs/RELEASES.md`. The fork's remote does
not carry those tags: they point at commits whose `go.mod` declares the old
module path, so they cannot install the fork.

- Tags are **annotated, unsigned** (`git tag -a`). Tagger identity:
  `Noam Y. Tenne <noam@10ne.org>`.
- A release tag points at the commit that holds the work it releases.
- A release also tags the `env` submodule `env/vX.Y.Z`, on the commit whose
  `env/go.mod` requires the root at `vX.Y.Z`.
- Every tag also has a **GitHub Release** (body: a short highlights header +
  that tag's Notes entry below), because a bare tag notifies no one.
- The version lives in the tag — there is no `VERSION` file or in-source version
  constant for the port. (`ai.PiAIVersion` is pi's `PI_AI_VERSION`, the
  upstream pi-ai version the catalog tracks, which the detailed User-Agent
  carries.) The port's `major.minor` follows the upstream `pi-ai` catalog
  `major.minor`; the `patch` is the port's own monotonic counter. **The fork
  breaks that rule once**, at `v1.11.39`: the module path changed, so the fork
  needs its own minor line to mark the break, and the patch counter continues
  where the port left it (38 → 39). From the next upstream-crossing release the
  line returns to following pi-ai.

## Releases

| Version | Date | Commit | Upstream pin | npm catalog | Headline |
|---|---|---|---|---|---|
| [`v1.11.39`](#v11139) | 2026-12-14 | `85a6d8c` | `9a1e8eb23` | pi-ai 1.10.0 | The fork's own module path: root `github.com/witsaba/go-pi` and `env` `github.com/witsaba/go-pi/env` — every import, all three `go.mod` files, the embedded pi-env daemons, the release automation and the docs re-pointed. First tag under the fork's path; the inherited `sky-valley/pi` tags cannot install it. Tags `v1.11.39` and `env/v1.11.39` |
| [`v1.11.40`](#v11140) | 2026-12-14 | `71c4fc8` | `9a1e8eb23` | pi-ai 1.10.0 | The MCP bridge: stdio MCP servers, their tools exposed as `mcp__<server>__<tool>`, configured from `mcp.json`, on the official Go MCP SDK. Tags `v1.11.40` and `env/v1.11.40` |
| [`v1.11.41`](#v11141) | 2026-12-22 | `2a1b7c5` | `9a1e8eb23` | pi-ai 1.10.0 | MCP over Streamable HTTP: remote servers, resolved headers and value expansion, OAuth sign-in; legacy SSE rejected. Tags `v1.11.41` and `env/v1.11.41` |

## Notes

### v1.11.41
MCP gains remote servers: a `url` entry in `mcp.json` connects over the
Streamable HTTP transport, with resolved headers and OAuth sign-in.

Across the release:
- **Streamable HTTP servers**: `type: "http"` / `"streamable-http"`, or a plain
  `url`, connects on the SDK's `StreamableClientTransport` — protocol
  negotiation (2026-07-28 `server/discover`, 2025-11-25 `initialize`), sessions
  and the optional GET SSE stream are the SDK's.
- **Headers and value resolution**: `headers` and `env` values (and
  `oauth.clientSecret`) accept `$VAR`, `${VAR}`, a leading `!command` and the
  `$$` / `$!` escapes, resolved at connect time; resolved values never appear
  in diagnostics.
- **OAuth sign-in**: the authorization-code flow runs on the official SDK's
  `AuthorizationCodeHandler`; go-pi prints the sign-in URL and serves the
  loopback callback. Tokens stay in memory per process; the endpoint must be
  https or loopback.
- **Legacy SSE is excluded**: `type: "sse"` and `auth: {provider}` entries are
  reported and skipped.
- **Docs**: `docs/mcp.md` covers remote servers, headers and OAuth;
  `docs/UPSTREAM.md` row 21 records what is discharged and what remains.

Not in this release: MCP resources, MCP prompts, persisted OAuth tokens,
`auth: {provider}` and `oauth.authServerMetadataUrl`. Upstream scope row 21
stays open for them.

Upstream is unchanged: the pin is still `9a1e8eb23` and the catalog is still
pi-ai 1.10.0 (1,693 models across 44 providers).

### v1.11.40
MCP support arrives as the stdio-and-tools subset of upstream scope row 21. A
configured MCP server is started over stdio with the session and its tools reach
the model as `mcp__<server>__<tool>`.

Across the release:
- **`mcp.json` configuration**: global `~/.pi/agent/mcp.json` and a trusted
  project's `.pi/mcp.json` (or `.mcp.json`). A project file is read only when
  the project is trusted; a `url` or non-`stdio` entry is reported and skipped.
- **A stdio bridge on the official Go MCP SDK**
  (`github.com/modelcontextprotocol/go-sdk v1.9.1`): tool discovery under a
  deadline with a pagination guard, tool names sanitized and bounded, input
  schemas validated to be object schemas, per-call deadline, content mapping.
- **New flags**: `pi --no-mcp` skips the configured servers;
  `pi --trust-project` is the explicit signal that a repository's `mcp.json`
  may be read.
- **Dependency**: the fork's first third-party runtime dependency. The repo's
  gate (`internal/policy/deps_test.go`) enforces the allowlist, so the E2 ruling
  is recorded in `docs/UPSTREAM.md` and the nine modules of the SDK graph are
  named there with their reasons. Pure Go, no cgo.
- **Docs**: new `docs/mcp.md`; README gains the package row and a usage note.

Not in this release: remote (streamable HTTP) servers, MCP OAuth, MCP resources
and MCP prompts. Upstream scope row 21 stays open for them.

Upstream is unchanged: the pin is still `9a1e8eb23` and the catalog is still
pi-ai 1.10.0 (1,693 models across 44 providers).

### v1.11.39
The fork's first release under its own module path. This repository is
`witsaba/go-pi`, a fork of `sky-valley/pi`; until now every Go module in the
tree still declared the upstream repository's path, so the fork could not be
imported as `github.com/witsaba/go-pi` — the module proxy rejects a module
whose declared path differs from the requested one, and every tag inherited
from `sky-valley/pi` points at a commit whose `go.mod` declares the old path.

Across the release:
- **The root module is `github.com/witsaba/go-pi`** (was
  `github.com/sky-valley/pi`): 420 import sites rewritten across `ai`, `agent`,
  `coding`, `cmd`, `chord`, `schema`, `telemetry`, `internal` and `env`.
- **`env/` is `github.com/witsaba/go-pi/env`** (was
  `github.com/sky-valley/pi/env`) and now requires the fork root, with a local
  `replace github.com/witsaba/go-pi => ../` so the submodule builds against the
  tree it lives in. A replace directive in a dependency module is ignored by
  consumers, so the published `env` module still resolves the root from the
  proxy.
- **`difftest/`** (module `pidiff`, internal, never published) requires and
  replaces the fork root.
- **The embedded pi-env daemons were regenerated** (`go generate ./...` in
  `env`): the daemon source changed, and `TestEmbeddedDaemonsAreCurrent`
  fails while the embedded binaries are stale.
- **The release automation follows the fork**: `.github/scripts/release.sh`
  defaults to `witsaba/go-pi`, and the env-bump step requires the fork root.
- **The docs and the local skills follow the fork**: README, `env/README`,
  `difftest/README`, `docs/UPSTREAM.md` (a new "Fork divergence" section),
  `docs/RELEASES.md`, and the `pi-sync` / `pi-triage` skills — the sync skill
  now carries a hard rule: never re-introduce `github.com/sky-valley/pi`.

Version: **v1.11.39**. The port's rule is that `major.minor` follows the
upstream pi-ai catalog's `major.minor` and the patch is the port's own
monotonic counter. That rule is deliberately broken once here: the module path
changed, so the fork needs its own minor line to mark the break, and the
patch counter continues where it was (38 → 39). The next upstream-crossing
release returns the line to following pi-ai.

Upstream is unchanged: the pin is still `9a1e8eb23` and the catalog is still
pi-ai 1.10.0 (1,693 models across 44 providers). This release ports nothing.
