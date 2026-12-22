package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/witsaba/go-pi/agent"
	"github.com/witsaba/go-pi/ai"
)

// httpHelperTimeout is the connect budget of the HTTP tests: generous for a
// loopback server, short enough that a stuck handshake fails the test rather
// than hanging it.
const httpHelperTimeout = 10 * time.Second

// startHTTPHelper serves the helper MCP server on a real Streamable HTTP
// endpoint. opts configures the server handler; wrappers, when given, wrap the
// handler from the inside out.
func startHTTPHelper(t *testing.T, opts *mcpsdk.StreamableHTTPOptions, wrappers ...func(http.Handler) http.Handler) *httptest.Server {
	t.Helper()
	srv := newHelperServer()
	var handler http.Handler = mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return srv }, opts)
	for _, wrap := range wrappers {
		handler = wrap(handler)
	}
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	return ts
}

// httpConfig is a config with one Streamable HTTP server at url.
func httpConfig(url string) Config {
	return Config{Servers: map[string]ServerConfig{
		"remote": {URL: url},
	}}
}

// recordedRequest is one HTTP request a wrapper observed before the MCP
// handler saw it.
type recordedRequest struct {
	httpMethod string
	// rpcMethod is the JSON-RPC method of a POST body, empty otherwise.
	rpcMethod string
	headers   http.Header
}

// requestRecorder wraps an http.Handler and records every request it receives.
type requestRecorder struct {
	mu   sync.Mutex
	seen []recordedRequest
}

// wrap returns the recording middleware.
func (rr *requestRecorder) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := recordedRequest{httpMethod: r.Method, headers: r.Header.Clone()}
		if r.Method == http.MethodPost {
			body, err := io.ReadAll(r.Body)
			if err == nil {
				r.Body.Close()
				r.Body = io.NopCloser(bytes.NewReader(body))
				var msg struct {
					Method string `json:"method"`
				}
				if json.Unmarshal(body, &msg) == nil {
					rec.rpcMethod = msg.Method
				}
			}
		}
		rr.mu.Lock()
		rr.seen = append(rr.seen, rec)
		rr.mu.Unlock()
		next.ServeHTTP(w, r)
	})
}

// snapshot returns a copy of the requests recorded so far.
func (rr *requestRecorder) snapshot() []recordedRequest {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	return append([]recordedRequest(nil), rr.seen...)
}

// sawRPC reports whether a request for the JSON-RPC method was recorded.
func (rr *requestRecorder) sawRPC(method string) bool {
	for _, r := range rr.snapshot() {
		if r.rpcMethod == method {
			return true
		}
	}
	return false
}

