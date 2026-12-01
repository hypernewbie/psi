//go:build windows

package pibridge

import (
	"context"
	"fmt"
	"io"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	pibridgepb "github.com/hypernewbie/psi/internal/pibridge/pb"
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

// pipeHandshakePhi is the smallest server that can accept a bridge Hello:
// it records the first envelope and answers Accepted, then holds the stream
// until the client goes away. It mirrors the handshake half of the
// unix-socket fakePhi in client_test.go, over a named pipe instead.
type pipeHandshakePhi struct {
	pibridgepb.UnimplementedIntegrationServer

	mu     sync.Mutex
	hellos []*pibridgepb.PiToPhi
	mds    []metadata.MD
}

func (f *pipeHandshakePhi) snapshot() (hellos []*pibridgepb.PiToPhi, mds []metadata.MD) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*pibridgepb.PiToPhi(nil), f.hellos...), append([]metadata.MD(nil), f.mds...)
}

func (f *pipeHandshakePhi) Connect(stream pibridgepb.Integration_ConnectServer) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	md, _ := metadata.FromIncomingContext(stream.Context())
	f.mu.Lock()
	f.hellos = append(f.hellos, first)
	f.mds = append(f.mds, md)
	f.mu.Unlock()
	hello := first.GetHello()
	if err := stream.Send(&pibridgepb.PhiToPi{
		PaneId:            first.GetPaneId(),
		ProcessId:         first.GetProcessId(),
		RuntimeGeneration: first.GetRuntimeGeneration(),
		Payload: &pibridgepb.PhiToPi_Accepted{Accepted: &pibridgepb.Accepted{
			ProtocolVersion:   protocolVersion,
			Capabilities:      hello.GetCapabilities(),
			RuntimeGeneration: first.GetRuntimeGeneration(),
			RuntimeId:         hello.GetRuntimeId(),
		}},
	}); err != nil {
		return err
	}
	<-stream.Context().Done()
	return stream.Context().Err()
}

func (f *pipeHandshakePhi) waitForHello(t *testing.T) (*pibridgepb.PiToPhi, metadata.MD) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if hellos, mds := f.snapshot(); len(hellos) == 1 {
			return hellos[0], mds[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	hellos, _ := f.snapshot()
	t.Fatalf("timed out waiting for hello (hellos=%d)", len(hellos))
	return nil, nil
}

// TestBridgeHandshakeOverNamedPipe proves the Windows transport end to end:
// a pipe Phi could have provisioned is dialable through the same dialer the
// bridge client uses, with the backslashes passed through verbatim.
// TestClientHelloOverNamedPipe runs the real bridge client (FromEnv through
// the gRPC handshake) against a pipe listener. The raw-byte test above
// proves winio dials; this one proves the Hello the picker gates on
// survives the pipe transport with its identity metadata intact.
func TestClientHelloOverNamedPipe(t *testing.T) {
	name := fmt.Sprintf(`\\.\pipe\phi-pi-handshake-%d-%d`, os.Getpid(), time.Now().UnixNano())
	lis, err := winio.ListenPipe(name, nil)
	if err != nil {
		t.Fatalf("listen pipe: %v", err)
	}
	fake := &pipeHandshakePhi{}
	gs := grpc.NewServer()
	pibridgepb.RegisterIntegrationServer(gs, fake)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)

	t.Setenv(envEndpoint, "unix:"+name)
	t.Setenv(envPaneID, "pane-9")
	t.Setenv(envProcessID, "proc-9")
	t.Setenv(envToken, "token-9")
	c := FromEnv(Snapshot{Generation: 3, SessionID: "session-9"})
	if c == nil {
		t.Fatal("pipe endpoint produced no client")
	}
	c.Start()
	t.Cleanup(c.Close)

	hello, md := fake.waitForHello(t)
	if hello.GetPaneId() != "pane-9" || hello.GetProcessId() != "proc-9" || hello.GetRuntimeGeneration() != 3 {
		t.Fatalf("envelope mismatch: %+v", hello)
	}
	if got := md.Get(metadataToken); len(got) != 1 || got[0] != "token-9" {
		t.Fatalf("token metadata = %v", got)
	}
	if hello.GetHello().GetSessionId() != "session-9" {
		t.Fatalf("hello mismatch: %+v", hello.GetHello())
	}
}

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
