//go:build unix

package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/hypernewbie/psi/internal/testutil"
)

func TestActualLiveMarkdown(t *testing.T) {
	if *reviewBinary == "" {
		t.Skip("set -psi-test-binary to run the delivered executable")
	}
	for _, tc := range []struct {
		name, firstDelta, preview, continuation, complete, finishDelta, marker string
	}{
		{"fence", "~~~go\nfunc greet() {", "func greet() {", "\n", "func greet() {", "~~~\nFENCE_DONE", "FENCE_DONE"},
		{"prose", "First words", "First words", " and more", "First words and more", "\n\nPROSE_DONE", "PROSE_DONE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, work := t.TempDir(), t.TempDir()
			agentDir := filepath.Join(home, "agent")
			allowNewline, allowClose := make(chan struct{}), make(chan struct{})
			releaseNewline := sync.OnceFunc(func() { close(allowNewline) })
			releaseClose := sync.OnceFunc(func() { close(allowClose) })
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if requests.Add(1) != 1 || r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
					t.Error("unexpected request to the synthetic provider")
					http.Error(w, "unexpected request", http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				flush := w.(http.Flusher).Flush
				delta := func(text string) {
					fmt.Fprintf(w, "event: content_block_delta\ndata: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":%q}}\n\n", text)
					flush()
				}
				fmt.Fprint(w, "event: message_start\ndata: {\"message\":{\"id\":\"synthetic\",\"model\":\"m\",\"usage\":{\"input_tokens\":1}}}\n\n")
				fmt.Fprint(w, "event: content_block_start\ndata: {\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
				delta(tc.firstDelta)
				select {
				case <-allowNewline:
				case <-r.Context().Done():
					return
				}
				delta(tc.continuation)
				select {
				case <-allowClose:
				case <-r.Context().Done():
					return
				}
				delta(tc.finishDelta)
				fmt.Fprint(w, "event: content_block_stop\ndata: {\"index\":0}\n\n")
				fmt.Fprint(w, "event: message_delta\ndata: {\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n")
				fmt.Fprint(w, "event: message_stop\ndata: {}\n\n")
				flush()
			}))
			defer server.Close()
			defer releaseClose()
			defer releaseNewline()
			reviewSettings(t, agentDir, server.URL)
			q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools")
			ready := func(screen *testutil.VTModel) bool {
				return semanticEditorReady(screen) && !screen.Modes["?2026"]
			}
			waitScreenState(q, "initial editor", ready)
			q.write("show the fixture\r")
			q.waitScreen(tc.preview)
			t.Logf("%s prefix visible before continuation", tc.name)
			releaseNewline()
			// Only prose changes visible text. The console test isolates the
			// newline frame; a provider flush cannot acknowledge a PTY draw.
			if tc.name == "prose" {
				q.waitScreen(tc.complete)
			}
			releaseClose()
			waitScreenState(q, "settled reply and editor", func(screen *testutil.VTModel) bool {
				return settledEditor(screen) && strings.Contains(screen.Text(), tc.marker)
			})
			checkTranscriptOrder(t, transcriptText(q.screen), tc.complete, tc.marker)
			const draft = "DRAFT_AFTER_REPLY"
			q.write(draft)
			waitScreenState(q, "next draft", func(screen *testutil.VTModel) bool {
				return ready(screen) && strings.Contains(screen.Text(), draft)
			})
			checkTranscriptOrder(t, transcriptText(q.screen), tc.complete, tc.marker)
			t.Logf("%s and final marker remain exactly once after next edit", tc.name)
			q.write("\x15")
			waitScreenState(q, "cleared draft", func(screen *testutil.VTModel) bool {
				return ready(screen) && !strings.Contains(screen.Text(), draft)
			})
			q.write("/quit\r")
			q.finish()
			if requests.Load() != 1 {
				t.Fatalf("provider received %d requests, want 1", requests.Load())
			}
		})
	}
	t.Run("reasoning pause", checkLiveReasoningPause)
	t.Run("separate response starts", checkLiveResponseStarts)
}

func checkLiveReasoningPause(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	release := make(chan struct{})
	allowAnswer := sync.OnceFunc(func() { close(release) })
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) != 1 {
			t.Error("unexpected request after the reasoning pause")
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: message_start\ndata: {\"message\":{\"id\":\"reasoning\",\"model\":\"m\",\"usage\":{\"input_tokens\":1}}}\n\n"+
			"event: content_block_start\ndata: {\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n"+
			"event: content_block_delta\ndata: {\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"VISIBLE_BEFORE_ANSWER\"}}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		fmt.Fprint(w, "event: content_block_stop\ndata: {\"index\":0}\n\n"+
			"event: content_block_start\ndata: {\"index\":1,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"+
			"event: content_block_delta\ndata: {\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"ANSWER_DONE\"}}\n\n"+
			"event: content_block_stop\ndata: {\"index\":1}\n\n"+
			"event: message_delta\ndata: {\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n"+
			"event: message_stop\ndata: {}\n\n")
	}))
	defer server.Close()
	defer allowAnswer()
	reviewSettings(t, agentDir, server.URL)
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools")
	waitScreenState(q, "initial editor", semanticEditorReady)
	q.write("reason before you answer\r")
	q.waitScreen("VISIBLE_BEFORE_ANSWER")
	allowAnswer()
	waitScreenState(q, "settled reasoning and answer", func(screen *testutil.VTModel) bool {
		return settledEditor(screen) && strings.Contains(screen.Text(), "ANSWER_DONE")
	})
	checkTranscriptOrder(t, transcriptText(q.screen), "VISIBLE_BEFORE_ANSWER", "ANSWER_DONE")
	q.write("/quit\r")
	q.finish()
}

func checkLiveResponseStarts(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		switch calls.Add(1) {
		case 1:
			fmt.Fprint(w, anthropicPTYText("**FIRST"))
		case 2:
			fmt.Fprint(w, anthropicPTYText("SECOND**"))
		default:
			t.Error("unexpected request in two-step loop")
			http.Error(w, "unexpected turn", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	reviewSettings(t, agentDir, server.URL)
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools")
	waitScreenState(q, "initial editor", semanticEditorReady)
	q.write("/loop 2 check\r")
	waitScreenState(q, "second loop answer and ready editor", func(screen *testutil.VTModel) bool {
		return settledEditor(screen) && strings.Contains(screen.Text(), "SECOND")
	})
	checkTranscriptOrder(t, transcriptText(q.screen), "**FIRST", "SECOND**")
	if calls.Load() != 2 {
		t.Fatalf("two-step loop made %d requests, want 2", calls.Load())
	}
	q.write("/quit\r")
	q.finish()
}
