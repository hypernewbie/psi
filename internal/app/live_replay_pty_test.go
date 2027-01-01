//go:build unix

package app

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/vt"

	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/testutil"
)

// replayVT consumes the same bytes as the review PTY model, but also records
// cell attributes. Its terminal replies are drained locally, never sent to Psi.
type replayVT struct {
	emulator *vt.Emulator
	offset   int
}

func newReplayVT(t *testing.T) *replayVT {
	e := vt.NewEmulator(80, 40)
	input, ok := e.InputPipe().(io.Closer)
	if !ok {
		t.Fatal("replay emulator input pipe cannot be closed")
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(io.Discard, e)
	}()
	t.Cleanup(func() {
		// Emulator.Close changes the closed flag checked by Read. Close
		// the pipe first so Read can finish without racing that change.
		_ = input.Close()
		<-done
		_ = e.Close()
	})
	return &replayVT{emulator: e}
}

func TestReplayVTDrainsRepliesBeforeClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v := newReplayVT(t)
		// A cursor position query (CSI 6 n) blocks replay until the reader
		// takes the reply. Cleanup must also unblock and join that reader.
		if _, err := v.emulator.WriteString("before\x1b[6nafter"); err != nil {
			t.Fatal(err)
		}
		if got := v.rowText(0); got != "beforeafter" {
			t.Fatalf("replay across cursor query: %q", got)
		}
	})
}

func (v *replayVT) sync(q *reviewPTY) {
	q.t.Helper()
	if _, err := v.emulator.Write(q.raw.Bytes()[v.offset:]); err != nil {
		q.t.Fatal(err)
	}
	v.offset = q.raw.Len()
}

func transcriptText(screen *testutil.VTModel) string {
	if len(screen.Scrollback) == 0 {
		return screen.Text()
	}
	return strings.Join(screen.Scrollback, "\n") + "\n" + screen.Text()
}

func settledEditor(screen *testutil.VTModel) bool {
	return !screen.Modes["?2026"] && semanticEditorReady(screen) && !strings.Contains(screen.Text(), "Working")
}

func checkTranscriptOrder(t *testing.T, text string, markers ...string) {
	t.Helper()
	row := -1
	for _, marker := range markers {
		next := thinkingLineIndex(text, marker)
		if next <= row || strings.Count(text, marker) != 1 {
			t.Fatalf("%q is missing, duplicated or out of order:\n%s", marker, text)
		}
		row = next
	}
}

func (v *replayVT) cellAt(x, y int) *uv.Cell {
	if y < 0 {
		return v.emulator.ScrollbackCellAt(x, y+v.emulator.ScrollbackLen())
	}
	return v.emulator.CellAt(x, y)
}

func (v *replayVT) rowText(y int) string {
	var line strings.Builder
	for x := 0; x < v.emulator.Width(); x++ {
		if cell := v.cellAt(x, y); cell != nil {
			line.WriteString(cell.Content)
		} else {
			line.WriteByte(' ')
		}
	}
	return strings.TrimRight(line.String(), " ")
}

func (v *replayVT) waitStyledReply(q *reviewPTY, marker, source string) replyStyle {
	q.t.Helper()
	waitScreenState(q, "settled reply "+marker, func(screen *testutil.VTModel) bool {
		if !settledEditor(screen) {
			return false
		}
		top, _, _, _, ok := wrapEditorLayout(screen)
		if !ok {
			return false
		}
		// A preview can leave the editor ready, but only a settled reply
		// has both blank rows between its last line and the editor.
		rows := strings.Split(screen.Text(), "\n")
		y := top - 1
		for y >= 0 && strings.TrimSpace(rows[y]) == "" {
			y--
		}
		return y >= 0 && top-y-1 >= 2 && strings.Contains(rows[y], marker)
	})
	return v.styledReply(q, marker, source)
}

type replyStyle struct {
	column int
	cells  []uv.Style
}

func (v *replayVT) styledReply(q *reviewPTY, marker, source string) replyStyle {
	q.t.Helper()
	v.sync(q)
	want := strings.ReplaceAll(source, "**", "")
	const bold = "BOLD"
	boldStart := strings.Index(want, bold)
	var result replyStyle
	for y := -v.emulator.ScrollbackLen(); y < v.emulator.Height(); y++ {
		row := v.rowText(y)
		if !strings.Contains(row, marker) {
			continue
		}
		if result.cells != nil {
			q.t.Fatalf("duplicate reply row for %s", marker)
		}
		text := strings.TrimLeft(row, " ")
		if text != want {
			q.t.Fatalf("reply %s: got %q, want %q", marker, row, want)
		}
		result.column = len(row) - len(text) // Only ASCII spaces precede the ASCII reply.
		result.cells = make([]uv.Style, len(text))
		for i := range result.cells {
			cell := v.cellAt(result.column+i, y)
			wantBold := i >= boldStart && i < boldStart+len(bold)
			if cell == nil || (cell.Style.Attrs&uv.AttrBold != 0) != wantBold {
				q.t.Fatalf("reply %s: cell %d did not have bold=%t", marker, i, wantBold)
			}
			result.cells[i] = cell.Style
		}
	}
	if result.cells == nil {
		q.t.Fatalf("missing reply row for %s", marker)
	}
	return result
}

