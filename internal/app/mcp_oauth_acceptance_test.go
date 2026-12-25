//go:build acceptance && unix

package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func newOAuthAcceptanceFixture(t *testing.T, deny *atomic.Bool) (resource string, grantRequests *atomic.Int32) {
	t.Helper()
	grantRequests = &atomic.Int32{}
	var mu sync.Mutex
	var challenge string
	mcpServer := sdk.NewServer(&sdk.Implementation{Name: "oauth-acceptance", Version: "1"}, nil)
	mcpServer.AddTool(&sdk.Tool{Name: "echo", Description: "OAuth acceptance tool", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "MCP_OAUTH|hello"}}}, nil
	})
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return mcpServer }, &sdk.StreamableHTTPOptions{Stateless: true})

	var origin string
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-protected-resource", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"resource": resource, "authorization_servers": []string{origin}, "scopes_supported": []string{"tools"}})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": origin, "authorization_endpoint": origin + "/authorize",
			"token_endpoint": origin + "/token", "registration_endpoint": origin + "/register",
			"code_challenge_methods_supported":               []string{"S256"},
			"token_endpoint_auth_methods_supported":          []string{"none"},
			"authorization_response_iss_parameter_supported": true,
		})
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		grantRequests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"client_id": "acceptance-client", "token_endpoint_auth_method": "none"})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		grantRequests.Add(1)
		mu.Lock()
		challenge = r.URL.Query().Get("code_challenge")
		mu.Unlock()
		redirect, err := url.Parse(r.URL.Query().Get("redirect_uri"))
		if err != nil {
			http.Error(w, "bad redirect", http.StatusBadRequest)
			return
		}
		query := redirect.Query()
		if deny.Load() {
			query.Set("error", "access_denied")
		} else {
			query.Set("code", "acceptance-code")
		}
		query.Set("state", r.URL.Query().Get("state"))
		query.Set("iss", origin)
		redirect.RawQuery = query.Encode()
		http.Redirect(w, r, redirect.String(), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		grantRequests.Add(1)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		hash := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		mu.Lock()
		want := challenge
		mu.Unlock()
		if base64.RawURLEncoding.EncodeToString(hash[:]) != want {
			http.Error(w, "PKCE mismatch", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "acceptance-access", "token_type": "Bearer", "expires_in": 3600})
	})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Allow", http.MethodPost)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("Authorization") != "Bearer acceptance-access" {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+origin+`/.well-known/oauth-protected-resource"`)
			http.Error(w, "authorization required", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	})
	server := httptest.NewUnstartedServer(mux)
	origin = "http://" + server.Listener.Addr().String()
	resource = origin + "/mcp"
	server.Start()
	t.Cleanup(server.Close)
	return resource, grantRequests
}

func TestMCPOAuthAcceptance(t *testing.T) {
	if *reviewBinary == "" {
		t.Skip("requires -psi-test-binary for the delivered executable")
	}
	base := t.TempDir()
	home, agentDir, work, tmp, binDir := filepath.Join(base, "home"), filepath.Join(base, "agent"), filepath.Join(base, "work"), filepath.Join(base, "tmp"), filepath.Join(base, "bin")
	for _, dir := range []string{home, agentDir, work, tmp, binDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	provider := newMCPManagementProvider()
	providerServer := httptest.NewServer(provider)
	t.Cleanup(providerServer.Close)
	writeMCPManagementProfile(t, agentDir, providerServer.URL)
	authPath := filepath.Join(agentDir, "auth.json")
	authBefore, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatal(err)
	}
	var deny atomic.Bool
	resource, grantRequests := newOAuthAcceptanceFixture(t, &deny)
	writeOAuthCallbackOpener(t, binDir)
	env := managementTestEnv(home, agentDir, tmp)
	cli := func(args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), *reviewBinary, args...)
		cmd.Dir, cmd.Env = work, env
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("standalone MCP %s exited: %v", args[1], err)
		}
		return output
	}
	cli("mcp", "add", "--scope", "user", "--transport", "http", "--oauth", "demo", resource)
	checkHealth := func(want string) {
		t.Helper()
		before := grantRequests.Load()
		if !bytes.Contains(cli("mcp", "list"), []byte("[auth: "+want+"]")) {
			t.Fatalf("MCP health did not report auth: %s", want)
		}
		if grantRequests.Load() != before {
			t.Fatal("MCP health check started consent")
		}
	}
	checkHealth("login-required")
	start := func(args ...string) *reviewPTY {
		q := startReviewProcessEnv(t, home, work, agentDir, *reviewBinary, binDir, env, args...)
		q.privateOutput = true
		return q
	}
	preferences := newMCPDisabledStore(agentDir)
	if err := preferences.set(work, "demo", true); err != nil {
		t.Fatal(err)
	}
	blocked := start("mcp", "login", "demo")
	blocked.wait("MCP server is disabled for this project")
	blocked.finishExitCode(1)
	if grantRequests.Load() != 0 {
		t.Fatal("project-disabled target started consent")
	}
	if err := preferences.set(work, "demo", false); err != nil {
		t.Fatal(err)
	}
	deny.Store(true)
	denied := start("mcp", "login", "demo")
	denied.wait("MCP OAuth authorization did not succeed")
	denied.finishExitCode(1)
	if grantRequests.Load() != 2 {
		t.Fatal("denied sign-in did not stop before token exchange")
	}
	checkHealth("login-required")
	deny.Store(false)
	beforeSignIn := grantRequests.Load()
	q := start("mcp", "login", "demo")
	q.wait("Signed in to MCP server demo.")
	q.finish()
	q.tty.Close()
	for chunk := range q.chunks {
		q.screen.Feed(chunk)
	}
	if !strings.Contains(q.screen.Text(), "Signed in to MCP server demo.") {
		t.Fatal("CLI erased the sign-in confirmation on exit")
	}
	checkHealth("ready")

	appArgs := []string{"--deny-project", "--no-context-files", "--no-skills", "--no-themes", "--no-session"}
	q = start(appArgs...)
	q.prompt()
	managementTurnExpect(t, q, provider.requests, true, "MCP_OAUTH|hello")
	q.write("/quit\r")
	q.finish()
	if grantRequests.Load()-beforeSignIn != 3 {
		t.Fatal("saved grant did not survive process restart without another registration or exchange")
	}

	if err := preferences.set(work, "demo", true); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(cli("mcp", "logout", "demo"), []byte("Removed MCP OAuth grant for demo.")) {
		t.Fatal("CLI did not confirm local grant removal for a disabled server")
	}
	if err := preferences.set(work, "demo", false); err != nil {
		t.Fatal(err)
	}
	checkHealth("login-required")
	q = start(appArgs...)
	q.prompt()
	managementTurn(t, q, provider.requests, false)
	q.write("/quit\r")
	q.finish()

	afterAuth, err := os.ReadFile(authPath)
	if err != nil || !bytes.Equal(authBefore, afterAuth) {
		t.Fatal("MCP OAuth changed the provider auth file")
	}
}

func writeOAuthCallbackOpener(t *testing.T, dir string) {
	t.Helper()
	name := "open"
	if goruntime.GOOS != "darwin" {
		name = "xdg-open"
	}
	body := "#!/bin/sh\nexec /usr/bin/curl -fsSL \"$1\" >/dev/null 2>&1\n"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
}
