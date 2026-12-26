package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/tools"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"
)

type oauthRefreshFixture struct {
	t                  *testing.T
	server             *httptest.Server
	resource           string
	origin             string
	profile            string
	configPath         string
	authPath           string
	registrations      atomic.Int32
	authorizations     atomic.Int32
	exchanges          atomic.Int32
	refreshes          atomic.Int32
	revocations        atomic.Int32
	validAccess        atomic.Value
	invalidGrantStatus atomic.Int32
	refreshAccess      atomic.Int32
	shortExpiry        atomic.Bool
	revokeStatus       atomic.Int32
}

func newOAuthRefreshFixture(t *testing.T) *oauthRefreshFixture {
	t.Helper()
	f := &oauthRefreshFixture{t: t}
	f.validAccess.Store("access-1")
	mcpServer := sdk.NewServer(&sdk.Implementation{Name: "oauth-refresh-fixture", Version: "1"}, nil)
	mcpServer.AddTool(&sdk.Tool{Name: "test-tool", Description: "OAuth refresh fixture", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "refreshed"}}}, nil
	})
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return mcpServer }, nil)

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-protected-resource", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"resource": f.origin, "authorization_servers": []string{f.origin}, "scopes_supported": []string{"tools"},
		})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": f.origin, "authorization_endpoint": f.origin + "/authorize", "token_endpoint": f.origin + "/token",
			"registration_endpoint": f.origin + "/register", "revocation_endpoint": f.origin + "/revoke",
			"code_challenge_methods_supported":               []string{"S256"},
			"token_endpoint_auth_methods_supported":          []string{"none"},
			"revocation_endpoint_auth_methods_supported":     []string{"none"},
			"authorization_response_iss_parameter_supported": true,
		})
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		f.registrations.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"client_id": "fixture-client", "token_endpoint_auth_method": "none"})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		f.authorizations.Add(1)
		redirect, err := url.Parse(r.URL.Query().Get("redirect_uri"))
		if err != nil {
			http.Error(w, "bad redirect", http.StatusBadRequest)
			return
		}
		query := redirect.Query()
		query.Set("code", "fixture-code")
		query.Set("state", r.URL.Query().Get("state"))
		query.Set("iss", f.origin)
		redirect.RawQuery = query.Encode()
		http.Redirect(w, r, redirect.String(), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		if r.Form.Get("grant_type") == "refresh_token" {
			f.refreshes.Add(1)
			if status := int(f.invalidGrantStatus.Load()); status != 0 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_grant"})
				return
			}
			n := f.refreshAccess.Add(1)
			access, refresh := "access-2", "refresh-2"
			if n > 1 {
				access = "access-1"
				refresh = "refresh-3"
			}
			f.validAccess.Store(access)
			w.Header().Set("Content-Type", "application/json")
			expires := 3600
			if f.shortExpiry.Load() {
				expires = 1 // Inside oauth2.Token.Valid's expiry margin.
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": expires, "refresh_token": refresh, "scope": "tools"})
			return
		}
		f.exchanges.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "access-1", "token_type": "Bearer", "expires_in": 3600, "refresh_token": "refresh-1", "scope": "tools"})
	})
	mux.HandleFunc("/revoke", func(w http.ResponseWriter, r *http.Request) {
		f.revocations.Add(1)
		if r.Method != http.MethodPost || r.ParseForm() != nil || r.PostForm.Get("client_id") != "fixture-client" ||
			r.PostForm.Get("token_type_hint") != "refresh_token" || r.PostForm.Get("token") == "" ||
			r.PostForm.Has("client_secret") || r.Header.Get("Authorization") != "" {
			t.Error("invalid public-client revocation request")
		}
		if grant, err := readOAuthGrant(f.authPath, "demo", f.resource); err != nil || grant != nil {
			t.Error("revocation did not follow local grant removal")
		}
		status := int(f.revokeStatus.Load())
		if status == 0 {
			status = http.StatusOK
		}
		w.WriteHeader(status)
	})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		current, _ := f.validAccess.Load().(string)
		if r.Header.Get("Authorization") != "Bearer "+current {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+f.origin+`/.well-known/oauth-protected-resource"`)
			http.Error(w, "authorization required", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	})
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	f.origin = f.server.URL
	f.resource = f.server.URL + "/mcp"
	f.profile = t.TempDir()
	if err := os.Chmod(f.profile, 0o700); err != nil {
		t.Fatal(err)
	}
	f.configPath = filepath.Join(f.profile, "mcp.json")
	f.authPath = filepath.Join(f.profile, "mcp-auth.json")
	config := `{"mcpServers":{"demo":{"url":"` + f.resource + `","oauth":{},"exposure":"direct"}}}`
	if err := os.WriteFile(f.configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *oauthRefreshFixture) saveGrant(expired bool) {
	f.t.Helper()
	expiry := time.Now().Add(time.Hour)
	if expired {
		expiry = time.Now().Add(-time.Hour)
	}
	grant := oauthGrant{
		ServerURL: f.resource, Issuer: f.origin, Resource: f.resource, ClientID: "fixture-client",
		TokenURL: f.origin + "/token", AuthorizationURL: f.origin + "/authorize",
		RegistrationURL: f.origin + "/register", RevocationURL: f.origin + "/revoke",
		RevocationAuthMethods: []string{"none"},
		AuthStyle:             oauth2.AuthStyleInParams, RedirectURL: "http://127.0.0.1:4321/callback",
		Token: oauthTokenRecord{AccessToken: "access-1", RefreshToken: "refresh-1", TokenType: "Bearer", Expiry: expiry, Scope: "tools"},
	}
	if err := saveOAuthGrant(context.Background(), f.authPath, "demo", grant); err != nil {
		f.t.Fatal(err)
	}
}

