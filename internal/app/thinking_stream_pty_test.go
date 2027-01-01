//go:build unix

package app

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/testutil"
)

func countThinkingLabelRows(text string) int {
	count := 0
	for row := range strings.SplitSeq(text, "\n") {
		if strings.TrimSpace(row) == "Thinking..." {
			count++
		}
	}
	return count
}

func TestCountThinkingLabelRowsIgnoresFooter(t *testing.T) {
	const footer = "/work/TestLiveThinking..."
	const label = "  Thinking... \n"
	for _, tc := range []struct {
		screen string
		want   int
	}{
		{footer, 0},
		{label + footer, 1},
		{label + label + footer, 2},
	} {
		if got := countThinkingLabelRows(tc.screen); got != tc.want {
			t.Errorf("label count for %q = %d, want %d", tc.screen, got, tc.want)
		}
	}
}

// TestActualAppShowsLiveThinkingAndCollapsesItWithCtrlT is the end-to-end
// proof: long reasoning reaches native scrollback before the answer arrives,
// and the toggle replaces it with Pi's collapsed label mid-run.
func TestActualAppShowsLiveThinkingAndCollapsesItWithCtrlT(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	releaseText := make(chan struct{})
	allowText := sync.OnceFunc(func() { close(releaseText) })
	var reasoning strings.Builder
	for i := 1; i <= 60; i++ {
		fmt.Fprintf(&reasoning, "reason %02d\n\n", i)
	}
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&reasoning, "unresolved %02d\n", i)
	}
	reasoning.WriteString("WEIGHOPTIONS")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, `event: message_start
data: {"message":{"id":"think","model":"synthetic-model","usage":{"input_tokens":1}}}

event: content_block_start
data: {"index":0,"content_block":{"type":"thinking","thinking":%q}}

event: content_block_delta
data: {"index":0,"delta":{"type":"thinking_delta","thinking":"MORE"}}

event: content_block_stop
data: {"index":0}

`, reasoning.String())
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-releaseText:
		case <-r.Context().Done():
			return
		}
		fmt.Fprint(w, `event: content_block_start
data: {"index":1,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"index":1,"delta":{"type":"text_delta","text":"ANSWER_TOKENS"}}

event: content_block_stop
data: {"index":1}

event: message_delta
data: {"delta":{"stop_reason":"end_turn"}}

event: message_stop
data: {}

`)
	}))
	defer server.Close()
	defer allowText()
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"synthetic-model","defaultThinkingLevel":"off","defaultTools":[],"compaction":{"enabled":false},"outputPad":0}`)
	writeAppFile(t, filepath.Join(agentDir, "models.json"), fmt.Sprintf(`{"providers":{"anthropic":{"models":[{"id":"synthetic-model","api":"anthropic-messages","baseUrl":%q,"contextWindow":65536,"maxTokens":4096,"reasoning":true,"input":["text"]}]}}}`, strings.TrimRight(server.URL, "/")))
	writeAppFile(t, filepath.Join(agentDir, "auth.json"), `{"anthropic":{"type":"api_key","key":"synthetic-thinking-key"}}`)

	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools")
	q.waitScreen("synthetic-model")
	q.write("hello\r")
	waitScreenState(q, "unresolved reasoning preview", func(screen *testutil.VTModel) bool {
		return !screen.Modes["?2026"] && strings.Contains(screen.Text(), "WEIGHOPTIONSMORE")
	})
	live := transcriptText(q.screen)
	for i := 1; i <= 60; i++ {
		needle := fmt.Sprintf("reason %02d", i)
		if got := strings.Count(live, needle); got != 1 {
			t.Fatalf("live reasoning %q appears %d times, want 1:\n%s", needle, got, live)
		}
	}
	history := strings.Join(q.screen.Scrollback, "\n")
	if !strings.Contains(history, "reason 01") || strings.Contains(history, "unresolved") {
		t.Fatalf("history did not separate settled and unresolved reasoning:\n%s", live)
	}

	// Toggle while the run is still live: only the reasoning has arrived.
	q.write("\x14")
	waitScreenState(q, "hidden reasoning label", func(screen *testutil.VTModel) bool {
		text := transcriptText(screen)
		return !screen.Modes["?2026"] && countThinkingLabelRows(text) == 1 && !strings.Contains(text, "reason 01") && !strings.Contains(text, "unresolved") && !strings.Contains(text, "WEIGHOPTIONSMORE")
	})
	allowText()
	// Raw output can match an earlier frame while the screen is mid-redraw.
	// Wait for the editor to be ready and the synchronized update to end.
	waitScreenState(q, "settled editor after the run", func(screen *testutil.VTModel) bool {
		return !screen.Modes["?2026"] && semanticEditorReady(screen) && strings.Contains(screen.Text(), "ANSWER_TOKENS")
	})
	screen := q.screen.Text()
	if strings.Contains(screen, "WEIGHOPTIONSMORE") {
		t.Fatalf("the hidden reasoning stayed on the screen:\n%s", screen)
	}
	if got := countThinkingLabelRows(screen); got != 1 {
		t.Fatalf("label count = %d, want 1:\n%s", got, screen)
	}
	if !strings.Contains(screen, "ANSWER_TOKENS") {
		t.Fatalf("the toggle removed the answer:\n%s", screen)
	}

	// The toggle works again and restores the reasoning.
	q.write("\x14")
	waitScreenState(q, "restored settled reasoning", func(screen *testutil.VTModel) bool {
		return !screen.Modes["?2026"] && strings.Contains(transcriptText(screen), "WEIGHOPTIONSMORE") && strings.Contains(screen.Text(), "Thinking blocks: visible")
	})
	restored := transcriptText(q.screen)
	last := -1
	for i := 1; i <= 90; i++ {
		needle := fmt.Sprintf("reason %02d", i)
		if i > 60 {
			needle = fmt.Sprintf("unresolved %02d", i-60)
		}
		pos := strings.Index(restored, needle)
		if got := strings.Count(restored, needle); got != 1 || pos <= last {
			t.Fatalf("restored reasoning %q missing, duplicated or reordered:\n%s", needle, restored)
		}
		last = pos
	}
	// The toggle's status banner hides the cursor, but typing must still
	// update the editor row and position beneath it.
	const draft = "RESTORED_EDIT"
	q.write(draft)
	waitScreenState(q, "editable prompt after revealing reasoning", func(screen *testutil.VTModel) bool {
		rows := strings.Split(screen.Text(), "\n")
		return !screen.Modes["?2026"] && rows[screen.CursorRow] == draft && screen.CursorCol == len(draft)
	})
	q.write("\x15/quit\r")
	q.finish()
}

// TestWhitespaceOnlyThinkingDoesNotSplitAnswer drives the app event loop with a
// reasoning block between two text blocks. The invisible reasoning must not
// leave the final punctuation on its own line.
func TestWhitespaceOnlyThinkingDoesNotSplitAnswer(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `event: message_start
data: {"message":{"id":"split","model":"split-model","usage":{"input_tokens":1}}}

