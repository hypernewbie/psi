//go:build windows

package app

import (
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func TestRPCWindowsTransportInterruptsBlockedIO(t *testing.T) {
	// Exercise a real inherited pipe rather than assuming the kernel's
	// cancellation APIs wake a synchronous writer.
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	defer reader.Close()
	pipe, err := newWindowsRPCWriter(writer)
	if err != nil {
		t.Fatal(err)
	}
	encoder := newRPCEncoder(pipe, nil)
	encoder.timeout = 100 * time.Millisecond
	done := make(chan error, 1)
	go func() { done <- encoder.Encode(map[string]any{"delta": strings.Repeat("x", 1<<20)}) }()
	select {
	case err := <-done:
		if err != os.ErrDeadlineExceeded {
			t.Errorf("full pipe write = %v, want deadline exceeded", err)
		}
	case <-time.After(8 * time.Second):
		// Break the pipe before joining so failure cannot leak the writer.
		_ = reader.Close()
		<-done
		t.Error("deadline did not interrupt the blocked pipe write")
	}
	if err := pipe.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRPCWindowsInputInterruptIsPersistent(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	input, err := newWindowsRPCReader(reader)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	if _, err := writer.Write([]byte("queued after shutdown")); err != nil {
		t.Fatal(err)
	}
	input.Interrupt()
	if n, err := input.Read(make([]byte, 32)); n != 0 || err != io.EOF {
		t.Fatalf("interrupted read = %d, %v; want EOF without dispatching queued input", n, err)
	}
}
