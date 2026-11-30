//go:build windows

package pibridge

import (
	"context"
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
)

func TestFromEnvAcceptsProvisionedPipe(t *testing.T) {
	target := `unix:\\.\pipe\phi-pi-0123456789abcdef0123456789abcdef`
	t.Setenv(envEndpoint, target)
	t.Setenv(envPaneID, "pane")
	t.Setenv(envProcessID, "proc")
	t.Setenv(envToken, "token")
	c := FromEnv(Snapshot{Generation: 1, SessionID: "s"})
	if c == nil {
		t.Fatal("windows refused the provisioned pipe target")
	}
	if c.endpoint != target {
		t.Fatalf("endpoint = %q, want %q", c.endpoint, target)
	}
	for _, key := range []string{envEndpoint, envPaneID, envProcessID, envToken, envAttachmentRoot} {
		if got := os.Getenv(key); got != "" {
			t.Errorf("%s not cleared: %q", key, got)
		}
	}
}

// TestDialEndpointReachesLocalPipe proves the Windows transport end to end:
// a pipe Phi could have provisioned is dialable through the same dialer the
// bridge client uses, with the backslashes passed through verbatim.
func TestDialEndpointReachesLocalPipe(t *testing.T) {
	name := fmt.Sprintf(`\\.\pipe\phi-pi-test-%d-%d`, os.Getpid(), time.Now().UnixNano())
	lis, err := winio.ListenPipe(name, nil)
	if err != nil {
		t.Fatalf("listen pipe: %v", err)
	}
	defer lis.Close()
	served := make(chan error, 1)
	go func() {
		conn, err := lis.Accept()
		if err != nil {
			served <- err
			return
		}
		defer conn.Close()
		buf := make([]byte, 4)
		if _, err := io.ReadFull(conn, buf); err != nil {
			served <- err
			return
		}
		if string(buf) != "ping" {
			served <- fmt.Errorf("server read %q, want %q", buf, "ping")
			return
		}
		_, err = conn.Write([]byte("pong"))
		served <- err
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := dialEndpoint(ctx, "unix:"+name)
	if err != nil {
		t.Fatalf("dialEndpoint: %v", err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatalf("client write: %v", err)
	}
	reply := make([]byte, 4)
	if _, err := io.ReadFull(conn, reply); err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(reply) != "pong" {
		t.Fatalf("client read %q, want %q", reply, "pong")
	}
	if err := <-served; err != nil {
		t.Fatalf("server: %v", err)
	}
}
