package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

// oauthCallbackTimeout bounds how long a pending authorization may wait for
// the user to finish the redirect before the connect gives up.
const oauthCallbackTimeout = 5 * time.Minute

// oauthInteraction records whether an interactive authorization is in
// progress, so the handshake deadline can give the user's sign-in its own
// budget instead of the network connect timeout.
type oauthInteraction struct {
	active atomic.Bool
	// events signals a sign-in starting or ending, so the handshake wait can
	// pause and resume its network deadline. Buffered so a begin/end pair
	// never blocks the fetcher.
	events chan struct{}
}

func newOAuthInteraction() *oauthInteraction {
	return &oauthInteraction{events: make(chan struct{}, 2)}
}

func (i *oauthInteraction) begin() {
	if i != nil {
		i.active.Store(true)
		i.signal()
	}
}

func (i *oauthInteraction) end() {
	if i != nil {
		i.active.Store(false)
		i.signal()
	}
}

// Events reports sign-in state changes; nil when there is no interaction.
func (i *oauthInteraction) Events() <-chan struct{} {
	if i == nil {
		return nil
	}
	return i.events
}

// Active reports whether a sign-in is waiting for the user.
func (i *oauthInteraction) Active() bool { return i != nil && i.active.Load() }

func (i *oauthInteraction) signal() {
	select {
	case i.events <- struct{}{}:
	default:
	}
}

// newOAuthHandler builds the SDK's authorization-code handler for one
// Streamable HTTP server.
//
// Tokens are persisted in memory only: the SDK handler keeps its oauth2 token
// source for the lifetime of the server connection, and nothing is written to
// disk. A new process therefore authorizes again.
func newOAuthHandler(ctx context.Context, sc ServerConfig, opts Options) (*auth.AuthorizationCodeHandler, error) {
	oauth := sc.OAuth
	// The https-or-loopback rule is enforced here rather than only in the
	// config loader: a Config built programmatically and passed to Connect
	// must not send bearer credentials over plain HTTP to a remote host.
	if u, err := url.Parse(sc.URL); err != nil || !secureForOAuth(u) {
		return nil, errors.New("oauth requires an https URL, or http on localhost, 127.0.0.1 or [::1]")
	}
	if oauth != nil && oauth.AuthServerMetadataURL != "" {
		// The pinned SDK's AuthorizationCodeHandlerConfig has no field for an
		// authorization-server metadata URL override, and discovery is not
		// parameterized by the embedder. Reject the setting instead of silently
		// ignoring it.
		return nil, errors.New("oauth.authServerMetadataUrl is not supported by this build")
	}

	var clientSecret string
	if oauth != nil && oauth.ClientSecret != "" {
		resolved, err := resolverFor(opts.Env).resolve(ctx, "oauth.clientSecret", oauth.ClientSecret)
		if err != nil {
			return nil, err
		}
		clientSecret = resolved
	}

	redirectURL, listener, err := oauthCallbackRedirect(oauth)
	if err != nil {
		return nil, err
	}
	closeListener := listener != nil
	abort := func() {
		if closeListener && listener != nil {
			listener.Close()
		}
	}

	prereg, dcr, cimd := oauthRegistrationConfig(oauth, redirectURL, clientSecret)

	cfg := &auth.AuthorizationCodeHandlerConfig{
		PreregisteredClient:             prereg,
		DynamicClientRegistrationConfig: dcr,
		ClientIDMetadataDocumentConfig:  cimd,
		RedirectURL:                     redirectURL,
		AuthorizationCodeFetcher: (&oauthCallbackFetcher{
			redirectURL: redirectURL,
			listener:    listener,
			out:         opts.OAuthPrompt,
			interaction: opts.oauth,
		}).Fetch,
		// The handler keeps tokens in memory, including the refresh token the
		// authorization server may issue, so advertise refresh-token use to
		// dynamic registration and request offline access when offered.
		RequestRefreshToken: true,
	}
	if oauth != nil && oauth.Scope != "" {
		scope := oauth.Scope
		cfg.ScopeFilter = func([]string) []string { return strings.Fields(scope) }
	}

	handler, err := auth.NewAuthorizationCodeHandler(cfg)
	if err != nil {
		abort()
		return nil, err
	}
	if listener != nil {
		// The pre-bound listener exists to learn its port before the SDK builds
		// the redirect URL. It belongs to the server's lifetime: close it if the
		// server closes before an authorization flow claims and closes it.
		context.AfterFunc(ctx, func() { listener.Close() })
	}
	return handler, nil
}

