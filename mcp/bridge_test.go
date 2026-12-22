package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/witsaba/go-pi/agent"
	"github.com/witsaba/go-pi/ai"
)

// helperEnv makes the test binary serve an MCP server over stdio instead of
// running the tests.
const helperEnv = "GO_PI_MCP_HELPER"

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == "1" {
		if err := serveHelper(); err != nil {
			fmt.Fprintf(os.Stderr, "helper: %v\n", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// newHelperServer builds the MCP server the tests expose: the echo, image,
// broken and hang tools. It carries no transport, so a test can serve it over
// stdio or Streamable HTTP.
func newHelperServer() *mcpsdk.Server {
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "helper", Version: "1.0.0"}, nil)

	srv.AddTool(&mcpsdk.Tool{
		Name:        "echo",
		Description: "echo the text back",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"text": map[string]any{"type": "string", "description": "the text"},
			},
			"required": []string{"text"},
		},
	}, func(_ context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
		var args struct {
			Text string `json:"text"`
		}
		if len(req.Params.Arguments) > 0 {
			if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
				return nil, err
			}
		}
		return &mcpsdk.CallToolResult{
			Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "echo: " + args.Text}},
		}, nil
	})

	srv.AddTool(&mcpsdk.Tool{
		Name:        "image",
		Description: "return a picture",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	}, func(_ context.Context, _ *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
		return &mcpsdk.CallToolResult{
			Content: []mcpsdk.Content{
				&mcpsdk.ImageContent{Data: []byte{1, 2, 3}, MIMEType: "image/png"},
			},
		}, nil
	})

	srv.AddTool(&mcpsdk.Tool{
		Name:        "broken",
		Description: "always fails",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	}, func(_ context.Context, _ *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
		return &mcpsdk.CallToolResult{
			Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "the server could not do that"}},
			IsError: true,
		}, nil
	})

	srv.AddTool(&mcpsdk.Tool{
		Name:        "hang",
		Description: "never answers",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})

	return srv
}

// serveHelper runs an MCP server with a few tools over stdio.
func serveHelper() error {
	srv := newHelperServer()

	if os.Getenv(helperSlowListEnv) != "" {
		// A server that completes the handshake and then never answers
		// tools/list.
		srv.AddReceivingMiddleware(func(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
			return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
				if method == "tools/list" {
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return next(ctx, method, req)
			}
		})
	}

	return srv.Run(context.Background(), &mcpsdk.StdioTransport{})
}

// helperConfig is the configuration of the helper server.
func helperConfig() Config {
	return Config{Servers: map[string]ServerConfig{
		"helper": {
			Command: os.Args[0],
			Env:     map[string]string{helperEnv: "1"},
		},
	}}
}

func TestBridgeExposesServerTools(t *testing.T) {
	bridge := Connect(context.Background(), helperConfig(), Options{ConnectTimeout: 30 * time.Second})
	defer bridge.Close()

	if len(bridge.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %v, want none", bridge.Diagnostics)
	}
	if len(bridge.Servers) != 1 {
		t.Fatalf("servers = %d, want 1", len(bridge.Servers))
	}

	tools := bridge.Tools()
	byName := map[string]int{}
	for _, tool := range tools {
		byName[tool.Name]++
	}
	for _, want := range []string{"mcp__helper__echo", "mcp__helper__image", "mcp__helper__broken"} {
		if byName[want] != 1 {
			t.Fatalf("tools = %v, want exactly one %q", byName, want)
		}
	}
}

func TestBridgeToolCarriesTheServerSchema(t *testing.T) {
	bridge := Connect(context.Background(), helperConfig(), Options{ConnectTimeout: 30 * time.Second})
	defer bridge.Close()

	var echo *ai.Schema
	for _, tool := range bridge.Tools() {
		if tool.Name == "mcp__helper__echo" {
			echo = tool.Parameters
		}
	}
	if echo == nil {
		t.Fatal("no mcp__helper__echo tool")
	}
	if echo.Type != "object" {
		t.Errorf("schema type = %q, want object", echo.Type)
	}
	text, ok := echo.Properties["text"]
	if !ok {
		t.Fatalf("schema properties = %v, want a text property", echo.Properties)
	}
	if text.Type != "string" {
		t.Errorf("text property type = %q, want string", text.Type)
	}
	if len(echo.Required) != 1 || echo.Required[0] != "text" {
		t.Errorf("required = %v, want [text]", echo.Required)
	}
}

