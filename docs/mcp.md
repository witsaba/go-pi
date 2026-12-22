# MCP servers in go-pi

go-pi can start MCP (Model Context Protocol) servers and hand their tools to the model.
A server's tool becomes a normal pi tool named `mcp__<server>__<tool>`, so the model
calls it like any other tool.

This build supports **stdio and Streamable HTTP servers, and tools only**: local servers
started as child processes and remote servers reached over HTTP, with their tools exposed
to the model. Legacy HTTP+SSE servers, OAuth auth providers, MCP resources and MCP
prompts are not supported yet.

## Quick path

1. Write `~/.pi/agent/mcp.json` (your own servers) or `<project>/.pi/mcp.json` (a
   repository's servers):

   ```json
   {
     "mcpServers": {
       "docs": {
         "command": "npx",
         "args": ["-y", "@modelcontextprotocol/server-filesystem", "."]
       }
     }
   }
   ```

2. Start pi. The banner names the servers that connected:

   ```
   pi (go) · anthropic/claude-opus-5-5 · cwd /work/project · mcp: docs
   ```

3. Ask for the tool. The model sees `mcp__docs__read_file` and calls it.

For a remote server, configure its Streamable HTTP endpoint:

```json
{
  "mcpServers": {
    "remote": {
      "url": "https://mcp.example.com/mcp",
      "headers": {"Authorization": "Bearer $MCP_TOKEN"}
    }
  }
}
```

An HTTP server with no `Authorization` header authorizes with OAuth: pass `--trust-project`
to trust a project file, and when the server asks for authorization go-pi prints the
sign-in URL to stderr and waits for the loopback callback.

A project's `mcp.json` is read only when the project is trusted — pass
`--trust-project` to the CLI, or set `SessionOptions.TrustProject` in the SDK. Without
that signal the file is ignored and the servers it names never start, because a
repository must not be able to make the agent run arbitrary commands.

## Details

| Topic | Decision |
|---|---|
| Config keys | stdio: `command`, `args`, `env`, `cwd`; HTTP: `url`, `headers`, `oauth`; `type`: `stdio`, `http`, `streamable-http` |
| Global file | `~/.pi/agent/mcp.json` |
| Project file | `<cwd>/.pi/mcp.json`, or `<cwd>/.mcp.json` when the first does not exist |
| Precedence | The project file overrides a global entry with the same server name |
| Server names | Letters, digits, `-` and `_`; the name becomes part of the tool name |
| Tool names | `mcp__<server>__<tool>` |
| Tool schema | The server's own input schema, validated against the model's arguments |
| Results | Text and image content; embedded resources become text; other content types are named, not dropped |
| Failure | A server that cannot start is reported and skipped; the other servers keep working |
| Disable | `pi --no-mcp` skips every configured server |
| Transports | stdio and Streamable HTTP; a `url` without `type` is a Streamable HTTP server; the legacy `sse` type is reported and skipped |
| Protocol versions | Negotiated by the MCP SDK: stateless 2026-07-28 via `server/discover`, otherwise `initialize` at 2025-11-25 |
| Value resolution | `env` values, `headers` values and `oauth.clientSecret` accept `$VAR`, `${VAR}`, a leading `!command`, and the `$$` / `$!` escapes; write `$$` for a literal `$` |
| OAuth | The default for an HTTP server without an `Authorization` header. `oauth` configures `clientId`, `clientSecret`, `callbackPort`, `callbackUrl` (http on loopback), `scope`, `clientName`, `clientRegistration` (`auto`/`dcr`/`cimd`); the endpoint must be https or http on `localhost`, `127.0.0.1` or `[::1]` |
| OAuth tokens | Held in memory per process, never written to disk; a new process signs in again |
| Not supported | Legacy HTTP+SSE, `auth: {provider}` entries, `oauth.authServerMetadataUrl`, MCP resources, MCP prompts |

## SDK use

```go
cfg, err := mcp.DefaultLoader(cwd, trustProject).Load()
if err != nil {
	return err
}
bridge := mcp.Connect(ctx, cfg, mcp.Options{WorkDir: cwd})
defer bridge.Close()

sess, err := coding.NewSession(coding.SessionOptions{
	Model:       model,
	Cwd:         cwd,
	CustomTools: bridge.Tools(),
})
```

`bridge.Tools()` returns `[]agent.AgentTool`; `bridge.Diagnostics` holds the servers that
did not connect and why. `mcp.Options.OAuthPrompt` (default stderr) receives the
authorization URL when a server needs OAuth.

## Checklist

- [ ] `mcp.json` parses and every entry has a `command` (stdio) or a `url` (HTTP).
- [ ] The project file is read only when the project is trusted.
- [ ] The server's tools appear to the model as `mcp__<server>__<tool>`.
- [ ] A tool call returns the server's content, and a failing tool reports an error.
- [ ] A remote server connects over Streamable HTTP; a `type: "sse"` entry is reported, not run.

## Next step

Upstream pi's MCP support is larger: resources, prompts, persisted OAuth tokens and
`auth: {provider}` entries. This port tracks that work in `docs/UPSTREAM.md` (scope row
21); the bridge here covers stdio and Streamable HTTP servers with header resolution and
OAuth sign-in, and the tools subset. MCP resources, prompts, persisted OAuth tokens and
`auth: {provider}` entries remain unported.
