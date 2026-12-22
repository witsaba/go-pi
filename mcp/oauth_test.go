package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

func TestStreamableTransportAttachesOAuthHandlerOnlyWithoutAuthorizationHeader(t *testing.T) {
	for _, tt := range []struct {
		name    string
		headers map[string]string
		want    bool
	}{
		{"no headers", nil, true},
		{"unrelated header", map[string]string{"X-Test": "1"}, true},
		{"authorization header", map[string]string{"Authorization": "Bearer token"}, false},
		{"lowercase authorization header", map[string]string{"authorization": "Bearer token"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			sc := ServerConfig{
				URL:     "http://127.0.0.1:1/mcp",
				Headers: tt.headers,
			}
			tr, err := streamableTransport(ctx, sc, Options{})
			if err != nil {
				t.Fatalf("streamableTransport: %v", err)
			}
			st, ok := tr.(*mcpsdk.StreamableClientTransport)
			if !ok {
				t.Fatalf("transport = %T, want *mcpsdk.StreamableClientTransport", tr)
			}
			if got := st.OAuthHandler != nil; got != tt.want {
				t.Errorf("OAuthHandler attached = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestOAuthCallbackRedirect(t *testing.T) {
	t.Run("ephemeral default", func(t *testing.T) {
		redirect, ln, err := oauthCallbackRedirect(nil)
		if err != nil {
			t.Fatalf("oauthCallbackRedirect: %v", err)
		}
		if ln == nil {
			t.Fatal("listener = nil, want an ephemeral loopback listener")
		}
		defer ln.Close()

		u, err := url.Parse(redirect)
		if err != nil {
			t.Fatalf("parse redirect %q: %v", redirect, err)
		}
		if u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Path != "/callback" {
			t.Errorf("redirect = %q, want http://127.0.0.1:<port>/callback", redirect)
		}
		wantPort := fmt.Sprintf("%d", ln.Addr().(*net.TCPAddr).Port)
		if got := u.Port(); got != wantPort {
			t.Errorf("redirect port = %q, want listener port %q", got, wantPort)
		}
	})

	t.Run("callbackPort", func(t *testing.T) {
		redirect, ln, err := oauthCallbackRedirect(&OAuthConfig{CallbackPort: 4321})
		if err != nil {
			t.Fatalf("oauthCallbackRedirect: %v", err)
		}
		if ln != nil {
			ln.Close()
			t.Fatal("listener = non-nil, want nil for a fixed port")
		}
		if want := "http://127.0.0.1:4321/callback"; redirect != want {
			t.Errorf("redirect = %q, want %q", redirect, want)
		}
	})

	t.Run("callbackUrl as-is", func(t *testing.T) {
		for _, want := range []string{
			"http://localhost:8123/oauth/callback",
			"http://127.0.0.1:8123/callback",
			"http://[::1]:8123/callback",
		} {
			redirect, ln, err := oauthCallbackRedirect(&OAuthConfig{CallbackURL: want, CallbackPort: 9999})
			if err != nil {
				t.Fatalf("oauthCallbackRedirect(%q): %v", want, err)
			}
			if ln != nil {
				ln.Close()
				t.Fatalf("listener = non-nil for callbackUrl %q, want nil", want)
			}
			if redirect != want {
				t.Errorf("redirect = %q, want %q", redirect, want)
			}
		}
	})

	t.Run("non-loopback callbackUrl rejected", func(t *testing.T) {
		_, _, err := oauthCallbackRedirect(&OAuthConfig{CallbackURL: "http://example.com/callback"})
		if err == nil {
			t.Fatal("error = nil, want a loopback error")
		}
		if !strings.Contains(err.Error(), "loopback") {
			t.Errorf("error = %q, want it to mention loopback", err)
		}
	})

	t.Run("https callbackUrl rejected", func(t *testing.T) {
		_, _, err := oauthCallbackRedirect(&OAuthConfig{CallbackURL: "https://127.0.0.1:8123/callback"})
		if err == nil {
			t.Fatal("error = nil, want the plain-http callback rule to reject https")
		}
	})
}

// TestAwaitHandshakePausesTheNetworkDeadline covers R4-001's regression: a
// sign-in longer than the connect timeout must not consume the network budget,
// and the post-sign-in network work gets a fresh budget.
func TestAwaitHandshakePausesTheNetworkDeadline(t *testing.T) {
	interaction := newOAuthInteraction()
	done := make(chan connectResult, 1)
	go func() {
		interaction.begin()
		time.Sleep(600 * time.Millisecond)
		interaction.end()
		time.Sleep(80 * time.Millisecond)
		done <- connectResult{}
	}()
	if _, timedOut := awaitHandshake(done, 200*time.Millisecond, interaction); timedOut {
		t.Fatal("timed out although the network deadline is paused during the sign-in")
	}
}

func TestOAuthRejectsPlainHTTPRemoteEndpoint(t *testing.T) {
	b := Connect(context.Background(), Config{Servers: map[string]ServerConfig{
		"remote": {URL: "http://example.com/mcp"},
	}}, Options{ConnectTimeout: 2 * time.Second})
	defer b.Close()
	if len(b.Servers) != 0 || len(b.Diagnostics) != 1 || !strings.Contains(b.Diagnostics[0].Message, "oauth requires an https URL") {
		t.Fatalf("servers=%d diagnostics=%v, want the oauth https/loopback diagnostic", len(b.Servers), b.Diagnostics)
	}
}

func TestOAuthServerKeepsTheConnectTimeoutForNetworkSetup(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		var conns []net.Conn
		for {
			c, err := ln.Accept()
			if err != nil {
				for _, c := range conns {
					c.Close()
				}
				return
			}
			conns = append(conns, c)
		}
	}()
	start := time.Now()
	b := Connect(context.Background(), Config{Servers: map[string]ServerConfig{
		"stall": {URL: "http://" + ln.Addr().String() + "/mcp"},
	}}, Options{ConnectTimeout: 400 * time.Millisecond})
	defer b.Close()
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("Connect took %s, want it bounded by the connect timeout", elapsed)
	}
	if len(b.Servers) != 0 || len(b.Diagnostics) != 1 || !strings.Contains(b.Diagnostics[0].Message, "timed out") {
		t.Fatalf("servers=%d diagnostics=%v, want one timeout diagnostic", len(b.Servers), b.Diagnostics)
	}
}

func TestOAuthRegistrationConfigMapsModes(t *testing.T) {
	const redirect = "http://127.0.0.1:9999/callback"

	t.Run("auto with client id and secret", func(t *testing.T) {
		prereg, dcr, cimd := oauthRegistrationConfig(&OAuthConfig{ClientID: "client-id", ClientSecret: "client-secret"}, redirect, "client-secret")
		if prereg == nil || prereg.ClientID != "client-id" || prereg.ClientSecretAuth == nil || prereg.ClientSecretAuth.ClientSecret != "client-secret" {
			t.Errorf("preregistered = %+v, want client-id with secret", prereg)
		}
		if dcr == nil || len(dcr.Metadata.RedirectURIs) != 1 || dcr.Metadata.RedirectURIs[0] != redirect {
			t.Errorf("dcr = %+v, want metadata carrying the redirect URI", dcr)
		}
		if cimd != nil {
			t.Errorf("cimd = %+v, want nil for a non-URL client id", cimd)
		}
	})

	t.Run("auto with URL client id also configures CIMD", func(t *testing.T) {
		const urlClient = "https://client.example/client.json"
		prereg, dcr, cimd := oauthRegistrationConfig(&OAuthConfig{ClientID: urlClient}, redirect, "")
		if prereg == nil || prereg.ClientID != urlClient {
			t.Errorf("preregistered = %+v, want client id %q", prereg, urlClient)
		}
		if cimd == nil || cimd.URL != urlClient {
			t.Errorf("cimd = %+v, want URL %q", cimd, urlClient)
		}
		if dcr == nil {
			t.Error("dcr = nil, want dynamic registration fallback")
		}
	})

	t.Run("cimd only", func(t *testing.T) {
		prereg, dcr, cimd := oauthRegistrationConfig(&OAuthConfig{ClientID: "https://client.example/client.json", ClientRegistration: "cimd"}, redirect, "")
		if prereg != nil || dcr != nil {
			t.Errorf("prereg = %+v, dcr = %+v, want both nil", prereg, dcr)
		}
		if cimd == nil || cimd.URL != "https://client.example/client.json" {
			t.Errorf("cimd = %+v, want the client id URL", cimd)
		}
	})

	t.Run("dcr only", func(t *testing.T) {
		prereg, dcr, cimd := oauthRegistrationConfig(&OAuthConfig{ClientID: "client-id", ClientSecret: "secret", ClientRegistration: "dcr", ClientName: "My Client"}, redirect, "secret")
		if prereg != nil || cimd != nil {
			t.Errorf("prereg = %+v, cimd = %+v, want both nil", prereg, cimd)
		}
		if dcr == nil {
			t.Fatal("dcr = nil, want metadata")
		}
		if dcr.Metadata.ClientName != "My Client" {
			t.Errorf("ClientName = %q, want %q", dcr.Metadata.ClientName, "My Client")
		}
		if !containsString(dcr.Metadata.GrantTypes, "refresh_token") {
			t.Errorf("GrantTypes = %v, want refresh_token", dcr.Metadata.GrantTypes)
		}
	})
}

func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func TestHTTPBridgeReportsAnUnresolvedOAuthClientSecret(t *testing.T) {
	record := &requestRecorder{}
	ts := startHTTPHelper(t, nil, record.wrap)

	cfg := Config{Servers: map[string]ServerConfig{
		"remote": {
			URL: ts.URL,
			OAuth: &OAuthConfig{
				ClientID:     "client",
				ClientSecret: "$MCP_TEST_MISSING_SECRET",
			},
		},
	}}
	opts := Options{ConnectTimeout: httpHelperTimeout, Env: []string{"UNRELATED=1"}}
	bridge := Connect(context.Background(), cfg, opts)
	defer bridge.Close()

	if len(bridge.Servers) != 0 {
		t.Errorf("servers = %d, want none: the client secret cannot be resolved", len(bridge.Servers))
	}
	if len(bridge.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %v, want one", bridge.Diagnostics)
	}
	want := "Failed to resolve oauth.clientSecret from environment variable: MCP_TEST_MISSING_SECRET"
	if !strings.Contains(bridge.Diagnostics[0].Message, want) {
		t.Errorf("diagnostic = %q, want it to contain %q", bridge.Diagnostics[0].Message, want)
	}
	if got := len(record.snapshot()); got != 0 {
		t.Errorf("the server observed %d requests, want none: the unresolved server must not connect", got)
	}
}

func TestHTTPBridgeReportsUnsupportedAuthServerMetadataURL(t *testing.T) {
	record := &requestRecorder{}
	ts := startHTTPHelper(t, nil, record.wrap)

	cfg := Config{Servers: map[string]ServerConfig{
		"remote": {
			URL: ts.URL,
			OAuth: &OAuthConfig{
				ClientID:              "client",
				AuthServerMetadataURL: "http://127.0.0.1/.well-known/oauth-authorization-server",
			},
		},
	}}
	bridge := Connect(context.Background(), cfg, Options{ConnectTimeout: httpHelperTimeout})
	defer bridge.Close()

	if len(bridge.Servers) != 0 {
		t.Errorf("servers = %d, want none", len(bridge.Servers))
	}
	if len(bridge.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %v, want one", bridge.Diagnostics)
	}
	want := "oauth.authServerMetadataUrl is not supported by this build"
	if !strings.Contains(bridge.Diagnostics[0].Message, want) {
		t.Errorf("diagnostic = %q, want it to contain %q", bridge.Diagnostics[0].Message, want)
	}
	if got := len(record.snapshot()); got != 0 {
		t.Errorf("the server observed %d requests, want none", got)
	}
}

// newTestOAuthFetcher builds a fetcher with an already bound ephemeral
// listener, so the test knows the redirect URL before the flow starts.
func newTestOAuthFetcher(t *testing.T, out io.Writer) (*oauthCallbackFetcher, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	redirect := fmt.Sprintf("http://127.0.0.1:%d/callback", port)
	return &oauthCallbackFetcher{redirectURL: redirect, listener: ln, out: out}, redirect
}

type fetchOutcome struct {
	res *auth.AuthorizationResult
	err error
}

func TestOAuthCallbackFetcherReturnsRedirectParameters(t *testing.T) {
	var out bytes.Buffer
	f, redirect := newTestOAuthFetcher(t, &out)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	const authURL = "https://auth.example/authorize?client_id=client&state=state-123"
	done := make(chan fetchOutcome, 1)
	go func() {
		res, err := f.Fetch(ctx, &auth.AuthorizationArgs{URL: authURL})
		done <- fetchOutcome{res, err}
	}()

	callback := redirect + "?code=the-code&state=the-state&iss=" + url.QueryEscape("https://auth.example")
	resp, err := http.Get(callback)
	if err != nil {
		t.Fatalf("callback request: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("callback status = %d, want 200", resp.StatusCode)
	}
	if want := "Authorization complete. You can close this window."; string(body) != want {
		t.Errorf("callback body = %q, want %q", string(body), want)
	}

	var got fetchOutcome
	select {
	case got = <-done:
	case <-ctx.Done():
		t.Fatal("Fetch did not return after the callback")
	}
	if got.err != nil {
		t.Fatalf("Fetch: %v", got.err)
	}
	if got.res.Code != "the-code" || got.res.State != "the-state" || got.res.Iss != "https://auth.example" {
		t.Errorf("result = %+v, want code/state/iss from the redirect", got.res)
	}
	if !strings.Contains(out.String(), authURL) {
		t.Errorf("presented text = %q, want it to contain the authorization URL %q", out.String(), authURL)
	}
}

func TestOAuthCallbackFetcherSurfacesAnErrorRedirect(t *testing.T) {
	f, redirect := newTestOAuthFetcher(t, io.Discard)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	done := make(chan fetchOutcome, 1)
	go func() {
		res, err := f.Fetch(ctx, &auth.AuthorizationArgs{URL: "https://auth.example/authorize"})
		done <- fetchOutcome{res, err}
	}()

	resp, err := http.Get(redirect + "?error=access_denied&error_description=user+denied&state=s")
	if err != nil {
		t.Fatalf("callback request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("callback status = %d, want 400", resp.StatusCode)
	}

	select {
	case got := <-done:
		if got.err == nil {
			t.Fatal("Fetch error = nil, want the access_denied error")
		}
		if !strings.Contains(got.err.Error(), "access_denied") || !strings.Contains(got.err.Error(), "user denied") {
			t.Errorf("Fetch error = %q, want access_denied and its description", got.err)
		}
	case <-ctx.Done():
		t.Fatal("Fetch did not return after the error redirect")
	}
}

func TestOAuthCallbackFetcherRequiresANonEmptyState(t *testing.T) {
	f, redirect := newTestOAuthFetcher(t, io.Discard)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	done := make(chan fetchOutcome, 1)
	go func() {
		res, err := f.Fetch(ctx, &auth.AuthorizationArgs{URL: "https://auth.example/authorize"})
		done <- fetchOutcome{res, err}
	}()

	resp, err := http.Get(redirect + "?code=the-code")
	if err != nil {
		t.Fatalf("callback request: %v", err)
	}
	resp.Body.Close()

	select {
	case got := <-done:
		if got.err == nil {
			t.Fatal("Fetch error = nil, want a missing-state error")
		}
		if !strings.Contains(got.err.Error(), "state") {
			t.Errorf("Fetch error = %q, want it to mention state", got.err)
		}
	case <-ctx.Done():
		t.Fatal("Fetch did not return after the rejected redirect")
	}
}

// oauthPromptRecorder captures the authorization URL the fetcher presents and
// signals when text is written, so a test can drive the redirect while the
// bridge is connecting.
type oauthPromptRecorder struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	wrote chan struct{}
}

func newOAuthPromptRecorder() *oauthPromptRecorder {
	return &oauthPromptRecorder{wrote: make(chan struct{}, 1)}
}

func (r *oauthPromptRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	r.buf.Write(p)
	r.mu.Unlock()
	select {
	case r.wrote <- struct{}{}:
	default:
	}
	return len(p), nil
}

func (r *oauthPromptRecorder) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.String()
}

// completeOAuthPrompt acts as the user's browser: it waits for the
// authorization URL, visits it, and follows the authorization server's
// redirect back to the bridge's loopback callback.
func completeOAuthPrompt(ctx context.Context, prompt *oauthPromptRecorder) error {
	select {
	case <-prompt.wrote:
	case <-ctx.Done():
		return fmt.Errorf("no authorization URL was presented: %w", ctx.Err())
	}
	lines := strings.Split(strings.TrimSpace(prompt.String()), "\n")
	authURL := strings.TrimSpace(lines[len(lines)-1])
	if _, err := url.ParseRequestURI(authURL); err != nil {
		return fmt.Errorf("authorization URL %q is invalid: %w", authURL, err)
	}

	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, authURL, nil)
	if err != nil {
		return err
	}
	resp, err := noRedirect.Do(req)
	if err != nil {
		return fmt.Errorf("visit authorization URL: %w", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		return fmt.Errorf("authorize status = %d, want 302", resp.StatusCode)
	}
	callback := resp.Header.Get("Location")
	if callback == "" {
		return errors.New("authorize response has no Location header")
	}

	cbReq, err := http.NewRequestWithContext(ctx, http.MethodGet, callback, nil)
	if err != nil {
		return err
	}
	cbResp, err := http.DefaultClient.Do(cbReq)
	if err != nil {
		return fmt.Errorf("visit callback URL: %w", err)
	}
	body, _ := io.ReadAll(cbResp.Body)
	cbResp.Body.Close()
	if cbResp.StatusCode != http.StatusOK {
		return fmt.Errorf("callback status = %d, body %q", cbResp.StatusCode, string(body))
	}
	if !strings.Contains(string(body), "Authorization complete. You can close this window.") {
		return fmt.Errorf("callback body = %q, want the completion text", string(body))
	}
	return nil
}

func TestHTTPBridgeCompletesOAuthFlow(t *testing.T) {
	const (
		clientID     = "e2e-client"
		clientSecret = "e2e-secret"
		accessToken  = "e2e-access-token"
		authCode     = "e2e-code"
	)

	var authBase atomic.Value
	var registeredRedirects sync.Map
	var mu sync.Mutex
	var codeChallenge string
	var registeredMetadata oauthex.ClientRegistrationMetadata

	authMux := http.NewServeMux()
	authMux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		base := authBase.Load().(string)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                         base,
			"authorization_endpoint":                         base + "/authorize",
			"token_endpoint":                                 base + "/token",
			"registration_endpoint":                          base + "/register",
			"response_types_supported":                       []string{"code"},
			"code_challenge_methods_supported":               []string{"S256"},
			"token_endpoint_auth_methods_supported":          []string{"client_secret_post", "client_secret_basic"},
			"authorization_response_iss_parameter_supported": true,
		})
	})
	authMux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var meta oauthex.ClientRegistrationMetadata
		if err := json.NewDecoder(r.Body).Decode(&meta); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		registeredMetadata = meta
		mu.Unlock()
		for _, u := range meta.RedirectURIs {
			registeredRedirects.Store(u, true)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{
			"client_id":                  clientID,
			"client_secret":              clientSecret,
			"token_endpoint_auth_method": "client_secret_basic",
			"redirect_uris":              meta.RedirectURIs,
		})
	})
	authMux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("client_id") != clientID {
			http.Error(w, "unknown client_id", http.StatusBadRequest)
			return
		}
		redirectURI := q.Get("redirect_uri")
		if _, ok := registeredRedirects.Load(redirectURI); !ok {
			http.Error(w, "invalid redirect_uri", http.StatusBadRequest)
			return
		}
		challenge := q.Get("code_challenge")
		if challenge == "" {
			http.Error(w, "missing code_challenge", http.StatusBadRequest)
			return
		}
		mu.Lock()
		codeChallenge = challenge
		mu.Unlock()

		target, err := url.Parse(redirectURI)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		query := target.Query()
		query.Set("code", authCode)
		query.Set("state", q.Get("state"))
		query.Set("iss", authBase.Load().(string))
		target.RawQuery = query.Encode()
		http.Redirect(w, r, target.String(), http.StatusFound)
	})
	authMux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		id, secret, ok := r.BasicAuth()
		if !ok {
			id = r.Form.Get("client_id")
			secret = r.Form.Get("client_secret")
		}
		if id != clientID || secret != clientSecret {
			http.Error(w, "bad client", http.StatusUnauthorized)
			return
		}
		if r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("code") != authCode {
			http.Error(w, "bad grant", http.StatusBadRequest)
			return
		}
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		mu.Lock()
		wantChallenge := codeChallenge
		mu.Unlock()
		if base64.RawURLEncoding.EncodeToString(sum[:]) != wantChallenge {
			http.Error(w, "pkce verification failed", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"access_token": accessToken,
			"token_type":   "Bearer",
			"expires_in":   3600,
		})
	})
	authSrv := httptest.NewServer(authMux)
	t.Cleanup(authSrv.Close)
	authBase.Store(authSrv.URL)

	var mcpBase atomic.Value
	mcpSrv := newHelperServer()
	mcpHandler := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return mcpSrv }, nil)
	resourceMux := http.NewServeMux()
	prmHandler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"resource":              mcpBase.Load().(string) + "/mcp",
			"authorization_servers": []string{authBase.Load().(string)},
		})
	}
	resourceMux.HandleFunc("/.well-known/oauth-protected-resource", prmHandler)
	resourceMux.HandleFunc("/.well-known/oauth-protected-resource/mcp", prmHandler)
	resourceMux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+accessToken {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource"`, mcpBase.Load().(string)))
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mcpHandler.ServeHTTP(w, r)
	})
	resourceSrv := httptest.NewServer(resourceMux)
	t.Cleanup(resourceSrv.Close)
	mcpBase.Store(resourceSrv.URL)

	prompt := newOAuthPromptRecorder()
	connectCtx, connectCancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer connectCancel()
	flowCtx, flowCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer flowCancel()

	authDone := make(chan error, 1)
	go func() {
		err := completeOAuthPrompt(flowCtx, prompt)
		if err != nil {
			connectCancel()
		}
		authDone <- err
	}()

	cfg := Config{Servers: map[string]ServerConfig{
		"remote": {
			URL:   resourceSrv.URL + "/mcp",
			OAuth: &OAuthConfig{ClientName: "go-pi test"},
		},
	}}
	bridge := Connect(connectCtx, cfg, Options{ConnectTimeout: httpHelperTimeout, OAuthPrompt: prompt})
	defer bridge.Close()

	if err := <-authDone; err != nil {
		t.Fatalf("authorization flow: %v", err)
	}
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
	meta := registeredMetadata
	mu.Unlock()
	if meta.ClientName != "go-pi test" {
		t.Errorf("registered client name = %q, want %q", meta.ClientName, "go-pi test")
	}
	if !containsString(meta.GrantTypes, "refresh_token") {
		t.Errorf("registered grant types = %v, want refresh_token", meta.GrantTypes)
	}
}
