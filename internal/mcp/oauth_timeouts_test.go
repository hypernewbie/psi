package mcp

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hypernewbie/psi/internal/config"
	"golang.org/x/oauth2"
)

func TestOAuthLoginRespectsProjectDisable(t *testing.T) {
	input := Input{UserPath: writeTestFile(t, t.TempDir(), "mcp.json", `{"mcpServers":{"demo":{"url":"https://example.test/mcp","oauth":{}}}}`)}
	manager := NewManager(Options{Input: input, ProjectDisabled: map[string]bool{"demo": true}})
	t.Cleanup(manager.Stop)
	if err := manager.PrepareLogin("demo"); ErrorClass(err) != "permission" {
		t.Fatalf("standalone login preparation for disabled server returned %v", err)
	}

	manager.Reload(input)
	manager.applyReload(dequeueManagementTestReload(t, manager))
	interact := func(context.Context, string, <-chan OAuthResult, func([]byte) (*OAuthResult, error)) (*OAuthResult, error) {
		t.Fatal("disabled server reached consent")
		return nil, nil
	}
	if err := manager.Login(t.Context(), "demo", interact); ErrorClass(err) != "permission" {
		t.Fatalf("interactive login for disabled server returned %v", err)
	}
}

func TestOAuthLogoutStopsWaitingForLogin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const budget = 2 * time.Second
		manager := NewManager(Options{Input: Input{OAuthTimeouts: config.MCPOAuthTimeouts{Cleanup: budget}}})
		defer manager.Stop()
		loginCtx, cancelLogin := context.WithCancel(t.Context())
		defer cancelLogin()
		done := make(chan struct{})
		defer close(done)
		manager.servers["demo"] = &serverState{
			cfg:         Server{Name: "demo", Source: "user", Enabled: true, OAuth: &OAuthConfig{}},
			loginCancel: cancelLogin, loginDone: done,
		}
		start := time.Now()
		status, err := manager.Logout(t.Context(), "demo")
		if status.Removed || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "logout did not remove the grant") {
			t.Fatalf("logout while sign-in was stuck = %+v, %v", status, err)
		}
		if !errors.Is(loginCtx.Err(), context.Canceled) || time.Since(start) != budget {
			t.Fatal("logout did not cancel sign-in and honor the configured cleanup limit")
		}
		interact := func(context.Context, string, <-chan OAuthResult, func([]byte) (*OAuthResult, error)) (*OAuthResult, error) {
			t.Fatal("a second sign-in reached consent before the first worker stopped")
			return nil, nil
		}
		if err := manager.Login(t.Context(), "demo", interact); ErrorClass(err) != "busy" {
			t.Fatalf("sign-in after an unconfirmed logout returned %v, want busy", err)
		}
	})
}

func TestOAuthRefreshRequestDeadlineIncludesResponseBody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const resource = "http://127.0.0.1/mcp"
		const requestBudget = 2 * time.Second
		bodyStarted := make(chan struct{})
		client, peer := net.Pipe()
		defer client.Close()
		defer peer.Close()
		go func() {
			defer peer.Close()
			req, err := http.ReadRequest(bufio.NewReader(peer))
			if err != nil {
				t.Error("fixture could not read refresh request")
				return
			}
			_, err = io.Copy(io.Discard, req.Body)
			req.Body.Close()
			if err != nil {
				t.Error("fixture could not drain refresh request")
				return
			}
			// Deliver headers and part of a body, then wait for the client to close.
			if _, err := io.WriteString(peer, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 20\r\n\r\n{"); err != nil {
				t.Error("fixture could not start refresh response")
				return
			}
			close(bodyStarted)
			_, _ = io.Copy(io.Discard, peer)
		}()
		opts := Options{
			Input: Input{OAuthTimeouts: config.MCPOAuthTimeouts{Request: requestBudget}},
			resolve: func(context.Context, string) ([]net.IPAddr, error) {
				return []net.IPAddr{{IP: net.IPv4(127, 0, 0, 1)}}, nil
			},
			dial: func(context.Context, string, string) (net.Conn, error) { return client, nil },
		}
		grant := oauthGrant{
			TokenURL: "http://127.0.0.1/token", ClientID: "fixture-client", AuthStyle: oauth2.AuthStyleInParams,
			Token: oauthTokenRecord{RefreshToken: "fixture-refresh-token"},
		}
		start := time.Now()
		_, err := refreshOAuthGrant(t.Context(), grant, Server{URL: resource}, opts)
		select {
		case <-bodyStarted:
		default:
			t.Fatal("refresh ended before receiving the response")
		}
		if ErrorClass(err) != "timeout" || time.Since(start) != requestBudget {
			t.Fatalf("stalled refresh returned class %q after %v, want timeout after %v", ErrorClass(err), time.Since(start), requestBudget)
		}
	})
}

func TestOAuthCLIManagerShutdownStopsWaitingForWorker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := NewManager(Options{})
		manager.pending = 1 // One worker has not returned from cleanup.
		defer manager.workerDone()
		const budget = 2 * time.Second
		ctx, cancel := context.WithTimeout(t.Context(), budget)
		defer cancel()
		start := time.Now()
		if err := manager.StopAndWait(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("shutdown returned %v, want deadline exceeded", err)
		}
		if time.Since(start) != budget || !errors.Is(manager.ctx.Err(), context.Canceled) {
			t.Fatal("shutdown did not stop the manager and honor the caller's deadline")
		}
	})
}
