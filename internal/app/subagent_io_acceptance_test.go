//go:build acceptance

package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

func awaitSubagentWorker(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("worker did not settle")
		return nil
	}
}

func subagentAcceptanceStdio(t *testing.T, id string) (*subagentStdio, *subagentLink) {
	t.Helper()
	stdio, err := openSubagentStdio()
	if err != nil {
		t.Fatal(err)
	}
	link := newSubagentLink(id)
	if err := stdio.startPumps(link); err != nil {
		stdio.closeChild()
		_ = stdio.close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		link.closeInput()
		stdio.stopInput()
		stdio.closeChild()
		<-link.inputDone
		<-stdio.stdoutPumpDone()
		_ = stdio.close()
	})
	return stdio, link
}

func TestSubagentStartWriteRejectsClosedPeer(t *testing.T) {
	stdio, link := subagentAcceptanceStdio(t, "worker-closed-input")
	// No child owns stdin, so a start frame cannot be delivered.
	stdio.closeChild()
	err := link.writeStart(t.Context(), []byte("start\n"))
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("start write to closed peer = %v, want pipe error", err)
	}
}

func TestSubagentInterruptedStartWriteSettles(t *testing.T) {
	stdio, link := subagentAcceptanceStdio(t, "worker-stalled-input")
	stdin, _ := stdio.childSpec()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- link.writeStart(ctx, bytes.Repeat([]byte{'x'}, subagentMaxFrameBytes)) }()
	// Read a byte to establish that the writer is active. The rest cannot fit
	// in the native pipe buffer; keep the peer open without draining it.
	if _, err := io.ReadFull(stdin, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := awaitSubagentWorker(t, result); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted start write = %v, want cancellation", err)
	}
	link.closeInput()
	stdio.stopInput()
	select {
	case <-link.inputDone:
		if link.inputErr == nil {
			t.Fatal("stalled write reported successful delivery")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("input pump did not stop with peer still open")
	}
}
