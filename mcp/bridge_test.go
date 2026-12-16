package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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

// serveHelper runs an MCP server with a few tools over stdio.
func serveHelper() error {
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
