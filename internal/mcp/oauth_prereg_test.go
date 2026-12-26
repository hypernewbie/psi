package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/tools"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func defaultOAuthTestInput() Input {
	return Input{OAuthTimeouts: (config.MCPOAuthTimeouts{}).WithDefaults()}
}

type oauthPreregFixture struct {
	t          *testing.T
	origin     string
	resource   string
	profile    string
	configPath string
	authPath   string

	registrations atomic.Int32
	mu            sync.Mutex
	authQuery     url.Values
	tokenForm     url.Values
	basicAuth     bool
}

func newOAuthPreregFixture(t *testing.T, stateless bool, authMethods ...string) *oauthPreregFixture {
	t.Helper()
	if len(authMethods) == 0 {
		authMethods = []string{"client_secret_post"}
	}
	f := &oauthPreregFixture{t: t}
	mcpServer := sdk.NewServer(&sdk.Implementation{Name: "oauth-prereg-fixture", Version: "1"}, nil)
	mcpServer.AddTool(&sdk.Tool{Name: "test-tool", Description: "OAuth prereg fixture", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "test"}}}, nil
	})
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return mcpServer }, &sdk.StreamableHTTPOptions{Stateless: stateless})

	mux := http.NewServeMux()
	resourceMetadata := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"resource": f.resource, "authorization_servers": []string{f.origin},
			"scopes_supported": []string{"read", "write"},
		})
	}
	mux.HandleFunc("/.well-known/oauth-protected-resource", resourceMetadata)
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", resourceMetadata)
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": f.origin, "authorization_endpoint": f.origin + "/authorize",
			"token_endpoint":                                 f.origin + "/token",
			"registration_endpoint":                          f.origin + "/register",
			"code_challenge_methods_supported":               []string{"S256"},
			"token_endpoint_auth_methods_supported":          authMethods,
			"scopes_supported":                               []string{"read", "write", "offline_access"},
			"authorization_response_iss_parameter_supported": true,
		})
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		f.registrations.Add(1)
		http.Error(w, "unexpected registration", http.StatusInternalServerError)
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.authQuery = r.URL.Query()
		f.mu.Unlock()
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
		basic := r.Header.Get("Authorization") != ""
		if basic {
			id, secret, ok := r.BasicAuth()
			if !ok || id != "fixture-client" || secret != "fixture-secret" {
				t.Error("unexpected client authentication header")
			}
		}
		if r.PostForm.Get("grant_type") == "refresh_token" {
			if !slices.Equal(r.PostForm["resource"], []string{f.resource}) {
				t.Error("refresh must retain the resource path from login")
			}
			f.mu.Lock()
			sameClient := basic == f.basicAuth && slices.Equal(r.PostForm["client_id"], f.tokenForm["client_id"])
			f.mu.Unlock()
			if r.PostForm.Get("refresh_token") != "fixture-refresh" || !sameClient || r.PostForm.Has("client_secret") {
				t.Error("refresh must use the same public or Basic authentication as login")
				http.Error(w, "bad refresh", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "prereg-access", "token_type": "Bearer", "expires_in": 3600, "refresh_token": "rotated-refresh"})
			return
		}
		if r.PostForm.Get("code") != "fixture-code" || r.PostForm.Get("code_verifier") == "" {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.tokenForm = r.PostForm
		f.basicAuth = basic
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "prereg-access", "token_type": "Bearer", "expires_in": 3600, "scope": "read write", "refresh_token": "fixture-refresh"})
	})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer prereg-access" {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+f.origin+`/.well-known/oauth-protected-resource"`)
			http.Error(w, "authorization required", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	})
	server := httptest.NewUnstartedServer(mux)
	f.origin = "http://" + server.Listener.Addr().String()
	f.resource = f.origin + "/mcp"
	server.Start()
	t.Cleanup(server.Close)
	f.profile = t.TempDir()
	if err := os.Chmod(f.profile, 0o700); err != nil {
		t.Fatal(err)
	}
	f.configPath = filepath.Join(f.profile, "mcp.json")
	f.authPath = filepath.Join(f.profile, "mcp-auth.json")
	return f
}

func (f *oauthPreregFixture) writeConfig(scopes string) {
	f.t.Helper()
	f.t.Setenv("PSI_TEST_CLIENT_SECRET", "fixture-secret")
	oauth := `{"clientId":"fixture-client","clientSecret":"${PSI_TEST_CLIENT_SECRET}"`
	if scopes != "" {
		oauth += `,"scopes":` + scopes
	}
	oauth += `}`
	config := `{"mcpServers":{"demo":{"url":"` + f.resource + `","oauth":` + oauth + `,"exposure":"direct"}}}`
	if err := os.WriteFile(f.configPath, []byte(config), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *oauthPreregFixture) input() Input {
	return Input{UserPath: f.configPath, AuthPath: f.authPath, Cwd: f.profile, ReadAvailable: true}
}

func (f *oauthPreregFixture) login(t *testing.T) *Manager {
	t.Helper()
	manager := NewManager(Options{Input: f.input(), Version: "test"})
	if err := manager.PrepareLogin("demo"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { manager.Stop(); manager.Wait() })
	interaction := func(ctx context.Context, authorizationURL string, callback <-chan OAuthResult, _ func([]byte) (*OAuthResult, error)) (*OAuthResult, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, authorizationURL, nil)
		if err != nil {
			return nil, err
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return nil, err
		}
		_, _ = io.Copy(io.Discard, response.Body)
		response.Body.Close()
		select {
		case result := <-callback:
			return &result, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err := manager.Login(t.Context(), "demo", interaction); err != nil {
		t.Fatalf("preregistered login failed: %v", err)
	}
	return manager
}

func TestOAuthLoginWithoutStandaloneSSE(t *testing.T) {
	// A stateless SDK server returns 405 for GET /mcp, as required when
	// the server does not offer a standalone SSE stream.
	f := newOAuthPreregFixture(t, true)
	f.writeConfig(`["read"]`)
	manager := f.login(t)
	snapshot := manager.Snapshot()
	if len(snapshot.Servers) != 1 {
		t.Fatal("expected one OAuth server")
	}
	status := snapshot.Servers[0]
	if status.Auth != "ready" || !status.NotificationsUnavailable {
		t.Fatalf("expected ready OAuth with no standalone notifications, got auth=%q notificationsUnavailable=%t", status.Auth, status.NotificationsUnavailable)
	}
	tool, ok := snapshot.Find("mcp__demo__test_tool")
	if !ok {
		t.Fatal("OAuth login did not publish the tool")
	}
	result := manager.Call(t.Context(), tool, tools.Invocation{Name: tool.Name})
	if result.IsError || len(result.Content) != 1 || result.Content[0].Type != "text" || result.Content[0].Text != "test" {
		t.Fatal("published OAuth tool did not return the fixture result")
	}
}

func TestOAuthPreregisteredTokenAuthentication(t *testing.T) {
	for _, method := range []string{"none", "client_secret_basic"} {
		t.Run(method, func(t *testing.T) {
			f := newOAuthPreregFixture(t, false, method)
			if method == "none" {
				writeTestFile(t, f.profile, "mcp.json", `{"mcpServers":{"demo":{"url":"`+f.resource+`","oauth":{"clientId":"fixture-client"}}}}`)
			} else {
				f.writeConfig("")
			}
			manager := f.login(t)
			grant, err := readOAuthGrant(f.authPath, "demo", f.resource)
			if err != nil || grant == nil || grant.Token.RefreshToken == "" {
				t.Fatal("login did not save a refresh token")
			}
			grant.Token.Expiry = time.Unix(1, 0)
			if err := saveOAuthGrant(t.Context(), f.authPath, "demo", *grant); err != nil {
				t.Fatal(err)
			}
			tool, ok := manager.Snapshot().Find("mcp__demo__test_tool")
			if !ok || manager.Call(t.Context(), tool, tools.Invocation{Name: tool.Name}).IsError {
				t.Fatal("client could not use the tool after expiry")
			}
			grant, err = readOAuthGrant(f.authPath, "demo", f.resource)
			if err != nil || grant == nil || grant.Token.RefreshToken != "rotated-refresh" {
				t.Fatal("client did not save the rotated grant")
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.tokenForm.Has("client_secret") {
				t.Fatal("unexpected secret in token form")
			}
			if method == "none" {
				if f.basicAuth || !slices.Equal(f.tokenForm["client_id"], []string{"fixture-client"}) {
					t.Fatal("public client must send its ID once in the form without authentication")
				}
			} else if !f.basicAuth || f.tokenForm.Has("client_id") {
				t.Fatal("Basic credentials must appear only in the header")
			}
		})
	}
}

func TestOAuthScopesPreregisteredAndRegistration(t *testing.T) {
	t.Run("explicit", func(t *testing.T) {
		f := newOAuthPreregFixture(t, false)
		f.writeConfig(`["write","custom"]`)
		manager := f.login(t)
		snapshot := manager.Snapshot()
		if tool, ok := snapshot.Find("mcp__demo__test_tool"); !ok {
			t.Fatalf("tool missing: %+v", snapshot.Servers)
		} else if result := manager.Call(t.Context(), tool, tools.Invocation{Name: tool.Name}); result.IsError {
			t.Fatalf("tool call = %+v", result)
		}
		if f.registrations.Load() != 0 {
			t.Fatalf("preregistered client made %d DCR requests", f.registrations.Load())
		}
		f.mu.Lock()
		authQuery, tokenForm := f.authQuery, f.tokenForm
		f.mu.Unlock()
		gotScope := strings.Fields(authQuery.Get("scope"))
		sort.Strings(gotScope)
		if got := strings.Join(gotScope, " "); got != "custom write" {
			t.Fatalf("authorization scope = %q", authQuery.Get("scope"))
		}
		if got := authQuery.Get("client_id"); got != "fixture-client" {
			t.Fatalf("authorization client_id = %q", got)
		}
		if got := tokenForm.Get("client_secret"); got != "fixture-secret" || tokenForm.Get("client_id") != "fixture-client" {
			t.Fatal("token endpoint did not receive the configured client credentials")
		}
		if tokenForm.Get("resource") != f.resource || tokenForm.Get("redirect_uri") != authQuery.Get("redirect_uri") {
			t.Fatal("token exchange used the wrong resource or redirect URI")
		}
		grant, err := readOAuthGrant(f.authPath, "demo", f.resource)
		if err != nil || grant == nil || !grant.ScopesConfigured || strings.Join(grant.RequestedScopes, " ") != "write custom" {
			t.Fatal("saved scope policy differs from the configured policy")
		}
		stored, err := os.ReadFile(f.authPath)
		if err != nil || bytes.Contains(stored, []byte("fixture-secret")) || !grant.Preregistered {
			t.Fatal("preregistered grant did not preserve credential ownership")
		}
		changed := Server{URL: f.resource, OAuth: &OAuthConfig{Scopes: grant.RequestedScopes, Issuer: grant.ConfiguredIssuer}}
		if oauthGrantMatchesIdentity(*grant, changed) {
			t.Fatal("DCR definition adopted a preregistered grant")
		}
		// Local removal in another process must affect the already-published connection.
		if err := os.Remove(f.authPath); err != nil {
			t.Fatal(err)
		}
		tool, _ := snapshot.Find("mcp__demo__test_tool")
		if result := manager.Call(t.Context(), tool, tools.Invocation{Name: tool.Name}); !result.IsError {
			t.Fatal("live connection used its login token after local removal")
		}
		if _, ok := manager.Snapshot().Find(tool.Name); ok {
			t.Fatal("signed-out route remained published")
		}
	})

	t.Run("empty", func(t *testing.T) {
		f := newOAuthPreregFixture(t, false)
		f.writeConfig(`[]`)
		manager := f.login(t)
		if _, ok := manager.Snapshot().Find("mcp__demo__test_tool"); !ok {
			t.Fatal("empty-scope login did not publish the tool")
		}
		f.mu.Lock()
		authQuery := f.authQuery
		f.mu.Unlock()
		if authQuery.Has("scope") {
			t.Fatalf("empty configured scope sent %q", authQuery.Get("scope"))
		}
		// A change in the resolved secret must retire even an unchanged
		// server definition and prevent reuse of the saved grant.
		t.Setenv("PSI_TEST_CLIENT_SECRET", "rotated-secret")
		manager.Reload(f.input())
		manager.applyReload(<-manager.reloads)
		manager.Wait()
		snapshot := manager.Snapshot()
		if _, ok := snapshot.Find("mcp__demo__test_tool"); ok || len(snapshot.Servers) != 1 || snapshot.Servers[0].Auth != "login-required" {
			t.Fatal("rotating the client secret did not require a new login")
		}
	})

	t.Run("absent", func(t *testing.T) {
		f := newOAuthPreregFixture(t, false)
		f.writeConfig("")
		manager := f.login(t)
		if _, ok := manager.Snapshot().Find("mcp__demo__test_tool"); !ok {
			t.Fatal("discovered-scope login did not publish the tool")
		}
		f.mu.Lock()
		authQuery := f.authQuery
		f.mu.Unlock()
		scope := strings.Fields(authQuery.Get("scope"))
		sort.Strings(scope)
		if strings.Join(scope, " ") != "offline_access read write" {
			t.Fatalf("discovered scope = %q", authQuery.Get("scope"))
		}
	})
}

func TestOAuthManualRedirectRequiresExactCallback(t *testing.T) {
	attempt := &oauthLoginAttempt{callbackURL: "http://127.0.0.1:4321/callback", expectedState: "expected"}
	const query = "?code=fixture&state=expected"
	for _, invalid := range []string{
		"bare-code",
		attempt.callbackURL + "?code=fixture&state=wrong",
		"http://localhost:4321/callback" + query,
		"http://127.0.0.1:4321/%63allback" + query,
		attempt.callbackURL + query + "#",
		attempt.callbackURL + query + "&state=expected",
	} {
		if _, err := attempt.parseManualRedirect([]byte(invalid)); err == nil {
			t.Fatal("invalid manual redirect was accepted")
		}
	}
	if result, err := attempt.parseManualRedirect([]byte(attempt.callbackURL + query)); err != nil || result.Code != "fixture" {
		t.Fatal("valid manual redirect was not parsed correctly")
	}
}

func TestOAuthRedirectListenerUsesConfiguredHostAndFixedPort(t *testing.T) {
	server := Server{Name: "demo", OAuth: &OAuthConfig{RedirectHost: "localhost"}}
	attempt, err := newOAuthLoginAttempt(nil, server, 1, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer attempt.close(time.Second)
	u, err := url.Parse(attempt.callbackURL)
	if err != nil || u.Hostname() != "localhost" || u.Path != "/callback" || u.Port() == "" || u.Port() == "0" {
		t.Fatal("callback did not use the configured localhost redirect")
	}
	port := attempt.listener.Addr().(*net.TCPAddr).Port
	fixed, err := newOAuthLoginAttempt(nil, Server{OAuth: &OAuthConfig{RedirectPort: port}}, 2, "", nil)
	if err == nil {
		fixed.close(time.Second)
		t.Fatal("fixed callback port was reused instead of failing")
	}
}

func TestOAuthRedirectLocalhostRefusesOccupiedIPv6Port(t *testing.T) {
	listener, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skip("IPv6 loopback unavailable")
	}
	defer listener.Close()
	server := Server{OAuth: &OAuthConfig{RedirectHost: "localhost", RedirectPort: listener.Addr().(*net.TCPAddr).Port}}
	if attempt, err := newOAuthLoginAttempt(nil, server, 1, "", nil); err == nil {
		attempt.close(time.Second)
		t.Fatal("localhost login accepted an occupied IPv6 callback port")
	}
}

func TestOAuthDiscoveryPathMetadataAndIssuer(t *testing.T) {
	var s256 atomic.Bool
	s256.Store(true)
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-protected-resource/deep/mcp", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"resource": serverURL(r) + "/deep/mcp", "authorization_servers": []string{serverURL(r) + "/tenant"},
		})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server/tenant", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		methods := []string{}
		if s256.Load() {
			methods = []string{"S256"}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": serverURL(r) + "/tenant", "authorization_endpoint": serverURL(r) + "/tenant/authorize",
			"token_endpoint": serverURL(r) + "/tenant/token", "registration_endpoint": serverURL(r) + "/register",
			"code_challenge_methods_supported": methods,
		})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	client, _ := oauthBackendClient(oauthLoopback, Options{Input: defaultOAuthTestInput()})
	discovery, err := validateOAuthDiscovery(t.Context(), Server{Name: "demo", URL: server.URL + "/deep/mcp", OAuth: &OAuthConfig{}}, nil, client)
	if err != nil || discovery == nil {
		t.Fatalf("path discovery = %+v, %v", discovery, err)
	}
	if discovery.issuer != server.URL+"/tenant" || discovery.resource != server.URL+"/deep/mcp" {
		t.Fatalf("path discovery selected %+v", discovery)
	}
	s256.Store(false)
	client, _ = oauthBackendClient(oauthLoopback, Options{Input: defaultOAuthTestInput()})
	if _, err := validateOAuthDiscovery(t.Context(), Server{Name: "demo", URL: server.URL + "/deep/mcp", OAuth: &OAuthConfig{}}, nil, client); err == nil {
		t.Fatal("discovery accepted metadata without S256")
	}
}

func serverURL(r *http.Request) string {
	return "http://" + r.Host
}

func TestOAuthDiscoveryRejectsIssuerMismatch(t *testing.T) {
	var reachedIssuer atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"resource": serverURL(r) + "/mcp", "authorization_servers": []string{serverURL(r)},
		})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		reachedIssuer.Store(true)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": serverURL(r) + "/other", "authorization_endpoint": serverURL(r) + "/authorize",
			"token_endpoint": serverURL(r) + "/token", "registration_endpoint": serverURL(r) + "/register",
			"code_challenge_methods_supported": []string{"S256"},
		})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	client, _ := oauthBackendClient(oauthLoopback, Options{Input: defaultOAuthTestInput()})
	if _, err := validateOAuthDiscovery(t.Context(), Server{Name: "demo", URL: server.URL + "/mcp", OAuth: &OAuthConfig{}}, nil, client); err == nil {
		t.Fatal("discovery accepted a mismatched issuer")
	}
	if !reachedIssuer.Load() {
		t.Fatal("discovery failed before checking issuer metadata")
	}
	reachedIssuer.Store(false)
	client, _ = oauthBackendClient(oauthLoopback, Options{})
	pinned := Server{URL: server.URL + "/mcp", OAuth: &OAuthConfig{Issuer: server.URL + "/tenant"}}
	if _, err := validateOAuthDiscovery(t.Context(), pinned, nil, client); err == nil || reachedIssuer.Load() {
		t.Fatal("discovery contacted an issuer outside the configured pin")
	}
}

func TestOAuthDiscoveryCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
	}))
	defer server.Close()
	client, _ := oauthBackendClient(oauthLoopback, Options{Input: defaultOAuthTestInput()})
	if _, err := validateOAuthDiscovery(ctx, Server{Name: "demo", URL: server.URL + "/mcp", OAuth: &OAuthConfig{}}, nil, client); err == nil {
		t.Fatal("canceled discovery succeeded")
	}
}

func TestOAuthNetworkPostRequiresValidation(t *testing.T) {
	calls := 0
	transport := &oauthBackendTransport{base: oauthRoundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: http.Header{}}, nil
	})}
	request, err := http.NewRequest(http.MethodPost, "http://127.0.0.1/token", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := transport.RoundTrip(request); err == nil || calls != 0 {
		t.Fatalf("unvalidated POST reached the backend: calls=%d err=%v", calls, err)
	}
	transport.allowPost("http://127.0.0.1/token")
	if _, err := transport.RoundTrip(request); err != nil || calls != 1 {
		t.Fatalf("validated POST = calls=%d err=%v", calls, err)
	}
	if _, err := transport.RoundTrip(request); err == nil || calls != 1 {
		t.Fatal("a consumed POST permission allowed a second exchange")
	}
	transport.discoveryComplete()
	request.Method = http.MethodGet
	if _, err := transport.RoundTrip(request); err == nil || calls != 1 {
		t.Fatal("the SDK could fetch new metadata after validation")
	}
}

func TestOAuthNetworkDifferentPublicOrigins(t *testing.T) {
	dialed := []string{}
	transport := oauthGuardedTransport(oauthPublic, Options{
		Input: defaultOAuthTestInput(),
		resolve: func(_ context.Context, host string) ([]net.IPAddr, error) {
			switch host {
			case "resource.example":
				return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
			case "auth.example":
				return []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}}, nil
			}
			return nil, errors.New("unexpected host")
		},
		dial: func(_ context.Context, _, address string) (net.Conn, error) {
			dialed = append(dialed, address)
			left, right := net.Pipe()
			_ = right.Close()
			return left, nil
		},
	})
	for _, target := range []string{"resource.example:443", "auth.example:443"} {
		conn, err := transport.DialContext(context.Background(), "tcp", target)
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()
	}
	if len(dialed) != 2 || dialed[0] != "8.8.8.8:443" || dialed[1] != "1.1.1.1:443" {
		t.Fatalf("public origins dialed %v", dialed)
	}
}

type oauthRoundTripFunc func(*http.Request) (*http.Response, error)

func (f oauthRoundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestOAuthDiscoveryRejectsOversizedMetadata(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"resource":"` + serverURL(r) + `/mcp","padding":"`))
		_, _ = w.Write(bytes.Repeat([]byte("x"), maxOAuthStoreSize+1))
		_, _ = w.Write([]byte(`"}`))
	}))
	defer server.Close()
	client, _ := oauthBackendClient(oauthLoopback, Options{Input: defaultOAuthTestInput()})
	// Check the transport directly: malformed metadata would also fail discovery
	// if the byte limit were missing.
	resp, err := client.Get(server.URL)
	if resp != nil {
		resp.Body.Close()
	}
	if ErrorClass(err) != "limit" {
		t.Fatalf("oversized metadata did not hit the size limit: %v", err)
	}
}
