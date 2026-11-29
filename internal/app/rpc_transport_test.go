//go:build unix

package app

import (
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestRPCUnixTransportRestoresSharedFlagsAndClosesOnExec(t *testing.T) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	conn := os.NewFile(uintptr(fds[0]), "rpc socket")
	t.Cleanup(func() { conn.Close(); unix.Close(fds[1]) })
	fd := conn.Fd()
	before, err := unix.FcntlInt(fd, unix.F_GETFL, 0)
	if err != nil || before&unix.O_NONBLOCK != 0 {
		t.Fatalf("fixture must start blocking: flags = %x, error = %v", before, err)
	}
	transport, err := openUnixRPCTransport(conn, conn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := transport.Close(); err != nil {
			t.Error(err)
		}
		if after, err := unix.FcntlInt(fd, unix.F_GETFL, 0); err != nil || after != before {
			t.Errorf("inherited flags after close = %x, %v; want %x", after, err, before)
		}
	}()
	for _, owned := range []int{transport.in.(*unixRPCReader).fd, transport.out.(*unixRPCWriter).fd} {
		flags, err := unix.FcntlInt(uintptr(owned), unix.F_GETFD, 0)
		if err != nil || flags&unix.FD_CLOEXEC == 0 {
			t.Errorf("owned descriptor %d can leak into a tool child: flags = %x, error = %v", owned, flags, err)
		}
	}

	// An expired frame must not write even if the peer is ready.
	writer := transport.out.(*unixRPCWriter)
	if err := writer.SetWriteDeadline(time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, err := writer.Write([]byte("late frame")); n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("expired write = %d, %v; want no bytes and deadline exceeded", n, err)
	}
}

func TestRPCUnixInputInterruptIsPersistent(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	transport, err := openUnixRPCTransport(reader, writer)
	if err != nil {
		t.Fatal(err)
	}
	defer transport.Close()
	if _, err := writer.Write([]byte("queued after shutdown")); err != nil {
		t.Fatal(err)
	}
	transport.InterruptInput()
	if n, err := transport.in.Read(make([]byte, 32)); n != 0 || err != io.EOF {
		t.Fatalf("interrupted read = %d, %v; want EOF without dispatching queued input", n, err)
	}
}