// oauthRegistrationConfig maps the oauth config to the SDK registration
// structs. The SDK attempts methods in the order CIMD, pre-registered, DCR;
// configuring several lets it follow that order.
func oauthRegistrationConfig(oauth *OAuthConfig, redirectURL, clientSecret string) (*oauthex.ClientCredentials, *auth.DynamicClientRegistrationConfig, *auth.ClientIDMetadataDocumentConfig) {
	var clientID, clientName, registration string
	if oauth != nil {
		clientID = oauth.ClientID
		clientName = oauth.ClientName
		registration = oauth.ClientRegistration
	}
	switch registration {
	case "cimd":
		return nil, nil, &auth.ClientIDMetadataDocumentConfig{URL: clientID}
	case "dcr":
		return nil, dynamicClientRegistration(redirectURL, clientName), nil
	default: // "", "auto"
		var prereg *oauthex.ClientCredentials
		var cimd *auth.ClientIDMetadataDocumentConfig
		if clientID != "" {
			prereg = &oauthex.ClientCredentials{ClientID: clientID}
			if clientSecret != "" {
				prereg.ClientSecretAuth = &oauthex.ClientSecretAuth{ClientSecret: clientSecret}
			}
			if isClientIDMetadataURL(clientID) {
				cimd = &auth.ClientIDMetadataDocumentConfig{URL: clientID}
			}
		}
		return prereg, dynamicClientRegistration(redirectURL, clientName), cimd
	}
}

// dynamicClientRegistration builds the DCR configuration: the loopback
// redirect URI, the configured client name, and refresh_token support in the
// advertised grant types.
func dynamicClientRegistration(redirectURL, clientName string) *auth.DynamicClientRegistrationConfig {
	return &auth.DynamicClientRegistrationConfig{
		Metadata: &oauthex.ClientRegistrationMetadata{
			RedirectURIs: []string{redirectURL},
			ClientName:   clientName,
			GrantTypes:   []string{"authorization_code", "refresh_token"},
		},
	}
}

