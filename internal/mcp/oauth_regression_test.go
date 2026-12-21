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
