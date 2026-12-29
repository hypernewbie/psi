//go:build profile && windows

package app

import (
	"io"
	"os"
	"strings"
	"testing"
)

func TestProfileUnreadStderr(t *testing.T) {
	// Only replace stderr in a child. The parent also bounds a stuck write.
	if _, child := profileChild(t, ""); !child {
		return
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	original := os.Stderr
	os.Stderr = writer
	defer func() { os.Stderr = original }()

	// Verify that the writer delivers a normal notice, not just that it
	// returns when the reader stops draining the pipe.
	profileNotice("ready")
	// Exceed the pipe capacity without a reader, as in the RPC transport test.
	profileNotice(strings.Repeat("x", 1<<20))
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(reader)
	if err != nil || !strings.HasPrefix(string(data), "ready\n") {
		t.Fatalf("missing initial notice: %d bytes, %v", len(data), err)
	}
}
