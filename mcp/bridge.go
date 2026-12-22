package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/witsaba/go-pi/agent"
	"github.com/witsaba/go-pi/ai"
)

// ClientName and ClientVersion identify this client to MCP servers.
const (
	ClientName    = "go-pi"
	ClientVersion = "1.11.39"
)

// DefaultConnectTimeout bounds how long one server may take to start and
// answer its first request.
const DefaultConnectTimeout = 15 * time.Second

// DefaultCallTimeout bounds how long one tool call may take. A server that
// accepts a call and never answers must not stall the model's tool execution:
// the call fails once the bound elapses, leaving the server connected for the
// calls that do answer.
const DefaultCallTimeout = 2 * time.Minute

// stderrLimit bounds how much of a server's stderr is kept for diagnostics.
const stderrLimit = 8 * 1024

// Options configure how the bridge starts MCP servers.
type Options struct {
	// ConnectTimeout bounds the time one server may take to start and answer
	// its first request. Zero means DefaultConnectTimeout.
	ConnectTimeout time.Duration
	// CallTimeout bounds the time one tool call may take. Zero means
	// DefaultCallTimeout. A caller that passes its own deadline keeps it when
	// that deadline is earlier.
	CallTimeout time.Duration
	// Env is the environment the server processes inherit. Empty means the
	// current process's environment.
	Env []string
	// WorkDir is the working directory of the server processes that do not
	// name one of their own.
	WorkDir string
	// OAuthPrompt receives the authorization URL when a remote server needs
	// OAuth. Zero means os.Stderr.
	OAuthPrompt io.Writer
	// oauth records whether an interactive authorization is in progress for
	// the connect in progress, so the handshake deadline can give the user's
	// sign-in its own budget. Connect sets it per call.
	oauth *oauthInteraction
}

func (o Options) connectTimeout() time.Duration {
	if o.ConnectTimeout > 0 {
		return o.ConnectTimeout
	}
	return DefaultConnectTimeout
}

func (o Options) callTimeout() time.Duration {
	if o.CallTimeout > 0 {
		return o.CallTimeout
	}
	return DefaultCallTimeout
}

// Bridge holds the MCP servers a session is connected to and the tools they
// expose.
type Bridge struct {
	// Servers are the servers that connected, in server-name order.
	Servers []*Server
	// Diagnostics reports the servers that could not be connected.
	Diagnostics []Diagnostic

	cancel context.CancelFunc
}

// Connect starts every server in cfg and connects to it over stdio or
// Streamable HTTP.
//
// A server that fails to start is reported as a diagnostic and skipped: one
// broken server must not cost the session its other servers. Connect returns
// a bridge that is always usable; check Diagnostics for what did not connect.
func Connect(ctx context.Context, cfg Config, opts Options) *Bridge {
	bridgeCtx, cancel := context.WithCancel(ctx)
	b := &Bridge{cancel: cancel}
	opts.oauth = newOAuthInteraction()
	for _, name := range sortedKeys(cfg.Servers) {
		srv, err := connectServer(bridgeCtx, name, cfg.Servers[name], opts)
		if err != nil {
			b.Diagnostics = append(b.Diagnostics, Diagnostic{Server: name, Message: err.Error()})
			continue
		}
		b.Servers = append(b.Servers, srv)
	}
	return b
}

// Close disconnects every server and stops its process.
func (b *Bridge) Close() error {
	var firstErr error
	for _, srv := range b.Servers {
		if err := srv.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if b.cancel != nil {
		b.cancel()
	}
	return firstErr
}

// Tools returns the pi tools the connected servers expose, named
// "mcp__<server>__<tool>".
func (b *Bridge) Tools() []agent.AgentTool {
	var out []agent.AgentTool
	seen := map[string]bool{}
	for _, srv := range b.Servers {
		for _, def := range srv.Tools {
			tool, err := srv.tool(def)
			if err != nil {
				b.Diagnostics = append(b.Diagnostics, Diagnostic{Server: srv.Name, Message: err.Error()})
				continue
			}
			if seen[tool.Name] {
				b.Diagnostics = append(b.Diagnostics, Diagnostic{
					Server:  srv.Name,
					Message: fmt.Sprintf("tool %q exposes the same name as another tool; skipped", def.Name),
				})
				continue
			}
			seen[tool.Name] = true
			out = append(out, tool)
		}
	}
	return out
}

// Server is one connected MCP server.
type Server struct {
	// Name is the server's name in the configuration.
	Name string
	// Tools are the tools the server announced.
	Tools []*mcpsdk.Tool

	session     *mcpsdk.ClientSession
	callTimeout time.Duration
	cancel      context.CancelFunc
}

// Close disconnects the server and stops its process.
func (s *Server) Close() error {
	var firstErr error
	if s.session != nil {
		if err := s.session.Close(); err != nil {
			firstErr = err
		}
	}
	if s.cancel != nil {
		s.cancel()
	}
	return firstErr
}

// ToolName is the name a server's tool is exposed under. Characters a
// provider does not accept in a tool name are replaced with "_", and the
// result is bounded to the provider's limit, so an unusual server tool name
// cannot make the provider reject the whole tool declaration.
func ToolName(server, tool string) string {
	prefix := "mcp__" + sanitizeToolName(server) + "__"
	body := sanitizeToolName(tool)
	const maxToolName = 64
	if room := maxToolName - len(prefix); room < 1 {
		// The server name alone fills the limit: cut the prefix so the tool
		// still gets a name instead of an empty one.
		return truncateName(prefix, maxToolName)
	} else if len(body) > room {
		body = truncateName(body, room)
	}
	if body == "" {
		return truncateName(prefix, maxToolName)
	}
	return prefix + body
}

// sanitizeToolName keeps the characters a provider accepts in a tool name.
func sanitizeToolName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	return b.String()
}

