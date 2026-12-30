//go:build unix

package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/hypernewbie/psi/internal/terminal"
	"github.com/hypernewbie/psi/internal/testutil"
)

func TestActualAppPTYResize(t *testing.T) {
	home, ws := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, ".pi", "agent")
	streamHold := make(chan struct{})
	var releaseStream sync.Once
	releaseStreamFn := func() { releaseStream.Do(func() { close(streamHold) }) }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(req.Body).Decode(&body)
		encoded, _ := json.Marshal(body)

		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: message_start\ndata: {\"message\":{\"id\":\"r1\",\"model\":\"local-model\",\"usage\":{\"input_tokens\":5}}}\n\n")

		if strings.Contains(string(encoded), "resize-stream") {
			fmt.Fprint(w, "event: content_block_start\ndata: {\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
			fmt.Fprint(w, "event: content_block_delta\ndata: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"STREAM_START\"}}\n\n")
			w.(http.Flusher).Flush()
			<-streamHold
			fmt.Fprint(w, "event: content_block_delta\ndata: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"STREAM_DONE\"}}\n\n")
			fmt.Fprint(w, "event: content_block_stop\ndata: {\"index\":0}\n\nevent: message_delta\ndata: {\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\nevent: message_stop\ndata: {}\n\n")
			return
		}

		fmt.Fprint(w, "event: content_block_start\ndata: {\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"APP_OK\"}}\n\n")
		fmt.Fprint(w, "event: content_block_stop\ndata: {\"index\":0}\n\nevent: message_delta\ndata: {\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\nevent: message_stop\ndata: {}\n\n")
	}))
	defer server.Close()
	defer releaseStreamFn()
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"local-model"}`)
	writeAppFile(t, filepath.Join(agentDir, "models.json"), `{"providers":{"anthropic":{"baseUrl":"`+server.URL+`/v1","models":[{"id":"local-model","maxTokens":4096,"contextWindow":8192},{"id":"second-model","maxTokens":4096,"contextWindow":8192}]}}}`)
	writeAppFile(t, filepath.Join(agentDir, "auth.json"), `{"anthropic":{"type":"api_key","key":"file-test-key"}}`)

	cmd := exec.Command(os.Args[0], "-test.run=^TestAppProcess$")
	cmd.Dir = ws
	cmd.Env = appTestEnv(home, agentDir)
	master, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()

	chunks := make(chan string, 256)
	go func() {
		defer close(chunks)
		buf := make([]byte, 4096)
		for {
			n, err := master.Read(buf)
			if n > 0 {
				chunks <- string(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()

	var pending string
	screen := testutil.NewVTModel(80, 24)
	wait := func(want string) {
		t.Helper()
		timer := time.NewTimer(8 * time.Second)
		defer timer.Stop()
		for {
			if i := strings.Index(pending, want); i >= 0 {
				pending = pending[i+len(want):]
				return
			}
			select {
			case chunk, ok := <-chunks:
				pending += chunk
				screen.Feed([]byte(chunk))
				if !ok {
					t.Fatalf("process exited waiting for %q: %q", want, pending)
				}
			case <-timer.C:
				t.Fatalf("timeout waiting for %q: %q screen=%q", want, pending, screen.Text())
			}
		}
	}
	write := func(s string) {
		t.Helper()
		if _, err := master.WriteString(s); err != nil {
			t.Fatal(err)
		}
	}
	waitVisible := func(want string) {
		t.Helper()
		deadline := time.NewTimer(8 * time.Second)
		defer deadline.Stop()
		for {
			all := append(append([]string(nil), screen.Scrollback...), strings.Split(screen.Text(), "\n")...)
			if strings.Contains(strings.Join(strings.Fields(strings.Join(all, " ")), ""), want) {
				return
			}
			select {
			case chunk, ok := <-chunks:
				if !ok {
					t.Fatalf("process exited waiting for visible %q", want)
				}
				pending += chunk
				screen.Feed([]byte(chunk))
			case <-deadline.C:
				t.Fatalf("timeout waiting for visible %q: %q", want, screen.Text())
			}
		}
	}
	waitEditor := func() { waitForEditorScreen(t, chunks, screen, &pending) }
	resize := func(width, height int) {
		t.Helper()
		pending = ""
		if err := pty.Setsize(master, &pty.Winsize{Rows: uint16(height), Cols: uint16(width)}); err != nil {
			t.Fatal(err)
		}
		screen.Resize(width, height)
		// Old text plus any PTY chunk is not a resize acknowledgement: it
		// can match before the clear, halfway through a retained-source
		// rebuild. Wait for the new clear and the complete synchronized
		// redraw before checking content or changing geometry again.
		wait("\x1b[2J\x1b[H\x1b[3J")
		wait("\x1b[?2026l")
	}
	wait("/ commands")
	waitEditor()

	write("my-draft-line")
	wait("my-draft-line")

	// Phase 1: Resize with active draft across sizes
	for _, size := range [][2]int{{120, 40}, {60, 16}, {40, 12}, {20, 6}, {80, 24}} {
		width, height := size[0], size[1]
		resize(width, height)
		if !semanticEditorReady(screen) || !strings.Contains(screen.Text(), "my-draft-line") {
			t.Fatalf("draft lost on resize to %dx%d: cursor=(%d,%d) visible=%v screen=%q", width, height, screen.CursorCol, screen.CursorRow, screen.CursorVisible, screen.Text())
		}
	}

	write("\x15") // Ctrl+U clear draft
	write("resize-stream\r")
	wait("STREAM_START")

	// Phase 2: Resize during streaming. The provider stays paused on streamHold,
	// so every footer below is produced without new provider data.
	const (
		fullModelLabel = "(anthropic) local-model"
		bareModelLabel = "local-model"
	)
	referenceText, referenceCaption := "", ""
	for index, size := range [][2]int{{120, 40}, {60, 16}, {40, 12}, {20, 6}, {80, 24}} {
		width, height := size[0], size[1]
		writesBefore := screen.WriteCalls
		erasesBefore := len(screen.EraseOps)
		if err := pty.Setsize(master, &pty.Winsize{Rows: uint16(height), Cols: uint16(width)}); err != nil {
			t.Fatal(err)
		}
		screen.Resize(width, height)
		timer := time.NewTimer(4 * time.Second)
		redrawDetected := false
		for !redrawDetected {
			select {
			case chunk, ok := <-chunks:
				if !ok {
					t.Fatalf("process exited on stream resize %dx%d", width, height)
				}
				pending += chunk
				screen.Feed([]byte(chunk))
				// ED3 records the resize rebuild's scrollback erase. Terminal
				// mode 2026 stays set until its synchronized redraw ends.
				if screen.WriteCalls <= writesBefore || !slices.Contains(screen.EraseOps[erasesBefore:], "ED3") || screen.Modes["?2026"] {
					continue
				}
				rows := strings.Split(screen.Text(), "\n")
				bottom := -1
				for i, row := range rows {
					if terminal.CellWidth(row) == width-1 && strings.Trim(row, "─") == "" {
						bottom = i
					}
				}
				if bottom < 0 {
					continue
				}
				top := -1
				for i := bottom - 1; i >= 0; i-- {
					if strings.Contains(rows[i], "─") {
						top = i
						break
					}
				}
				if top < 0 || !strings.Contains(rows[top], "Working") {
					continue
				}
				if screen.CursorRow <= top || screen.CursorRow >= bottom {
					continue
				}
				statsIndex := bottom + 2
				// Tiny layouts omit the folder row and keep only stats.
				if height < 8 {
					statsIndex = bottom + 1
				}
				if statsIndex >= len(rows) {
					continue
				}
				stats := rows[statsIndex]
				wrapSafe := width - 1
				// The VT model trims trailing spaces. Accept a short row only
				// when the tiny layout has no room for even a truncated model
				// label after the complete caption and minimum two-cell gap.
				statsWidth := terminal.CellWidth(stats)
				captionOnly := height < 8 && stats == referenceText &&
					statsWidth < wrapSafe && statsWidth+2 >= wrapSafe
				if statsWidth != wrapSafe && !captionOnly {
					continue
				}
				if index == 0 {
					track, ok := contextBarTrackCells(stats)
					if !ok {
						continue
					}
					open := strings.IndexByte(stats, '[')
					closeAt := strings.IndexByte(stats[open:], ']')
					if closeAt < 0 {
						continue
					}
					usage := strings.TrimSpace(stats[:open])
					fields := strings.Fields(strings.TrimSpace(stats[open+closeAt+1:]))
					if len(fields) == 0 {
						continue
					}
					caption := fields[0]
					if len(fields) > 1 && fields[1] == "(auto)" {
						caption += " (auto)"
					}
					if !strings.Contains(caption, "%/8.2k") || strings.HasPrefix(caption, "~") || strings.Contains(caption, "...") {
						continue
					}
					referenceText, referenceCaption = strings.TrimSpace(usage+" "+caption), caption
					const wantTrack = 10 // the initial 120-column frame fits a full track
					if !strings.HasSuffix(stats, fullModelLabel) || track != wantTrack {
						continue
					}
					t.Logf("streaming footer reference %dx%d: %q (track %d)", width, height, referenceText, track)
					redrawDetected = true
					continue
				}
				modelLabel := fullModelLabel
				if terminal.CellWidth(referenceText)+2+terminal.CellWidth(modelLabel) > wrapSafe {
					modelLabel = bareModelLabel
				}
				fitsModel := terminal.CellWidth(referenceText)+2+terminal.CellWidth(modelLabel) <= wrapSafe
				wantTrack := 0
				if fitsModel {
					// Reserve the model gap, brackets and caption separator.
					wantTrack = min(10, wrapSafe-terminal.CellWidth(referenceText)-terminal.CellWidth(modelLabel)-2-3)
				}
				if fitsModel && wantTrack >= 4 {
					track, ok := contextBarTrackCells(stats)
					if !ok || track != wantTrack {
						continue
					}
					usage := strings.TrimSpace(stats[:strings.IndexByte(stats, '[')])
					if strings.TrimSpace(usage+" "+referenceCaption) != referenceText {
						continue
					}
					if !strings.Contains(stats, "] "+referenceCaption) || !strings.HasSuffix(stats, modelLabel) {
						continue
					}
				} else {
					if strings.ContainsAny(stats, "[]") {
						continue
					}
					if terminal.CellWidth(referenceText) <= wrapSafe {
						if !strings.HasPrefix(stats, referenceText) {
							continue
						}
					} else {
						firstCounter := strings.Fields(referenceText)[0]
						if !strings.HasPrefix(stats, firstCounter) || !strings.Contains(stats, "...") {
							continue
						}
					}
				}
				t.Logf("streaming footer %dx%d: %q", width, height, stats)
				redrawDetected = true
			case <-timer.C:
				t.Fatalf("stream resize to %dx%d did not redraw within timeout: screen=%q", width, height, screen.Text())
			}
		}
		timer.Stop()
	}

	releaseStreamFn()
	waitVisible("STREAM_DONE")
	waitEditor()

	// Rebuild once more after settlement. The completed assistant block must
	// survive a full main-screen clear and reappear from retained source.
	resize(60, 16)
	waitVisible("STREAM_STARTSTREAM_DONE")

	// Phase 3: Resize while model picker is open
	write("/model\r")
	wait("Models ·")

	for _, size := range [][2]int{{120, 40}, {60, 16}, {40, 12}, {20, 6}, {80, 24}} {
		width, height := size[0], size[1]
		resize(width, height)
		if !strings.Contains(screen.Text(), "local-model") {
			t.Fatalf("selected model lost on resize to %dx%d: screen=%q", width, height, screen.Text())
		}
	}

	write("\x1b") // Cancel picker
	timer := time.NewTimer(4 * time.Second)
	for strings.Contains(screen.Text(), "Models ·") || strings.Contains(screen.Text(), "select ·") {
		select {
		case chunk, ok := <-chunks:
			if !ok {
				t.Fatal("process exited waiting for picker to close")
			}
			pending += chunk
			screen.Feed([]byte(chunk))
		case <-timer.C:
			t.Fatalf("picker did not close within timeout: screen=%q", screen.Text())
		}
	}
	timer.Stop()
	waitEditor()

	write("\x15") // Picker cancellation restores its command draft; clear it before quitting.
	write("/quit\r")
	finished := make(chan error, 1)
	go func() { finished <- cmd.Wait() }()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("quit did not exit: screen=%q pending=%q", screen.Text(), pending)
	}
}
