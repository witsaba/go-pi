package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseArgsReadsTheMCPFlags(t *testing.T) {
	opts := parseArgs([]string{"--no-mcp", "--trust-project", "-C", "/work", "hello"})
	if !opts.noMCP {
		t.Error("noMCP = false, want true")
	}
	if !opts.trustProject {
		t.Error("trustProject = false, want true")
	}
	if opts.cwd != "/work" {
		t.Errorf("cwd = %q, want /work", opts.cwd)
	}
	if len(opts.promptParts) != 1 || opts.promptParts[0] != "hello" {
		t.Errorf("promptParts = %v, want [hello]", opts.promptParts)
	}
}

func TestStartMCPDisabled(t *testing.T) {
	startup := startMCP(context.Background(), t.TempDir(), false, true)
	if startup.bridge != nil {
		t.Error("bridge != nil, want none when MCP is disabled")
	}
	if len(startup.tools) != 0 {
		t.Errorf("tools = %v, want none", startup.tools)
	}
	if len(startup.notes) != 0 {
		t.Errorf("notes = %v, want none", startup.notes)
	}
}

func TestStartMCPReportsAMalformedConfig(t *testing.T) {
	cwd := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	writeConfig(t, filepath.Join(cwd, ".pi", "mcp.json"), `{"mcpServers":`)

	startup := startMCP(context.Background(), cwd, true, false)
	if len(startup.notes) != 1 {
		t.Fatalf("notes = %v, want one", startup.notes)
	}
	if !strings.Contains(startup.notes[0], "mcp.json") {
		t.Errorf("note = %q, want it to name the file", startup.notes[0])
	}
	if len(startup.tools) != 0 {
		t.Errorf("tools = %v, want none", startup.tools)
	}
}

func TestStartMCPIgnoresAnUntrustedProject(t *testing.T) {
	cwd := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	writeConfig(t, filepath.Join(cwd, ".pi", "mcp.json"), `{"mcpServers":{"docs":{"command":"docs-server"}}}`)

	startup := startMCP(context.Background(), cwd, false, false)
	if len(startup.tools) != 0 {
		t.Errorf("tools = %v, want none from an untrusted project", startup.tools)
	}
	if len(startup.notes) != 1 || !strings.Contains(startup.notes[0], "not trusted") {
		t.Errorf("notes = %v, want one mentioning trust", startup.notes)
	}
}

func writeConfig(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// TestExitHooksRunOnTheFatalPath covers the cleanup that has to happen when
// the CLI exits through fatal, where deferred calls do not run: the MCP server
// processes must not be left behind.
func TestExitHooksRunOnTheFatalPath(t *testing.T) {
	ran := 0
	onExit(func() { ran++ })
	onExit(func() { ran++ })

	runExitHooks()

	if ran != 2 {
		t.Fatalf("cleanups ran %d times, want 2", ran)
	}
	if len(exitHooks) != 0 {
		t.Errorf("exitHooks = %d after running, want none", len(exitHooks))
	}
	// A second exit must not run the same cleanups again.
	runExitHooks()
	if ran != 2 {
		t.Errorf("cleanups ran %d times after a second exit, want 2", ran)
	}
}
