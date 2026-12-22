package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestLoadMergesGlobalAndProject(t *testing.T) {
	dir := t.TempDir()
	global := filepath.Join(dir, "global", "mcp.json")
	project := filepath.Join(dir, "project", ".pi", "mcp.json")
	writeFile(t, global, `{"mcpServers":{"docs":{"command":"docs-server","args":["--root","."]},"shared":{"command":"global-shared"}}}`)
	writeFile(t, project, `{"mcpServers":{"shared":{"command":"project-shared"},"local":{"command":"local-server"}}}`)

	loader := Loader{
		GlobalPath:     global,
		ProjectPaths:   []string{project},
		ProjectTrusted: true,
	}
	cfg, err := loader.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if len(cfg.Servers) != 3 {
		t.Fatalf("servers = %d (%v), want 3", len(cfg.Servers), cfg.Servers)
	}
	if got := cfg.Servers["docs"].Command; got != "docs-server" {
		t.Errorf("docs command = %q, want docs-server", got)
	}
	if got := cfg.Servers["docs"].Args; len(got) != 2 || got[0] != "--root" {
		t.Errorf("docs args = %v, want [--root .]", got)
	}
	// The project file overrides the global entry with the same server name.
	if got := cfg.Servers["shared"].Command; got != "project-shared" {
		t.Errorf("shared command = %q, want project-shared", got)
	}
	if got := cfg.Servers["local"].Command; got != "local-server" {
		t.Errorf("local command = %q, want local-server", got)
	}
	if len(cfg.Diagnostics) != 0 {
		t.Errorf("diagnostics = %v, want none", cfg.Diagnostics)
	}
	if len(cfg.Sources) != 2 {
		t.Errorf("sources = %v, want the global and the project file", cfg.Sources)
	}
}

func TestLoadSkipsProjectFileWhenUntrusted(t *testing.T) {
	dir := t.TempDir()
	project := filepath.Join(dir, ".pi", "mcp.json")
	writeFile(t, project, `{"mcpServers":{"local":{"command":"local-server"}}}`)

	loader := Loader{ProjectPaths: []string{project}, ProjectTrusted: false}
	cfg, err := loader.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Servers) != 0 {
		t.Fatalf("servers = %v, want none from an untrusted project", cfg.Servers)
	}
	if len(cfg.Diagnostics) != 1 || !strings.Contains(cfg.Diagnostics[0].Message, "not trusted") {
		t.Fatalf("diagnostics = %v, want one mentioning trust", cfg.Diagnostics)
	}
	if cfg.Diagnostics[0].Server != "local" {
		t.Errorf("diagnostic server = %q, want local", cfg.Diagnostics[0].Server)
	}
}

func TestLoadAcceptsHTTPServers(t *testing.T) {
	dir := t.TempDir()
	global := filepath.Join(dir, "mcp.json")
	writeFile(t, global, `{"mcpServers":{
		"remote":{"url":"https://example.com/mcp"},
		"typed":{"type":"http","url":"https://example.com/mcp","headers":{"Authorization":"Bearer t"}},
		"stream":{"type":"streamable-http","url":"http://127.0.0.1:8080/mcp"},
		"oauth":{"url":"https://example.com/oauth","oauth":{"clientId":"id","clientSecret":"secret","scope":"read","clientRegistration":"dcr","callbackPort":8765}},
		"local":{"command":"local-server"}
	}}`)

	cfg, err := Loader{GlobalPath: global}.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %v, want none", cfg.Diagnostics)
	}
	if len(cfg.Servers) != 5 {
		t.Fatalf("servers = %d (%v), want 5", len(cfg.Servers), cfg.Servers)
	}
	if got := cfg.Servers["remote"].URL; got != "https://example.com/mcp" {
		t.Errorf("remote url = %q", got)
	}
	if got := cfg.Servers["typed"].Headers["Authorization"]; got != "Bearer t" {
		t.Errorf("typed authorization header = %q", got)
	}
	if got := cfg.Servers["stream"].Type; got != "streamable-http" {
		t.Errorf("stream type = %q", got)
	}
	oc := cfg.Servers["oauth"].OAuth
	if oc == nil {
		t.Fatal("oauth config = nil, want the parsed object")
	}
	if oc.ClientID != "id" || oc.ClientSecret != "secret" || oc.Scope != "read" || oc.ClientRegistration != "dcr" || oc.CallbackPort != 8765 {
		t.Errorf("oauth config = %+v", *oc)
	}
	if cfg.Servers["local"].Command != "local-server" {
		t.Errorf("local command = %q", cfg.Servers["local"].Command)
	}
}