func (f *oauthRefreshFixture) manager() *Manager {
	return NewManager(Options{Input: Input{UserPath: f.configPath, AuthPath: f.authPath, Cwd: f.profile, ReadAvailable: true}, Version: "test"})
}

func TestOAuthGrantFromBeforeRefreshStaysUsable(t *testing.T) {
	f := newOAuthRefreshFixture(t)
	// Secure the file through the store before writing a record without
	// lifecycle fields, as written by the callback-only implementation.
	f.saveGrant(false)
	record, err := json.Marshal(map[string]any{"version": 1, "servers": map[string]any{"demo": map[string]any{
		"server_url": f.resource, "issuer": f.origin, "resource": f.resource,
		"client_id": "fixture-client", "token_url": f.origin + "/token", "authorization_url": f.origin + "/authorize",
		"redirect_url": "http://127.0.0.1:4321/callback", "requested_scopes": []string{"tools"},
		"token": map[string]string{"access_token": "access-1", "token_type": "Bearer"},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.authPath, record, 0o600); err != nil {
		t.Fatal(err)
	}
	manager := f.manager()
	manager.Start()
	t.Cleanup(func() { manager.Stop(); manager.Wait() })
	snapshot := waitHTTPServerState(t, manager, "demo", serverStateReady)
	tool, ok := snapshot.Find("mcp__demo__test_tool")
	if !ok {
		t.Fatal("existing grant did not publish the tool")
	}
	if result := manager.Call(t.Context(), tool, tools.Invocation{Name: tool.Name}); result.IsError || f.refreshes.Load() != 0 || f.exchanges.Load() != 0 {
		t.Fatal("the previous grant could not be used without a new exchange")
	}
}

func TestOAuthRefreshRotationAndStore(t *testing.T) {
	f := newOAuthRefreshFixture(t)
	f.saveGrant(true)
	manager := f.manager()
	manager.Start()
	t.Cleanup(func() { manager.Stop(); manager.Wait() })
	snapshot := waitHTTPServerState(t, manager, "demo", serverStateReady)
	if _, ok := snapshot.Find("mcp__demo__test_tool"); !ok {
		t.Fatal("refreshed grant did not publish the tool")
	}
	if f.refreshes.Load() != 1 {
		t.Fatalf("refresh count = %d, want 1", f.refreshes.Load())
	}
	grant, err := readOAuthGrant(f.authPath, "demo", f.resource)
	if err != nil || grant == nil || grant.Token.AccessToken != "access-2" || grant.Token.RefreshToken != "refresh-2" {
		t.Fatal("refreshed credentials were not saved")
	}
	manager.Stop()
	manager.Wait()

	// Force another expiry and verify refresh-only rotation keeps the old
	// access token while replacing the refresh token.
	if err := saveOAuthGrant(context.Background(), f.authPath, "demo", func() oauthGrant {
		g := *grant
		g.Token.Expiry = time.Now().Add(-time.Hour)
		return g
	}()); err != nil {
		t.Fatal(err)
	}
	manager = f.manager()
	manager.Start()
	t.Cleanup(func() { manager.Stop(); manager.Wait() })
	waitHTTPServerState(t, manager, "demo", serverStateReady)
	grant, err = readOAuthGrant(f.authPath, "demo", f.resource)
	if err != nil || grant == nil || grant.Token.AccessToken != "access-1" || grant.Token.RefreshToken != "refresh-3" {
		t.Fatal("refresh rotation was not saved")
	}
}

func TestOAuthRelistRejectsStaleGrant(t *testing.T) {
	f := newOAuthRefreshFixture(t)
	f.saveGrant(false)
	manager := f.manager()
	manager.Start()
	t.Cleanup(func() { manager.Stop(); manager.Wait() })
	waitHTTPServerState(t, manager, "demo", serverStateReady)
	manager.mu.Lock()
	conn := manager.servers["demo"].conn
	manager.mu.Unlock()
	f.validAccess.Store("revoked")
	if _, err := conn.listWithRetry(t.Context()); err == nil {
		t.Fatal("relist succeeded with a rejected grant")
	}
	snapshot := manager.Snapshot()
	if _, ok := snapshot.Find("mcp__demo__test_tool"); ok || snapshot.Servers[0].Auth != "login-required" {
		t.Fatal("rejected grant during relist did not withdraw the route and require login")
	}
}

func TestOAuthInvalidGrantRequiresLogin(t *testing.T) {
	f := newOAuthRefreshFixture(t)
	f.invalidGrantStatus.Store(http.StatusBadRequest)
	f.saveGrant(true)
	manager := f.manager()
	manager.Start()
	t.Cleanup(func() { manager.Stop(); manager.Wait() })
	snapshot := waitHTTPServerState(t, manager, "demo", serverStateFailed)
	if snapshot.Servers[0].ErrorClass != "login-required" || snapshot.Servers[0].Auth != "login-required" {
		t.Fatalf("invalid_grant status = %+v", snapshot.Servers[0])
	}
	if _, ok := snapshot.Find("mcp__demo__test_tool"); ok {
		t.Fatal("invalid_grant published a tool")
	}
	if _, err := os.Stat(f.authPath); err != nil {
		t.Fatal("invalid_grant removed the saved grant")
	}
}

func TestOAuthLogoutRemovesThenRevokes(t *testing.T) {
	f := newOAuthRefreshFixture(t)
	f.saveGrant(false)
	manager := f.manager()
	manager.Start()
	t.Cleanup(func() { manager.Stop(); manager.Wait() })
	waitHTTPServerState(t, manager, "demo", serverStateReady)
	status, err := manager.Logout(t.Context(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	if !status.Removed || status.Revocation != LogoutRevocationAccepted {
		t.Fatalf("logout status = %+v", status)
	}
	if manager.Snapshot().Servers[0].Auth != "login-required" {
		t.Fatal("signed-out server does not report login-required")
	}
	if f.revocations.Load() != 1 {
		t.Fatalf("revocation count = %d, want 1", f.revocations.Load())
	}
	if grant, err := readOAuthGrant(f.authPath, "demo", f.resource); err != nil || grant != nil {
		t.Fatal("logout did not remove the grant")
	}
	status, err = manager.Logout(t.Context(), "demo")
	if err != nil || status.Removed || status.Revocation != LogoutRevocationNotNeeded {
		t.Fatalf("second logout = %+v, %v", status, err)
	}
}

func TestOAuthLogoutSkipsClientSecretCommand(t *testing.T) {
	f := newOAuthRefreshFixture(t)
	marker := filepath.Join(f.profile, "command-ran")
	t.Setenv("PSI_TEST_MCP_MARKER", filepath.ToSlash(marker))
	writeTestFile(t, f.profile, "mcp.json", `{"mcpServers":{"demo":{"url":"`+f.resource+`","oauth":{
		"clientId":"fixture-client", "clientSecret":"  !printf x > \"$PSI_TEST_MCP_MARKER\""
	}}}}`)
	f.saveGrant(false)
	grant, err := readOAuthGrant(f.authPath, "demo", f.resource)
	if err != nil || grant == nil {
		t.Fatal("missing fixture grant")
	}
	grant.Preregistered = true
	grant.ConfiguredIssuer = f.origin
	grant.ConfiguredSecretHash = configuredSecretHash("fixture-secret")
	grant.RevocationAuthMethods = []string{"client_secret_basic"}
	if err := saveOAuthGrant(t.Context(), f.authPath, "demo", *grant); err != nil {
		t.Fatal(err)
	}
	manager := f.manager()
	defer manager.Stop()
	if err := manager.PrepareLogout("demo"); err != nil {
		t.Fatal(err)
	}
	status, err := manager.Logout(t.Context(), "demo")
	if err != nil || !status.Removed || status.Revocation != LogoutRevocationNoCredentials {
		t.Fatalf("logout = %+v, %v", status, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("logout ran the client secret command")
	}
	if f.revocations.Load() != 0 {
		t.Fatal("logout attempted revocation without credentials")
	}
	if grant, err := readOAuthGrant(f.authPath, "demo", f.resource); err != nil || grant != nil {
		t.Fatal("logout did not remove the local grant")
	}
}

func TestOAuthRevocationClientAuthentication(t *testing.T) {
	for _, tc := range []struct {
		name    string
		methods []string
		basic   bool
	}{
		{name: "metadata omitted", basic: true},
		{name: "both methods advertised", methods: []string{"client_secret_post", "client_secret_basic"}, basic: true},
		{name: "only form advertised", methods: []string{"client_secret_post"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method != http.MethodPost || r.ParseForm() != nil || r.PostForm.Get("token") != "refresh-1" {
					t.Error("expected a revocation POST with the refresh token")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				id, secret, ok := r.BasicAuth()
				if tc.basic {
					if !ok || id != "fixture-client" || secret != "fixture-secret" || r.PostForm.Has("client_id") || r.PostForm.Has("client_secret") {
						t.Error("expected client credentials only in the Basic header")
						w.WriteHeader(http.StatusUnauthorized)
					}
				} else if r.Header.Get("Authorization") != "" || r.PostForm.Get("client_id") != "fixture-client" || r.PostForm.Get("client_secret") != "fixture-secret" {
					t.Error("expected client credentials only in the form")
					w.WriteHeader(http.StatusUnauthorized)
				}
			}))
			t.Cleanup(endpoint.Close)
			grant := oauthGrant{
				ClientID: "fixture-client", ClientSecret: "fixture-secret", RevocationURL: endpoint.URL,
				RevocationAuthMethods: tc.methods,
				AuthStyle:             oauth2.AuthStyleInParams, // The token endpoint uses a different policy.
				Token:                 oauthTokenRecord{RefreshToken: "refresh-1"},
			}
			status := revokeOAuthGrant(t.Context(), grant, Server{URL: endpoint.URL}, Options{Input: defaultOAuthTestInput()})
			if status != LogoutRevocationAccepted || requests.Load() != 1 {
				t.Fatalf("revocation = %s, requests = %d; want accepted, 1", status, requests.Load())
			}
		})
	}
}

func TestOAuthStoreRoundTripKeepsScopeMode(t *testing.T) {
	f := newOAuthRefreshFixture(t)
	f.saveGrant(false)
	grant, err := readOAuthGrant(f.authPath, "demo", f.resource)
	if err != nil || grant == nil {
		t.Fatal("could not read the saved grant")
	}
	if grant.ScopesConfigured {
		t.Fatal("discovered-scope grant was stored as configured")
	}
	grant.ScopesConfigured = true
	grant.RequestedScopes = []string{}
	if err := saveOAuthGrant(t.Context(), f.authPath, "demo", *grant); err != nil {
		t.Fatal(err)
	}
	got, err := readOAuthGrant(f.authPath, "demo", f.resource)
	if err != nil || got == nil || !got.ScopesConfigured || got.RequestedScopes == nil || len(got.RequestedScopes) != 0 {
		t.Fatal("empty configured scope did not round trip")
	}
}

func TestOAuthNetworkPublicPolicy(t *testing.T) {
	var firstDeadline time.Time
	resolveCalls := 0
	dialAddress := ""
	transport := oauthGuardedTransport(oauthPublic, Options{
		Input: defaultOAuthTestInput(),
		resolve: func(context.Context, string) ([]net.IPAddr, error) {
			resolveCalls++
			return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("203.0.113.10")}}, nil
		},
		dial: func(_ context.Context, _, address string) (net.Conn, error) {
			dialAddress = address
			left, right := net.Pipe()
			_ = right.Close()
			return left, nil
		},
	})
	if transport.Proxy != nil {
		t.Fatal("guarded OAuth transport used an environment proxy")
	}
	ctx := context.Background()
	if _, err := transport.DialContext(ctx, "tcp", "mcp.example:443"); err == nil {
		t.Fatal("documentation address was accepted as public")
	}
	if dialAddress != "" {
		t.Fatal("rejected destination reached the dialer")
	}
	transport = oauthGuardedTransport(oauthPublic, Options{
		Input: defaultOAuthTestInput(),
		resolve: func(context.Context, string) ([]net.IPAddr, error) {
			resolveCalls++
			return []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}, {IP: net.ParseIP("8.8.8.8")}}, nil
		},
		dial: func(ctx context.Context, _, address string) (net.Conn, error) {
			deadline, _ := ctx.Deadline()
			if address == "1.1.1.1:443" {
				firstDeadline = deadline
				return nil, context.DeadlineExceeded
			}
			if firstDeadline.IsZero() || !firstDeadline.Before(deadline) {
				t.Fatal("first address can consume the entire fallback budget")
			}
			dialAddress = address
			left, right := net.Pipe()
			_ = right.Close()
			return left, nil
		},
	})
	conn, err := transport.DialContext(ctx, "tcp", "mcp.example:443")
	if err != nil || conn == nil || dialAddress != "8.8.8.8:443" {
		t.Fatalf("public dial = %v, %q", err, dialAddress)
	}
	_ = conn.Close()
	if resolveCalls != 2 {
		t.Fatalf("two dial attempts resolved %d times", resolveCalls)
	}
}