func truncateName(name string, limit int) string {
	if len(name) <= limit {
		return name
	}
	return name[:limit]
}

// connectServer starts one server and lists its tools.
func connectServer(parent context.Context, name string, sc ServerConfig, opts Options) (*Server, error) {
	// The server's context outlives the handshake: the SDK ties the session
	// to the context it was connected with, so the same context owns the
	// process (or the HTTP session) and the session.
	srvCtx, srvCancel := context.WithCancel(parent)

	transport, stderr, err := serverTransport(srvCtx, sc, opts)
	if err != nil {
		srvCancel()
		return nil, err
	}
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: ClientName, Version: ClientVersion}, nil)

	done := make(chan connectResult, 1)
	go func() {
		session, err := client.Connect(srvCtx, transport, nil)
		done <- connectResult{session: session, err: err}
	}()

	res, timedOut := awaitHandshake(done, opts.connectTimeout(), opts.oauth)
	if timedOut {
		// Stop the process; the pending connect then fails and its goroutine
		// returns.
		srvCancel()
		<-done
		return nil, fmt.Errorf("connect: timed out after %s%s", opts.connectTimeout(), stderrSuffix(stderr))
	}
	if res.err != nil {
		srvCancel()
		return nil, fmt.Errorf("connect: %w%s", res.err, stderrSuffix(stderr))
	}
	session := res.session

	// Tool discovery gets its own deadline: the connect timeout covers the
	// handshake, and a server that completes it and then never answers
	// tools/list must not block the session's startup forever.
	listCtx, listCancel := context.WithTimeout(srvCtx, opts.connectTimeout())
	tools, err := listTools(listCtx, session)
	listCancel()
	if err != nil {
		srvCancel()
		return nil, fmt.Errorf("list tools: %w%s", err, stderrSuffix(stderr))
	}

	return &Server{
		Name:        name,
		Tools:       tools,
		session:     session,
		callTimeout: opts.callTimeout(),
		cancel:      srvCancel,
	}, nil
}

// serverTransport builds the MCP transport for one server entry: a stdio
// command for stdio servers, or a Streamable HTTP client for remote ones. The
// returned stderr buffer is nil for HTTP servers.
func serverTransport(ctx context.Context, sc ServerConfig, opts Options) (mcpsdk.Transport, *boundedBuffer, error) {
	if isHTTPConfig(sc) {
		t, err := streamableTransport(ctx, sc, opts)
		return t, nil, err
	}
	env, err := resolveEnvValues(ctx, sc.Env, opts)
	if err != nil {
		return nil, nil, err
	}
	cmd := exec.CommandContext(ctx, sc.Command, sc.Args...)
	cmd.Env = serverEnv(opts.Env, env)
	cmd.Dir = sc.Cwd
	if cmd.Dir == "" {
		cmd.Dir = opts.WorkDir
	}
	stderr := &boundedBuffer{limit: stderrLimit}
	cmd.Stderr = stderr
	return &mcpsdk.CommandTransport{Command: cmd}, stderr, nil
}

