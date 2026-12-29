//go:build unix

package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/hypernewbie/psi/internal/session"
)

func TestActualAppReloadBump(t *testing.T) {
	bodies := make(chan map[string]any, 2)
	stop := make(chan struct{})
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := requests.Add(1)
		var body map[string]any
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Errorf("decode bump request: %v", err)
			return
		}
		select {
		case bodies <- body:
		case <-stop:
			return
		case <-req.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			compactHoldPartial(w, req, "BUMP_PARTIAL", stop)
			return
		}
		fmt.Fprint(w, compactTextTurn("BUMP_RETRY_REPLY"))
	}))
	defer server.Close()
	defer close(stop)
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	bumpReviewSettings(t, agentDir, server.URL)
	store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: filepath.Join(home, "sessions"), AgentDir: agentDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	const original = "existing bump question"
	appendBumpUser(t, store, original)
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools", "--session", store.File())
	q.prompt()
	q.write("/b\r")
	first := compactWaitBody(t, bodies)
	q.wait("BUMP_PARTIAL")
	q.write("/reload\r")
	q.wait("Cancelling the run for reload.")
	second := compactWaitBody(t, bodies)
	q.wait("BUMP_RETRY_REPLY")
	q.prompt()
	q.write("/dequeue\r")
	q.wait("No queued messages to restore")
	q.write("/quit\r")
	q.finish()
	if n := requests.Load(); n != 2 {
		t.Fatalf("bump requests = %d, want 2", n)
	}
	for _, body := range []map[string]any{first, second} {
		if text := compactRequestText(t, body); text != original+"\n" {
			t.Fatalf("bump user content = %q, want only the existing question", text)
		}
	}
	_, entries, _, err := session.ReadFileEntries(store.File())
	if err != nil {
		t.Fatal(err)
	}
	users := 0
	for _, entry := range entries {
		if entry.Message != nil && entry.Message.Message.User != nil {
			users++
		}
	}
	if users != 1 {
		t.Fatalf("bump left %d user records, want the original only", users)
	}
}