func (s replyStyle) check(t *testing.T, marker string, baseline replyStyle) {
	t.Helper()
	if s.column != baseline.column || len(s.cells) != len(baseline.cells) {
		t.Fatalf("reply %s: column=%d, cells=%d; BASE column=%d, cells=%d", marker, s.column, len(s.cells), baseline.column, len(baseline.cells))
	}
	for i, style := range s.cells {
		if !style.Equal(&baseline.cells[i]) {
			t.Fatalf("reply %s: cell %d style %+v differs from BASE style %+v", marker, i, style, baseline.cells[i])
		}
	}
}

func (v *replayVT) check(q *reviewPTY, markers []string, attributes map[string]uint8, settled bool) {
	q.t.Helper()
	v.sync(q)
	e := v.emulator
	var lines []string
	for y := -e.ScrollbackLen(); y < e.Height(); y++ {
		row := v.rowText(y)
		lines = append(lines, row)
		for marker, attr := range attributes {
			if i := strings.Index(row, marker); i >= 0 {
				// Each marked span is ASCII and starts after an ASCII margin.
				for x := i; x < i+len(marker); x++ {
					if cell := v.cellAt(x, y); cell == nil || cell.Style.Attrs&attr == 0 {
						q.t.Fatalf("styled emulator lost the expected attribute on %q", marker)
					}
				}
			}
		}
	}
	styled, plain := strings.Join(lines, "\n"), transcriptText(q.screen)
	checkTranscriptOrder(q.t, plain, markers...)
	checkTranscriptOrder(q.t, styled, markers...)
	plainRows := strings.Split(plain, "\n")
	first, last := markers[0], markers[len(markers)-1]
	plainStart, plainEnd := thinkingLineIndex(plain, first), thinkingLineIndex(plain, last)
	styledStart, styledEnd := thinkingLineIndex(styled, first), thinkingLineIndex(styled, last)
	if !slices.Equal(plainRows[plainStart:plainEnd+1], lines[styledStart:styledEnd+1]) {
		q.t.Fatal("terminal emulators disagree between the first and last transcript markers")
	}
	if settled {
		if !slices.Equal(q.screen.Scrollback, lines[:e.ScrollbackLen()]) {
			q.t.Fatal("terminal emulators disagree about scrollback")
		}
		pos := e.CursorPosition()
		if e.CursorHidden() == q.screen.CursorVisible || pos.X != q.screen.CursorCol || pos.Y != q.screen.CursorRow {
			q.t.Fatalf("terminal emulators disagree at the editor cursor: styled=(%d,%d) review=(%d,%d)", pos.X, pos.Y, q.screen.CursorCol, q.screen.CursorRow)
		}
		for _, row := range strings.Split(q.screen.Text(), "\n") {
			if strings.Contains(row, "(anthropic)") && !strings.Contains(styled, row) {
				q.t.Fatalf("terminal emulators disagree about the footer: %q", row)
			}
		}
	}
}

func checkSavedAnswers(t *testing.T, path, work string, want ...string) {
	t.Helper()
	loaded, err := session.OpenFile(path, work, false)
	if err != nil {
		t.Fatal(err)
	}
	var answers []string
	complete, err := loaded.Timeline(false, 0, func(it session.TranscriptItem) bool {
		if it.Kind == session.KindAssistant {
			answers = append(answers, it.Text)
		}
		return true
	})
	if err != nil || !complete || !slices.Equal(answers, want) {
		t.Fatalf("persisted answers %q, want %q (complete=%t err=%v)", answers, want, complete, err)
	}
}

func TestActualLiveReplay(t *testing.T) {
	if *reviewBinary == "" {
		t.Skip("requires -psi-test-binary")
	}
	for _, scenario := range []string{"reasoning and late emphasis", "cancelled fence", "reasoning tool boundary"} {
		t.Run(scenario, func(t *testing.T) { checkActualLiveReplay(t, scenario) })
	}
}

