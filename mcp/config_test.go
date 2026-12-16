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

func TestLoadReportsInvalidEntries(t *testing.T) {
	dir := t.TempDir()
	global := filepath.Join(dir, "mcp.json")
	writeFile(t, global, `{"mcpServers":{
		"bad name":{"command":"x"},
		"remote":{"url":"https://example.com/mcp"},
		"nocmd":{"args":["x"]},
		"typed":{"command":"x","type":"http"},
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
	if len(cfg.Diagnostics) != 4 {
		t.Fatalf("diagnostics = %v, want 4", cfg.Diagnostics)
	}
	byServer := map[string]string{}
	for _, d := range cfg.Diagnostics {
		byServer[d.Server] = d.Message
	}
	if !strings.Contains(byServer["bad name"], "name") {
		t.Errorf("bad-name diagnostic = %q", byServer["bad name"])
	}
	if !strings.Contains(byServer["remote"], "url") {
		t.Errorf("remote diagnostic = %q", byServer["remote"])
	}
	if !strings.Contains(byServer["nocmd"], "command") {
		t.Errorf("no-command diagnostic = %q", byServer["nocmd"])
	}
	if !strings.Contains(byServer["typed"], "type") {
		t.Errorf("typed diagnostic = %q", byServer["typed"])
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