// streamableTransport builds the Streamable HTTP transport for a remote
// server. Protocol version negotiation, session handling (Mcp-Session-Id,
// the standalone GET stream, DELETE on close) and retries belong to the SDK's
// transport; go-pi only supplies the endpoint, the headers and (when
// configured) the OAuth handler.
func streamableTransport(ctx context.Context, sc ServerConfig, opts Options) (mcpsdk.Transport, error) {
	headers, err := resolveHeaderValues(ctx, sc.Headers, opts)
	if err != nil {
		return nil, err
	}
	t := &mcpsdk.StreamableClientTransport{Endpoint: sc.URL}
	if len(headers) > 0 {
		t.HTTPClient = &http.Client{Transport: headerTransport{headers: headers}}
	}
	if usesOAuth(sc) {
		handler, err := newOAuthHandler(ctx, sc, opts)
		if err != nil {
			return nil, err
		}
		t.OAuthHandler = handler
	}
	return t, nil
}

// headerTransport adds the configured headers to every request the MCP
// transport sends. Headers are injected at the HTTP client layer rather than
// by wrapping the transport: the SDK's transport is consulted through optional
// interfaces a wrapper would hide, which would silently disable session
// callbacks such as the standalone SSE stream.
//
// The SDK restricts redirects to the request's origin unless the client sets
// CheckRedirect, so a configured client keeps credential headers from
// following an off-origin redirect.
type headerTransport struct {
	base    http.RoundTripper
	headers map[string]string
}

func (h headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := h.base
	if base == nil {
		base = http.DefaultTransport
	}
	clone := req.Clone(req.Context())
	for k, v := range h.headers {
		clone.Header.Set(k, v)
	}
	return base.RoundTrip(clone)
}

// connectResult is one server's handshake outcome.
type connectResult struct {
	session *mcpsdk.ClientSession
	err     error
}

// awaitHandshake waits for a server handshake. The network wait is bounded by
// timeout; while an OAuth sign-in waits for the user the deadline is paused
// (the sign-in has the fetcher's own timeout), and when the sign-in ends the
// remaining network work gets a fresh timeout budget. timedOut reports an
// expired network budget.
func awaitHandshake(done <-chan connectResult, timeout time.Duration, interaction *oauthInteraction) (connectResult, bool) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	events := interaction.Events()
	for {
		select {
		case res := <-done:
			return res, false
		case <-events:
			if interaction.Active() {
				// The sign-in waits for the user: pause the network deadline
				// instead of charging the sign-in against it.
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				continue
			}
			timer.Reset(timeout)
		case <-timer.C:
			return connectResult{}, true
		}
	}
}

// listTools asks the server for every tool it exposes, following the
// pagination cursor.
func listTools(ctx context.Context, session *mcpsdk.ClientSession) ([]*mcpsdk.Tool, error) {
	return listAllTools(func(cursor string) ([]*mcpsdk.Tool, string, error) {
		res, err := session.ListTools(ctx, &mcpsdk.ListToolsParams{Cursor: cursor})
		if err != nil {
			return nil, "", err
		}
		return res.Tools, res.NextCursor, nil
	})
}

// maxToolPages bounds how many pages of a paginated tool list are followed,
// so a server that keeps inventing new cursors cannot make discovery run on.
const maxToolPages = 1000

// listAllTools collects every page of a paginated list.
//
// A server that keeps handing back the same cursor would otherwise be followed
// forever, keeping the session from ever starting, so a repeated cursor ends
// the listing with an error; so does running past maxToolPages.
func listAllTools(list func(cursor string) (tools []*mcpsdk.Tool, next string, err error)) ([]*mcpsdk.Tool, error) {
	var tools []*mcpsdk.Tool
	var cursor string
	seen := map[string]bool{}
	for page := 0; ; page++ {
		if page >= maxToolPages {
			return nil, fmt.Errorf("the server's tool list has more than %d pages", maxToolPages)
		}
		items, next, err := list(cursor)
		if err != nil {
			return nil, err
		}
		tools = append(tools, items...)
		if next == "" {
			return tools, nil
		}
		if seen[next] {
			return nil, fmt.Errorf("pagination cursor %q repeated: the server's tool list does not terminate", next)
		}
		seen[next] = true
		cursor = next
	}
}

