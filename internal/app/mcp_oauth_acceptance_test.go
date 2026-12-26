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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/term"
)

type oauthAcceptanceFixture struct {
	server         *httptest.Server
	resource       string
	stallDiscovery atomic.Bool
	deny           atomic.Bool
	registrations  atomic.Int32
	authorizations atomic.Int32
	exchanges      atomic.Int32
	revocations    atomic.Int32
	mu             sync.Mutex
	challenge      string
	redirect       string
}

func newOAuthAcceptanceFixture(t *testing.T) *oauthAcceptanceFixture {
	t.Helper()
	f := &oauthAcceptanceFixture{}
	mcpServer := sdk.NewServer(&sdk.Implementation{Name: "oauth-acceptance", Version: "1"}, nil)
	mcpServer.AddTool(&sdk.Tool{Name: "echo", Description: "OAuth acceptance tool", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "MCP_OAUTH|hello"}}}, nil
	})
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return mcpServer }, &sdk.StreamableHTTPOptions{Stateless: true})

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-protected-resource", func(w http.ResponseWriter, r *http.Request) {
		if f.stallDiscovery.Load() {
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"resource": f.resource, "authorization_servers": []string{serverOrigin(f.server.URL)},
			"scopes_supported": []string{"tools"},
		})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": serverOrigin(f.server.URL), "authorization_endpoint": f.server.URL + "/authorize",
			"token_endpoint": f.server.URL + "/token", "registration_endpoint": f.server.URL + "/register",
			"revocation_endpoint":                            f.server.URL + "/revoke",
			"code_challenge_methods_supported":               []string{"S256"},
			"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
			"token_endpoint_auth_methods_supported":          []string{"none"},
			"authorization_response_iss_parameter_supported": true,
		})
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		var registration struct {
			GrantTypes []string `json:"grant_types"`
		}
		if json.NewDecoder(r.Body).Decode(&registration) != nil || !slices.Contains(registration.GrantTypes, "refresh_token") {
			t.Error("registration did not request the advertised refresh grant type")
			http.Error(w, "missing refresh grant type", http.StatusBadRequest)
			return
		}
		f.registrations.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"client_id": "acceptance-client", "token_endpoint_auth_method": "none"})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		f.authorizations.Add(1)
		f.mu.Lock()
		f.challenge = r.URL.Query().Get("code_challenge")
		f.redirect = r.URL.Query().Get("redirect_uri")
		f.mu.Unlock()
		redirect, err := url.Parse(r.URL.Query().Get("redirect_uri"))
		if err != nil {
			http.Error(w, "bad redirect", http.StatusBadRequest)
			return
		}
		query := redirect.Query()
		if f.deny.Load() {
			query.Set("error", "access_denied")
		} else {
			query.Set("code", "acceptance-code")
		}
		query.Set("state", r.URL.Query().Get("state"))
		query.Set("iss", serverOrigin(f.server.URL))
		redirect.RawQuery = query.Encode()
		http.Redirect(w, r, redirect.String(), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		f.exchanges.Add(1)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		hash := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		f.mu.Lock()
		challenge := f.challenge
		f.mu.Unlock()
		if base64.RawURLEncoding.EncodeToString(hash[:]) != challenge {
			http.Error(w, "PKCE mismatch", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "acceptance-access", "token_type": "Bearer", "expires_in": 3600, "refresh_token": "acceptance-refresh", "scope": "tools"})
	})
	mux.HandleFunc("/revoke", func(w http.ResponseWriter, r *http.Request) {
		f.revocations.Add(1)
		_ = r.ParseForm()
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Allow", http.MethodPost)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("Authorization") != "Bearer acceptance-access" {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+serverOrigin(f.server.URL)+`/.well-known/oauth-protected-resource"`)
			http.Error(w, "authorization required", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	})
	f.server = httptest.NewUnstartedServer(mux)
	f.resource = "http://" + f.server.Listener.Addr().String() + "/mcp"
	f.server.Start()
	t.Cleanup(f.server.Close)
	return f
}

func serverOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return u.Scheme + "://" + u.Host
}

func (f *oauthAcceptanceFixture) counts() (int32, int32, int32, int32) {
	return f.registrations.Load(), f.authorizations.Load(), f.exchanges.Load(), f.revocations.Load()
}

func TestMCPOAuthAcceptance(t *testing.T) {
	if *reviewBinary == "" {
		t.Skip("requires -psi-test-binary for the delivered executable")
	}
	base := t.TempDir()
	home, agentDir, work, tmp := filepath.Join(base, "home"), filepath.Join(base, "agent"), filepath.Join(base, "work"), filepath.Join(base, "tmp")
	for _, dir := range []string{home, agentDir, work, tmp} {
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
	fixture := newOAuthAcceptanceFixture(t)
	binDir := filepath.Join(base, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	urlFile := filepath.Join(base, "authorization-url")
	writeOAuthOpener(t, binDir, "auto", urlFile)
	env := append(managementTestEnv(home, agentDir, tmp), "OAUTH_URL_FILE="+urlFile)
	cliAdd := exec.Command(*reviewBinary, "mcp", "add", "--scope", "user", "--transport", "http", "--oauth", "demo", fixture.resource)
	cliAdd.Dir, cliAdd.Env = work, env
	if output, err := cliAdd.CombinedOutput(); err != nil {
		t.Fatalf("CLI OAuth add failed: %v: %s", err, output)
	}

	checkHealth := func(want string) {
		t.Helper()
		r, a, e, _ := fixture.counts()
		cmd := exec.CommandContext(t.Context(), *reviewBinary, "mcp", "list")
		cmd.Dir, cmd.Env = work, env
		output, err := cmd.CombinedOutput()
		if err != nil || !bytes.Contains(output, []byte("[auth: "+want+"]")) {
			t.Fatalf("CLI MCP health check did not report auth: %s (exit error: %v)", want, err)
		}
		if gotR, gotA, gotE, _ := fixture.counts(); gotR != r || gotA != a || gotE != e {
			t.Fatal("CLI MCP health check started a new grant")
		}
	}
	checkHealth("login-required")

	// Standalone CLI login, using the callback path. No real browser runs.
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
	if err := preferences.set(work, "demo", false); err != nil {
		t.Fatal(err)
	}

	fixture.deny.Store(true)
	denied := start("mcp", "login", "demo")
	denied.wait("MCP OAuth authorization did not succeed")
	denied.finishExitCode(1)
	if r, a, e, _ := fixture.counts(); r != 1 || a != 1 || e != 0 {
		t.Fatal("denied sign-in did not stop before token exchange")
	}
	checkHealth("login-required")
	fixture.deny.Store(false)

	// A premature paste must not block cancellation while discovery is stalled.
	fixture.stallDiscovery.Store(true)
	pending := start("mcp", "login", "demo")
	pending.waitScreen("Starting sign-in")
	pending.write("incomplete\r")
	pending.waitScreen("Completing sign-in")
	pending.write("\x03")
	pending.waitScreen("MCP sign-in cancelled.")
	pending.finish()

	// Keep discovery stalled and verify the explicit CLI reads user settings.
	settingsPath := filepath.Join(agentDir, "settings.json")
	settings, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	writeAppFile(t, settingsPath, `{"timeouts":{"mcpOAuth":{"consent":1}}}`)
	timedOut := start("mcp", "login", "demo")
	timedOut.wait("MCP sign-in timed out")
	timedOut.finishExitCode(1)
	writeAppFile(t, settingsPath, string(settings))
	fixture.stallDiscovery.Store(false)

	loginCLI := func() {
		t.Helper()
		q := start("mcp", "login", "demo")
		q.wait("Signed in to MCP server demo.")
		q.finish()
		// Check the final screen, not an intermediate frame before picker cleanup.
		q.tty.Close()
		for chunk := range q.chunks {
			q.screen.Feed(chunk)
		}
		if !strings.Contains(q.screen.Text(), "Signed in to MCP server demo.") {
			t.Fatal("CLI erased the sign-in confirmation on exit")
		}
	}
	loginCLI()
	checkHealth("ready")

	appArgs := []string{"--deny-project", "--no-context-files", "--no-skills", "--no-themes", "--no-session"}
	q := start(appArgs...)
	q.prompt()
	managementTurnExpect(t, q, provider.requests, true, "MCP_OAUTH|hello")
	q.write("/mcp status\r")
	q.wait("[auth: ready]") // The text row can wrap in the 80-column viewport.

	// The saved grant survives a complete process restart without a new
	// registration or exchange.
	beforeRegistration, beforeAuthorization, beforeExchange, _ := fixture.counts()
	q.write("/quit\r")
	q.finish()
	q = start(appArgs...)
	q.prompt()
	managementTurnExpect(t, q, provider.requests, true, "MCP_OAUTH|hello")
	if r, a, e, _ := fixture.counts(); r != beforeRegistration || a != beforeAuthorization || e != beforeExchange {
		t.Fatalf("restart initiated a new grant: DCR=%d authorize=%d exchange=%d", r, a, e)
	}
	q.write("/quit\r")
	q.finish()

	// A failed browser launcher must leave the masked paste path usable.
	if err := os.Remove(filepath.Join(agentDir, "mcp-auth.json")); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(urlFile)
	writeOAuthOpener(t, binDir, "fail", urlFile)
	q = start(appArgs...)
	q.prompt()
	startManualLogin := func() string {
		t.Helper()
		q.write("/mcp login demo\r")
		q.waitScreen("The browser did not open")
		// The launch-failed UI appears only after the fixture opener has exited.
		authorizationURL, err := os.ReadFile(urlFile)
		if err != nil {
			t.Fatal("opener did not capture the authorization URL")
		}
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		response, err := client.Get(string(authorizationURL))
		if err != nil {
			t.Fatal("fixture authorization request failed")
		}
		defer response.Body.Close()
		location := response.Header.Get("Location")
		if location == "" {
			t.Fatal("authorization server returned no redirect")
		}
		return location
	}
	q.write(startManualLogin() + "\r")
	q.waitScreen("Signed in to MCP server demo.")
	managementTurnExpect(t, q, provider.requests, true, "MCP_OAUTH|hello")

	// Interactive logout removes the local grant and attempts revocation.
	q.write("/mcp logout demo\r")
	q.waitScreen("Removed MCP OAuth grant for demo.")
	q.write("/quit\r")
	q.finish()
	if fixture.revocations.Load() == 0 {
		t.Fatal("interactive logout did not request revocation")
	}

	q = start(appArgs...)
	q.prompt()
	// Cancellation can also beat a queued PasteStart. Ordinary keys must
	// work immediately after the discarded transaction.
	startManualLogin()
	if err := q.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	q.waitScreen("MCP sign-in cancelled.")
	q.write("\x1b[200~PRIVATE-QUEUED\x1b[201~new-draft")
	q.waitScreen("new-draft")
	if bytes.Contains(q.raw.Bytes(), []byte("PRIVATE-")) {
		t.Fatal("cancelled sign-in exposed a queued paste to the editor")
	}
	q.write("\x03")

	location := startManualLogin()
	if err := q.cmd.Process.Signal(syscall.SIGTSTP); err != nil {
		t.Fatal(err)
	}
	q.wait("\x1b[?2004l") // bracketed paste disabled before releasing the terminal
	// Wait for the child to stop before sending SIGCONT. The terminal must
	// already be back in its original mode while the process is stopped.
	if _, err := syscall.Wait4(q.cmd.Process.Pid, nil, syscall.WUNTRACED, nil); err != nil {
		t.Fatal(err)
	}
	state, err := term.GetState(int(q.tty.Fd()))
	if err != nil || !sameTermState(state, q.original) {
		t.Fatalf("consent suspension did not restore terminal settings: %v", err)
	}
	if err := q.cmd.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	q.wait("\x1b[?2004h")
	q.wait("The browser did not open")

	// The browser can finish while the decoder is still collecting a masked
	// paste. Neither the paste nor its remaining chunks belong to the prompt.
	q.write("\x1b[200~PRIVATE-PASTE")
	callback, err := http.Get(location)
	if err != nil {
		t.Fatal("fixture callback failed")
	}
	callback.Body.Close()
	q.waitScreen("Signed in to MCP server demo.")
	q.write("PRIVATE-TAIL\x1b[201~next-draft")
	q.waitScreen("next-draft")
	if bytes.Contains(q.raw.Bytes(), []byte("PRIVATE-")) {
		t.Fatal("callback exposed a masked paste to the editor")
	}
	q.write("\x03/mcp logout demo\r")
	q.waitScreen("Removed MCP OAuth grant for demo.")
	startManualLogin()
	if err := q.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	q.finish()

	// The CLI login/logout path also needs no browser or ready connection.
	writeOAuthOpener(t, binDir, "auto", urlFile)
	loginCLI()
	if err := preferences.set(work, "demo", true); err != nil {
		t.Fatal(err)
	}
	cliLogout := exec.CommandContext(t.Context(), *reviewBinary, "mcp", "logout", "demo")
	cliLogout.Dir, cliLogout.Env = work, env
	logoutOutput, err := cliLogout.CombinedOutput()
	if err != nil || !strings.Contains(string(logoutOutput), "Removed MCP OAuth grant for demo.") {
		t.Fatalf("CLI logout failed: %v: %s", err, logoutOutput)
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

func writeOAuthOpener(t *testing.T, dir, mode, urlFile string) {
	t.Helper()
	name := "open"
	if goruntime.GOOS != "darwin" {
		name = "xdg-open"
	}
	body := "#!/bin/sh\nprintf '%s' \"$1\" > \"$OAUTH_URL_FILE\"\n"
	if mode == "auto" {
		body += "/usr/bin/curl -fsSL \"$1\" >/dev/null 2>&1 || exit 1\n"
	} else {
		body += "exit 1\n"
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}
}
