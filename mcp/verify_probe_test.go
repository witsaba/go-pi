package mcp

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// TestConfigDiagnosticsMatchSpec pins the exact diagnostic strings of S4 and
// checks the retired stdio-only wording is gone.
func TestConfigDiagnosticsMatchSpec(t *testing.T) {
	dir := t.TempDir()
	g := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(g, []byte(`{"mcpServers":{
		"sse":{"type":"sse","url":"https://e.com/sse"},
		"grpc":{"type":"grpc","command":"x"},
		"nourl":{"type":"http"},
		"ftp":{"url":"ftp://e.com/mcp"},
		"nocmd":{"args":[]},
		"urlonly":{"url":"https://e.com/mcp"},
		"http":{"type":"http","url":"http://127.0.0.1:9/mcp","headers":{"Authorization":"Bearer t"}},
		"ohttp":{"url":"http://e.com/mcp"},
		"oauthglobal":{"url":"https://e.com/mcp","auth":{"provider":"p"}}
	}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Loader{GlobalPath: g}.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"urlonly", "http"} {
		if _, ok := cfg.Servers[name]; !ok {
			t.Errorf("missing valid %s", name)
		}
	}
	want := map[string]string{
		"sse":         "legacy SSE transport is not supported; use the streamable HTTP URL",
		"grpc":        `unsupported type "grpc": use "stdio", "http" or "streamable-http"`,
		"nourl":       "missing url",
		"ftp":         "url must be an http or https URL",
		"nocmd":       "missing command",
		"ohttp":       "oauth requires an https URL, or http on localhost, 127.0.0.1 or [::1]",
		"oauthglobal": "auth providers are not supported",
	}
	for _, d := range cfg.Diagnostics {
		if strings.Contains(d.Message, "only stdio servers are supported") || strings.Contains(d.Message, "url servers are not supported") {
			t.Errorf("retired diagnostic present: %s", d.Message)
		}
		if w, ok := want[d.Server]; ok {
			if d.Message != w {
				t.Errorf("%s diagnostic = %q, want %q", d.Server, d.Message, w)
			}
			delete(want, d.Server)
		}
	}
	for server := range want {
		t.Errorf("missing diagnostic for %s", server)
	}
}

// TestResolvedValuesNeverLeak covers S5: resolved values reach their consumer,
// and neither a resolution error nor a connect diagnostic contains a value.
func TestResolvedValuesNeverLeak(t *testing.T) {
	const secret = "TOPSECRETVALUE"
	r := resolverFor([]string{"V=" + secret})
	got, err := r.resolve(context.Background(), `env "E"`, "pre $V post $$lit $!bang")
	if err != nil || got != "pre "+secret+" post $lit !bang" {
		t.Fatalf("resolve=%q err=%v", got, err)
	}
	got, err = r.resolve(context.Background(), `header "X"`, "!printf 'cmdout\\n'")
	if err != nil || got != "cmdout" {
		t.Fatalf("command=%q err=%v", got, err)
	}
	_, err = r.resolve(context.Background(), `header "Authorization"`, "Bearer $MISSING_VAR")
	want := `Failed to resolve header "Authorization" from environment variable: MISSING_VAR`
	if err == nil || err.Error() != want {
		t.Errorf("err=%v want %q", err, want)
	}
	r2 := valueResolver{run: func(context.Context, string) (string, error) { return secret, errors.New("exit status 1") }}
	if _, err = r2.resolve(context.Background(), `env "TOKEN"`, "!bad"); err == nil || strings.Contains(err.Error(), secret) {
		t.Errorf("command output leaked or no error: %v", err)
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	u := ts.URL
	ts.Close()
	b := Connect(context.Background(), Config{Servers: map[string]ServerConfig{"r": {URL: u, Headers: map[string]string{"X-Key": secret}}}}, Options{ConnectTimeout: 500000000, Env: []string{"K=" + secret}})
	defer b.Close()
	for _, d := range b.Diagnostics {
		if strings.Contains(d.Message, secret) {
			t.Errorf("diagnostic leaked header value: %q", d.Message)
		}
	}
	b2 := Connect(context.Background(), Config{Servers: map[string]ServerConfig{"r": {URL: "http://127.0.0.1:1/mcp", Headers: map[string]string{"X-Key": "$K", "Authorization": "$NOPE"}}}}, Options{Env: []string{"K=" + secret}})
	defer b2.Close()
	if len(b2.Diagnostics) != 1 || strings.Contains(b2.Diagnostics[0].Message, secret) {
		t.Errorf("diags=%v", b2.Diagnostics)
	}
}

// TestHeaderStopsOffOriginRedirect covers the credential-header rule: an
// off-origin redirect must not be followed, so headers never reach its target.
func TestHeaderStopsOffOriginRedirect(t *testing.T) {
	var leaked, hits atomic.Int32
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("X-Secret") != "" || r.Header.Get("Authorization") != "" {
			leaked.Add(1)
		}
		w.WriteHeader(200)
	}))
	defer evil.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evil.URL+"/x", http.StatusTemporaryRedirect)
	}))
	defer origin.Close()
	b := Connect(context.Background(), Config{Servers: map[string]ServerConfig{"r": {URL: origin.URL, Headers: map[string]string{"X-Secret": "TOPSECRET", "Authorization": "Bearer TOPSECRET"}}}}, Options{ConnectTimeout: 2000000000})
	defer b.Close()
	if leaked.Load() != 0 || hits.Load() != 0 {
		t.Fatalf("off-origin redirect target contacted: hits=%d leaked=%d diags=%v", hits.Load(), leaked.Load(), b.Diagnostics)
	}
	if len(b.Diagnostics) != 1 || !strings.Contains(b.Diagnostics[0].Message, "redirect not followed") {
		t.Errorf("diagnostics = %v, want redirect rejection", b.Diagnostics)
	}
}

// TestOAuthCallbackLoopbackOnly covers the callback rule: only plain-HTTP
// loopback callback URLs are accepted, and the listener binds 127.0.0.1.
func TestOAuthCallbackLoopbackOnly(t *testing.T) {
	for _, bad := range []string{"http://example.com/cb", "http://0.0.0.0:80/cb", "http://192.168.1.5:80/cb", "https://127.0.0.1:443/cb", "http://localhost.evil.com/cb"} {
		if _, _, err := oauthCallbackRedirect(&OAuthConfig{CallbackURL: bad}); err == nil {
			t.Errorf("callbackUrl %q accepted, want rejected", bad)
		}
	}
	redirect, ln, err := oauthCallbackRedirect(&OAuthConfig{CallbackPort: 43210})
	if err != nil || ln != nil || redirect != "http://127.0.0.1:43210/callback" {
		t.Fatalf("port redirect=%q ln=%v err=%v", redirect, ln, err)
	}
	addr, err := redirectListenAddr(redirect)
	if err != nil {
		t.Fatal(err)
	}
	if host, _, _ := net.SplitHostPort(addr); host != "127.0.0.1" {
		t.Errorf("listen host=%q want 127.0.0.1", host)
	}
}
