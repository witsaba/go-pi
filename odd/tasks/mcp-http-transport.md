# MCP Streamable HTTP transport

Objective: let go-pi's MCP bridge connect to remote MCP servers over Streamable HTTP, with header value resolution and OAuth, mirroring upstream pi 1.10 behaviour on top of the pinned official Go SDK.
Branch: `feature/mcp-http-transport` (from `main` @ 11011ca). Delivery strategy: work-unit commits. Test runner: `go test ./...`.

## Specs

- **S1** — "implementing http/SSE transport on the MCP in go-pi"
  Acceptance: an `mcpServers` entry carrying a `url` (with or without `type: "http"`) connects to a remote MCP server and its tools are exposed through `Bridge.Tools()` and `CallTool` exactly like stdio tools (`mcp__<server>__<tool>`, 64-char cap unchanged).
  Constraint: "http/SSE" means the Streamable HTTP transport (2025-11-25 and the stateless 2026-07-28 revision); its SSE streaming inside POST responses is part of that transport, not the legacy HTTP+SSE transport.

- **S2** — Transport contract.
  Constraint: Streamable HTTP is provided by the pinned SDK's `mcp.StreamableClientTransport` (go-sdk v1.9.1, `mcp/streamable.go:2158-2205`); go-pi does not re-implement HTTP JSON-RPC or hand-set `Mcp-Session-Id` / `Mcp-Protocol-Version`. Protocol negotiation is the SDK's: `server/discover` first, legacy `initialize` at 2025-11-25 otherwise, accepting 2025-11-25, 2025-06-18, 2025-03-26, 2024-11-05.

- **S3** — Legacy SSE excluded.
  Constraint: `type: "sse"` is a per-server diagnostic reading `legacy SSE transport is not supported; use the streamable HTTP URL` (upstream wording); no Streamable HTTP → legacy SSE fallback exists; 405 on the GET stream means "no GET stream", not downgrade.

- **S4** — Config shape.
  Constraint: `type` accepts `""`, `"stdio"`, `"http"`, `"streamable-http"`. HTTP servers require `url` matching `^https?://`; a `url`-only entry is an HTTP server (upstream parity). HTTP servers accept `headers` (string map) and `oauth` (object). stdio entries keep `command`/`args`/`env`/`cwd` unchanged. New diagnostics: `unsupported type %q: use "stdio", "http" or "streamable-http"`, `missing url`, `url must be an http or https URL`, `missing command` (stdio, unchanged). The retired strings `unsupported type %q: only stdio servers are supported` and `url servers are not supported: only stdio servers are supported` are removed. Invalid entries are reported and skipped; other servers still connect.

- **S5** — Value resolution.
  Constraint: `env` values, `headers` values and `oauth.clientSecret` resolve `$VAR`, `${VAR}`, `!command` (whole value only) and the `$$` / `$!` escapes, at connect time. An unresolvable value skips that server with a diagnostic naming the variable or command (upstream wording: `Failed to resolve <desc> from environment variable: NAME`). Resolved values never appear in diagnostics, logs, or error text.

- **S6** — OAuth.
  Constraint: an HTTP server defaults to OAuth unless an `Authorization` header (case-insensitive) is configured. `oauth` fields mirror upstream: `clientId`, `clientSecret`, `callbackPort`, `callbackUrl`, `scope`, `clientName`, `clientRegistration` (`auto|dcr|cimd`), `authServerMetadataUrl`. The handler is `auth.NewAuthorizationCodeHandler` from the pinned SDK; go-pi supplies the embedder half: a loopback callback listener and URL presentation, token persistence policy, and the https/localhost URL rule for OAuth servers. Upstream's `auth: {provider}` has no equivalent in the Go SDK: an entry carrying `auth` is reported and skipped (`auth is only allowed in the global mcp.json` in a project file, `auth providers are not supported` otherwise) — recorded divergence.

- **S7** — No behavioural drift for stdio.
  Constraint: stdio servers, `--no-mcp`, `--trust-project`, tool naming, schema checks, pagination and result mapping are unchanged; the project file stays trust-gated.

- **S8** — Dependencies stay allowlisted.
  Constraint: the bridge adds no module outside the allowlist in `internal/policy/deps_test.go`; the go-sdk allowlist reason text is updated to name stdio and Streamable HTTP.

- **S9** — Docs.
  Constraint: `docs/mcp.md` drops "stdio servers and tools only" and documents the remote form, headers and OAuth; `docs/UPSTREAM.md` row 21 records what is now discharged and what remains (resources, prompts).

## Tasks

