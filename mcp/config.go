// Package mcp bridges Model Context Protocol servers into go-pi.
//
// A bridge connects to MCP servers over stdio or Streamable HTTP, lists their
// tools and exposes each one to the model as a pi tool named
// "mcp__<server>__<tool>". Servers are configured through an mcp.json file, in
// the shape MCP clients conventionally use:
//
//	{"mcpServers": {"docs": {"command": "docs-server", "args": ["--root", "."]}}}
//	{"mcpServers": {"remote": {"url": "https://example.com/mcp"}}}
//
// This package deliberately depends on nothing but the official Go MCP SDK
// and go-pi's own agent and ai packages.
package mcp

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// ServerConfig is one MCP server entry in an mcp.json file.
type ServerConfig struct {
	// Type is the transport the entry asks for: "stdio", "http" or
	// "streamable-http". Empty means stdio, or Streamable HTTP when the entry
	// carries a URL. Anything else is reported and the entry is skipped.
	Type string `json:"type,omitempty"`
	// Command is the executable that starts a stdio server. It is required
	// for stdio servers.
	Command string `json:"command,omitempty"`
	// Args are the arguments passed to Command.
	Args []string `json:"args,omitempty"`
	// Env holds extra environment variables for the server process, on top of
	// the environment go-pi itself runs with. Values may use $VAR, ${VAR},
	// a leading !command and the $$ / $! escapes.
	Env map[string]string `json:"env,omitempty"`
	// Cwd is the server process's working directory. It defaults to the
	// session's working directory.
	Cwd string `json:"cwd,omitempty"`
	// URL is the MCP endpoint of a Streamable HTTP server.
	URL string `json:"url,omitempty"`
	// Headers are the HTTP headers sent to a Streamable HTTP server. Values
	// may use $VAR, ${VAR}, a leading !command and the $$ / $! escapes.
	Headers map[string]string `json:"headers,omitempty"`
	// OAuth configures the OAuth client of a Streamable HTTP server. When it
	// is absent and no Authorization header is configured, the server still
	// uses OAuth (the transport default).
	OAuth *OAuthConfig `json:"oauth,omitempty"`
	// Auth names an upstream pi auth provider. The Go SDK has no provider
	// registry, so an entry that carries one is reported and skipped.
	Auth *AuthConfig `json:"auth,omitempty"`
}

// OAuthConfig is the OAuth client configuration of a Streamable HTTP server.
type OAuthConfig struct {
	// ClientID is a pre-registered OAuth client ID.
	ClientID string `json:"clientId,omitempty"`
	// ClientSecret is the pre-registered client secret. It may use $VAR,
	// ${VAR} and !command.
	ClientSecret string `json:"clientSecret,omitempty"`
	// CallbackPort is the port of the local loopback listener that receives
	// the authorization redirect.
	CallbackPort int `json:"callbackPort,omitempty"`
	// CallbackURL is the full redirect URL. It defaults to
	// http://127.0.0.1:<CallbackPort>/callback.
	CallbackURL string `json:"callbackUrl,omitempty"`
	// Scope is the space-separated scope list to request.
	Scope string `json:"scope,omitempty"`
	// ClientName is the display name used when registering the client.
	ClientName string `json:"clientName,omitempty"`
	// ClientRegistration is how the client registers: "auto" (the default),
	// "dcr" or "cimd".
	ClientRegistration string `json:"clientRegistration,omitempty"`
	// AuthServerMetadataURL overrides the authorization server metadata URL.
	AuthServerMetadataURL string `json:"authServerMetadataUrl,omitempty"`
}

// AuthConfig is an upstream pi auth provider reference.
type AuthConfig struct {
	// Provider names a pi-configured auth provider.
	Provider string `json:"provider,omitempty"`
}

// Diagnostic reports a configuration or runtime problem that did not stop the
// bridge: an invalid server entry, an ignored project file, a server that
// failed to start.
type Diagnostic struct {
	// Source is the file the diagnostic came from, empty for runtime ones.
	Source string
	// Server is the server name the diagnostic is about, empty when it is
	// about the file as a whole.
	Server string
	// Message describes the problem.
	Message string
}

