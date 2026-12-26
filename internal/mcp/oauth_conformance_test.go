//go:build mcpconformance

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/secretmem"
	"github.com/hypernewbie/psi/internal/tools"
)

var conformanceResults = flag.String("conformance-results", "", "directory for completed MCP auth scenarios")

// TestConformanceClient is invoked by @modelcontextprotocol/conformance@0.1.16.
// The runner appends the fixture URL and selects one scenario via the environment.
func TestConformanceClient(t *testing.T) {
	scenario := os.Getenv("MCP_CONFORMANCE_SCENARIO")
	if scenario == "" && flag.NArg() == 0 && *conformanceResults == "" {
		t.Skip("requires the MCP conformance runner")
	}
	if flag.NArg() != 1 {
		t.Fatal("expected one conformance fixture URL")
	}
	switch scenario {
	case "auth/metadata-default", "auth/metadata-var1", "auth/metadata-var2", "auth/metadata-var3",
		"auth/basic-cimd", "auth/scope-from-www-authenticate", "auth/scope-from-scopes-supported",
		"auth/scope-omitted-when-undefined", "auth/scope-step-up", "auth/scope-retry-limit",
		"auth/token-endpoint-auth-basic", "auth/token-endpoint-auth-post", "auth/token-endpoint-auth-none",
		"auth/pre-registration":
	default:
		t.Fatal("expected a scenario from the pinned conformance auth suite")
	}
	resource, err := conformanceURL(flag.Arg(0))
	if err != nil || resource.EscapedPath() != "/mcp" || resource.RawQuery != "" || resource.ForceQuery {
		t.Fatal("expected an HTTP loopback /mcp fixture URL")
	}

	checkConformanceScenario(t, scenario, resource)
	// The pinned suite counts server checks but discards client exit codes.
	// Record only the allowlisted scenario name, after all client checks and
	// manager shutdown. Never reuse a marker from a previous run.
	if *conformanceResults != "" {
		if err := os.Mkdir(filepath.Join(*conformanceResults, filepath.Base(scenario)), 0o700); err != nil {
			t.Fatal("could not record conformance scenario completion")
		}
	}
}

