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
			got := len(cfg.Servers) == 1 && cfg.Servers[0].OAuth != nil
			if got != tc.wantOAuth {
				t.Fatalf("OAuth accepted = %v, warnings = %v", got, cfg.Warnings)
			}
		})
	}
}

func TestOAuthReloadRunsClientSecretCommandOnce(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "runs")
	t.Setenv("PSI_TEST_MCP_MARKER", filepath.ToSlash(marker))
	// The command writes a marker but no secret, so setup fails before any
	// network access. The next reload must not also run it during comparison.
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

func TestSameConnectionConfigIncludesOAuthPresence(t *testing.T) {
	plain := Server{URL: "http://127.0.0.1:1234/mcp"}
	authorized := plain
	authorized.OAuth = &OAuthConfig{}
	if sameConnectionConfig(plain, authorized) || sameConnectionConfig(authorized, plain) || !sameConnectionConfig(authorized, authorized) {
		t.Fatal("OAuth presence was not part of connection identity")
	}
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

func TestOAuthDCRFlow(t *testing.T) {
	resource := ""
	var registrations, authorizations, exchanges, toolCalls atomic.Int32
	var initializes atomic.Int32
	var challengeCall atomic.Int32
	var challengeGet atomic.Int32
	var insufficientScope atomic.Bool
	var replacementPosts atomic.Int32
	var prmRequests, metadataRequests atomic.Int32
	var expectedChallenge, expectedResource, expectedRedirect string
	type registrationRequest struct {
		RedirectURIs []string `json:"redirect_uris"`
	}
	var registration registrationRequest

	mcpServer := sdk.NewServer(&sdk.Implementation{Name: "oauth-fixture", Version: "1"}, nil)
	mcpServer.AddTool(&sdk.Tool{Name: "test-tool", Description: "OAuth fixture", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "authorized"}}}, nil
	})
	mcpHandler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return mcpServer }, nil)

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/missing", func(w http.ResponseWriter, r *http.Request) {
		prmRequests.Add(1)
		http.NotFound(w, r)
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
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token",
			"registration_endpoint": issuer + "/register", "code_challenge_methods_supported": []string{"S256"},
			"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
			"response_types_supported":                       []string{"code"},
			"authorization_response_iss_parameter_supported": true,
			"token_endpoint_auth_methods_supported":          []string{"none"},
		})
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&registration); err != nil || len(registration.RedirectURIs) != 1 {
			http.Error(w, "invalid registration", http.StatusBadRequest)
			return
		}
		expectedRedirect = registration.RedirectURIs[0]
		if !strings.HasPrefix(expectedRedirect, "http://127.0.0.1:") || !strings.HasSuffix(expectedRedirect, "/callback") {
			http.Error(w, "invalid redirect", http.StatusBadRequest)
			return
		}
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
		expectedChallenge = r.URL.Query().Get("code_challenge")
		redirect, err := url.Parse(r.URL.Query().Get("redirect_uri"))
		if err != nil || redirect.Scheme != "http" || redirect.Host == "" {
			http.Error(w, "invalid redirect", http.StatusBadRequest)
			return
		}
		if redirect.String() != expectedRedirect {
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
		if base64.RawURLEncoding.EncodeToString(hash[:]) != expectedChallenge || r.Form.Get("resource") != expectedResource {
			http.Error(w, "invalid PKCE or resource", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "fixture-access-token", "token_type": "Bearer", "expires_in": 3600, "refresh_token": "fixture-refresh-token", "scope": "tools"})
	})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			method := rpcMethod(r)
			if method == "initialize" {
				initializes.Add(1)
			}
			if method == "tools/call" {
				toolCalls.Add(1)
				if status := challengeCall.Load(); status != 0 {
					if status == http.StatusUnauthorized {
						w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+strings.TrimSuffix(resource, "/mcp")+`/.well-known/missing"`)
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
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+strings.TrimSuffix(resource, "/mcp")+`/.well-known/missing"`)
			http.Error(w, "authorization required", int(challengeGet.Load()))
			return
		}
		if r.Header.Get("Authorization") != "Bearer fixture-access-token" {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+strings.TrimSuffix(resource, "/mcp")+`/.well-known/missing"`)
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
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	resource = server.URL + "/mcp"
	expectedResource = strings.TrimSuffix(resource, "/mcp")

	profile := t.TempDir()
	if err := os.Chmod(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(profile, "mcp.json")
	configData, err := json.Marshal(map[string]any{"mcpServers": map[string]any{
		"demo":    map[string]any{"url": resource, "oauth": map[string]any{}, "exposure": "direct"},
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
	waitHTTPServerState(t, manager, "demo", serverStateFailed)
	siblingSnapshot := waitHTTPServerState(t, manager, "sibling", serverStateReady)
	siblingTool, ok := siblingSnapshot.Find("mcp__sibling__test_tool")
	if !ok {
		t.Fatal("sibling tool was not available before OAuth login")
	}
	if status := manager.Snapshot().Servers[0]; status.ErrorClass != "login-required" {
		t.Fatalf("startup without a grant reported %q", status.ErrorClass)
	}
	if _, ok := manager.Snapshot().Find("mcp__demo__test_tool"); ok {
		t.Fatal("startup without a grant published an OAuth tool")
	}
	if got := registrations.Load() + authorizations.Load() + exchanges.Load(); got != 0 {
		t.Fatalf("startup without consent made %d OAuth requests", got)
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
		t.Fatalf("OAuth login failed: %v (PRM=%d AS=%d DCR=%d authorization=%d exchange=%d)", err, prmRequests.Load(), metadataRequests.Load(), registrations.Load(), authorizations.Load(), exchanges.Load())
	}
	snapshot := manager.Snapshot()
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
	// Dial settings are captured by the transport. A reload replaces that
	// transport without restarting siblings or obtaining a new grant.
	reloaded := input
	reloaded.OAuthTimeouts.Dial = 7 * time.Second
	manager.Reload(reloaded)
	reloadCtx, cancelReload := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelReload()
	for {
		snapshot := manager.Snapshot()
		if next, ok := snapshot.Find(tool.Name); ok && next.Epoch != tool.Epoch {
			if sibling, ok := snapshot.Find(siblingTool.Name); !ok || sibling.Epoch != siblingTool.Epoch {
				t.Fatal("OAuth timeout reload disturbed a non-OAuth sibling")
			}
			break
		}
		select {
		case <-manager.snapshotChange:
		case <-reloadCtx.Done():
			t.Fatal("OAuth timeout reload did not reconnect with the saved grant")
		}
	}
	if registrations.Load() != 1 || authorizations.Load() != 1 || exchanges.Load() != 1 {
		t.Fatal("OAuth timeout reload started a new grant")
	}
	manager.Stop()
	manager.Wait()

	fresh := newManager()
	fresh.Start()
	t.Cleanup(func() { fresh.Stop(); fresh.Wait() })
	snapshot = waitHTTPServerState(t, fresh, "demo", serverStateReady)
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
	beforeDCR, beforeAuthorization, beforeExchange := registrations.Load(), authorizations.Load(), exchanges.Load()
	fresh.Stop()
	fresh.Wait()
	challengeGet.Store(http.StatusUnauthorized)
	fresh = newManager()
	fresh.Start()
	snapshot = waitHTTPServerState(t, fresh, "demo", serverStateFailed)
	waitHTTPServerState(t, fresh, "sibling", serverStateReady)
	snapshot = fresh.Snapshot()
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

	// A generic 403 is a denial, not a scope request, and leaves the route in
	// place without starting consent.
	if err := fresh.Login(t.Context(), "demo", interaction); err != nil {
		t.Fatalf("login before generic denial failed: %v", err)
	}
	snapshot = fresh.Snapshot()
	tool, ok = snapshot.Find("mcp__demo__test_tool")
	if !ok {
		t.Fatal("tool missing before generic 403")
	}
	beforeDCR, beforeAuthorization, beforeExchange = registrations.Load(), authorizations.Load(), exchanges.Load()
	beforeCalls := toolCalls.Load()
	challengeCall.Store(http.StatusForbidden)
	result = fresh.Call(t.Context(), tool, tools.Invocation{Name: tool.Name})
	challengeCall.Store(0)
	if !result.IsError || !strings.Contains(result.Content[0].Text, "auth") {
		t.Fatalf("generic 403 result = %+v", result)
	}
	if toolCalls.Load()-beforeCalls != 1 || registrations.Load() != beforeDCR || authorizations.Load() != beforeAuthorization || exchanges.Load() != beforeExchange {
		t.Fatal("generic 403 replayed the request or started consent")
	}
	if _, ok := fresh.Snapshot().Find("mcp__demo__test_tool"); !ok || fresh.Snapshot().Servers[0].State != serverStateReady {
		t.Fatalf("generic 403 withdrew the published route: %+v", fresh.Snapshot().Servers)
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

	// A corrupt store is never overwritten, even when a new grant succeeds.
	if err := os.WriteFile(authPath, []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	corruptStore := []byte("not-json")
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
	fresh.Reload(Input{UserPath: configPath, AuthPath: authPath, Cwd: profile, ReadAvailable: true})
	waitHTTPServerState(t, fresh, "demo", serverStateFailed)
	defer cancelLogin()
	if err := <-firstDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("replaced login returned %v", err)
	}
	if replacementPosts.Load() != 0 || len(fresh.Snapshot().Tools) != 0 {
		t.Fatalf("replacement target setup count=%d tools=%d", replacementPosts.Load(), len(fresh.Snapshot().Tools))
	}
}
