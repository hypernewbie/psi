//go:build localperf

package perfhttp

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
)

func TestPerfFailedUploadCountsAsAnAttempt(t *testing.T) {
	transport := New("answer")
	client := http.Client{Transport: transport}
	const endpoint = "https://example.invalid/submit"
	failure := errors.New("interrupted upload")
	if _, err := client.Post(endpoint, "text/plain", iotest.ErrReader(failure)); !errors.Is(err, failure) {
		t.Fatalf("upload error = %v, want %v", err, failure)
	}
	// A successful retry must not make this look like a single request.
	response, err := client.Post(endpoint, "text/plain", strings.NewReader("prompt"))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if got := transport.Requests(); got != 2 {
		t.Fatalf("POST attempts = %d, want 2", got)
	}
}
