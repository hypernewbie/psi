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

func TestOAuthDialReservesTimeForNextAddress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, peer := net.Pipe()
		defer client.Close()
		defer peer.Close()
		transport := oauthGuardedTransport(oauthLoopback, Options{
			Input: defaultOAuthTestInput(),
			resolve: func(context.Context, string) ([]net.IPAddr, error) {
				return []net.IPAddr{{IP: net.IPv6loopback}, {IP: net.IPv4(127, 0, 0, 1)}}, nil
			},
			dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				switch address {
				case "[::1]:443":
					<-ctx.Done() // The first address never responds.
					return nil, ctx.Err()
				case "127.0.0.1:443":
					return client, ctx.Err()
				default:
					t.Fatalf("unexpected destination %q", address)
					return nil, context.Canceled
				}
			},
		})
		started := time.Now()
		conn, err := transport.DialContext(t.Context(), "tcp", "localhost:443")
		if err != nil || conn != client || time.Since(started) == 0 || time.Since(started) >= defaultOAuthTestInput().OAuthTimeouts.Dial {
			t.Fatalf("did not reach the second address within the shared synthetic deadline: %v", err)
		}
	})
}

func TestOAuthLogoutStopsWaitingForReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const budget = 2 * time.Second
		manager := NewManager(Options{Input: Input{OAuthTimeouts: config.MCPOAuthTimeouts{Cleanup: budget}}})
		defer manager.Stop()
		loginCtx, cancelLogin := context.WithCancel(t.Context())
		defer cancelLogin()
		server := Server{Name: "demo", Source: "user", Enabled: true, OAuth: &OAuthConfig{}}
		loginDone := make(chan struct{})
		state := &serverState{cfg: server, epoch: 1, setupActive: true, loginCancel: cancelLogin, loginDone: loginDone}
		manager.servers[server.Name] = state
		manager.lastEpoch = state.epoch
		attempt := &oauthLoginAttempt{manager: manager, server: server, epoch: state.epoch}
		inReplace := make(chan struct{})
		replaceDone := make(chan error, 1)
		go func() {
			replaceDone <- attempt.replace(loginCtx, "staged", "target", func(_, _ string) error {
				close(inReplace)
				// If a regression holds the manager mutex here, release it
				// after the logout budget so the elapsed assertion can fail.
				<-time.After(2 * budget)
				return nil
			})
			close(loginDone)
		}()
		<-inReplace
		start := time.Now()
		status, err := manager.Logout(t.Context(), server.Name)
		if status.Removed || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "logout did not remove the grant") {
			t.Fatalf("logout during replacement: removed=%v, error=%v", status.Removed, err)
		}
		if !errors.Is(loginCtx.Err(), context.Canceled) || time.Since(start) != budget {
			t.Fatal("logout did not cancel sign-in and bound its wait during replacement")
		}
		interaction := func(context.Context, string, <-chan OAuthResult, func([]byte) (*OAuthResult, error)) (*OAuthResult, error) {
			t.Error("a second sign-in reached consent before the first worker stopped")
			return nil, context.Canceled
		}
		if err := manager.Login(t.Context(), server.Name, interaction); ErrorClass(err) != "busy" {
			t.Fatalf("sign-in after unconfirmed logout returned %v, want busy", err)
		}
		if err := <-replaceDone; err != nil {
			t.Fatalf("authorized replacement failed: %v", err)
		}
		if attempt.current() {
			t.Fatal("logout did not retire the old login epoch")
		}
		if err := attempt.replace(loginCtx, "staged", "target", func(_, _ string) error {
			t.Error("retired login reached the filesystem")
			return nil
		}); ErrorClass(err) != "cancelled" {
			t.Fatalf("retired replacement returned %v, want cancelled", err)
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
		input := defaultOAuthTestInput()
		input.OAuthTimeouts.Request = requestBudget
		opts := Options{
			Input: input,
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

func TestOAuthRevocationDoesNotWaitForResponseBody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const origin = "http://127.0.0.1"
		client, peer := net.Pipe()
		defer client.Close()
		finished := make(chan struct{})
		defer close(finished)
		go func() {
			defer peer.Close()
			req, err := http.ReadRequest(bufio.NewReader(peer))
			if err != nil {
				t.Error("fixture could not read revocation request")
				return
			}
			_, err = io.Copy(io.Discard, req.Body)
			req.Body.Close()
			if err != nil {
				t.Error("fixture could not drain revocation request")
				return
			}
			// The status is conclusive, but the advertised body never arrives.
			if _, err := io.WriteString(peer, "HTTP/1.1 200 OK\r\nContent-Length: 1\r\n\r\n"); err != nil {
				t.Error("fixture could not send revocation status")
				return
			}
			<-finished
		}()
		opts := Options{
			Input: defaultOAuthTestInput(),
			dial:  func(context.Context, string, string) (net.Conn, error) { return client, nil },
		}
		grant := oauthGrant{
			RevocationURL: origin + "/revoke", ClientID: "fixture-client",
			Token: oauthTokenRecord{RefreshToken: "fixture-refresh-token"},
		}
		started := time.Now()
		status := revokeOAuthGrant(t.Context(), grant, Server{URL: origin + "/mcp"}, opts)
		if status != LogoutRevocationAccepted || time.Since(started) != 0 {
			t.Fatalf("revocation did not return on headers: status=%q, synthetic wait=%v", status, time.Since(started))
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