- **T1** — Extend `ServerConfig` (`headers`, `oauth`, `auth`) and validation for `http`/`streamable-http`, `sse` rejection, url scheme, missing command/url. Links S3, S4. Route: inline. Status: done. Commit: `15800a3`.
- **T2** — Config value resolution (`$VAR`/`${VAR}`/`!command`/escapes) with exact errors, applied to `env`, `headers`, `oauth.clientSecret`. Links S5. Route: inline. Status: done. Commit: `fc35580`.
- **T3** — Transport seam in `mcp/bridge.go`: split transport construction out of `connectServer` into stdio vs `StreamableClientTransport`; inject headers via the `HTTPClient` `RoundTripper` (never wrap the transport); HTTP session lifetime tied to the per-server context; connect/list-tools timeouts and diagnostics reused as-is. Links S1, S2, S4, S7. Route: inline. Status: done. Commit: `783de21`.
- **T4** — HTTP integration tests: `httptest.NewServer(mcp.NewStreamableHTTPHandler(...))` hosting `mcp.NewServer` + `AddTool`, covering stateful (2025-11-25 `initialize`, session DELETE on `Close`, 404 session expiry diagnostic) and stateless (2026-07-28 `Stateless: true`, `server/discover`) servers, header delivery, `405` GET-stream tolerance, skipped invalid entries alongside a healthy server. Links S1, S2, S4, S5. Route: worker. Status: done. Commit: `783de21`.
- **T5a** — Wire `auth.NewAuthorizationCodeHandler` into the Streamable HTTP transport: map `oauth` config to `AuthorizationCodeHandlerConfig`, attach the handler only when no `Authorization` header is configured. Links S6. Route: worker. Status: done. Commit: `e32fdf5`.
- **T5b** — Implement the embedder half of OAuth: an `AuthorizationCodeFetcher` that binds a loopback listener on callbackPort/callbackUrl, presents the authorization URL to the user, validates state/iss and returns code+state+iss; decide token persistence (in-memory per process) and record the choice; enforce the https/localhost URL rule for OAuth servers. Links S6. Route: worker. Status: done. Commit: `e32fdf5`.
- **T6** — Dependency policy: update the go-sdk allowlist reason; add `golang.org/x/oauth2` as a direct requirement if T5 imports it. Links S8. Route: inline. Status: done. Commit: `e32fdf5`.
- **T7** — Docs and parity ledger: `docs/mcp.md`, `docs/UPSTREAM.md` row 21. Links S9. Route: inline. Status: done.
- **T8** — Verification: `go test ./...`, differential check of stdio config/connect behaviour against the base commit (shared validation code changed), then RDD assess and independent verification for the named high-risk items. Links S3, S4, S5, S6. Route: gentle-ai-verify. Status: done.

## Risk

- T1: item 3 — the config format gains fields and two published diagnostic strings change.
- T2: item 3 — resolution semantics change what `env` values mean.
- T3/T4: item 2 — headers carry credentials; resolved values must never reach diagnostics.
- T5a/T5b: item 2 — OAuth tokens and client secrets, callback listener binding, token storage.
→ Verification rule fires: named items 2 and 3 → independent `gentle-ai-verify` after the candidate is complete; RDD assess on the work-unit commit.

## Log

