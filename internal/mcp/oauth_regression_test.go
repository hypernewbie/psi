package mcp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOAuthLoginRedactsInterpolationFailure(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MCP_FIXTURE_VALUE", "invalid\nheader")
	path := writeTestFile(t, dir, "mcp.json", `{"mcpServers":{"demo":{
		"url":"https://example.test/mcp", "oauth":{},
		"headers":{"X-Private-Fixture":"${MCP_FIXTURE_VALUE}"}
	}}}`)
	manager := NewManager(Options{Input: Input{UserPath: path, AuthPath: filepath.Join(dir, "mcp-auth.json")}})
	defer manager.Stop()
	if err := manager.PrepareLogin("demo"); err != nil {
		t.Fatal(err)
	}
	err := manager.Login(t.Context(), "demo", func(context.Context, string, <-chan OAuthResult, func([]byte) (*OAuthResult, error)) (*OAuthResult, error) {
		t.Error("invalid header reached consent")
		return nil, context.Canceled
	})
	if ErrorClass(err) != "config" || strings.Contains(err.Error(), "Private-Fixture") {
		t.Fatal("login lost the error class or disclosed the configured header name")
	}
}

func TestOAuthExpiredHandshakePreservesStoredGrant(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "mcp-auth.json")
	server := Server{Name: "demo", URL: "https://example.test/mcp", Source: "user", Enabled: true, OAuth: &OAuthConfig{}}
	grant := oauthGrant{
		ServerURL: server.URL, Resource: server.URL, ClientID: "fixture", Issuer: "https://example.test",
		TokenURL: "https://example.test/token", AuthorizationURL: "https://example.test/authorize",
		RedirectURL: "http://127.0.0.1:4321/callback", Token: oauthTokenRecord{AccessToken: "fixture-old", TokenType: "Bearer"},
	}
	if err := saveOAuthGrant(t.Context(), path, server.Name, grant); err != nil {
		t.Fatal(err)
	}
	manager := NewManager(Options{Input: Input{AuthPath: path}})
	defer manager.Stop()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	manager.servers[server.Name] = &serverState{cfg: server, setupActive: true, loginCancel: cancel}
	// Model a slow handshake that outlived the new token after exchange.
	grant.Token.AccessToken = "fixture-new"
	grant.Token.Expiry = time.Unix(0, 0) // The Unix epoch is expired, unlike the zero time.
	attempt := &oauthLoginAttempt{manager: manager, server: server, authPath: path, pending: &grant}
	conn := &connection{manager: manager, server: server.Name, oauthAttempt: attempt}
	source := loginTokenSource{pending: grant.token(), stored: storedOAuthTokenSource{conn: conn}}
	if token, err := source.Token(); err == nil || token != nil {
		t.Error("handshake returned an expired bearer token")
	}
	lease, err := acquireOAuthGrant(ctx, path, server.Name, defaultOAuthTestInput().OAuthTimeouts.StoreLock)
	if err != nil {
		t.Fatal(err)
	}
	err = savePendingOAuthGrant(ctx, attempt, lease)
	lease.unlock()
	if ErrorClass(err) != "login-required" {
		t.Errorf("expired grant save class = %q, want login-required", ErrorClass(err))
	}
	stored, err := readOAuthGrant(path, server.Name, server.URL)
	if err != nil || stored == nil || stored.Token.AccessToken != "fixture-old" {
		t.Fatal("expired handshake displaced the saved grant")
	}
	// The commit guard rejects the grant after the writer stages its tokens.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Fatal("expired handshake left files beside the OAuth store")
	}
}

func TestOAuthCallbackAcceptsOnlyOneValidResult(t *testing.T) {
	attempt := &oauthLoginAttempt{
		callbackURL:   "http://127.0.0.1:4321/callback",
		callback:      make(chan OAuthResult, 1),
		expectedState: "expected",
		discovery:     oauthDiscovery{issuer: "https://issuer.example", issuerRequired: true},
	}
	callback := func(query string, want int) {
		t.Helper()
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, attempt.callbackURL+"?"+query, nil)
		attempt.handleCallback(response, request)
		if response.Code != want {
			t.Fatalf("callback status = %d, want %d", response.Code, want)
		}
	}
	const issuer = "&iss=https://issuer.example"
	callback("state=wrong&error=access_denied"+issuer, http.StatusBadRequest)
	callback("state=expected&error=access_denied&iss=https://wrong.example", http.StatusBadRequest)
	callback("state=expected&error=access_denied&code=unexpected"+issuer, http.StatusBadRequest)
	callback("state=expected&error=access_denied"+issuer, http.StatusOK)
	select {
	case result := <-attempt.callback:
		if !result.denied || result.Code != "" {
			t.Fatal("valid denial did not deliver a terminal result without a code")
		}
	default:
		t.Fatal("valid denial did not settle the callback")
	}
	callback("state=expected&code=second-code"+issuer, http.StatusConflict)
}

