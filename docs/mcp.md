# MCP servers in go-pi

go-pi can start MCP (Model Context Protocol) servers and hand their tools to the model.
A server's tool becomes a normal pi tool named `mcp__<server>__<tool>`, so the model
calls it like any other tool.

This build supports **stdio servers and tools only**: local servers started as child
processes, and their tools exposed to the model. Remote (streamable HTTP) servers, OAuth,
MCP resources and MCP prompts are not supported yet.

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

A project's `mcp.json` is read only when the project is trusted — pass
`--trust-project` to the CLI, or set `SessionOptions.TrustProject` in the SDK. Without
that signal the file is ignored and the servers it names never start, because a
repository must not be able to make the agent run arbitrary commands.

## Details

| Topic | Decision |
|---|---|
| Configuration file | `mcpServers` map: `{"<name>": {"command": "...", "args": [...], "env": {...}, "cwd": "..."}}` |
| Global file | `~/.pi/agent/mcp.json` |
| Project file | `<cwd>/.pi/mcp.json`, or `<cwd>/.mcp.json` when the first does not exist |
| Precedence | The project file overrides a global entry with the same server name |
| Server names | Letters, digits, `-` and `_`; the name becomes part of the tool name |
| Tool names | `mcp__<server>__<tool>` |
| Tool schema | The server's own input schema, validated against the model's arguments |
| Results | Text and image content; embedded resources become text; other content types are named, not dropped |
| Failure | A server that cannot start is reported and skipped; the other servers keep working |
| Disable | `pi --no-mcp` skips every configured server |
| Transports | stdio only; a `url` or a non-`stdio` `type` is reported and skipped |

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
did not connect and why.

## Checklist

- [ ] `mcp.json` parses and every entry has a `command`.
- [ ] The project file is read only when the project is trusted.
- [ ] The server's tools appear to the model as `mcp__<server>__<tool>`.
- [ ] A tool call returns the server's content, and a failing tool reports an error.

## Next step

Upstream pi's MCP support is larger: remote servers, OAuth, resources and prompts. This
port tracks that work in `docs/UPSTREAM.md` (scope row 21); the bridge here covers the
stdio and tools subset of it.
