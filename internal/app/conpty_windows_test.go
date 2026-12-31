//go:build windows

package app

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/charmbracelet/x/vt"
	"golang.org/x/sys/windows"

	"github.com/hypernewbie/psi/internal/session"
)

const procThreadAttributePseudoConsole = 0x00020016

var conptyBinary = flag.String("psi-test-binary", "", "Run the ConPTY regression against this executable instead of the test helper")

// TestActualWindowsConPTYInteraction exercises the real interactive entrypoint
// with console input/output. Cross-compilation alone does not cover this path.
func TestActualWindowsConPTYInteraction(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := t.TempDir()
	pageArrived := make(chan struct{}, 1)
	releasePage := make(chan struct{})
	var releasePageOnce sync.Once
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case pageArrived <- struct{}{}:
		default:
		}
		select {
		case <-releasePage:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<!doctype html><html><head><title>ConPTY Page</title></head><body><p>CONPTY_BODY</p></body></html>`)
	}))
	defer func() {
		releasePageOnce.Do(func() { close(releasePage) })
		page.Close()
	}()
	server, streamStarted, releaseStream, toolStarted := startConPTYTestProvider(t, agentDir, page.URL+"/page")
	defer server.Close()
	mcpFixture := newMCPPanelHTTPFixture(t)
	mcpEndpoint := mcpFixture.Endpoint("/conpty")
	mcpEndpoint.HoldFirstInitialize(t)
	mcpConfigPath := filepath.Join(agentDir, "mcp.json")
	mcpBaseline := `{"mcpServers":{` + mcpFixture.ServerEntry("conpty-fixture", "/conpty") + `}}`
	writeAppFile(t, mcpConfigPath, mcpBaseline)
	inRead, inWrite, outRead, outWrite := windows.Handle(0), windows.Handle(0), windows.Handle(0), windows.Handle(0)
	if err := windows.CreatePipe(&inRead, &inWrite, nil, 0); err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(inWrite)
	defer func() {
		if inRead != 0 {
			_ = windows.CloseHandle(inRead)
		}
	}()
	if err := windows.CreatePipe(&outRead, &outWrite, nil, 0); err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(outRead)
	defer func() {
		if outWrite != 0 {
			_ = windows.CloseHandle(outWrite)
		}
	}()

	var pseudo windows.Handle
	if err := windows.CreatePseudoConsole(windows.Coord{X: 80, Y: 24}, inRead, outWrite, 0, &pseudo); err != nil {
		t.Fatalf("CreatePseudoConsole: %v", err)
	}
	defer windows.ClosePseudoConsole(pseudo)
	_ = windows.CloseHandle(inRead)
	inRead = 0
	_ = windows.CloseHandle(outWrite)
	outWrite = 0

	attributes, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		t.Fatal(err)
	}
	defer attributes.Delete()
	if err := attributes.Update(procThreadAttributePseudoConsole, pseudoConsoleValue(pseudo), unsafe.Sizeof(pseudo)); err != nil {
		t.Fatal(err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := " -test.run=^TestAppProcess$"
	if *conptyBinary != "" {
		exe, err = filepath.Abs(*conptyBinary)
		if err != nil {
			t.Fatal(err)
		}
		args = " --deny-project --tools read,bash,fetch_content"
	}
	appName, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		t.Fatal(err)
	}
	commandLine, err := windows.UTF16PtrFromString(windows.EscapeArg(exe) + args)
	if err != nil {
		t.Fatal(err)
	}
	cwd, err := windows.UTF16PtrFromString(work)
	if err != nil {
		t.Fatal(err)
	}
	tempDir := filepath.Join(home, "tmp")
	if err := os.MkdirAll(tempDir, 0o700); err != nil {
		t.Fatal(err)
	}
	env := utf16.Encode([]rune(conptyTestEnvironment(home, agentDir, tempDir)))
	startup := windows.StartupInfoEx{}
	startup.StartupInfo.Cb = uint32(unsafe.Sizeof(startup))
	startup.StartupInfo.Flags = windows.STARTF_USESTDHANDLES
	startup.ProcThreadAttributeList = attributes.List()
	var process windows.ProcessInformation
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT)
	if err := windows.CreateProcess(appName, commandLine, nil, nil, false, flags, &env[0], cwd, &startup.StartupInfo, &process); err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(process.Thread)
	defer windows.CloseHandle(process.Process)
	defer func() {
		if result, _ := windows.WaitForSingleObject(process.Process, 0); result == uint32(windows.WAIT_TIMEOUT) {
			_ = windows.TerminateProcess(process.Process, 1)
			_, _ = windows.WaitForSingleObject(process.Process, 5000)
		}
	}()

	readChunks := make(chan []byte, 32)
	go func() {
		defer close(readChunks)
		buf := make([]byte, 4096)
		for {
			var n uint32
			err := windows.ReadFile(outRead, buf, &n, nil)
			if n > 0 {
				readChunks <- append([]byte(nil), buf[:n]...)
			}
			if err != nil || n == 0 {
				return
			}
		}
	}()

	screen, raw := vt.NewEmulator(80, 24), &bytes.Buffer{}
	defer screen.Close()
	drain := func() {
		t.Helper()
		for {
			select {
			case chunk, ok := <-readChunks:
				if !ok {
					return
				}
				raw.Write(chunk)
				if _, err := screen.Write(chunk); err != nil {
					t.Fatalf("update ConPTY screen: %v", err)
				}
			default:
				return
			}
		}
	}
	waitFor := func(label string, match func(string) bool) {
		t.Helper()
		deadline := time.NewTimer(10 * time.Second)
		defer deadline.Stop()
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			drain()
			if match(conptyVisibleText(screen)) {
				return
			}
			select {
			case chunk, ok := <-readChunks:
				if !ok {
					t.Fatalf("ConPTY closed waiting for %s: %q", label, conptyVisibleText(screen))
				}
				raw.Write(chunk)
				if _, err := screen.Write(chunk); err != nil {
					t.Fatalf("update ConPTY screen: %v", err)
				}
			case <-tick.C:
			case <-deadline.C:
				waitState, _ := windows.WaitForSingleObject(process.Process, 0)
				var exitCode uint32
				_ = windows.GetExitCodeProcess(process.Process, &exitCode)
				t.Fatalf("timeout waiting for %s: screen=%q raw=%q process_wait=%#x exit_code=%d", label, conptyVisibleText(screen), raw.String(), waitState, exitCode)
			}
		}
	}
	write := func(text string) {
		t.Helper()
		data := []byte(text)
		for len(data) > 0 {
			var n uint32
			if err := windows.WriteFile(inWrite, data, &n, nil); err != nil {
				t.Fatal(err)
			}
			if n == 0 {
				t.Fatal("ConPTY accepted zero input bytes")
			}
			data = data[n:]
		}
	}

	resize := func(width, height int) {
		t.Helper()
		if err := windows.ResizePseudoConsole(pseudo, windows.Coord{X: int16(width), Y: int16(height)}); err != nil {
			t.Fatalf("ResizePseudoConsole(%dx%d): %v", width, height, err)
		}
		screen.Resize(width, height)
	}
	waitFor("inline editor", func(_ string) bool { return conptyEditorReady(screen) })
	// MCP checkpoint: the enabled user fixture's initialize request is held.
	mcpEndpoint.WaitInitializeHeld(t)
	write("/mcp\r")
	waitFor("MCP fixture list", func(text string) bool {
		if !strings.Contains(text, "MCP servers") || !strings.Contains(text, "conpty-fixture · connecting") {
			return false
		}
		for _, line := range strings.Split(text, "\n") {
			if strings.Contains(line, "→") && strings.Contains(line, "conpty-fixture") {
				return true
			}
		}
		return false
	})
	write("\r")
	waitFor("MCP fixture actions", func(text string) bool {
		return strings.Contains(text, "MCP server conpty-fixture") && strings.Contains(text, "Disable for this project")
	})
	write("\r")
	waitFor("project-disabled MCP row", func(text string) bool {
		return strings.Contains(text, "MCP servers") && strings.Contains(text, "conpty-fixture · disabled · disabled for this project")
	})
	preferencePath := filepath.Join(agentDir, "mcp-disabled.json")
	mcpEntries := readMCPDisabledEntries(t, preferencePath)
	canonicalWork := canonicalTrustPath(work)
	if len(mcpEntries) != 1 || len(mcpEntries[canonicalWork]) != 1 || mcpEntries[canonicalWork][0] != "conpty-fixture" {
		t.Fatalf("MCP disable store = %#v, want %q -> [conpty-fixture]", mcpEntries, canonicalWork)
	}
	if data, err := os.ReadFile(mcpConfigPath); err != nil || string(data) != mcpBaseline {
		t.Fatalf("MCP definition changed: %q, %v", data, err)
	}
	write("\x1b")
	waitFor("editor after MCP list", func(text string) bool {
		return conptyEditorReady(screen) && !strings.Contains(text, "MCP servers") && !strings.Contains(text, "MCP server conpty-fixture")
	})
	// ConPTY may emit its own screen initialization before the child starts.
	// Check only the application's interactive redraws below.
	drain()
	raw.Reset()
	const draftText = "draft" // Non-hex letters cannot occur in the session UUID header.
	const bangCommand = "printf 'CONPTY_%s\\n' BANG"
	const privateCommand = "printf 'CONPTY_%s\\n' PRIVATE"
	for _, tc := range []struct{ input, output string }{
		{"!" + bangCommand, "CONPTY_BANG"},
		{"!!" + privateCommand, "CONPTY_PRIVATE"},
	} {
		write(tc.input + "\r")
		waitFor(tc.output, func(text string) bool {
			return strings.Contains(text, tc.output) && conptyEditorReady(screen)
		})
	}
	const cancelCommand = "sleep 30 & : > shell-started; wait"
	write("!" + cancelCommand + "\r")
	waitFor("shell process started", func(_ string) bool {
		_, err := os.Stat(filepath.Join(work, "shell-started"))
		return err == nil
	})
	write("\x03")
	waitFor("cancelled shell", func(text string) bool {
		return strings.Contains(text, "(cancelled)") && conptyEditorReady(screen)
	})
	write(draftText)
	waitFor("typed draft", func(text string) bool { return strings.Contains(text, draftText) })
	expectedDraft := draftText
	for _, size := range [][2]int{{120, 40}, {80, 24}, {60, 16}, {40, 12}, {20, 6}, {80, 24}} {
		resize(size[0], size[1])
		waitFor("resize without a key", func(_ string) bool {
			return conptyEditorReady(screen) && conptyLayoutSized(screen)
		})
		expectedDraft += "x"
		write("x") // A real key redraws the active editor at the new size.
		waitFor("resized draft and cursor", func(text string) bool {
			return strings.Contains(text, expectedDraft) && conptyEditorReady(screen)
		})
		visible := conptyVisibleText(screen)
		if !strings.Contains(visible, expectedDraft) || !conptyEditorReady(screen) {
			t.Fatalf("resize to %dx%d lost active draft/cursor %q: %q", size[0], size[1], expectedDraft, visible)
		}
	}
	write("\x03")
	waitFor("cleared draft", func(text string) bool { return !strings.Contains(text, draftText) })
	write(conptySkillPrompt + "\r")
	waitFor("collapsed inline skill", func(text string) bool {
		prompt, skill := strings.Index(text, conptySkillPrompt), strings.Index(text, "[skill] demo")
		return prompt >= 0 && skill > prompt && !strings.Contains(text, "DEMO_BODY")
	})
	waitFor("stream start", func(text string) bool { return strings.Contains(text, "STREAM_SENTINEL") })
	select {
	case <-streamStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("synthetic stream did not start")
	}
	for _, size := range [][2]int{{120, 40}, {80, 24}, {60, 16}, {40, 12}, {20, 6}, {80, 24}} {
		resize(size[0], size[1])
		beforeBytes := raw.Len()
		waitFor("stream resize", func(text string) bool { return raw.Len() > beforeBytes && conptyBusyVisible(text) })
	}
	write("/usage anthropic\r")
	waitFor("unsupported account panel", func(text string) bool { return strings.Contains(text, "provider is not supported") })
	write("\x1b") // Esc dismisses usage without ending the stream.
	waitFor("usage panel dismissed during stream", func(text string) bool {
		return !strings.Contains(text, "provider is not supported") && conptyBusyVisible(text)
	})
	// The busy editor hides its cursor. Verify it accepts input instead.
	const usageDraft = "draft after usage"
	write(usageDraft)
	waitFor("draft after usage", func(text string) bool {
		return strings.Contains(text, usageDraft) && conptyBusyVisible(text)
	})
	write("\x15") // Ctrl+U clears the draft without interrupting the stream.
	waitFor("cleared usage draft", func(text string) bool {
		return !strings.Contains(text, usageDraft) && conptyBusyVisible(text)
	})
	close(releaseStream)
	waitFor("stream completion", func(text string) bool { return strings.Contains(text, "STREAM_FINISHED") })
	waitFor("editor after stream", func(_ string) bool { return conptyEditorReady(screen) })
	write("\x0f")
	waitFor("expanded inline skill", func(text string) bool { return strings.Contains(text, "DEMO_BODY") })
	write("\x0f")
	waitFor("collapsed inline skill again", func(text string) bool {
		return strings.Contains(text, "[skill] demo") && !strings.Contains(text, "DEMO_BODY")
	})
	write("resize-tool\r")
	select {
	case <-toolStarted:
	case <-time.After(8 * time.Second):
		t.Fatal("synthetic tool request did not start")
	}
	waitFor("running bash tool", func(text string) bool { return strings.Contains(text, "sleep 5") })
	for _, size := range [][2]int{{120, 40}, {80, 24}, {60, 16}, {40, 12}, {20, 6}, {80, 24}} {
		resize(size[0], size[1])
		beforeBytes := raw.Len()
		waitFor("tool resize", func(text string) bool { return raw.Len() > beforeBytes && conptyBusyVisible(text) })
	}
	waitFor("tool completion", func(text string) bool { return strings.Contains(text, "TOOL_FINISHED") })
	waitFor("editor after tool", func(_ string) bool { return conptyEditorReady(screen) })
	// Web card: the call is visible while the page is held, then the settled
	// call and its result replace it with no stale progress row.
	write("web-fetch\r")
	select {
	case <-pageArrived:
	case <-time.After(8 * time.Second):
		t.Fatalf("web page request did not start: screen=%q", conptyVisibleText(screen))
	}
	waitFor("pending web card", func(text string) bool { return strings.Contains(text, "fetch "+page.URL+"/page") })
	if text := conptyVisibleText(screen); strings.Contains(text, "ConPTY Page") {
		t.Fatalf("pending web card already shows the result: %q", text)
	}
	releasePageOnce.Do(func() { close(releasePage) })
	waitFor("web completion", func(text string) bool { return strings.Contains(text, "WEB_FINISHED") })
	waitFor("editor after web", func(_ string) bool { return conptyEditorReady(screen) })
	waitFor("settled web card", func(text string) bool {
		return strings.Contains(text, "ConPTY Page") && strings.Contains(text, "chars)")
	})
	if text := conptyVisibleText(screen); strings.Contains(text, "fetching page") {
		t.Fatalf("stale web progress row: %q", text)
	}
	write("/model\r")
	waitFor("model picker", func(text string) bool {
		return conptyModelPickerReady(text, "local-model") && conptyEditorReady(screen)
	})
	// Both local model names remain distinguishable at 20 columns. Other
	// adjacent catalog names can have identical visible prefixes when clipped.
	write("local-model")
	waitFor("filtered model picker", func(text string) bool {
		return strings.Contains(text, "2 matches") && conptyModelPickerReady(text, "local-model")
	})
	for _, size := range [][2]int{{120, 40}, {80, 24}, {60, 16}, {40, 12}, {20, 6}, {80, 24}} {
		beforeSelection := conptyPickerSelection(screen)
		if beforeSelection == "" {
			t.Fatalf("model picker has no visible selected row before resize to %dx%d: %q", size[0], size[1], conptyVisibleText(screen))
		}
		beforeBytes := raw.Len()
		resize(size[0], size[1])
		waitFor("picker resize without a key", func(_ string) bool {
			return raw.Len() > beforeBytes && conptyEditorReady(screen) && conptyLayoutSized(screen) && pickerSelectionMatches(screen, beforeSelection)
		})
		beforeBytes = raw.Len()
		write("\x1b[B")
		waitFor(fmt.Sprintf("picker resize %dx%d", size[0], size[1]), func(_ string) bool {
			return raw.Len() > beforeBytes && conptyEditorReady(screen) && conptyPickerSelection(screen) != "" && conptyPickerSelection(screen) != beforeSelection
		})
	}
	write("\x03\x03") // Cancel the picker, then clear any restored search text.
	waitFor("editor after picker", func(_ string) bool { return conptyEditorReady(screen) && !conptyPickerVisible(screen) })
	write("work interrupted by quit\r")
	waitFor("partial reply before quit", func(text string) bool { return strings.Contains(text, quitPartial) })
	write("/quit\r")
	result := make(chan error, 1)
	go func() {
		code, err := windows.WaitForSingleObject(process.Process, 10_000)
		if err != nil {
			result <- err
			return
		}
		if code != windows.WAIT_OBJECT_0 {
			result <- fmt.Errorf("psi did not exit after /quit (wait result %#x)", code)
			return
		}
		var exitCode uint32
		if err := windows.GetExitCodeProcess(process.Process, &exitCode); err != nil {
			result <- err
		} else if exitCode != 0 {
			result <- fmt.Errorf("psi exited with code %d", exitCode)
		}
		result <- nil
	}()
	select {
	case err := <-result:
		if err != nil {
			drain()
			t.Fatalf("%v: screen=%q", err, conptyVisibleText(screen))
		}
	case <-time.After(12 * time.Second):
		windows.TerminateProcess(process.Process, 1)
		t.Fatal("psi did not settle and exit under ConPTY")
	}
	drain()
	sessionFile := assertAbortedQuitSession(t, work, agentDir)
	_, entries, _, err := session.ReadFileEntries(sessionFile)
	if err != nil {
		t.Fatal(err)
	}
	var shells []*session.BashExecutionMessage
	skillPrompts := 0
	for _, entry := range entries {
		if entry.Message == nil {
			continue
		}
		message := entry.Message.Message
		if message.BashExecution != nil {
			shells = append(shells, message.BashExecution)
		}
		if user := message.User; user != nil && (user.Content == conptySkillPrompt || len(user.SkillBlocks) > 0) {
			skillPrompts++
			if user.Content != conptySkillPrompt || len(user.SkillBlocks) != 1 || !strings.Contains(user.SkillBlocks[0], "DEMO_BODY") {
				t.Fatalf("saved prompt group = %+v", user)
			}
		}
	}
	if skillPrompts != 1 {
		t.Fatalf("saved %d skill prompts, want one", skillPrompts)
	}
	if len(shells) != 3 {
		t.Fatalf("saved shell executions = %d, want 3", len(shells))
	}
	for i, want := range []struct {
		command, output string
		excluded        bool
	}{
		{bangCommand, "CONPTY_BANG\n", false},
		{privateCommand, "CONPTY_PRIVATE\n", true},
	} {
		got := shells[i]
		if got.Command != want.command || got.Output != want.output || got.ExcludeFromContext == nil || *got.ExcludeFromContext != want.excluded || got.Cancelled || got.ExitCode == nil || *got.ExitCode != 0 {
			t.Fatalf("saved shell %d = %+v, want %+v and exit code 0", i, got, want)
		}
	}
	if got := shells[2]; got.Command != cancelCommand || !got.Cancelled || got.ExitCode != nil {
		t.Fatalf("saved cancelled shell = %+v", got)
	}
	// The inline session must never switch to the alternate screen. Full
	// viewport clears inside synchronized output (2026h/l) are expected:
	// they rebuild the main screen on resize.
	for _, sequence := range [][]byte{[]byte("\x1b[?1049h")} {
		if at := bytes.Index(raw.Bytes(), sequence); at >= 0 {
			start, end := max(0, at-24), min(raw.Len(), at+len(sequence)+24)
			t.Fatalf("inline session emitted forbidden screen control %q at %d: %q", sequence, at, raw.Bytes()[start:end])
		}
	}
}

func conptyVisibleText(screen *vt.Emulator) string {
	rows := make([]string, screen.Height())
	for y := 0; y < screen.Height(); y++ {
		var row strings.Builder
		for x := 0; x < screen.Width(); x++ {
			if cell := screen.CellAt(x, y); cell != nil {
				row.WriteString(cell.Content)
			} else {
				row.WriteByte(' ')
			}
		}
		rows[y] = strings.TrimRight(row.String(), " ")
	}
	return strings.Join(rows, "\n")
}

func conptyEditorReady(screen *vt.Emulator) bool {
	if screen == nil || screen.CursorHidden() || screen.Height() < 3 {
		return false
	}
	pos := screen.CursorPosition()
	if pos.Y <= 0 || pos.Y >= screen.Height()-1 {
		return false
	}
	rows := strings.Split(conptyVisibleText(screen), "\n")
	above, below := false, false
	for i, row := range rows {
		if strings.Contains(row, "─") {
			above = above || i < pos.Y
			below = below || i > pos.Y
		}
	}
	return above && below
}

func conptyLayoutSized(screen *vt.Emulator) bool {
	border := strings.Repeat("─", max(1, screen.Width()-1))
	for _, row := range strings.Split(conptyVisibleText(screen), "\n") {
		if row == border {
			return true
		}
	}
	return false
}

func conptyBusyVisible(text string) bool {
	return strings.Contains(text, "Working") || strings.Contains(text, "Esc/Ctrl+C")
}

func conptyPickerVisible(screen *vt.Emulator) bool {
	text := conptyVisibleText(screen)
	return strings.Contains(text, "Models ·") || strings.Contains(text, "→ ")
}

func conptyPickerSelection(screen *vt.Emulator) string {
	return conptyPickerSelectionText(conptyVisibleText(screen))
}

// pickerSelectionMatches compares the selected label across a resize. Narrow
// viewports clip long model names, so one side may be a prefix of the other.
func pickerSelectionMatches(screen *vt.Emulator, want string) bool {
	if want == "" {
		return false
	}
	sel := conptyPickerSelection(screen)
	return sel != "" && (sel == want || strings.HasPrefix(want, sel) || strings.HasPrefix(sel, want))
}

func pseudoConsoleValue(handle windows.Handle) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&handle))
}

func conptyTestEnvironment(home, agentDir, tempDir string) string {
	values := []string{
		"HOME=" + home,
		"LANG=C.UTF-8",
		"PATH=C:\\Program Files\\Git\\usr\\bin;" + os.Getenv("SystemRoot") + `\System32`,
		"PSI_APP_TEST_TOOLS=read,bash,fetch_content",
		"PI_CODING_AGENT_DIR=" + agentDir,
		"PI_CODING_AGENT_SESSION_DIR=",
		"PSI_APP_TEST_PROCESS=1",
		"TERM=xterm",
		"TEMP=" + tempDir,
		"TMP=" + tempDir,
		"USERPROFILE=" + home,
		"SystemRoot=" + os.Getenv("SystemRoot"),
	}
	sort.Slice(values, func(i, j int) bool { return strings.ToUpper(values[i]) < strings.ToUpper(values[j]) })
	return strings.Join(values, "\x00") + "\x00\x00"
}