event: content_block_start
data: {"index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"index":0,"delta":{"type":"text_delta","text":"The answer ends here"}}

event: content_block_stop
data: {"index":0}

event: content_block_start
data: {"index":1,"content_block":{"type":"thinking","thinking":"\n\n"}}

event: content_block_stop
data: {"index":1}

event: content_block_start
data: {"index":2,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"index":2,"delta":{"type":"text_delta","text":"."}}

event: content_block_stop
data: {"index":2}

event: message_delta
data: {"delta":{"stop_reason":"end_turn"}}

event: message_stop
data: {}

`)
	}))
	defer server.Close()
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"split-model","defaultThinkingLevel":"off","defaultTools":[],"compaction":{"enabled":false},"outputPad":0}`)
	writeAppFile(t, filepath.Join(agentDir, "models.json"), fmt.Sprintf(`{"providers":{"anthropic":{"models":[{"id":"split-model","api":"anthropic-messages","baseUrl":%q,"contextWindow":65536,"maxTokens":4096,"reasoning":true,"input":["text"]}]}}}`, strings.TrimRight(server.URL, "/")))
	writeAppFile(t, filepath.Join(agentDir, "auth.json"), `{"anthropic":{"type":"api_key","key":"synthetic-split-key"}}`)

	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools")
	q.waitScreen("split-model")
	q.write("hello\r")
	q.wait("The answer ends here")
	// The activity row hides the cursor until the run settles. Wait for the
	// editor-ready event, not a quiet interval that can end between deltas.
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	for !semanticEditorReady(q.screen) {
		select {
		case chunk, ok := <-q.chunks:
			if !ok {
				t.Fatalf("process exited before the answer settled: %q", q.raw.String())
			}
			q.pending += string(chunk)
			q.raw.Write(chunk)
			q.screen.Feed(chunk)
		case <-timer.C:
			t.Fatalf("timeout waiting for the answer to settle: %q", q.raw.String())
		}
	}

	visible := strings.Join(q.screen.Scrollback, "\n") + "\n" + q.screen.Text()
	if !strings.Contains(visible, "The answer ends here.") {
		t.Fatalf("answer was split by whitespace reasoning:\n%s", visible)
	}

	q.write("/quit\r")
	q.finish()
}