func TestOAuthAuthorizeClosesChallengeBodyBeforeDiscovery(t *testing.T) {
	manager := NewManager(Options{})
	t.Cleanup(manager.Stop)
	server := Server{Name: "demo", URL: "http://127.0.0.1:4321/mcp", Source: "user", Enabled: true, OAuth: &OAuthConfig{}}
	_, cancel := context.WithCancel(t.Context())
	defer cancel()
	manager.servers[server.Name] = &serverState{cfg: server, epoch: 1, setupActive: true, loginCancel: cancel}
	body := &closeTrackingBody{closed: make(chan struct{})}
	discoveryReached := false
	attempt := &oauthLoginAttempt{
		manager: manager, server: server, epoch: 1,
		backend: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			discoveryReached = true
			select {
			case <-body.closed:
			default:
				t.Error("challenge body remained open when discovery began")
			}
			return nil, errors.New("fixture discovery interrupted")
		})},
	}
	attempt.permit.Store(true)
	conn := &connection{oauthAttempt: attempt}
	conn.errClass.Store("")
	handler := &oauthHandler{stored: storedOAuthTokenSource{conn: conn}}
	ctx := withOAuthSetupRequest(t.Context(), attempt)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response := &http.Response{
		StatusCode: http.StatusUnauthorized, Header: http.Header{"Www-Authenticate": {"Bearer"}}, Body: body,
	}
	if err := handler.Authorize(ctx, request, response); ErrorClass(err) != "oauth" || !discoveryReached {
		t.Fatalf("authorization did not reach discovery and report its failure: %v", err)
	}
}

func TestOAuthSharedEndpointDoesNotReplayLostPost(t *testing.T) {
	const endpoint = "https://issuer.example/shared"
	calls := 0
	transport := &oauthBackendTransport{policy: oauthPublic, base: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodGet {
			var body string
			switch req.URL.Path {
			case "/.well-known/oauth-protected-resource/mcp":
				body = `{"resource":"https://issuer.example/mcp","authorization_servers":["https://issuer.example"]}`
			case "/.well-known/oauth-authorization-server":
				body = `{
					"issuer":"https://issuer.example",
					"authorization_endpoint":"https://issuer.example/auth",
					"registration_endpoint":"https://issuer.example/shared",
					"token_endpoint":"https://issuer.example/shared",
					"code_challenge_methods_supported":["S256"]
				}`
			default:
				t.Fatalf("unexpected discovery path %s", req.URL.Path)
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		calls++
		_ = req.Body.Close()
		return nil, errors.New("fixture connection lost after sending request")
	})}
	server := Server{URL: "https://issuer.example/mcp"}
	discovery, err := validateOAuthDiscovery(t.Context(), server, []string{"Bearer"}, &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{"registration", "exchange"} {
		if phase == "exchange" {
			transport.allowPost(discovery.tokenEndpoint)
		}
		calls = 0
		for range 2 {
			body := &closeTrackingBody{closed: make(chan struct{})}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, body)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := transport.RoundTrip(req); err == nil {
				t.Fatal("unexpected POST success")
			}
			select {
			case <-body.closed:
			default:
				t.Error("request body was not closed")
			}
		}
		if calls != 1 {
			t.Errorf("sent %d %s requests, want exactly one", calls, phase)
		}
	}
}

func TestOAuthEndpointPortBounds(t *testing.T) {
	if validOAuthEndpoint("https://issuer.example:65536/token", oauthPublic) ||
		validOAuthEndpoint("http://127.0.0.1:0/register", oauthLoopback) {
		t.Error("OAuth accepted an unusable endpoint port")
	}
	if !validOAuthEndpoint("https://issuer.example:65535/token", oauthPublic) {
		t.Error("OAuth rejected the highest valid port")
	}
	for _, raw := range []string{
		"http://127.0.0.1/callback",
		"http://127.0.0.1:0/callback",
		"http://127.0.0.1:65536/callback",
		"http://127.0.0.1:4321/callback#fragment",
	} {
		if validLoopbackCallback(raw) {
			t.Errorf("accepted invalid saved callback %s", raw)
		}
	}
}

func TestOAuthFailedReloadSettlesCancelledLogin(t *testing.T) {
	manager := NewManager(Options{})
	defer manager.Stop()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server := Server{Name: "demo", Source: "user", Enabled: true, OAuth: &OAuthConfig{}}
	manager.order = []string{server.Name}
	manager.servers[server.Name] = &serverState{
		cfg: server, status: serverStateConnecting, setupActive: true, loginCancel: cancel,
	}
	manager.Reload(Input{UserPath: writeTestFile(t, t.TempDir(), "mcp.json", "{")})
	manager.applyReload(<-manager.reloads)
	snapshot := manager.Snapshot()
	if ctx.Err() == nil || snapshot.ReloadError == "" {
		t.Fatal("expected a cancelled login and a failed reload")
	}
	if got := snapshot.Servers[0]; got.State != serverStateFailed || got.ErrorClass != "cancelled" {
		t.Fatalf("cancelled login after failed reload = %s (%s)", got.State, got.ErrorClass)
	}
}

func TestOAuthStoreRejectsAmbiguousFields(t *testing.T) {
	for _, data := range []string{
		`{"version":1,"servers":{"demo":{},"demo":{}}}`,
		`{"version":1,"servers":{"demo":{"token":{"access_token":"fixture-a","access_token":"fixture-b"}}}}`,
		`{"version":1,"servers":{"demo":{"token":{"access_token":"fixture-a","ACCESS_TOKEN":"fixture-b"}}}}`,
	} {
		if _, err := decodeOAuthStore([]byte(data)); ErrorClass(err) != "store" {
			t.Fatalf("ambiguous store returned %v, want store error", err)
		}
	}
	store, err := decodeOAuthStore([]byte(`{"version":1,"servers":{"demo":{},"Demo":{}}}`))
	if err != nil || len(store.Servers) != 2 {
		t.Fatalf("case-sensitive server names were not preserved: %v", err)
	}
}