func TestLoadReportsInvalidEntries(t *testing.T) {
	dir := t.TempDir()
	global := filepath.Join(dir, "mcp.json")
	writeFile(t, global, `{"mcpServers":{
		"bad name":{"command":"x"},
		"sse":{"type":"sse","url":"https://example.com/sse"},
		"grpc":{"type":"grpc","command":"x"},
		"nourl":{"type":"http"},
		"ftp":{"type":"http","url":"ftp://example.com/mcp"},
		"nocmd":{"args":["x"]},
		"stdioheaders":{"command":"x","headers":{"A":"b"}},
		"stdiooauth":{"command":"x","oauth":{"clientId":"id"}},
		"stdioauth":{"command":"x","auth":{"provider":"p"}},
		"plainhttp":{"url":"http://example.com/mcp"},
		"badreg":{"url":"https://example.com/mcp","oauth":{"clientRegistration":"magic"}},
		"badport":{"url":"https://example.com/mcp","oauth":{"callbackPort":70000}},
		"good":{"command":"good-server"}
	}}`)

	cfg, err := Loader{GlobalPath: global}.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Servers) != 1 {
		t.Fatalf("servers = %v, want only the valid entry", cfg.Servers)
	}
	if _, ok := cfg.Servers["good"]; !ok {
		t.Fatalf("servers = %v, want good", cfg.Servers)
	}
	if len(cfg.Diagnostics) != 12 {
		t.Fatalf("diagnostics = %v, want 12", cfg.Diagnostics)
	}
	byServer := map[string]string{}
	for _, d := range cfg.Diagnostics {
		byServer[d.Server] = d.Message
	}
	for server, want := range map[string]string{
		"bad name":     "name",
		"sse":          "legacy SSE transport is not supported",
		"grpc":         "unsupported type",
		"nourl":        "missing url",
		"ftp":          "http or https",
		"nocmd":        "command",
		"stdioheaders": "http",
		"stdiooauth":   "http",
		"stdioauth":    "auth",
		"plainhttp":    "oauth requires an https URL",
		"badreg":       "clientRegistration",
		"badport":      "callbackPort",
	} {
		if !strings.Contains(byServer[server], want) {
			t.Errorf("%s diagnostic = %q, want it to mention %q", server, byServer[server], want)
		}
	}
}

func TestLoadRejectsAuthInProjectFile(t *testing.T) {
	dir := t.TempDir()
	project := filepath.Join(dir, ".pi", "mcp.json")
	writeFile(t, project, `{"mcpServers":{"p":{"url":"https://example.com/mcp","auth":{"provider":"corp"}}}}`)

	cfg, err := Loader{ProjectPaths: []string{project}, ProjectTrusted: true}.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Servers) != 0 {
		t.Fatalf("servers = %v, want none", cfg.Servers)
	}
	if len(cfg.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %v, want one", cfg.Diagnostics)
	}
	if !strings.Contains(cfg.Diagnostics[0].Message, "auth is only allowed in the global mcp.json") {
		t.Errorf("diagnostic = %q", cfg.Diagnostics[0].Message)
	}
}

func TestLoadAllowsIDTOAuthOnlyOnHTTPSOrLocalhost(t *testing.T) {
	dir := t.TempDir()
	global := filepath.Join(dir, "mcp.json")
	writeFile(t, global, `{"mcpServers":{
		"loopback":{"url":"http://localhost:9000/mcp","oauth":{"clientId":"id"}},
		"v6":{"url":"http://[::1]:9000/mcp","oauth":{"clientId":"id"}},
		"remote":{"url":"http://example.com/mcp","oauth":{"clientId":"id"}},
		"header":{"url":"http://example.com/mcp","headers":{"Authorization":"Bearer t"}}
	}}`)

	cfg, err := Loader{GlobalPath: global}.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, name := range []string{"loopback", "v6", "header"} {
		if _, ok := cfg.Servers[name]; !ok {
			t.Errorf("servers = %v, want %q accepted", cfg.Servers, name)
		}
	}
	if _, ok := cfg.Servers["remote"]; ok {
		t.Errorf("servers = %v, want the plain-http oauth server rejected", cfg.Servers)
	}
	if len(cfg.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %v, want one", cfg.Diagnostics)
	}
}

func TestLoadFailsOnMalformedFile(t *testing.T) {
	dir := t.TempDir()
	global := filepath.Join(dir, "mcp.json")
	writeFile(t, global, `{"mcpServers":`)

	_, err := Loader{GlobalPath: global}.Load()
	if err == nil {
		t.Fatal("Load returned no error for a malformed file")
	}
	if !strings.Contains(err.Error(), global) {
		t.Errorf("error = %v, want it to name the file", err)
	}
}

func TestLoadPrefersPiDirectoryOverDotMCPJSON(t *testing.T) {
	dir := t.TempDir()
	piFile := filepath.Join(dir, ".pi", "mcp.json")
	dotFile := filepath.Join(dir, ".mcp.json")
	writeFile(t, piFile, `{"mcpServers":{"a":{"command":"from-pi-dir"}}}`)
	writeFile(t, dotFile, `{"mcpServers":{"b":{"command":"from-dot-mcp"}}}`)

	cfg, err := Loader{ProjectPaths: []string{piFile, dotFile}, ProjectTrusted: true}.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, ok := cfg.Servers["a"]; !ok {
		t.Errorf("servers = %v, want the .pi/mcp.json entry", cfg.Servers)
	}
	if _, ok := cfg.Servers["b"]; ok {
		t.Errorf("servers = %v, want only the first project file read", cfg.Servers)
	}
}

func TestDefaultLoaderPaths(t *testing.T) {
	loader := DefaultLoader("/work/project", true)
	if !strings.HasSuffix(loader.GlobalPath, filepath.Join(".pi", "agent", "mcp.json")) {
		t.Errorf("global path = %q", loader.GlobalPath)
	}
	if len(loader.ProjectPaths) != 2 {
		t.Fatalf("project paths = %v, want two candidates", loader.ProjectPaths)
	}
	if !strings.HasSuffix(loader.ProjectPaths[0], filepath.Join(".pi", "mcp.json")) {
		t.Errorf("first project path = %q", loader.ProjectPaths[0])
	}
	if !strings.HasSuffix(loader.ProjectPaths[1], ".mcp.json") {
		t.Errorf("second project path = %q", loader.ProjectPaths[1])
	}
	if !loader.ProjectTrusted {
		t.Error("project trusted = false, want true")
	}
}