func TestBridgeToolName(t *testing.T) {
	if got := ToolName("docs", "search"); got != "mcp__docs__search" {
		t.Errorf("ToolName = %q, want mcp__docs__search", got)
	}
}

func TestBridgeToolDescription(t *testing.T) {
	bridge := Connect(context.Background(), helperConfig(), Options{ConnectTimeout: 30 * time.Second})
	defer bridge.Close()

	for _, tool := range bridge.Tools() {
		if tool.Name == "mcp__helper__echo" {
			if tool.Description != "echo the text back" {
				t.Errorf("description = %q, want the server's", tool.Description)
			}
			return
		}
	}
	t.Fatal("no mcp__helper__echo tool")
}

func TestBridgeCallsAServerTool(t *testing.T) {
	bridge := Connect(context.Background(), helperConfig(), Options{ConnectTimeout: 30 * time.Second})
	defer bridge.Close()

	var call func(ctx context.Context, params map[string]any) (agent.AgentToolResult, error)
	for _, tool := range bridge.Tools() {
		if tool.Name == "mcp__helper__echo" {
			call = func(ctx context.Context, params map[string]any) (agent.AgentToolResult, error) {
				return tool.Execute(ctx, "call-1", params, nil)
			}
		}
	}
	if call == nil {
		t.Fatal("no mcp__helper__echo tool")
	}

	res, err := call(context.Background(), map[string]any{"text": "hello"})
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
	if res.IsError {
		t.Error("IsError = true, want false")
	}
}

func TestBridgeReportsAFailingTool(t *testing.T) {
	bridge := Connect(context.Background(), helperConfig(), Options{ConnectTimeout: 30 * time.Second})
	defer bridge.Close()

	for _, tool := range bridge.Tools() {
		if tool.Name != "mcp__helper__broken" {
			continue
		}
		res, err := tool.Execute(context.Background(), "call-1", map[string]any{}, nil)
		if err != nil {
			t.Fatalf("call: %v", err)
		}
		if !res.IsError {
			t.Error("IsError = false, want true for a failing tool")
		}
		return
	}
	t.Fatal("no mcp__helper__broken tool")
}

func TestBridgeReportsAServerThatCannotStart(t *testing.T) {
	cfg := Config{Servers: map[string]ServerConfig{
		"broken": {Command: filepath.Join(t.TempDir(), "does-not-exist")},
	}}
	bridge := Connect(context.Background(), cfg, Options{ConnectTimeout: 10 * time.Second})
	defer bridge.Close()

	if len(bridge.Servers) != 0 {
		t.Errorf("servers = %d, want none", len(bridge.Servers))
	}
	if len(bridge.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %v, want one", bridge.Diagnostics)
	}
	if bridge.Diagnostics[0].Server != "broken" {
		t.Errorf("diagnostic server = %q, want broken", bridge.Diagnostics[0].Server)
	}
	if !strings.Contains(bridge.Diagnostics[0].Message, "connect") {
		t.Errorf("diagnostic = %q, want it to mention the connection", bridge.Diagnostics[0].Message)
	}
}

func TestBridgeKeepsWorkingServersWhenOneFails(t *testing.T) {
	cfg := helperConfig()
	cfg.Servers["broken"] = ServerConfig{Command: filepath.Join(t.TempDir(), "does-not-exist")}

	bridge := Connect(context.Background(), cfg, Options{ConnectTimeout: 30 * time.Second})
	defer bridge.Close()

	if len(bridge.Servers) != 1 || bridge.Servers[0].Name != "helper" {
		t.Fatalf("servers = %v, want only the helper", bridge.Servers)
	}
	if len(bridge.Diagnostics) != 1 {
		t.Errorf("diagnostics = %v, want one for the broken server", bridge.Diagnostics)
	}
	if len(bridge.Tools()) == 0 {
		t.Error("tools = none, want the helper's tools")
	}
}

// TestBridgeResolvesEnvValues covers $VAR / ${VAR} references in a server's
// env: a resolvable value reaches the process, an unresolvable one skips the
// server with a diagnostic naming the variable (never a resolved value).
func TestBridgeResolvesEnvValues(t *testing.T) {
	opts := Options{
		ConnectTimeout: 30 * time.Second,
		Env:            append(os.Environ(), "GO_PI_MCP_HELPER_VALUE=1"),
	}
	cfg := Config{Servers: map[string]ServerConfig{
		"helper": {
			Command: os.Args[0],
			Env:     map[string]string{helperEnv: "$GO_PI_MCP_HELPER_VALUE"},
		},
	}}
	bridge := Connect(context.Background(), cfg, opts)
	defer bridge.Close()
	if len(bridge.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %v, want none", bridge.Diagnostics)
	}
	if len(bridge.Servers) != 1 {
		t.Fatalf("servers = %d, want the helper to connect with the resolved env", len(bridge.Servers))
	}
}