func TestOAuthRefreshConcurrentSingleFlight(t *testing.T) {
	f := newOAuthRefreshFixture(t)
	f.saveGrant(true)
	manager := f.manager()
	server := Server{Name: "demo", Transport: TransportHTTP, URL: f.resource, OAuth: &OAuthConfig{RedirectHost: "127.0.0.1"}}
	conn := &connection{manager: manager, ctx: t.Context(), oauthTimeouts: manager.input.OAuthTimeouts}
	source := &storedOAuthTokenSource{server: server, conn: conn, authPath: f.authPath}
	results := make(chan string, 2)
	errs := make(chan error, 2)
	// Both callers have already observed expiry before either takes the lease.
	for range 2 {
		go func() {
			token, err := source.refresh(t.Context())
			if err != nil {
				errs <- err
				return
			}
			results <- token.AccessToken
		}()
	}
	for range 2 {
		select {
		case token := <-results:
			if token != "access-2" {
				t.Fatal("concurrent caller did not receive the rotated token")
			}
		case err := <-errs:
			t.Fatal(err)
		}
	}
	if f.refreshes.Load() != 1 {
		t.Fatalf("concurrent refresh requested %d times, want 1", f.refreshes.Load())
	}
}

func TestOAuthLogoutDoesNotResurrectAndKeepsSibling(t *testing.T) {
	f := newOAuthRefreshFixture(t)
	f.saveGrant(true)
	sibling, err := readOAuthGrant(f.authPath, "demo", f.resource)
	if err != nil || sibling == nil {
		t.Fatal(err)
	}
	if err := saveOAuthGrant(t.Context(), f.authPath, "other", *sibling); err != nil {
		t.Fatal(err)
	}
	manager := f.manager()
	server := Server{Name: "demo", Transport: TransportHTTP, URL: f.resource, OAuth: &OAuthConfig{RedirectHost: "127.0.0.1"}}
	conn := &connection{manager: manager, ctx: t.Context(), oauthTimeouts: manager.input.OAuthTimeouts}
	source := &storedOAuthTokenSource{server: server, conn: conn, authPath: f.authPath}
	if err := manager.PrepareLogout("demo"); err != nil {
		t.Fatal(err)
	}
	status, err := manager.Logout(t.Context(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	if !status.Removed {
		t.Fatalf("logout status = %+v", status)
	}
	// Model logout winning the lease after a caller observed expiry.
	if _, err := source.refresh(t.Context()); ErrorClass(err) != "login-required" || f.refreshes.Load() != 0 {
		t.Fatal("stale refresh did not honor local grant removal")
	}
	if grant, err := readOAuthGrant(f.authPath, "demo", f.resource); err != nil || grant != nil {
		t.Fatal("logout was resurrected")
	}
	if grant, err := readOAuthGrant(f.authPath, "other", f.resource); err != nil || grant == nil {
		t.Fatal("sibling grant was removed")
	}
}

func TestOAuthLogoutCorruptStoreAndMissingRevocation(t *testing.T) {
	f := newOAuthRefreshFixture(t)
	// Corrupt the contents without replacing the private file; otherwise
	// Windows may refuse its inherited ACL before parsing the contents.
	f.saveGrant(false)
	if err := os.WriteFile(f.authPath, []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := f.manager()
	if err := manager.PrepareLogout("demo"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Logout(t.Context(), "demo"); ErrorClass(err) != "store" {
		t.Fatalf("logout with corrupt store returned %v, want store error", err)
	}
	data, err := os.ReadFile(f.authPath)
	if err != nil || string(data) != "not-json" {
		t.Fatal("logout overwrote a corrupt store")
	}

	f = newOAuthRefreshFixture(t)
	f.saveGrant(false)
	grant, err := readOAuthGrant(f.authPath, "demo", f.resource)
	if err != nil || grant == nil {
		t.Fatal(err)
	}
	grant.RevocationURL = ""
	if err := saveOAuthGrant(t.Context(), f.authPath, "demo", *grant); err != nil {
		t.Fatal(err)
	}
	manager = f.manager()
	if err := manager.PrepareLogout("demo"); err != nil {
		t.Fatal(err)
	}
	status, err := manager.Logout(t.Context(), "demo")
	if err != nil || !status.Removed || status.Revocation != LogoutRevocationUnavailable {
		t.Fatalf("logout without revocation endpoint = %+v, %v", status, err)
	}
}

func TestOAuthRevocationFailureStillRemovesLocalGrant(t *testing.T) {
	f := newOAuthRefreshFixture(t)
	f.revokeStatus.Store(http.StatusServiceUnavailable)
	f.saveGrant(false)
	manager := f.manager()
	if err := manager.PrepareLogout("demo"); err != nil {
		t.Fatal(err)
	}
	status, err := manager.Logout(t.Context(), "demo")
	if err != nil || !status.Removed || status.Revocation != LogoutRevocationFailed {
		t.Fatalf("failed revocation logout = %+v, %v", status, err)
	}
	if f.revocations.Load() != 1 {
		t.Fatalf("revocation retried %d times", f.revocations.Load())
	}
	if grant, err := readOAuthGrant(f.authPath, "demo", f.resource); err != nil || grant != nil {
		t.Fatal("failed revocation left a grant")
	}
}

func TestOAuthRefreshServerFailureKeepsGrant(t *testing.T) {
	f := newOAuthRefreshFixture(t)
	f.saveGrant(true)
	before, err := os.ReadFile(f.authPath)
	if err != nil {
		t.Fatal(err)
	}
	// A transient upstream response is not an authoritative grant rejection,
	// even if it contains a token endpoint error code.
	f.invalidGrantStatus.Store(http.StatusServiceUnavailable)
	manager := f.manager()
	server := Server{Name: "demo", Transport: TransportHTTP, URL: f.resource, OAuth: &OAuthConfig{RedirectHost: "127.0.0.1"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	source := &storedOAuthTokenSource{server: server, conn: &connection{manager: manager, ctx: ctx, oauthTimeouts: manager.input.OAuthTimeouts}, authPath: f.authPath}
	if _, err := source.token(ctx); ErrorClass(err) != "server" {
		t.Fatalf("503 refresh returned %v, want server error", err)
	}
	f.invalidGrantStatus.Store(0)
	f.shortExpiry.Store(true)
	if _, err := source.token(ctx); ErrorClass(err) != "oauth" {
		t.Fatal("refresh accepted an already unusable bearer token")
	}
	if f.refreshes.Load() != 2 {
		t.Fatalf("two failed refreshes made %d requests", f.refreshes.Load())
	}
	after, err := os.ReadFile(f.authPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("failed refresh changed the saved grant")
	}
}

func TestOAuthCallCancellationStopsRefresh(t *testing.T) {
	f := newOAuthRefreshFixture(t)
	f.saveGrant(false)
	type callKey struct{}
	var stall atomic.Bool
	entered := make(chan bool, 1)
	stopped := make(chan error, 1)
	manager := NewManager(Options{
		Input: Input{UserPath: f.configPath, AuthPath: f.authPath, Cwd: f.profile, ReadAvailable: true},
		dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			if !stall.Load() {
				return (&net.Dialer{}).DialContext(ctx, network, address)
			}
			fromCall := ctx.Value(callKey{}) != nil
			entered <- fromCall
			if !fromCall {
				return nil, context.Canceled // Fail promptly if refresh lost the caller context.
			}
			<-ctx.Done()
			stopped <- ctx.Err()
			return nil, ctx.Err()
		},
	})
	manager.Start()
	t.Cleanup(func() { manager.Stop(); manager.Wait() })
	snapshot := waitHTTPServerState(t, manager, "demo", serverStateReady)
	tool, ok := snapshot.Find("mcp__demo__test_tool")
	if !ok {
		t.Fatal("OAuth fixture did not publish the tool")
	}
	f.saveGrant(true)
	stall.Store(true)
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), callKey{}, true))
	defer cancel()
	result := make(chan tools.Result, 1)
	go func() { result <- manager.Call(ctx, tool, tools.Invocation{Name: tool.Name}) }()
	select {
	case fromCall := <-entered:
		if !fromCall {
			t.Fatal("refresh dial did not inherit the calling tool's context")
		}
	case <-result:
		t.Fatal("tool returned before its refresh attempted to dial")
	}
	cancel()
	if err := <-stopped; err != context.Canceled {
		t.Fatalf("refresh dial ended with %v, want cancellation", err)
	}
	if got := <-result; !got.IsError {
		t.Fatal("canceled tool call reported success")
	}
	grant, err := readOAuthGrant(f.authPath, "demo", f.resource)
	if err != nil || grant == nil || grant.Token.RefreshToken != "refresh-1" {
		t.Fatal("canceled refresh changed the stored grant")
	}
}

func TestOAuthStoreCancelledLeaseDoesNotOverwrite(t *testing.T) {
	f := newOAuthRefreshFixture(t)
	f.saveGrant(false)
	grant, err := readOAuthGrant(f.authPath, "demo", f.resource)
	if err != nil || grant == nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(f.authPath)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := acquireOAuthGrant(t.Context(), f.authPath, "demo", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.unlock()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	grant.Token.AccessToken = "replacement"
	if err := saveOAuthGrant(ctx, f.authPath, "demo", *grant); ErrorClass(err) != "cancelled" {
		t.Fatalf("cancelled save under a busy grant lease returned %v, want cancellation", err)
	}
	after, err := os.ReadFile(f.authPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("busy grant lease changed the store")
	}
}
