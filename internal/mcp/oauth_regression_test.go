package mcp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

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
	conn := &connection{}
	conn.errClass.Store("")
	handler := &explicitOAuthHandler{attempt: attempt, server: server, conn: conn}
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

func TestOAuthLostExchangeResponseDoesNotReplay(t *testing.T) {
	const endpoint = "https://issuer.example/token"
	calls := 0
	transport := &oauthBackendTransport{policy: oauthPublic, base: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		_ = req.Body.Close()
		return nil, errors.New("fixture connection lost after sending request")
	})}
	transport.allowPost(endpoint)
	for range 2 {
		body := &closeTrackingBody{closed: make(chan struct{})}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, body)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := transport.RoundTrip(req); err == nil {
			t.Fatal("unexpected token exchange success")
		}
		select {
		case <-body.closed:
		default:
			t.Error("request body was not closed")
		}
	}
	if calls != 1 {
		t.Fatalf("sent %d token requests, want exactly one", calls)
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