// Run the same binary as the suite. Only a literal registration that completes
// login and the tool call may leave a marker.
func TestConformanceClientCompletion(t *testing.T) {
	f := newOAuthPreregFixture(t, true, "client_secret_basic")
	results := t.TempDir()
	marker := filepath.Join(results, "pre-registration")
	t.Setenv("MCP_CONFORMANCE_SCENARIO", "auth/pre-registration")
	run := func() error {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestConformanceClient$", "-conformance-results", results, f.resource)
		return cmd.Run()
	}
	// Interpolation would yield valid credentials if the guard regressed.
	t.Setenv("PSI_TEST_CLIENT_SECRET", "fixture-secret")
	t.Setenv("MCP_CONFORMANCE_CONTEXT", `{"client_id":"fixture-client","client_secret":"${PSI_TEST_CLIENT_SECRET}"}`)
	var exit *exec.ExitError
	if err := run(); !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("expected client to reject interpolation, got %v", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed client must not report completion")
	}
	t.Setenv("MCP_CONFORMANCE_CONTEXT", `{"client_id":"fixture-client","client_secret":"fixture-secret"}`)
	if err := run(); err != nil {
		t.Fatalf("preregistered fixture client failed: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("successful client did not report completion")
	}
}

func checkConformanceScenario(t *testing.T, scenario string, resource *url.URL) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	client := &http.Client{
		Transport: oauthGuardedTransport(oauthLoopback, Options{Input: defaultOAuthTestInput()}),
		Timeout:   10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	defer client.CloseIdleConnections()

	profile := t.TempDir()
	if err := os.Chmod(profile, 0o700); err != nil {
		t.Fatal("could not make the fixture profile private")
	}
	configPath := filepath.Join(profile, "mcp.json")
	authPath := filepath.Join(profile, "mcp-auth.json")
	const serverName = "fixture"
	oauth := map[string]string{}
	if scenario == "auth/pre-registration" {
		setConformanceClientRegistration(t, ctx, client, resource, oauth)
	}
	config, err := json.Marshal(map[string]any{"mcpServers": map[string]any{
		serverName: map[string]any{"url": resource.String(), "exposure": "direct", "oauth": oauth},
	}})
	if err != nil {
		t.Fatal("could not encode fixture configuration")
	}
	err = os.WriteFile(configPath, config, 0o600)
	secretmem.Wipe(config)
	if err != nil {
		t.Fatal("could not write fixture configuration")
	}

	manager := NewManager(Options{Input: Input{UserPath: configPath, AuthPath: authPath, Cwd: profile, ReadAvailable: true}, Version: "test"})
	defer func() { manager.Stop(); manager.Wait() }()
	if err := manager.PrepareLogin(serverName); err != nil {
		t.Fatalf("fixture login preparation failed (%s)", ErrorClass(err))
	}
	var authorizations atomic.Int32
	interaction := func(ctx context.Context, authorizationURL string, _ <-chan OAuthResult, parse func([]byte) (*OAuthResult, error)) (*OAuthResult, error) {
		if authorizations.Add(1) != 1 {
			return nil, errors.New("unexpected repeat authorization")
		}
		// Treat the fixture's redirect as a manual paste. Never follow it or
		// display either URL; the production parser validates the callback.
		resp, err := conformanceGET(ctx, client, authorizationURL)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusFound {
			return nil, errors.New("fixture authorization did not return a redirect")
		}
		// net/http retains the header string. We own only the parser input.
		redirect := []byte(resp.Header.Get("Location"))
		defer secretmem.Wipe(redirect)
		return parse(redirect)
	}
	err = manager.Login(ctx, serverName, interaction)
	const toolName = "mcp__fixture__test_tool"
	tool, published := manager.Snapshot().Find(toolName)
	if authorizations.Load() != 1 {
		t.Fatalf("expected exactly one consent attempt, got %d (login class %q)", authorizations.Load(), ErrorClass(err))
	}
	if scenario == "auth/scope-retry-limit" {
		if ErrorClass(err) != "login-required" || published {
			t.Fatal("repeated insufficient scope did not end login without publication")
		}
		return
	}
	if err != nil || !published || tool.RawName != "test-tool" {
		t.Fatalf("fixture login did not publish test-tool (login class %q)", ErrorClass(err))
	}
	result := manager.Call(ctx, tool, tools.Invocation{Name: tool.Name})
	if scenario == "auth/scope-step-up" {
		if !result.IsError || len(result.Content) != 1 || result.Content[0].Text != "MCP tool fixture/test-tool failed (login-required)" || authorizations.Load() != 1 {
			t.Fatal("the tool's scope challenge did not fail without starting consent")
		}
		return
	}
	if result.IsError || len(result.Content) != 1 || result.Content[0].Type != "text" || result.Content[0].Text != "test" {
		t.Fatal("published test-tool did not return the fixture result")
	}
}

func conformanceURL(raw string) (*url.URL, error) {
	u, err := validateEndpoint(raw)
	if err != nil || u.Scheme != "http" || u.Port() == "" || !isLoopbackHost(u.Hostname()) {
		return nil, errors.New("invalid conformance fixture endpoint")
	}
	return u, nil
}

func conformanceGET(ctx context.Context, client *http.Client, rawURL string) (*http.Response, error) {
	if _, err := conformanceURL(rawURL); err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errors.New("invalid conformance fixture endpoint")
	}
	resp, err := client.Do(request)
	if err != nil {
		return nil, errors.New("conformance fixture GET failed")
	}
	return resp, nil
}

func setConformanceClientRegistration(t *testing.T, ctx context.Context, client *http.Client, resource *url.URL, oauth map[string]string) {
	t.Helper()
	// The runner passes synthetic credentials only for this scenario. The
	// separate fixture issuer must be pinned before supplying the secret.
	var registration struct {
		ID     string `json:"client_id"`
		Secret string `json:"client_secret"`
	}
	// The environment and JSON decoder retain string copies. Wipe only
	// the byte buffer this test owns.
	data := []byte(os.Getenv("MCP_CONFORMANCE_CONTEXT"))
	defer secretmem.Wipe(data)
	if json.Unmarshal(data, &registration) != nil || registration.ID == "" || registration.Secret == "" {
		t.Fatal("missing preregistered conformance client")
	}
	// The fixture supplies a literal, not a request to run a command or read
	// another environment variable through the production config resolver.
	if isCommand(registration.Secret) || variablePattern.MatchString(registration.Secret) {
		t.Fatal("conformance client secret must be literal")
	}
	prmURL := *resource
	prmURL.Path = "/.well-known/oauth-protected-resource/mcp"
	resp, err := conformanceGET(ctx, client, prmURL.String())
	if err != nil {
		t.Fatal("could not fetch preregistration fixture metadata")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatal("preregistration fixture metadata request failed")
	}
	var prm struct {
		Resource string   `json:"resource"`
		Issuers  []string `json:"authorization_servers"`
	}
	body, err := readBounded(resp.Body, maxOAuthStoreSize)
	defer secretmem.Wipe(body)
	if err != nil || json.Unmarshal(body, &prm) != nil || prm.Resource != resource.String() || len(prm.Issuers) != 1 {
		t.Fatal("invalid preregistration fixture metadata")
	}
	issuer, err := conformanceURL(prm.Issuers[0])
	if err != nil || issuer.RawQuery != "" || issuer.ForceQuery {
		t.Fatal("expected a loopback preregistration fixture issuer")
	}
	oauth["issuer"] = issuer.String()
	oauth["clientId"] = registration.ID
	oauth["clientSecret"] = registration.Secret
}