// String renders the diagnostic for display.
func (d Diagnostic) String() string {
	switch {
	case d.Source != "" && d.Server != "":
		return fmt.Sprintf("%s: server %q: %s", d.Source, d.Server, d.Message)
	case d.Source != "":
		return fmt.Sprintf("%s: %s", d.Source, d.Message)
	case d.Server != "":
		return fmt.Sprintf("server %q: %s", d.Server, d.Message)
	default:
		return d.Message
	}
}

// Config is the merged set of MCP servers the bridge should connect to.
type Config struct {
	// Servers maps a server name to its configuration.
	Servers map[string]ServerConfig
	// Sources lists the configuration files that were read, in read order.
	Sources []string
	// Diagnostics lists the problems found while reading the configuration.
	Diagnostics []Diagnostic
}

// configFile is the on-disk shape of an mcp.json file.
type configFile struct {
	MCPServers map[string]ServerConfig `json:"mcpServers"`
}

// serverNamePattern is the set of characters a server name may use. The name
// becomes part of a tool name ("mcp__<server>__<tool>"), so it must not carry
// characters a provider would reject in a tool name.
var serverNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Loader reads MCP server configuration from disk.
//
// The global file configures the user's own servers; the project file
// configures the servers of one repository and is read only when the project
// is trusted, because a repository can otherwise hand the agent arbitrary
// commands to run.
type Loader struct {
	// GlobalPath is the user's global mcp.json. Empty means no global file.
	GlobalPath string
	// ProjectPaths are the candidate project mcp.json files. The first one
	// that exists is read.
	ProjectPaths []string
	// ProjectTrusted allows the project file to be read.
	ProjectTrusted bool
}

// DefaultLoader returns the loader for a session rooted at cwd: the global
// file at ~/.pi/agent/mcp.json, and the project's file at <cwd>/.pi/mcp.json
// or, failing that, <cwd>/.mcp.json.
func DefaultLoader(cwd string, projectTrusted bool) Loader {
	l := Loader{
		ProjectPaths: []string{
			filepath.Join(cwd, ".pi", "mcp.json"),
			filepath.Join(cwd, ".mcp.json"),
		},
		ProjectTrusted: projectTrusted,
	}
	if home, err := os.UserHomeDir(); err == nil {
		l.GlobalPath = filepath.Join(home, ".pi", "agent", "mcp.json")
	}
	return l
}