// toolByName returns the named tool the bridge exposes.
func toolByName(t *testing.T, bridge *Bridge, name string) agent.AgentTool {
	t.Helper()
	for _, tool := range bridge.Tools() {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("no %s tool", name)
	return agent.AgentTool{}
}

// TestHTTPBridgeConnectsToAStatefulServer covers a Streamable HTTP server that
// keeps a session (the 2025-11-25 revision): the client probes server/discover,
// falls back to initialize, lists and calls tools, and ends the session with a
// DELETE carrying its Mcp-Session-Id when the bridge closes.
func TestHTTPBridgeConnectsToAStatefulServer(t *testing.T) {
	record := &requestRecorder{}
	ts := startHTTPHelper(t, nil, record.wrap)

	bridge := Connect(context.Background(), httpConfig(ts.URL), Options{ConnectTimeout: httpHelperTimeout})
	defer bridge.Close()

	if len(bridge.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %v, want none", bridge.Diagnostics)
	}
	if len(bridge.Servers) != 1 {
		t.Fatalf("servers = %d, want 1", len(bridge.Servers))
	}

	byName := map[string]bool{}
	for _, tool := range bridge.Tools() {
		byName[tool.Name] = true
	}
	for _, want := range []string{"mcp__remote__echo", "mcp__remote__image", "mcp__remote__broken"} {
		if !byName[want] {
			t.Errorf("tools = %v, want %q", byName, want)
		}
	}

	echo := toolByName(t, bridge, "mcp__remote__echo")
	res, err := echo.Execute(context.Background(), "call-1", map[string]any{"text": "hello"}, nil)
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if len(res.Content) != 1 {
		t.Fatalf("content = %v, want one block", res.Content)
	}
	text, ok := res.Content[0].(ai.TextContent)
	if !ok {
		t.Fatalf("content block = %T, want ai.TextContent", res.Content[0])
	}
	if text.Text != "echo: hello" {
		t.Errorf("text = %q, want %q", text.Text, "echo: hello")
	}

	if !record.sawRPC("initialize") {
		t.Errorf("the server saw no initialize request, want the legacy 2025-11-25 handshake")
	}

	if err := bridge.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	var sawDelete bool
	for _, r := range record.snapshot() {
		if r.httpMethod == http.MethodDelete {
			sawDelete = true
			if r.headers.Get("Mcp-Session-Id") == "" {
				t.Error("the DELETE that ended the session carried no Mcp-Session-Id")
			}
		}
	}
	if !sawDelete {
		t.Error("the server saw no DELETE request, want the session to be terminated on Close")
	}
}

// TestHTTPBridgeConnectsToAStatelessServer covers a sessionless Streamable
// HTTP server (the 2026-07-28 revision): the client's server/discover probe
// succeeds, so the legacy initialize handshake is never sent, and the tools
// are listed and callable.
func TestHTTPBridgeConnectsToAStatelessServer(t *testing.T) {
	record := &requestRecorder{}
	ts := startHTTPHelper(t, &mcpsdk.StreamableHTTPOptions{Stateless: true}, record.wrap)

	bridge := Connect(context.Background(), httpConfig(ts.URL), Options{ConnectTimeout: httpHelperTimeout})
	defer bridge.Close()

	if len(bridge.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %v, want none", bridge.Diagnostics)
	}
	if len(bridge.Servers) != 1 {
		t.Fatalf("servers = %d, want 1", len(bridge.Servers))
	}

	byName := map[string]bool{}
	for _, tool := range bridge.Tools() {
		byName[tool.Name] = true
	}
	for _, want := range []string{"mcp__remote__echo", "mcp__remote__image", "mcp__remote__broken"} {
		if !byName[want] {
			t.Errorf("tools = %v, want %q", byName, want)
		}
	}

	if !record.sawRPC("server/discover") {
		t.Error("the server saw no server/discover request, want the 2026-07-28 handshake")
	}
	if record.sawRPC("initialize") {
		t.Error("the server saw an initialize request, want the stateless server to answer server/discover")
	}
}

// TestHTTPBridgeSendsResolvedHeaders covers a config that resolves a header
// value from the environment: every request the server observes must carry the
// resolved headers.
func TestHTTPBridgeSendsResolvedHeaders(t *testing.T) {
	record := &requestRecorder{}
	ts := startHTTPHelper(t, nil, record.wrap)

	cfg := Config{Servers: map[string]ServerConfig{
		"remote": {
			URL: ts.URL,
			Headers: map[string]string{
				"Authorization": "Bearer $MCP_TEST_TOKEN",
				"X-Test":        "value",
			},
		},
	}}
	opts := Options{ConnectTimeout: httpHelperTimeout, Env: []string{"MCP_TEST_TOKEN=secret"}}
	bridge := Connect(context.Background(), cfg, opts)
	defer bridge.Close()

	if len(bridge.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %v, want none", bridge.Diagnostics)
	}
	if len(bridge.Servers) != 1 {
		t.Fatalf("servers = %d, want 1", len(bridge.Servers))
	}

	requests := record.snapshot()
	if len(requests) == 0 {
		t.Fatal("the server observed no requests")
	}
	for _, r := range requests {
		if got := r.headers.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("%s %s: Authorization = %q, want %q", r.httpMethod, r.rpcMethod, got, "Bearer secret")
		}
		if got := r.headers.Get("X-Test"); got != "value" {
			t.Errorf("%s %s: X-Test = %q, want %q", r.httpMethod, r.rpcMethod, got, "value")
		}
	}
}

// TestHTTPBridgeSkipsAServerWhoseHeaderCannotResolve covers a header that
// names an unset variable: the server must be skipped, with a diagnostic
// naming the header and the variable, and it must never be contacted.
func TestHTTPBridgeSkipsAServerWhoseHeaderCannotResolve(t *testing.T) {
	record := &requestRecorder{}
	ts := startHTTPHelper(t, nil, record.wrap)

	cfg := Config{Servers: map[string]ServerConfig{
		"remote": {
			URL:     ts.URL,
			Headers: map[string]string{"Authorization": "Bearer $MCP_TEST_MISSING_TOKEN"},
		},
	}}
	opts := Options{ConnectTimeout: httpHelperTimeout, Env: []string{"MCP_TEST_TOKEN=secret"}}
	bridge := Connect(context.Background(), cfg, opts)
	defer bridge.Close()

	if len(bridge.Servers) != 0 {
		t.Errorf("servers = %d, want none: the header cannot be resolved", len(bridge.Servers))
	}
	if len(bridge.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %v, want one", bridge.Diagnostics)
	}
	want := `Failed to resolve header "Authorization" from environment variable: MCP_TEST_MISSING_TOKEN`
	if !strings.Contains(bridge.Diagnostics[0].Message, want) {
		t.Errorf("diagnostic = %q, want it to contain %q", bridge.Diagnostics[0].Message, want)
	}
	if got := len(record.snapshot()); got != 0 {
		t.Errorf("the server observed %d requests, want none: the unresolved server must not connect", got)
	}
}

