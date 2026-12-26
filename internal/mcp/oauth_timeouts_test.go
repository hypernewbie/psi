package mcp

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestOAuthDialReservesTimeForNextAddress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, peer := net.Pipe()
		defer client.Close()
		defer peer.Close()
		transport := oauthGuardedTransport(oauthLoopback, Options{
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
		if err != nil || conn != client || time.Since(started) == 0 || time.Since(started) >= oauthDialTimeout {
			t.Fatalf("did not reach the second address within the shared synthetic deadline: %v", err)
		}
	})
}

func TestOAuthLogoutStopsWaitingForReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := NewManager(Options{})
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
				<-time.After(2 * oauthCleanupTimeout)
				return nil
			})
			close(loginDone)
		}()
		<-inReplace
		start := time.Now()
		removed, err := manager.Logout(t.Context(), server.Name)
		if removed || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "logout did not remove the grant") {
			t.Fatalf("logout during replacement: removed=%v, error=%v", removed, err)
		}
		if !errors.Is(loginCtx.Err(), context.Canceled) || time.Since(start) != oauthCleanupTimeout {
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