// tool turns one MCP tool into the pi tool the model calls.
func (s *Server) tool(def *mcpsdk.Tool) (agent.AgentTool, error) {
	if def == nil || def.Name == "" {
		return agent.AgentTool{}, fmt.Errorf("tool without a name")
	}
	params := &ai.Schema{}
	if def.InputSchema != nil {
		raw, err := json.Marshal(def.InputSchema)
		if err != nil {
			return agent.AgentTool{}, fmt.Errorf("tool %q: encode input schema: %w", def.Name, err)
		}
		if trimmed := strings.TrimSpace(string(raw)); trimmed != "" && trimmed != "null" {
			if err := json.Unmarshal(raw, params); err != nil {
				return agent.AgentTool{}, fmt.Errorf("tool %q: decode input schema: %w", def.Name, err)
			}
		}
	}
	// A tool's arguments are always an object. A schema that says otherwise,
	// or that carries a "type" the schema model could not read, would be sent
	// to the provider as an invalid declaration and fail every call.
	if params.Type == "" && len(params.Extra) == 0 {
		params.Type = "object"
	}
	if err := checkObjectSchema(params); err != nil {
		return agent.AgentTool{}, fmt.Errorf("tool %q: %w", def.Name, err)
	}
	if params.Type == "object" && params.Properties == nil {
		params.Properties = map[string]*ai.Schema{}
	}

	name := ToolName(s.Name, def.Name)
	return agent.AgentTool{
		Name:        name,
		Description: def.Description,
		Parameters:  params,
		Label:       name,
		Execute: func(ctx context.Context, toolCallID string, args map[string]any, onUpdate agent.ToolUpdateFunc) (agent.AgentToolResult, error) {
			if s.callTimeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, s.callTimeout)
				defer cancel()
			}
			res, err := s.session.CallTool(ctx, &mcpsdk.CallToolParams{Name: def.Name, Arguments: args})
			if err != nil {
				return agent.AgentToolResult{}, fmt.Errorf("call %s: %w", def.Name, err)
			}
			return agent.AgentToolResult{
				Content:           mapContent(res.Content),
				StructuredContent: res.StructuredContent,
				IsError:           res.IsError,
			}, nil
		},
	}, nil
}

// checkObjectSchema rejects an input schema that is not an object schema.
func checkObjectSchema(params *ai.Schema) error {
	// "type" that the schema model could not read lands in Extra; it was not a
	// type name, so the declaration would carry the original value as well.
	if _, bad := params.Extra["type"]; bad {
		return fmt.Errorf("input schema has a type that is not a single type name")
	}
	if params.Type != "object" {
		return fmt.Errorf("input schema type %q is not object", params.Type)
	}
	return nil
}

// mapContent turns MCP content into the content the model sees.
func mapContent(content []mcpsdk.Content) ai.ContentList {
	out := ai.ContentList{}
	for _, c := range content {
		switch t := c.(type) {
		case *mcpsdk.TextContent:
			out = append(out, ai.TextContent{Text: t.Text})
		case *mcpsdk.ImageContent:
			out = append(out, ai.ImageContent{
				Data:     base64.StdEncoding.EncodeToString(t.Data),
				MimeType: t.MIMEType,
			})
		case *mcpsdk.EmbeddedResource:
			out = append(out, ai.TextContent{Text: resourceText(t.Resource)})
		case *mcpsdk.AudioContent:
			out = append(out, ai.TextContent{Text: fmt.Sprintf("[audio content omitted: %s]", t.MIMEType)})
		default:
			out = append(out, ai.TextContent{Text: fmt.Sprintf("[unsupported MCP content: %T]", c)})
		}
	}
	return out
}

// resourceText renders an embedded resource as text.
func resourceText(res *mcpsdk.ResourceContents) string {
	if res == nil {
		return "[embedded resource]"
	}
	if res.Text != "" {
		return res.Text
	}
	if res.URI != "" {
		return fmt.Sprintf("[embedded resource: %s]", res.URI)
	}
	return "[embedded resource]"
}

// serverEnv builds a server process's environment: the inherited one, plus
// the server's own variables.
func serverEnv(base []string, extra map[string]string) []string {
	if len(base) == 0 {
		base = os.Environ()
	}
	if len(extra) == 0 {
		return base
	}
	env := make([]string, 0, len(base)+len(extra))
	for _, kv := range base {
		if key, _, ok := strings.Cut(kv, "="); ok {
			if _, overridden := extra[key]; overridden {
				continue
			}
		}
		env = append(env, kv)
	}
	for k, v := range extra {
		env = append(env, k+"="+v)
	}
	return env
}

// stderrSuffix renders a server's captured stderr for an error message.
func stderrSuffix(stderr *boundedBuffer) string {
	if stderr == nil {
		return ""
	}
	text := strings.TrimSpace(stderr.String())
	if text == "" {
		return ""
	}
	return " (server stderr: " + text + ")"
}

// boundedBuffer keeps the first limit bytes written to it.
type boundedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if remaining := b.limit - b.buf.Len(); remaining > 0 {
		if len(p) > remaining {
			b.buf.Write(p[:remaining])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string { return b.buf.String() }
