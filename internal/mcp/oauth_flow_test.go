package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/tools"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestOAuthConfigIsUserHTTPOnly(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name, entry string
		wantOAuth   bool
	}{
		{"valid", `"url":"http://127.0.0.1:1234/mcp","oauth":{}`, true},
		{"remote resource", `"url":"https://example.invalid/mcp","oauth":{}`, true},
		{"null", `"url":"http://127.0.0.1:1234/mcp","oauth":null`, false},
		{"unknown key", `"url":"http://127.0.0.1:1234/mcp","oauth":{"unknown":true}`, false},
		{"stdio", `"command":"fixture","oauth":{}`, false},
		{"secret without ID", `"url":"https://example.test/mcp","oauth":{"clientSecret":"fixture"}`, false},
		{"issuer with query", `"url":"https://example.test/mcp","oauth":{"issuer":"https://example.test?tenant=x"}`, false},
		{"insecure issuer", `"url":"https://example.test/mcp","oauth":{"issuer":"http://auth.example"}`, false},
		{"duplicate client ID", `"url":"https://example.test/mcp","oauth":{"clientId":"first","clientId":"second"}`, false},
		{"IPv6 redirect host", `"url":"https://example.test/mcp","oauth":{"redirectHost":"[::1]"}`, false},
		{"quote in scope", `"url":"https://example.test/mcp","oauth":{"scopes":["bad\"scope"]}`, false},
		{"backslash in scope", `"url":"https://example.test/mcp","oauth":{"scopes":["bad\\scope"]}`, false},
		{"duplicate scope", `"url":"https://example.test/mcp","oauth":{"scopes":["read","read"]}`, false},
		{"non-loopback redirect", `"url":"https://example.test/mcp","oauth":{"redirectHost":"0.0.0.0"}`, false},
		{"negative redirect port", `"url":"https://example.test/mcp","oauth":{"redirectPort":-1}`, false},
		{"port overflow", `"url":"https://example.test/mcp","oauth":{"redirectPort":65536}`, false},
		{"combined scopes", `"url":"https://example.test/mcp","oauth":{"scopes":["read write"]}`, false},
		{"authorization header", `"url":"http://127.0.0.1:1234/mcp","oauth":{},"headers":{"aUtHoRiZaTiOn":"Bearer fixture"}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			name := strings.ReplaceAll(tc.name, " ", "-")
			path := writeTestFile(t, dir, "config-"+name+".json", `{"mcpServers":{"demo":{`+tc.entry+`}}}`)
			cfg, err := LoadConfig(path, "", false)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantOAuth {
				if len(cfg.Servers) != 1 || cfg.Servers[0].OAuth == nil {
					t.Fatal("valid OAuth entry was not loaded")
				}
			} else if len(cfg.Servers) != 0 || len(cfg.Warnings) != 1 {
				t.Fatal("invalid OAuth entry was not rejected with a warning")
			}
		})
	}
}

func TestOAuthResolvedSecretValidation(t *testing.T) {
	server := Server{Source: "user", OAuth: &OAuthConfig{ClientID: "fixture", ClientSecret: "${PSI_TEST_CLIENT_SECRET}"}}
	for _, value := range []string{"", "fixture\nsecret", strings.Repeat("x", 8193)} {
		t.Setenv("PSI_TEST_CLIENT_SECRET", value)
		if _, err := Resolve(t.Context(), server, false); ErrorClass(err) != "config" || (value != "" && strings.Contains(err.Error(), value)) {
			t.Fatalf("invalid resolved secret of length %d was accepted or exposed", len(value))
		}
	}
}

func TestOAuthReloadRunsClientSecretCommandOnce(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "runs")
	t.Setenv("PSI_TEST_MCP_MARKER", filepath.ToSlash(marker))
	// An empty result makes setup fail before any network access. Reload must
	// run the command during setup only, not again during comparison.
	user := writeTestFile(t, dir, "mcp.json", `{"mcpServers":{"demo":{"url":"https://example.invalid/mcp","oauth":{
		"clientId":"fixture", "clientSecret":"!printf x >> \"$PSI_TEST_MCP_MARKER\""
	}}}}`)
	input := Input{UserPath: user, Cwd: dir, ReadAvailable: true}
	manager := NewManager(Options{Input: input})
	defer manager.Stop()
	for _, want := range []string{"x", "xx"} {
		manager.Reload(input)
		manager.applyReload(<-manager.reloads)
		manager.Wait()
		if got, err := os.ReadFile(marker); err != nil || string(got) != want {
			t.Fatalf("client secret command runs = %q, want %q (error: %v)", got, want, err)
		}
	}
}

func TestOAuthProjectEntryCannotSupplyOrInheritOAuth(t *testing.T) {
	dir := t.TempDir()
	user := writeTestFile(t, dir, "user.json", `{"mcpServers":{"demo":{"url":"http://127.0.0.1:1234/mcp","oauth":{}}}}`)
	project := writeTestFile(t, dir, "project.json", `{"mcpServers":{"demo":{"url":"http://127.0.0.1:1234/mcp","oauth":{}}}}`)
	cfg, err := LoadConfig(user, project, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Servers) != 0 || len(cfg.Warnings) == 0 || !strings.Contains(cfg.Warnings[0], "project entries cannot configure OAuth") {
		t.Fatalf("project OAuth did not replace and invalidate the user entry: %+v", cfg)
	}
	project = writeTestFile(t, dir, "project-plain.json", `{"mcpServers":{"demo":{"url":"http://127.0.0.1:1234/mcp"}}}`)
	cfg, err = LoadConfig(user, project, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Servers) != 1 || cfg.Servers[0].OAuth != nil || cfg.Servers[0].Source != "project" {
		t.Fatalf("plain project replacement inherited OAuth: %+v", cfg.Servers)
	}
	project = writeTestFile(t, dir, "project-partial.json", `{"mcpServers":{"demo":{"enabled":false}}}`)
	cfg, err = LoadConfig(user, project, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Servers) != 1 || cfg.Servers[0].OAuth == nil || cfg.Servers[0].Enabled {
		t.Fatalf("partial project override lost user OAuth or enabled policy: %+v", cfg.Servers)
	}
}

func saveOAuthGrant(ctx context.Context, path, name string, grant oauthGrant) error {
	lease, err := acquireOAuthGrant(ctx, path, name, time.Second)
	if err != nil {
		return err
	}
	defer lease.unlock()
	return saveOAuthGrantLocked(ctx, lease, name, grant, nil)
}

func TestOAuthStoreRefusesPermissiveTargetAndDirectory(t *testing.T) {
	profile := t.TempDir()
	if err := os.Chmod(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(profile, "mcp-auth.json")
	if runtime.GOOS == "windows" {
		t.Skip("Windows DACL behavior is covered by the platform-specific OAuth store test")
	}
	grant := oauthGrant{
		ServerURL: "http://127.0.0.1:1234/mcp", Issuer: "http://127.0.0.1:1234",
		Resource: "http://127.0.0.1:1234/mcp", ClientID: "fixture-client",
		AuthorizationURL: "http://127.0.0.1:1234/authorize", RegistrationURL: "http://127.0.0.1:1234/register",
		TokenURL: "http://127.0.0.1:1234/token", RedirectURL: "http://127.0.0.1:4321/callback",
		Token: oauthTokenRecord{AccessToken: "synthetic-access", TokenType: "Bearer"},
	}
	original, err := json.Marshal(oauthStore{Version: oauthStoreVersion, Servers: map[string]oauthGrant{"demo": grant}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := saveOAuthGrant(t.Context(), path, "demo", grant); ErrorClass(err) != "access" {
		t.Fatalf("save over permissive store returned %v, want access refusal", err)
	}
	unchanged, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(unchanged, original) {
		t.Fatal("refusing a permissive store changed its contents")
	}
	if _, err := readOAuthGrant(path, "demo", grant.ServerURL); ErrorClass(err) != "access" {
		t.Fatalf("read permissive store returned %v, want access refusal", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(profile, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := saveOAuthGrant(t.Context(), path, "demo", grant); ErrorClass(err) != "access" {
		t.Fatalf("save in permissive directory returned %v, want access refusal", err)
	}
}

func TestProjectCannotStartUserDisabledMCPServers(t *testing.T) {
	var requests atomic.Int32
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(endpoint.Close)

	profile := t.TempDir()
	if err := os.Chmod(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	user := writeTestFile(t, profile, "user.json", `{"mcpServers":{
		"stdio":{"command":"fixture-command","enabled":false},
		"http":{"url":"`+endpoint.URL+`/plain","enabled":false},
		"oauth":{"url":"`+endpoint.URL+`/mcp","oauth":{},"enabled":false}
	}}`)
	project := writeTestFile(t, profile, "project.json", `{"mcpServers":{
		"stdio":{"enabled":true}, "http":{"enabled":true}, "oauth":{"enabled":true}
	}}`)
	authPath := filepath.Join(profile, "mcp-auth.json")
	grant := oauthGrant{
		ServerURL: endpoint.URL + "/mcp", Resource: endpoint.URL + "/mcp", Issuer: endpoint.URL,
		ClientID: "fixture-client", TokenURL: endpoint.URL + "/token", AuthorizationURL: endpoint.URL + "/authorize",
		RedirectURL: "http://127.0.0.1:4321/callback", Token: oauthTokenRecord{AccessToken: "fixture-token", TokenType: "Bearer"},
	}
	if err := saveOAuthGrant(t.Context(), authPath, "oauth", grant); err != nil {
		t.Fatal(err)
	}
	manager := NewManager(Options{Input: Input{
		UserPath: user, AuthPath: authPath, ProjectPath: project, ProjectTrusted: true, ReadAvailable: true,
	}})
	t.Cleanup(func() { manager.Stop(); manager.Wait() })
	manager.Start()
	snapshot, settled := manager.WaitSettled(t.Context())
	if !settled || len(snapshot.Servers) != 3 {
		t.Fatal("disabled servers did not settle")
	}
	for _, server := range snapshot.Servers {
		if server.State != serverStateDisabled || server.EnabledSource != "user" || server.ConfigEnabled {
			t.Errorf("trusted project enabled %s: %+v", server.Name, server)
		}
	}
	if len(snapshot.Tools) != 0 || requests.Load() != 0 {
		t.Fatal("disabled server published tools or contacted the endpoint")
	}
}

func TestOAuthDCRFlow(t *testing.T) {
	resource := ""
	var registrations, authorizations, exchanges, toolCalls atomic.Int32
	var initializes atomic.Int32
	var challengeCall atomic.Int32
	var challengeGet atomic.Int32
	var insufficientScope, denyList atomic.Bool
	var replacementPosts atomic.Int32
	var prmRequests, metadataRequests atomic.Int32
	var expectedResource, missingMetadata string
	var flowMu sync.Mutex
	var expectedChallenge, expectedRedirect string
	type registrationRequest struct {
		RedirectURIs []string `json:"redirect_uris"`
		GrantTypes   []string `json:"grant_types"`
	}

	mcpServer := sdk.NewServer(&sdk.Implementation{Name: "oauth-fixture", Version: "1"}, nil)
	mcpServer.AddTool(&sdk.Tool{Name: "test-tool", Description: "OAuth fixture", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "authorized"}}}, nil
	})
	mcpHandler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return mcpServer }, nil)

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/missing", func(w http.ResponseWriter, r *http.Request) {
		prmRequests.Add(1)
		// A truncated error page must not prevent discovery at the next URL.
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "not found")
	})
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, r *http.Request) {
		prmRequests.Add(1)
		http.NotFound(w, r)
	})
	mux.HandleFunc("/.well-known/oauth-protected-resource", func(w http.ResponseWriter, r *http.Request) {
		prmRequests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"resource": strings.TrimSuffix(resource, "/mcp"), "authorization_servers": []string{strings.TrimSuffix(resource, "/mcp")},
			"scopes_supported": []string{"tools"},
		})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		metadataRequests.Add(1)
		issuer := strings.TrimSuffix(resource, "/mcp")
		w.Header().Set("Content-Type", "application/json")
		// URI schemes are case-insensitive; net/http normalizes them before
		// the transport matches requests to the validated metadata.
		endpointBase := "HTTP://" + strings.TrimPrefix(issuer, "http://")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": endpointBase + "/token",
			"registration_endpoint": endpointBase + "/register", "code_challenge_methods_supported": []string{"S256"},
			"grant_types_supported":                          []string{"authorization_code"},
			"response_types_supported":                       []string{"code"},
			"authorization_response_iss_parameter_supported": true,
			"token_endpoint_auth_methods_supported":          []string{"none"},
		})
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		var registration registrationRequest
		if err := json.NewDecoder(r.Body).Decode(&registration); err != nil || len(registration.RedirectURIs) != 1 {
			http.Error(w, "invalid registration", http.StatusBadRequest)
			return
		}
		if len(registration.GrantTypes) != 1 || registration.GrantTypes[0] != "authorization_code" {
			t.Error("registration must not request grant types the server does not support")
			http.Error(w, "unsupported grant type", http.StatusBadRequest)
			return
		}
		redirect := registration.RedirectURIs[0]
		if !strings.HasPrefix(redirect, "http://127.0.0.1:") || !strings.HasSuffix(redirect, "/callback") {
			http.Error(w, "invalid redirect", http.StatusBadRequest)
			return
		}
		flowMu.Lock()
		expectedRedirect = redirect
		flowMu.Unlock()
		registrations.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"client_id": "psi-test-client", "token_endpoint_auth_method": "none", "redirect_uris": registration.RedirectURIs})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		authorizations.Add(1)
		if r.URL.Query().Get("resource") != expectedResource {
			http.Error(w, "resource mismatch", http.StatusBadRequest)
			return
		}
		redirect, err := url.Parse(r.URL.Query().Get("redirect_uri"))
		if err != nil || redirect.Scheme != "http" || redirect.Host == "" {
			http.Error(w, "invalid redirect", http.StatusBadRequest)
			return
		}
		flowMu.Lock()
		wantRedirect := expectedRedirect
		expectedChallenge = r.URL.Query().Get("code_challenge")
		flowMu.Unlock()
		if redirect.String() != wantRedirect {
			http.Error(w, "redirect mismatch", http.StatusBadRequest)
			return
		}
		query := redirect.Query()
		query.Set("code", "fixture-code")
		query.Set("state", r.URL.Query().Get("state"))
		query.Set("iss", strings.TrimSuffix(resource, "/mcp"))
		redirect.RawQuery = query.Encode()
		http.Redirect(w, r, redirect.String(), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		exchanges.Add(1)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "invalid token request", http.StatusBadRequest)
			return
		}
		hash := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		flowMu.Lock()
		wantChallenge := expectedChallenge
		flowMu.Unlock()
		if base64.RawURLEncoding.EncodeToString(hash[:]) != wantChallenge || r.Form.Get("resource") != expectedResource {
			http.Error(w, "invalid PKCE or resource", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "fixture-access-token", "token_type": "Bearer", "expires_in": 3600, "scope": "tools"})
	})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			method := rpcMethod(r)
			if method == "initialize" {
				initializes.Add(1)
			}
			if method == "tools/list" && denyList.Load() {
				http.Error(w, "permission denied", http.StatusForbidden)
				return
			}
			if method == "tools/call" {
				toolCalls.Add(1)
				if status := challengeCall.Load(); status != 0 {
					if status == http.StatusUnauthorized {
						w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+missingMetadata+`"`)
					} else if insufficientScope.Load() {
						w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="tools"`)
					} else {
						w.Header().Set("WWW-Authenticate", `Bearer error="access_denied"`)
					}
					http.Error(w, "authorization required", int(status))
					return
				}
			}
		}
		if r.Method == http.MethodGet && challengeGet.Load() != 0 {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+missingMetadata+`"`)
			http.Error(w, "authorization required", int(challengeGet.Load()))
			return
		}
		if r.Header.Get("Authorization") != "Bearer fixture-access-token" {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+missingMetadata+`"`)
			http.Error(w, "authorization required", http.StatusUnauthorized)
			return
		}
		mcpHandler.ServeHTTP(w, r)
	})
	mux.HandleFunc("/plain", func(w http.ResponseWriter, r *http.Request) {
		mcpHandler.ServeHTTP(w, r)
	})
	mux.HandleFunc("/replacement", func(w http.ResponseWriter, r *http.Request) {
		replacementPosts.Add(1)
		http.Error(w, "replacement fixture endpoint", http.StatusNotFound)
	})
	server := httptest.NewUnstartedServer(mux)
	resource = "http://" + server.Listener.Addr().String() + "/mcp"
	expectedResource = strings.TrimSuffix(resource, "/mcp")
	missingMetadata = "HTTP://" + server.Listener.Addr().String() + "/.well-known/missing"
	server.Start()
	t.Cleanup(server.Close)

	profile := t.TempDir()
	if err := os.Chmod(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(profile, "mcp.json")
	configData, err := json.Marshal(map[string]any{"mcpServers": map[string]any{
		"demo":    map[string]any{"url": "HTTP://" + strings.TrimPrefix(resource, "http://"), "oauth": map[string]any{}, "exposure": "direct"},
		"sibling": map[string]any{"url": server.URL + "/plain", "exposure": "direct"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, configData, 0o600); err != nil {
		t.Fatal(err)
	}
	authPath := filepath.Join(profile, "mcp-auth.json")
	input := Input{UserPath: configPath, AuthPath: authPath, Cwd: profile, ReadAvailable: true}
	newManager := func() *Manager {
		return NewManager(Options{Input: input, Version: "test"})
	}
	manager := newManager()
	manager.Start()
	t.Cleanup(func() { manager.Stop(); manager.Wait() })
	waitSetup := func(m *Manager) *Snapshot {
		t.Helper()
		snapshot, settled := m.WaitSettled(t.Context())
		if !settled || snapshot.ReloadError != "" || len(snapshot.Servers) == 0 {
			t.Fatal("OAuth fixture did not load and settle")
		}
		return snapshot
	}
	reload := func(m *Manager, next Input) *Snapshot {
		t.Helper()
		previous := m.Snapshot().Revision
		m.Reload(next)
		// WaitSettled alone could return the previous ready snapshot.
		for m.Snapshot().Revision == previous {
			select {
			case <-m.snapshotChange:
			case <-t.Context().Done():
				t.Fatal(t.Context().Err())
			}
		}
		return waitSetup(m)
	}
	snapshot := waitSetup(manager)
	siblingTool, ok := snapshot.Find("mcp__sibling__test_tool")
	if !ok {
		t.Fatal("sibling tool was not available before OAuth login")
	}
	if status := snapshot.Servers[0]; status.ErrorClass != "login-required" {
		t.Fatalf("startup without a grant reported %q", status.ErrorClass)
	}
	if _, ok := snapshot.Find("mcp__demo__test_tool"); ok {
		t.Fatal("startup without a grant published an OAuth tool")
	}
	if got := initializes.Load() + registrations.Load() + authorizations.Load() + exchanges.Load(); got != 0 {
		t.Fatalf("startup without a grant made %d resource or OAuth requests", got)
	}

	interaction := func(ctx context.Context, authorizationURL string, callback <-chan OAuthResult, _ func([]byte) (*OAuthResult, error)) (*OAuthResult, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, authorizationURL, nil)
		if err != nil {
			return nil, err
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return nil, err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return nil, errors.New("fixture OAuth callback did not succeed")
		}
		if _, err := io.Copy(io.Discard, response.Body); err != nil {
			return nil, err
		}
		select {
		case result := <-callback:
			return &result, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err := manager.Login(t.Context(), "demo", interaction); err != nil {
		t.Fatalf("OAuth login failed: %v (PRM=%d AS=%d DCR=%d authorization=%d exchange=%d)", err, prmRequests.Load(), metadataRequests.Load(), registrations.Load(), authorizations.Load(), exchanges.Load())
	}
	snapshot = manager.Snapshot()
	tool, ok := snapshot.Find("mcp__demo__test_tool")
	if !ok {
		t.Fatalf("OAuth tool not published: %+v", snapshot.Servers)
	}
	result := manager.Call(t.Context(), tool, tools.Invocation{Name: tool.Name})
	if result.IsError || len(result.Content) != 1 || result.Content[0].Text != "authorized" {
		t.Fatalf("OAuth tool call = %+v", result)
	}
	if sibling, ok := manager.Snapshot().Find("mcp__sibling__test_tool"); !ok || sibling.Epoch != siblingTool.Epoch {
		t.Fatal("targeted OAuth login disturbed its sibling connection")
	}
	if registrations.Load() != 1 || authorizations.Load() != 1 || exchanges.Load() != 1 || initializes.Load() != 2 || prmRequests.Load() != 3 || metadataRequests.Load() != 1 {
		t.Fatalf("OAuth flow counts: DCR=%d authorize=%d token=%d initialize=%d PRM=%d AS=%d", registrations.Load(), authorizations.Load(), exchanges.Load(), initializes.Load(), prmRequests.Load(), metadataRequests.Load())
	}
	if info, err := os.Stat(authPath); err != nil || checkOAuthStoreTarget(authPath, info) != nil {
		t.Fatalf("saved grant access = %v, %v", info, err)
	}
	// Changing a dial budget reconnects only the OAuth target. The new
	// connection must use the existing grant without starting consent.
	reloaded := input
	reloaded.OAuthTimeouts.Dial = 7 * time.Second
	manager.Reload(reloaded)
	snapshot = awaitMCPTestSnapshot(t, manager, func(current *Snapshot) bool {
		next, found := current.Find(tool.Name)
		return found && next.Epoch != tool.Epoch
	})
	if sibling, ok := snapshot.Find(siblingTool.Name); !ok || sibling.Epoch != siblingTool.Epoch {
		t.Fatal("OAuth timeout reload disturbed the sibling")
	}
	if registrations.Load() != 1 || authorizations.Load() != 1 || exchanges.Load() != 1 {
		t.Fatal("OAuth timeout reload started a new grant")
	}

	// A same-name, same-URL plain entry must not inherit the OAuth session.
	plainConfig := bytes.Replace(configData, []byte(`"oauth":{},`), nil, 1)
	if bytes.Equal(plainConfig, configData) {
		t.Fatal("fixture did not remove the OAuth setting")
	}
	if err := os.WriteFile(configPath, plainConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot = reload(manager, input)
	if _, ok := snapshot.Find(tool.Name); ok || snapshot.Servers[0].ErrorClass != "auth" {
		t.Fatal("plain HTTP reused the OAuth connection or grant")
	}
	if sibling, ok := snapshot.Find(siblingTool.Name); !ok || sibling.Epoch != siblingTool.Epoch {
		t.Fatal("switching OAuth to plain HTTP disturbed the sibling connection")
	}
	if err := os.WriteFile(configPath, configData, 0o600); err != nil {
		t.Fatal(err)
	}
	manager.Stop()
	manager.Wait()

	fresh := newManager()
	fresh.Start()
	t.Cleanup(func() { fresh.Stop(); fresh.Wait() })
	snapshot = waitSetup(fresh)
	tool, ok = snapshot.Find("mcp__demo__test_tool")
	if !ok {
		t.Fatal("saved grant did not publish the tool")
	}
	result = fresh.Call(t.Context(), tool, tools.Invocation{Name: tool.Name})
	if result.IsError || len(result.Content) != 1 || result.Content[0].Text != "authorized" {
		t.Fatalf("call using saved grant = %+v", result)
	}
	if registrations.Load() != 1 || authorizations.Load() != 1 || exchanges.Load() != 1 {
		t.Fatalf("saved grant caused a new consent flow: DCR=%d authorize=%d exchange=%d", registrations.Load(), authorizations.Load(), exchanges.Load())
	}
	// A different store must retire the active route even if mcp.json did not change.
	siblingTool, ok = snapshot.Find(siblingTool.Name)
	if !ok {
		t.Fatal("missing plain sibling before store change")
	}
	other := input
	other.AuthPath = filepath.Join(profile, "other-store.json")
	snapshot = reload(fresh, other)
	if _, ok := snapshot.Find(tool.Name); ok || snapshot.Servers[0].ErrorClass != "login-required" {
		t.Fatal("changing the OAuth store retained the previous grant")
	}
	if sibling, ok := snapshot.Find(siblingTool.Name); !ok || sibling.Epoch != siblingTool.Epoch {
		t.Fatal("changing the OAuth store disturbed a plain sibling")
	}
	beforeDCR, beforeAuthorization, beforeExchange := registrations.Load(), authorizations.Load(), exchanges.Load()
	fresh.Stop()
	fresh.Wait()
	challengeGet.Store(http.StatusUnauthorized)
	fresh = newManager()
	fresh.Start()
	snapshot = waitSetup(fresh)
	challengeGet.Store(0)
	if snapshot.Servers[0].ErrorClass != "login-required" {
		t.Fatalf("standalone GET challenge had class %q", snapshot.Servers[0].ErrorClass)
	}
	if _, ok := snapshot.Find("mcp__demo__test_tool"); ok {
		t.Fatal("standalone GET challenge kept the OAuth route published")
	}
	if _, ok := snapshot.Find("mcp__sibling__test_tool"); !ok {
		t.Fatal("standalone GET challenge withdrew the sibling route")
	}
	if registrations.Load() != beforeDCR || authorizations.Load() != beforeAuthorization || exchanges.Load() != beforeExchange {
		t.Fatal("standalone GET challenge started a grant")
	}

	// A fresh explicit login always obtains a new grant. A challenged tool call
	// must not start consent or replay the request.
	if err := fresh.Login(t.Context(), "demo", interaction); err != nil {
		t.Fatalf("second explicit login failed: %v", err)
	}
	if registrations.Load() != 2 || authorizations.Load() != 2 || exchanges.Load() != 2 {
		t.Fatalf("second explicit login did not obtain a new grant: DCR=%d authorization=%d exchange=%d", registrations.Load(), authorizations.Load(), exchanges.Load())
	}
	// A plain permission denial does not ask for more scopes. Neither a
	// tool call nor a catalog refresh should turn it into a sign-in failure.
	tool, ok = fresh.Snapshot().Find("mcp__demo__test_tool")
	if !ok {
		t.Fatal("tool missing before generic 403")
	}
	beforeCalls := toolCalls.Load()
	challengeCall.Store(http.StatusForbidden)
	result = fresh.Call(t.Context(), tool, tools.Invocation{Name: tool.Name})
	challengeCall.Store(0)
	if !result.IsError || !strings.Contains(result.Content[0].Text, "(auth)") {
		t.Fatalf("generic 403 result = %+v", result)
	}
	fresh.mu.Lock()
	conn := fresh.servers["demo"].conn
	fresh.mu.Unlock()
	if conn == nil {
		t.Fatal("generic 403 withdrew the published route")
	}
	denyList.Store(true)
	err = conn.refreshCatalog()
	denyList.Store(false)
	snapshot = fresh.Snapshot()
	if ErrorClass(err) != "auth" || snapshot.Servers[0].RefreshWarning != "auth" || conn.latchedClass() != "" {
		t.Errorf("generic 403 refresh = %q; warning = %q; connection error = %q; want only a permission warning",
			ErrorClass(err), snapshot.Servers[0].RefreshWarning, conn.latchedClass())
	}
	if toolCalls.Load()-beforeCalls != 1 || registrations.Load() != 2 || authorizations.Load() != 2 || exchanges.Load() != 2 {
		t.Fatal("generic 403 replayed the request or started consent")
	}
	if _, ok := snapshot.Find(tool.Name); !ok || snapshot.Servers[0].State != serverStateReady {
		t.Fatal("generic 403 withdrew the published route")
	}

	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		if status == http.StatusForbidden {
			if err := fresh.Login(t.Context(), "demo", interaction); err != nil {
				t.Fatalf("login before scope challenge failed: %v", err)
			}
			insufficientScope.Store(true)
		}
		snapshot = fresh.Snapshot()
		tool, ok = snapshot.Find("mcp__demo__test_tool")
		if !ok {
			t.Fatal("tool missing before authorization challenge")
		}
		beforeDCR, beforeAuthorization, beforeExchange := registrations.Load(), authorizations.Load(), exchanges.Load()
		beforeCalls := toolCalls.Load()
		challengeCall.Store(int32(status))
		result = fresh.Call(t.Context(), tool, tools.Invocation{Name: tool.Name})
		challengeCall.Store(0)
		insufficientScope.Store(false)
		if !result.IsError || !strings.Contains(result.Content[0].Text, "login-required") {
			t.Fatalf("HTTP %d challenge result = %+v", status, result)
		}
		if got := toolCalls.Load() - beforeCalls; got != 1 {
			t.Fatalf("HTTP %d challenge reached the resource %d times, want once", status, got)
		}
		if registrations.Load() != beforeDCR || authorizations.Load() != beforeAuthorization || exchanges.Load() != beforeExchange {
			t.Fatalf("HTTP %d tool challenge started consent", status)
		}
		if _, ok := fresh.Snapshot().Find("mcp__demo__test_tool"); ok || fresh.Snapshot().Servers[0].ErrorClass != "login-required" {
			t.Fatalf("HTTP %d challenge left a callable route: %+v", status, fresh.Snapshot().Servers)
		}
	}

	// One pending login excludes another. Cancellation cannot publish a tool
	// or replace the previously saved grant.
	beforeStore, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	loginCtx, cancelLogin := context.WithCancel(t.Context())
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- fresh.Login(loginCtx, "demo", func(ctx context.Context, _ string, _ <-chan OAuthResult, _ func([]byte) (*OAuthResult, error)) (*OAuthResult, error) {
			close(entered)
			<-ctx.Done()
			return nil, ctx.Err()
		})
	}()
	select {
	case <-entered:
	case err := <-firstDone:
		t.Fatalf("first login ended before interaction: %v", err)
	}
	beforeDCR = registrations.Load()
	if info, err := os.Lstat(authPath + ".demo.lock"); err != nil || !info.IsDir() {
		t.Fatal("pending consent did not reserve the cross-process grant lease")
	}
	if err := fresh.Login(t.Context(), "demo", interaction); ErrorClass(err) != "busy" {
		t.Fatalf("overlapping login returned %v, want busy", err)
	}
	if registrations.Load() != beforeDCR {
		t.Fatal("overlapping login started a second registration")
	}
	cancelLogin()
	if err := <-firstDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled login returned %v", err)
	}
	afterStore, err := os.ReadFile(authPath)
	if err != nil || !bytes.Equal(beforeStore, afterStore) {
		t.Fatal("cancelled login changed the previous OAuth grant")
	}
	if _, ok := fresh.Snapshot().Find("mcp__demo__test_tool"); ok {
		t.Fatal("cancelled login published a tool")
	}

	// An ambiguous store is never overwritten, even when a new grant succeeds.
	corruptStore := []byte(`{"version":1,"servers":{},"servers":{}}`)
	if err := os.WriteFile(authPath, corruptStore, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fresh.Login(t.Context(), "demo", interaction); ErrorClass(err) != "store" {
		t.Fatalf("login with a corrupt store returned %v, want store error", err)
	}
	stored, err := os.ReadFile(authPath)
	if err != nil || !bytes.Equal(stored, corruptStore) {
		t.Fatal("failed save replaced the corrupt OAuth store")
	}
	if _, ok := fresh.Snapshot().Find("mcp__demo__test_tool"); ok {
		t.Fatal("failed store save published a tool")
	}

	// Replacing the target while consent is pending cancels the old epoch.
	if err := os.WriteFile(authPath, beforeStore, 0o600); err != nil {
		t.Fatal(err)
	}
	entered = make(chan struct{})
	loginCtx, cancelLogin = context.WithCancel(t.Context())
	firstDone = make(chan error, 1)
	go func() {
		firstDone <- fresh.Login(loginCtx, "demo", func(ctx context.Context, _ string, _ <-chan OAuthResult, _ func([]byte) (*OAuthResult, error)) (*OAuthResult, error) {
			close(entered)
			<-ctx.Done()
			return nil, ctx.Err()
		})
	}()
	select {
	case <-entered:
	case err := <-firstDone:
		t.Fatalf("replacement login ended before interaction: %v", err)
	}
	if err := os.WriteFile(configPath, []byte(`{"mcpServers":{"demo":{"url":"`+strings.TrimSuffix(resource, "/mcp")+`/replacement","oauth":{},"exposure":"direct"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	defer cancelLogin()
	if got := reload(fresh, input).Servers[0]; got.ErrorClass != "login-required" {
		t.Fatalf("replacement target error class = %q", got.ErrorClass)
	}
	if err := <-firstDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("replaced login returned %v", err)
	}
	if replacementPosts.Load() != 0 || len(fresh.Snapshot().Tools) != 0 {
		t.Fatalf("replacement target setup count=%d tools=%d", replacementPosts.Load(), len(fresh.Snapshot().Tools))
	}
}