- **L1** (2026-12-16) — User request, verbatim: "explore the MCP implementation, i need you web research about the latest MCP versions and contratcs and even check the MCP implementation for the original Pi agent and build a ODD plan for implementing http/SSE transport on the MCP in go-pi".
- **L2** (2026-12-16) — Scope decision (user): Streamable HTTP only; legacy HTTP+SSE excluded.
- **L3** (2026-12-16) — Scope decision (user): headers + `$VAR`/`${VAR}`/`!command` expansion + OAuth are in scope.
- **L4** (2026-12-16) — Research: current revision 2026-07-28 (stateless, POST-only); 2025-11-25 is the last revision with sessions, GET stream and `Last-Event-ID`; HTTP+SSE deprecated since 2025-03-26. Upstream pi 1.10.0 has its own `pi-mcp` with `StreamableHttpTransport`, no legacy SSE, no fallback. go-sdk v1.9.1 already negotiates 2026-07-28 via `server/discover` and falls back to `initialize` at 2025-11-25.
- **L5** (2026-12-16) — Open risk on the OAuth surface closed by probing go-sdk v1.9.1: `auth.AuthorizationCodeHandler` ships PRM/AS discovery, CIMD→pre-registered→DCR registration, PKCE, RFC 9207, refresh and `insufficient_scope` step-up; the embedder supplies `AuthorizationCodeFetcher` + `RedirectURL`; no loopback listener, no browser open, no token persistence. T5 split into T5a (wire handler) and T5b (callback fetcher + storage policy).
- **L6** (2026-12-16) — Worktree: `feature/mcp-http-transport` in `../go-pi-worktrees/mcp-http-transport` from `main` @ 11011ca.
- **L7** (2026-12-16) — Decisions recorded during implementation: (1) `oauth.authServerMetadataUrl` has no override in go-sdk v1.9.1's `AuthorizationCodeHandlerConfig`, so an entry carrying it is skipped with the diagnostic `oauth.authServerMetadataUrl is not supported by this build`; (2) `oauth.callbackUrl` must be an http loopback URL because go-pi serves the callback itself over plain HTTP; (3) OAuth tokens are in memory only (per process), nothing is written to disk; (4) upstream's `auth: {provider}` has no Go SDK equivalent — an entry carrying `auth` is reported and skipped; (5) an OAuth server's handshake is bounded by `oauthCallbackTimeout + 1m` (6 min) instead of the default connect timeout so the interactive sign-in is not cancelled at 15 s; (6) the OAuth callback fetcher prints the authorization URL to `Options.OAuthPrompt` (default stderr) and never launches a browser.
- **L8** (2026-12-16) — Work units and slice boundary: `15800a3` config validation + fields (381 lines), `fc35580` value resolution, `783de21` transport seam + HTTP integration tests, `e32fdf5` OAuth handler, loopback fetcher and dependency allowlist wording. The branch passes the ~400-line review slice; the delivery shape (chained PRs: config+resolution, transport, OAuth, docs) is chosen when publishing.
- **L9** (2026-12-16) — TDD note: T1 and T2 observed RED before their implementation; T3/T4 and T5a/T5b were written implementation-then-tests by the parent and the delegated workers (tests green on the same pass), so the RED phase was not observed there.
- **L10** (2026-12-16) — Verification evidence: `go test ./mcp/ ./cmd/pi/ ./internal/policy/` pass; `go vet ./mcp/` clean; `go test ./...` fails only in `./coding` with the three pre-existing failures recorded in `mcp-bridge.md` L12 (`TestLookupMacOSVariants`, `TestReadAbortEndsABlockedStream`, `TestLoadSkillsAndFormat`). Differential check (base `11011ca` vs branch, scratch copy in `/tmp`, not committed): stdio config loading is byte-identical for valid entries, project override, untrusted project, bad name, missing command and malformed file; only the intended changes differ — `http` entries are now accepted, `sse` reads `legacy SSE transport is not supported; use the streamable HTTP URL`, and an unknown type reads `unsupported type %q: use "stdio", "http" or "streamable-http"`.
- **L11** (2026-12-16) — Independent verifier (`gentle-ai-verify`): S1–S9 all met, no blockers. Advisories: A1 T3–T5 written tests-after (recorded in L9); A2 stale "Next step" sentence; A3 docs did not mention `$$` escaping for literal `$`; A4 `oauth.callbackPort` range not validated; A5 pre-existing unsanitized stdio stderr. A2/A3/A4 fixed and the verifier's durable probe committed as `mcp/verify_probe_test.go` (pins S4 diagnostics, S5 no-leak, same-origin redirect rejection, loopback callback rule). A5 left as follow-up.
- **L12** (2026-12-16) — First native review (lineage `review-a83b4b4efde0140d`, tier high, 2495 changed lines): `correction_required` with two CRITICAL findings, both corrected within the 150-line plan (140 diff lines): `R3-oauth-scheme-bypass` — the https/loopback OAuth rule is now enforced in `newOAuthHandler` (`mcp/oauth.go`), not only in the loader; `R4-001` — an `oauthInteraction` gate lets the handshake timer extend only while a sign-in actually waits for the user, so network setup keeps `Options.ConnectTimeout`.
- **L13** (2026-12-16) — The targeted validator rejected that correction (`oauth-timer-coupling` at `mcp/bridge.go:244-263`): the single handshake timer kept running during the sign-in and was only reset when it fired while active, so sign-in time was charged to the network budget and an extension outlived the sign-in. Lineage became `escalated` (stopped). Fixed in `6444cbf`: `awaitHandshake` pauses the network deadline while the fetcher waits for the user and restarts a fresh `ConnectTimeout` when the sign-in ends; `TestAwaitHandshakePausesTheNetworkDeadline` pins it.
- **L14** (2026-12-16) — Fresh native review (lineage `review-7ecb2ae97e72123c`, tier high, 2645 changed lines, 4 lenses): **approved**, authority burned. Non-blocking advisories left as follow-ups: R2-001..003, R3-001..005, R4-001..003 (scheme check in `secureForOAuth`, unreachable `resolveValues` branch, post-sign-in budget not pinned, `!command` outside the connect deadline and `sh` on Windows, callback listener race and `localhost` binding, `command`+`url` ambiguity, OAuth blocking subsequent servers, callback root-path/favicon race, 5-minute OAuth wait blocking serial connects).
