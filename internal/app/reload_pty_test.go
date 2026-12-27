//go:build unix

package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hypernewbie/psi/internal/session"
)

func TestActualAppReloadRetriesOriginalInput(t *testing.T) {
	const original = "original work"
	const partial = "RELOAD_PARTIAL"
	const steering = "STRANDED_STEERING"
	const initial = "INITIAL_INSTRUCTIONS_MARKER"
	const updated = "UPDATED_INSTRUCTIONS_MARKER"
	bodies := make(chan map[string]any, 2)
	releaseReply := make(chan struct{})
	stop := make(chan struct{})
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := requests.Add(1)
		var body map[string]any
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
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
		switch n {
		case 1:
			compactHoldPartial(w, req, partial, stop)
		case 2:
			select {
			case <-releaseReply:
			case <-stop:
				return
			case <-req.Context().Done():
				return
			}
			fmt.Fprint(w, compactTextTurn("RETRY_DONE"))
		default:
			t.Errorf("unexpected provider request %d", n)
		}
	}))
	defer server.Close()
	defer close(stop)

	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"local-model","defaultThinkingLevel":"off","compaction":{"enabled":false},"retry":{"enabled":false}}`)
	writeAppFile(t, filepath.Join(agentDir, "models.json"), `{"providers":{"anthropic":{"models":[{"id":"local-model","api":"anthropic-messages","baseUrl":"`+server.URL+`","contextWindow":65536,"maxTokens":4096,"input":["text"]}]}}}`)
	writeAppFile(t, filepath.Join(agentDir, "auth.json"), `{"anthropic":{"type":"api_key","key":"synthetic-key"}}`)
	instructions := filepath.Join(work, "AGENTS.md")
	writeAppFile(t, instructions, initial+"\n")
	store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: filepath.Join(home, "sessions"), AgentDir: agentDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(agentMessageUser("seed")); err != nil {
		t.Fatal(err)
	}

	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools", "--session", store.File())
	q.prompt()
	q.write(original + "\r")
	first := compactWaitBody(t, bodies)
	q.wait(partial)
	q.write(steering + "\r")
	q.waitScreen("Steering: " + steering)
	writeAppFile(t, instructions, updated+"\n")
	q.write("/reload\r")
	q.waitScreenMatch("reload accepted or returned to editor", func(text string) bool {
		return strings.Contains(text, "Cancelling the run for reload.") || strings.Contains(text, "\n/reload\n")
	})
	if !strings.Contains(q.raw.String(), "Cancelling the run for reload.") {
		t.Fatal("busy reload was returned to the editor instead of interrupting the run")
	}
	second := compactWaitBody(t, bodies)

	_, entries, _, err := session.ReadFileEntries(store.File())
	if err != nil {
		t.Fatal(err)
	}
	var turns []string
	for _, entry := range entries {
		if entry.Message == nil {
			continue
		}
		msg := entry.Message.Message
		if msg.User != nil && msg.User.Content != "seed" {
			turns = append(turns, fmt.Sprintf("user:%v", msg.User.Content))
		}
		if msg.Assistant != nil {
			text := ""
			for _, block := range msg.Assistant.Content {
				if block.Text != nil {
					text += block.Text.Text
				}
			}
			turns = append(turns, msg.Assistant.StopReason+":"+text)
		}
	}
	if want := []string{"user:" + original, "aborted:" + partial, "user:" + original}; !reflect.DeepEqual(turns, want) {
		t.Fatalf("persisted turns = %q, want %q", turns, want)
	}
	for i, check := range []struct {
		body             map[string]any
		marker, unwanted string
	}{{first, initial, updated}, {second, updated, initial}} {
		system, err := json.Marshal(check.body["system"])
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(system), check.marker) || strings.Contains(string(system), check.unwanted) {
			t.Fatalf("request %d did not use the expected instructions", i+1)
		}
		if text := compactRequestText(t, check.body); !strings.HasSuffix(text, original+"\n") || strings.Contains(text, steering) {
			t.Fatalf("request %d user text = %q", i+1, text)
		}
	}
	close(releaseReply)
	q.wait("RETRY_DONE")
	q.waitScreenMatch("restored editor draft", func(text string) bool {
		return strings.Contains(text, "\n"+steering+"\n") && !strings.Contains(text, "Steering: "+steering)
	})
	q.write("\x03")
	q.write("/quit\r")
	q.finish()
	if n := requests.Load(); n != 2 {
		t.Fatalf("provider requests = %d, want 2", n)
	}
}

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