// Load reads the configuration files and returns the merged server set.
//
// A malformed file is an error: the user wrote it and has to fix it. A
// malformed project file in an untrusted repository is only a diagnostic: an
// untrusted repository must not be able to stop the agent from starting.
func (l Loader) Load() (Config, error) {
	cfg := Config{Servers: map[string]ServerConfig{}}

	if l.GlobalPath != "" {
		if err := l.read(&cfg, l.GlobalPath, false); err != nil {
			return cfg, err
		}
	}

	projectPath := l.projectPath()
	if projectPath == "" {
		return cfg, nil
	}
	if !l.ProjectTrusted {
		// Report the servers the file asks for without running any of them.
		entries, err := l.entries(projectPath)
		if err != nil {
			cfg.Diagnostics = append(cfg.Diagnostics, Diagnostic{
				Source:  projectPath,
				Message: "project MCP config could not be read: " + err.Error(),
			})
			return cfg, nil
		}
		for _, name := range sortedKeys(entries) {
			cfg.Diagnostics = append(cfg.Diagnostics, Diagnostic{
				Source:  projectPath,
				Server:  name,
				Message: "project MCP server ignored: project is not trusted",
			})
		}
		return cfg, nil
	}
	if err := l.read(&cfg, projectPath, true); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// projectPath returns the first project configuration file that exists.
func (l Loader) projectPath() string {
	for _, p := range l.ProjectPaths {
		if p == "" {
			continue
		}
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

// entries reads the server entries of one configuration file.
func (l Loader) entries(path string) (map[string]ServerConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var file configFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, err
	}
	if file.MCPServers == nil {
		return map[string]ServerConfig{}, nil
	}
	return file.MCPServers, nil
}

// read reads one configuration file into cfg, validating every entry. A
// project file overrides a global entry with the same server name.
func (l Loader) read(cfg *Config, path string, isProject bool) error {
	entries, err := l.entries(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("mcp config %s: %w", path, err)
	}
	cfg.Sources = append(cfg.Sources, path)

	for _, name := range sortedKeys(entries) {
		sc := entries[name]
		if msg := validateEntry(name, sc, isProject); msg != "" {
			cfg.Diagnostics = append(cfg.Diagnostics, Diagnostic{
				Source:  path,
				Server:  name,
				Message: msg,
			})
			continue
		}
		cfg.Servers[name] = sc
	}
	return nil
}

// validateEntry checks one server entry and returns the reason it must be
// skipped, or "" when the entry is usable.
func validateEntry(name string, sc ServerConfig, isProject bool) string {
	if !serverNamePattern.MatchString(name) {
		return fmt.Sprintf("invalid server name %q: use letters, digits, %q and %q", name, "-", "_")
	}
	switch sc.Type {
	case "", "stdio", "http", "streamable-http":
	case "sse":
		return "legacy SSE transport is not supported; use the streamable HTTP URL"
	default:
		return fmt.Sprintf("unsupported type %q: use %q, %q or %q", sc.Type, "stdio", "http", "streamable-http")
	}
	if sc.Auth != nil {
		if isProject {
			return "auth is only allowed in the global mcp.json"
		}
		return "auth providers are not supported"
	}
	if !isHTTPConfig(sc) {
		if sc.URL != "" {
			return "stdio servers do not use a url"
		}
		if len(sc.Headers) > 0 {
			return "headers are only supported on http servers"
		}
		if sc.OAuth != nil {
			return "oauth is only supported on http servers"
		}
		if sc.Command == "" {
			return "missing command"
		}
		return ""
	}
	if sc.URL == "" {
		return "missing url"
	}
	u, err := url.Parse(sc.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "url must be an http or https URL"
	}
	if sc.OAuth != nil {
		if p := sc.OAuth.CallbackPort; p < 0 || p > 65535 {
			return fmt.Sprintf("oauth.callbackPort %d is not a valid port", p)
		}
		switch sc.OAuth.ClientRegistration {
		case "", "auto", "dcr", "cimd":
		default:
			return fmt.Sprintf("oauth.clientRegistration %q is not supported: use %q, %q or %q", sc.OAuth.ClientRegistration, "auto", "dcr", "cimd")
		}
	}
	// OAuth is the transport's default for an HTTP server without an
	// Authorization header, so its credentials must not cross plain HTTP to a
	// remote host.
	if usesOAuth(sc) && !secureForOAuth(u) {
		return "oauth requires an https URL, or http on localhost, 127.0.0.1 or [::1]"
	}
	return ""
}

// isHTTPConfig reports whether an entry asks for the Streamable HTTP
// transport: an explicit http type, or a url without a stdio type.
func isHTTPConfig(sc ServerConfig) bool {
	switch sc.Type {
	case "http", "streamable-http":
		return true
	case "stdio":
		return false
	default:
		return sc.URL != ""
	}
}

// usesOAuth reports whether an HTTP entry will use OAuth: it does unless the
// entry configures an Authorization header itself (case-insensitive).
func usesOAuth(sc ServerConfig) bool {
	for k := range sc.Headers {
		if strings.EqualFold(k, "Authorization") {
			return false
		}
	}
	return true
}

// secureForOAuth reports whether an endpoint may carry OAuth credentials:
// https anywhere, or plain http on the loopback host only.
func secureForOAuth(u *url.URL) bool {
	if u.Scheme == "https" {
		return true
	}
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

// sortedKeys returns the map keys in a stable order, so diagnostics and the
// order in which servers are connected do not depend on map iteration.
func sortedKeys(m map[string]ServerConfig) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