func TestBridgeReportsAnUnresolvedEnvValue(t *testing.T) {
	cfg := Config{Servers: map[string]ServerConfig{
		"unresolved": {
			Command: os.Args[0],
			Env: map[string]string{
				helperEnv: "1",
				"TOKEN":   "${GO_PI_MCP_TEST_MISSING_VAR}",
			},
		},
	}}
	bridge := Connect(context.Background(), cfg, Options{ConnectTimeout: 10 * time.Second})
	defer bridge.Close()

	if len(bridge.Servers) != 0 {
		t.Errorf("servers = %d, want none", len(bridge.Servers))
	}
	if len(bridge.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %v, want one", bridge.Diagnostics)
	}
	want := `Failed to resolve env "TOKEN" from environment variable: GO_PI_MCP_TEST_MISSING_VAR`
	if !strings.Contains(bridge.Diagnostics[0].Message, want) {
		t.Errorf("diagnostic = %q, want it to contain %q", bridge.Diagnostics[0].Message, want)
	}
}

// TestListAllToolsStopsOnARepeatedCursor covers a server that hands back the
// same pagination cursor forever: discovery must end with an error instead of
// looping and keeping the session from ever starting.
func TestListAllToolsStopsOnARepeatedCursor(t *testing.T) {
	calls := 0
	list := func(cursor string) ([]*mcpsdk.Tool, string, error) {
		calls++
		if calls > 50 {
			t.Fatal("listAllTools kept following a repeated cursor")
		}
		return []*mcpsdk.Tool{{Name: "tool"}}, "same-cursor", nil
	}

	_, err := listAllTools(list)
	if err == nil {
		t.Fatal("listAllTools returned no error for a repeated cursor")
	}
	if !strings.Contains(err.Error(), "cursor") {
		t.Errorf("error = %v, want it to mention the cursor", err)
	}
	if calls > 2 {
		t.Errorf("listAllTools called the server %d times, want it to stop at the repeat", calls)
	}
}

func TestListAllToolsFollowsAChainOfCursors(t *testing.T) {
	pages := map[string]struct {
		tools []*mcpsdk.Tool
		next  string
	}{
		"":       {tools: []*mcpsdk.Tool{{Name: "one"}}, next: "page-2"},
		"page-2": {tools: []*mcpsdk.Tool{{Name: "two"}}, next: "page-3"},
		"page-3": {tools: []*mcpsdk.Tool{{Name: "three"}}},
	}
	list := func(cursor string) ([]*mcpsdk.Tool, string, error) {
		page, ok := pages[cursor]
		if !ok {
			return nil, "", nil
		}
		return page.tools, page.next, nil
	}

	tools, err := listAllTools(list)
	if err != nil {
		t.Fatalf("listAllTools: %v", err)
	}
	if len(tools) != 3 {
		t.Fatalf("tools = %d, want 3", len(tools))
	}
}

// TestBridgeToolCallHasADeadline covers a server that accepts a call and never
// answers: the call must fail once the bridge's call timeout elapses instead
// of stalling the model's tool execution forever.
func TestBridgeToolCallHasADeadline(t *testing.T) {
	bridge := Connect(context.Background(), helperConfig(), Options{
		ConnectTimeout: 30 * time.Second,
		CallTimeout:    300 * time.Millisecond,
	})
	defer bridge.Close()

	for _, tool := range bridge.Tools() {
		if tool.Name != "mcp__helper__hang" {
			continue
		}
		start := time.Now()
		_, err := tool.Execute(context.Background(), "call-1", map[string]any{}, nil)
		elapsed := time.Since(start)
		if err == nil {
			t.Fatal("Execute returned no error for a server that never answers")
		}
		if elapsed > 5*time.Second {
			t.Errorf("Execute took %s, want it to stop at the call timeout", elapsed)
		}
		return
	}
	t.Fatal("no mcp__helper__hang tool")
}