// TestHTTPBridgeToleratesA405GetStream covers a server that answers the
// standalone SSE GET with 405 Method Not Allowed: the stream is optional, so
// the server must still connect and list its tools.
func TestHTTPBridgeToleratesA405GetStream(t *testing.T) {
	record := &requestRecorder{}
	var mu sync.Mutex
	getAnswers := 0
	noGetStream := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				mu.Lock()
				getAnswers++
				mu.Unlock()
				w.Header().Set("Allow", http.MethodPost)
				http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	ts := startHTTPHelper(t, nil, noGetStream, record.wrap)

	bridge := Connect(context.Background(), httpConfig(ts.URL), Options{ConnectTimeout: httpHelperTimeout})
	defer bridge.Close()

	if len(bridge.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %v, want none", bridge.Diagnostics)
	}
	if len(bridge.Servers) != 1 {
		t.Fatalf("servers = %d, want 1", len(bridge.Servers))
	}
	if len(bridge.Tools()) == 0 {
		t.Error("tools = none, want the helper's tools")
	}
	mu.Lock()
	gets := getAnswers
	mu.Unlock()
	if gets == 0 {
		t.Error("the server saw no GET request, want the 405 tolerance to be exercised")
	}
}

// TestHTTPBridgeReportsAnExpiredSession covers a server that answers every
// request carrying a session ID with 404: the connect must fail promptly with
// a diagnostic about the connection or tool listing, neither hanging nor
// panicking.
func TestHTTPBridgeReportsAnExpiredSession(t *testing.T) {
	expired := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Mcp-Session-Id") != "" {
				http.Error(w, "session not found", http.StatusNotFound)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	ts := startHTTPHelper(t, nil, expired)

	start := time.Now()
	bridge := Connect(context.Background(), httpConfig(ts.URL), Options{ConnectTimeout: httpHelperTimeout})
	defer bridge.Close()
	elapsed := time.Since(start)

	if len(bridge.Servers) != 0 {
		t.Errorf("servers = %d, want none: the session is gone", len(bridge.Servers))
	}
	if len(bridge.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %v, want one for the expired session", bridge.Diagnostics)
	}
	msg := bridge.Diagnostics[0].Message
	if !strings.Contains(msg, "connect") && !strings.Contains(msg, "list tools") {
		t.Errorf("diagnostic = %q, want it to mention the connection or tool listing", msg)
	}
	if strings.Contains(msg, "timed out") {
		t.Errorf("diagnostic = %q, want the session expiry reported, not the connect timeout", msg)
	}
	if elapsed >= httpHelperTimeout {
		t.Errorf("Connect took %s, want it to stop before the connect timeout", elapsed)
	}
}

// TestHTTPBridgeKeepsValidServersWhenAnEntryIsInvalid covers a config file with
// one healthy Streamable HTTP server and one legacy SSE entry: the invalid
// entry is reported and skipped, and the healthy server still connects.
func TestHTTPBridgeKeepsValidServersWhenAnEntryIsInvalid(t *testing.T) {
	ts := startHTTPHelper(t, nil)

	path := filepath.Join(t.TempDir(), "mcp.json")
	content := `{"mcpServers":{"remote":{"url":` + strconv.Quote(ts.URL) + `},"legacy":{"type":"sse","url":"https://example.com/sse"}}}`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	cfg, err := Loader{GlobalPath: path}.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Servers) != 1 {
		t.Fatalf("config servers = %v, want only remote", cfg.Servers)
	}
	if len(cfg.Diagnostics) != 1 {
		t.Fatalf("config diagnostics = %v, want one for legacy", cfg.Diagnostics)
	}
	if cfg.Diagnostics[0].Server != "legacy" {
		t.Errorf("diagnostic server = %q, want legacy", cfg.Diagnostics[0].Server)
	}
	if !strings.Contains(cfg.Diagnostics[0].Message, "legacy SSE transport is not supported") {
		t.Errorf("diagnostic = %q, want the legacy SSE rejection", cfg.Diagnostics[0].Message)
	}

	bridge := Connect(context.Background(), cfg, Options{ConnectTimeout: httpHelperTimeout})
	defer bridge.Close()
	if len(bridge.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %v, want none: the valid server connects", bridge.Diagnostics)
	}
	if len(bridge.Servers) != 1 || bridge.Servers[0].Name != "remote" {
		t.Fatalf("servers = %v, want only remote", bridge.Servers)
	}
	if len(bridge.Tools()) == 0 {
		t.Error("tools = none, want the remote server's tools")
	}
}