// isClientIDMetadataURL reports whether s satisfies the SDK's client ID
// metadata document URL rules: a non-root HTTPS URL with no credentials, no
// fragment and no dot path segments.
func isClientIDMetadataURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Path == "" || u.User != nil {
		return false
	}
	if strings.Contains(s, "#") {
		return false
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// oauthCallbackRedirect decides the callback redirect URL for one server.
//
// A configured callbackUrl is used as-is but must point at a loopback host. A
// positive callbackPort binds no port yet: the fetcher binds it when the
// authorization flow starts. With neither configured, an ephemeral loopback
// listener is bound now to learn its port; the listener is handed to the
// fetcher so the redirect reaches it.
func oauthCallbackRedirect(oauth *OAuthConfig) (string, net.Listener, error) {
	if oauth != nil && oauth.CallbackURL != "" {
		u, err := url.Parse(oauth.CallbackURL)
		// go-pi serves the callback itself over plain HTTP on the loopback
		// interface, so an https callback would have nothing to answer it.
		if err != nil || u.Scheme != "http" || !isLoopbackHost(u.Hostname()) {
			return "", nil, fmt.Errorf("oauth.callbackUrl %q must be an http loopback URL (localhost, 127.0.0.1 or [::1])", oauth.CallbackURL)
		}
		return oauth.CallbackURL, nil, nil
	}
	if oauth != nil && oauth.CallbackPort > 0 {
		return fmt.Sprintf("http://127.0.0.1:%d/callback", oauth.CallbackPort), nil, nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, fmt.Errorf("oauth callback listener: %w", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	return fmt.Sprintf("http://127.0.0.1:%d/callback", port), ln, nil
}

// isLoopbackHost reports whether host is one of the loopback names the
// callback URL rule accepts.
func isLoopbackHost(host string) bool {
	return strings.EqualFold(host, "localhost") || host == "127.0.0.1" || host == "::1"
}

// oauthCallbackFetcher is go-pi's embedder half of the SDK authorization code
// flow: it presents the authorization URL to the user, serves the loopback
// callback, and returns the code, state and issuer from the redirect.
type oauthCallbackFetcher struct {
	redirectURL string
	// listener is the pre-bound ephemeral listener, if any. The fetcher takes
	// ownership and closes it when the flow ends.
	listener net.Listener
	// out receives the authorization URL. Nil means os.Stderr.
	out io.Writer
	// interaction marks the time the fetcher waits for the user.
	interaction *oauthInteraction
}

// Fetch implements auth.AuthorizationCodeFetcher.
func (f *oauthCallbackFetcher) Fetch(ctx context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
	f.interaction.begin()
	defer f.interaction.end()
	out := f.out
	if out == nil {
		out = os.Stderr
	}
	fmt.Fprintf(out, "Open this URL to authorize the MCP server:\n%s\n", args.URL)

	ln := f.listener
	f.listener = nil
	if ln == nil {
		addr, err := redirectListenAddr(f.redirectURL)
		if err != nil {
			return nil, err
		}
		ln, err = net.Listen("tcp", addr)
		if err != nil {
			return nil, fmt.Errorf("oauth callback listener: %w", err)
		}
	}
	defer ln.Close()

	u, err := url.Parse(f.redirectURL)
	if err != nil {
		return nil, fmt.Errorf("oauth callback URL: %w", err)
	}
	path := u.Path
	if path == "" {
		path = "/"
	}

	resultCh := make(chan *auth.AuthorizationResult, 1)
	errCh := make(chan error, 1)
	mux := http.NewServeMux()
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if e := q.Get("error"); e != "" {
			msg := e
			if desc := q.Get("error_description"); desc != "" {
				msg += ": " + desc
			}
			http.Error(w, "Authorization failed. You can close this window.", http.StatusBadRequest)
			flush(w)
			select {
			case errCh <- fmt.Errorf("authorization failed: %s", msg):
			default:
			}
			return
		}
		state := q.Get("state")
		code := q.Get("code")
		if state == "" || code == "" {
			msg := "authorization response is missing state"
			if state != "" {
				msg = "authorization response is missing code"
			}
			http.Error(w, "Authorization failed. You can close this window.", http.StatusBadRequest)
			flush(w)
			select {
			case errCh <- errors.New(msg):
			default:
			}
			return
		}
		res := &auth.AuthorizationResult{
			Code:  code,
			State: state,
			Iss:   q.Get("iss"),
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprint(w, "Authorization complete. You can close this window.")
		flush(w)
		select {
		case resultCh <- res:
		default:
		}
	})

	srv := &http.Server{Handler: mux}
	serveErr := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()
	defer srv.Close()

	timer := time.NewTimer(oauthCallbackTimeout)
	defer timer.Stop()
	select {
	case res := <-resultCh:
		return res, nil
	case err := <-errCh:
		return nil, err
	case err := <-serveErr:
		return nil, fmt.Errorf("oauth callback server: %w", err)
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, fmt.Errorf("oauth authorization timed out after %s", oauthCallbackTimeout)
	}
}

// flush flushes the response when the writer supports it, so the browser sees
// the callback page before the fetcher closes the server.
func flush(w http.ResponseWriter) {
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

// redirectListenAddr returns the host:port the callback listener must bind to
// serve redirectURL.
func redirectListenAddr(redirectURL string) (string, error) {
	u, err := url.Parse(redirectURL)
	if err != nil || u.Hostname() == "" {
		return "", fmt.Errorf("oauth callback URL %q has no host", redirectURL)
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return net.JoinHostPort(u.Hostname(), port), nil
}