// TestBridgeSanitizesToolNames covers a server that announces tool names a
// provider would reject: the exposed name must stay provider-safe, or the
// whole tool declaration is refused.
func TestBridgeSanitizesToolNames(t *testing.T) {
	cases := []struct{ server, tool, want string }{
		{"docs", "search", "mcp__docs__search"},
		{"docs", "fs.search", "mcp__docs__fs_search"},
		{"docs", "bad name!", "mcp__docs__bad_name_"},
		{"docs", "tool/with/slash", "mcp__docs__tool_with_slash"},
	}
	for _, c := range cases {
		got := ToolName(c.server, c.tool)
		if got != c.want {
			t.Errorf("ToolName(%q, %q) = %q, want %q", c.server, c.tool, got, c.want)
		}
		if !toolNamePattern.MatchString(got) {
			t.Errorf("ToolName(%q, %q) = %q, which a provider would reject", c.server, c.tool, got)
		}
	}
	long := ToolName("server", strings.Repeat("x", 200))
	if len(long) > 64 {
		t.Errorf("a long tool name is %d chars, want at most 64", len(long))
	}
	if !toolNamePattern.MatchString(long) {
		t.Errorf("a long tool name %q is not provider-safe", long)
	}
}

// TestBridgeSkipsToolsWithUnusableSchemas covers a server whose input schema
// is not an object schema: the tool must be skipped with a diagnostic rather
// than declared with a schema that fails every call.
func TestBridgeSkipsToolsWithUnusableSchemas(t *testing.T) {
	b := &Bridge{}
	b.Servers = []*Server{{Name: "s", Tools: []*mcpsdk.Tool{
		{Name: "stringy", InputSchema: map[string]any{"type": "string"}},
		{Name: "badtype", InputSchema: map[string]any{"type": 123}},
		{Name: "good", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
		{Name: "noschema"},
	}}}

	tools := b.Tools()
	names := map[string]bool{}
	for _, tool := range tools {
		names[tool.Name] = true
	}
	if names["mcp__s__stringy"] {
		t.Error("a non-object schema was exposed as a usable tool")
	}
	if names["mcp__s__badtype"] {
		t.Error("a schema with a non-string type was exposed as a usable tool")
	}
	if !names["mcp__s__good"] {
		t.Error("the valid tool was not exposed")
	}
	if !names["mcp__s__noschema"] {
		t.Error("a tool with no input schema was not exposed")
	}
	if len(b.Diagnostics) != 2 {
		t.Errorf("diagnostics = %v, want one per skipped tool", b.Diagnostics)
	}
}

// TestBridgeSkipsDuplicateToolNames covers two server tools that expose the
// same name after sanitizing: the second one must not be declared twice.
func TestBridgeSkipsDuplicateToolNames(t *testing.T) {
	b := &Bridge{}
	b.Servers = []*Server{{Name: "s", Tools: []*mcpsdk.Tool{
		{Name: "a.b", InputSchema: map[string]any{"type": "object"}},
		{Name: "a_b", InputSchema: map[string]any{"type": "object"}},
	}}}

	tools := b.Tools()
	if len(tools) != 1 {
		t.Fatalf("tools = %d, want 1 (the second name is taken)", len(tools))
	}
	if len(b.Diagnostics) != 1 {
		t.Errorf("diagnostics = %v, want one for the skipped duplicate", b.Diagnostics)
	}
}

// toolNamePattern is the character set and length a provider accepts in a
// tool name.
var toolNamePattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// helperSlowListEnv makes the helper server never answer tools/list, so the
// bridge's discovery deadline is what ends the wait.
const helperSlowListEnv = "GO_PI_MCP_HELPER_SLOW_LIST"

// TestBridgeBoundsToolDiscovery covers a server that completes the initialize
// handshake and then never answers tools/list: discovery must end at its
// deadline instead of blocking the session's startup forever.
func TestBridgeBoundsToolDiscovery(t *testing.T) {
	cfg := Config{Servers: map[string]ServerConfig{
		"slow": {
			Command: os.Args[0],
			Env: map[string]string{
				helperEnv:         "1",
				helperSlowListEnv: "1",
			},
		},
	}}
	start := time.Now()
	bridge := Connect(context.Background(), cfg, Options{ConnectTimeout: 500 * time.Millisecond})
	defer bridge.Close()
	elapsed := time.Since(start)

	if elapsed > 8*time.Second {
		t.Fatalf("Connect took %s, want it to stop at the discovery deadline", elapsed)
	}
	if len(bridge.Servers) != 0 {
		t.Errorf("servers = %d, want none: the server never listed its tools", len(bridge.Servers))
	}
	if len(bridge.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %v, want one for the slow server", bridge.Diagnostics)
	}
	if !strings.Contains(bridge.Diagnostics[0].Message, "list tools") {
		t.Errorf("diagnostic = %q, want it to mention tool listing", bridge.Diagnostics[0].Message)
	}
}