func checkActualLiveReplay(t *testing.T, scenario string) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	if err := os.WriteFile(filepath.Join(work, "fixture.txt"), []byte("SYNTHETIC_READ_RESULT"), 0o600); err != nil {
		t.Fatal(err)
	}
	const seed = 4107
	rng := rand.New(rand.NewSource(seed))
	var reasoning strings.Builder
	var marks []string
	for i := 1; i <= 4; i++ {
		marker := fmt.Sprintf("REPLAY_REASON_%02d", i)
		fmt.Fprintf(&reasoning, "%s choice %d\n", marker, rng.Intn(100))
		marks = append(marks, marker)
	}
	const partial = "**REPLAY_EMPHASIS"
	const final = "REPLAY_FINAL"
	const code = "```go\nfunc main() {\n    REPLAY_PARTIAL"
	const toolReason = "REPLAY_TOOL_REASON"
	const afterTool = "REPLAY_AFTER_TOOL"
	const resizeClear = "\x1b[2J\x1b[H\x1b[3J"
	allowTail, allowStop := make(chan struct{}), make(chan struct{})
	releaseTail := sync.OnceFunc(func() { close(allowTail) })
	releaseStop := sync.OnceFunc(func() { close(allowStop) })
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		request := calls.Add(1)
		if request > 1 && (scenario != "reasoning tool boundary" || request != 2) {
			t.Error("unexpected request during persisted replay")
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		emit := func(name, data string) { fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data) }
		start := func(index int, block string) {
			emit("content_block_start", fmt.Sprintf(`{"index":%d,"content_block":%s}`, index, block))
		}
		delta := func(index int, kind, key, text string) {
			value, _ := json.Marshal(text)
			emit("content_block_delta", fmt.Sprintf(`{"index":%d,"delta":{"type":%q,%q:%s}}`, index, kind, key, value))
		}
		stop := func(index int) { emit("content_block_stop", fmt.Sprintf(`{"index":%d}`, index)) }
		finish := func(reason string) {
			emit("message_delta", fmt.Sprintf(`{"delta":{"stop_reason":%q}}`, reason))
			emit("message_stop", `{}`)
		}
		flush := w.(http.Flusher).Flush
		emit("message_start", fmt.Sprintf(`{"message":{"id":"replay-%d","model":"m","usage":{"input_tokens":1}}}`, request))
		switch scenario {
		case "reasoning and late emphasis":
			start(0, `{"type":"thinking","thinking":""}`)
			delta(0, "thinking_delta", "thinking", reasoning.String())
			stop(0)
			start(1, `{"type":"text","text":""}`)
			delta(1, "text_delta", "text", partial)
			flush()
			select {
			case <-allowTail:
			case <-r.Context().Done():
				return
			}
			delta(1, "text_delta", "text", "**\n\n")
			delta(1, "text_delta", "text", final)
			flush()
			select {
			case <-allowStop:
			case <-r.Context().Done():
				return
			}
			stop(1)
			finish("end_turn")
		case "cancelled fence":
			start(0, `{"type":"text","text":""}`)
			delta(0, "text_delta", "text", code)
			flush()
			select {
			case <-r.Context().Done():
			case <-allowStop: // Release the handler if the test fails before Esc.
			}
		case "reasoning tool boundary":
			if request == 1 {
				start(0, `{"type":"thinking","thinking":""}`)
				delta(0, "thinking_delta", "thinking", toolReason+"\nSECOND_TOOL_REASON\n")
				stop(0)
				start(1, `{"type":"tool_use","id":"replay-tool","name":"read","input":{}}`)
				delta(1, "input_json_delta", "partial_json", `{"path":"fixture.txt"}`)
				stop(1)
				finish("tool_use")
			} else {
				start(0, `{"type":"text","text":""}`)
				delta(0, "text_delta", "text", afterTool)
				stop(0)
				finish("end_turn")
			}
		}
	}))
	defer server.Close()
	defer releaseTail()
	defer releaseStop()
	reviewSettings(t, agentDir, server.URL)
	store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: filepath.Join(home, "sessions"), AgentDir: agentDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(agentMessageUser("saved replay fixture")); err != nil {
		t.Fatal(err)
	}
	args := []string{"--deny-project", "--session", store.File()}
	if scenario == "reasoning tool boundary" {
		args = append(args, "--tools", "read")
	} else {
		args = append(args, "--no-tools")
	}
	attrs := map[string]uint8{}
	q := startReviewPTY(t, home, work, agentDir, args...)
	waitScreenState(q, "initial editor", semanticEditorReady)
	styled := newReplayVT(t)
	var heaps []string
	profileCase := expectProfile && scenario == "reasoning and late emphasis"
	if profileCase {
		heaps = append(heaps, saveProfileHeap(q, heaps))
	}
	started := time.Now()
	q.write("replay fixture\r")
	waitPreview := func(marker string) {
		t.Helper()
		waitScreenState(q, marker, func(s *testutil.VTModel) bool {
			return !s.Modes["?2026"] && strings.Contains(s.Text(), marker)
		})
	}
	var last, savedAnswer string
	wantCalls := int32(1)
	switch scenario {
	case "reasoning and late emphasis":
		t.Logf("seed=%d reasoning=%q text=%q source offsets after the four deltas=[%d,%d,%d,%d]", seed, reasoning.String(), partial+"**\n\n"+final, reasoning.Len(), reasoning.Len()+len(partial), reasoning.Len()+len(partial)+4, reasoning.Len()+len(partial)+4+len(final))
		waitPreview(partial)
		t.Logf("first visible output after %v", time.Since(started))
		styled.check(q, append(marks, partial), map[string]uint8{marks[0]: uv.AttrItalic}, false)
		q.pending = ""
		styled.emulator.Resize(48, 40)
		webCardResize(t, q, 48, 40)
		q.wait(resizeClear)
		waitPreview(partial)
		styled.check(q, append(marks, partial), map[string]uint8{marks[0]: uv.AttrItalic}, false)
		releaseTail()
		waitPreview(final)
		last = final
		t.Logf("last scheduled preview after %v", time.Since(started))
		marks = append(marks, "REPLAY_EMPHASIS", last)
		attrs[marks[0]], attrs["REPLAY_EMPHASIS"] = uv.AttrItalic, uv.AttrBold
		styled.check(q, marks, attrs, false)
		releaseStop()
		savedAnswer = partial + "**\n\n" + last
	case "cancelled fence":
		last = "REPLAY_PARTIAL"
		waitPreview(last)
		q.write("\x1b")
		q.wait("interrupted")
		marks = []string{"func main() {", last}
		savedAnswer = code
	case "reasoning tool boundary":
		last = afterTool
		marks = []string{toolReason, "SECOND_TOOL_REASON", "fixture.txt", last}
		savedAnswer = last
		wantCalls = 2
	}
	readyWithAnswer := func(s *testutil.VTModel) bool {
		return settledEditor(s) && strings.Contains(transcriptText(s), last)
	}
	waitScreenState(q, "settled transcript and ready editor", readyWithAnswer)
	t.Logf("settled after %v", time.Since(started))
	styled.check(q, marks, attrs, true)
	checkEdit := func(q *reviewPTY, screen *replayVT) {
		q.write("REPLAY_NEXT_EDIT")
		waitScreenState(q, "editable prompt", func(s *testutil.VTModel) bool {
			return !s.Modes["?2026"] && strings.Contains(s.Text(), "REPLAY_NEXT_EDIT")
		})
		screen.check(q, marks, attrs, true)
		q.write("\x15")
	}
	checkEdit(q, styled)
	if profileCase {
		heaps = append(heaps, saveProfileHeap(q, heaps))
	}
	q.write("/quit\r")
	q.finish()
	var firstCapture string
	if profileCase {
		firstCapture = checkCaptures(t, work, true, heaps)
		t.Log("first replay process has a readable trace and both idle heap captures")
	}
	checkSavedAnswers(t, store.File(), work, savedAnswer)
	reopenStart := time.Now()
	replay := startReviewPTY(t, home, work, agentDir, args...)
	waitScreenState(replay, "reopened transcript", readyWithAnswer)
	t.Logf("reopened after %v", time.Since(reopenStart))
	reopened := newReplayVT(t)
	reopened.check(replay, marks, attrs, true)
	if scenario == "reasoning and late emphasis" {
		replay.write("\x14")
		replay.wait("Thinking blocks: hidden")
		waitScreenState(replay, "hidden replay", func(s *testutil.VTModel) bool {
			text := transcriptText(s)
			return !s.Modes["?2026"] && strings.Contains(text, last) && strings.Count(text, "Thinking...") == 1 && !strings.Contains(text, "REPLAY_REASON_")
		})
		reopened.check(replay, []string{"Thinking...", "REPLAY_EMPHASIS", last}, map[string]uint8{"REPLAY_EMPHASIS": uv.AttrBold}, true)
		replay.write("\x14")
		replay.wait("Thinking blocks: visible")
		waitScreenState(replay, "revealed replay", func(s *testutil.VTModel) bool {
			text := transcriptText(s)
			return !s.Modes["?2026"] && strings.Contains(text, last) && strings.Contains(text, marks[0])
		})
		reopened.check(replay, marks, attrs, true)
	}
	checkEdit(replay, reopened)
	replay.write("/quit\r")
	replay.finish()
	if calls.Load() != wantCalls {
		t.Fatalf("provider request count %d, want %d", calls.Load(), wantCalls)
	}
	if profileCase {
		var next []string
		for _, path := range profilePaths(t, work, "psi-profile-") {
			if path != firstCapture {
				next = append(next, path)
			}
		}
		if len(next) != 1 {
			t.Fatalf("reopen produced %d new capture directories, want 1", len(next))
		}
		checkTrace(t, filepath.Join(next[0], "trace.out"))
		t.Log("reopened replay process has a readable trace")
	}
}
