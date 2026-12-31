//go:build acceptance && windows

package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/charmbracelet/x/vt"
	"golang.org/x/sys/windows"
)

type subagentConPTY struct {
	t       *testing.T
	input   *os.File
	process windows.Handle
	chunks  chan []byte
	screen  *vt.Emulator
	pending string
}

func startSubagentInteractivePTY(t *testing.T, binary string, dirs subagentAcceptanceDirs, args ...string) subagentInteractivePTY {
	t.Helper()
	pipe := func() (*os.File, *os.File) {
		var r, w windows.Handle
		if err := windows.CreatePipe(&r, &w, nil, 0); err != nil {
			t.Fatal(err)
		}
		read, write := os.NewFile(uintptr(r), "conpty read"), os.NewFile(uintptr(w), "conpty write")
		t.Cleanup(func() { _ = read.Close(); _ = write.Close() })
		return read, write
	}
	inRead, inWrite := pipe()
	outRead, outWrite := pipe()
	const width, height = 80, 40
	var pseudo windows.Handle
	if err := windows.CreatePseudoConsole(windows.Coord{X: width, Y: height}, windows.Handle(inRead.Fd()), windows.Handle(outWrite.Fd()), 0, &pseudo); err != nil {
		t.Fatal(err)
	}
	_ = inRead.Close()
	_ = outWrite.Close()
	q := &subagentConPTY{t: t, input: inWrite, chunks: make(chan []byte, 64), screen: vt.NewEmulator(width, height)}
	closing, drained := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(q.chunks)
		defer close(drained)
		buf := make([]byte, 4096)
		for {
			n, err := outRead.Read(buf)
			if n > 0 {
				select {
				case q.chunks <- append([]byte(nil), buf[:n]...):
				case <-closing:
					// Keep draining until ClosePseudoConsole releases the pipe.
				}
			}
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		close(closing)
		windows.ClosePseudoConsole(pseudo)
		<-drained
		_ = q.screen.Close()
	})
	attributes, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		t.Fatal(err)
	}
	defer attributes.Delete()
	if err := attributes.Update(procThreadAttributePseudoConsole, pseudoConsoleValue(pseudo), unsafe.Sizeof(pseudo)); err != nil {
		t.Fatal(err)
	}
	wide := func(value string) *uint16 {
		p, err := windows.UTF16PtrFromString(value)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	command := []string{windows.EscapeArg(binary)}
	for _, arg := range args {
		command = append(command, windows.EscapeArg(arg))
	}
	env := utf16.Encode([]rune(conptyTestEnvironment(dirs.home, dirs.agentDir, filepath.Join(dirs.home, "tmp"))))
	startup := windows.StartupInfoEx{}
	startup.StartupInfo.Cb = uint32(unsafe.Sizeof(startup))
	startup.StartupInfo.Flags = windows.STARTF_USESTDHANDLES
	startup.ProcThreadAttributeList = attributes.List()
	var process windows.ProcessInformation
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT)
	if err := windows.CreateProcess(wide(binary), wide(strings.Join(command, " ")), nil, nil, false, flags, &env[0], wide(dirs.work), &startup.StartupInfo, &process); err != nil {
		t.Fatal(err)
	}
	_ = windows.CloseHandle(process.Thread)
	q.process = process.Process
	t.Cleanup(func() {
		if state, _ := windows.WaitForSingleObject(q.process, 0); state == uint32(windows.WAIT_TIMEOUT) {
			_ = windows.TerminateProcess(q.process, 1)
			_, _ = windows.WaitForSingleObject(q.process, 5000)
		}
		_ = windows.CloseHandle(q.process)
	})
	return q
}

func (q *subagentConPTY) write(text string) {
	q.t.Helper()
	if _, err := q.input.WriteString(text); err != nil {
		q.t.Fatal(err)
	}
}

func (q *subagentConPTY) prompt() {
	q.until("editor", func() bool { return conptyEditorReady(q.screen) })
}

func (q *subagentConPTY) wait(text string) {
	q.until(text, func() bool {
		if _, after, found := strings.Cut(q.pending, text); found {
			q.pending = after
			return true
		}
		return false
	})
}

func (q *subagentConPTY) waitScreen(text string) {
	q.until(text, func() bool { return strings.Contains(conptyVisibleText(q.screen), text) })
}

func (q *subagentConPTY) until(label string, ready func() bool) {
	q.t.Helper()
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	for !ready() {
		select {
		case chunk, ok := <-q.chunks:
			if !ok {
				q.t.Fatalf("ConPTY closed waiting for %q", label)
			}
			q.pending += string(chunk)
			if _, err := q.screen.Write(chunk); err != nil {
				q.t.Fatal(err)
			}
		case <-deadline.C:
			q.t.Fatalf("ConPTY did not show %q: %q", label, conptyVisibleText(q.screen))
		}
	}
}

func (q *subagentConPTY) finish() {
	q.t.Helper()
	state, err := windows.WaitForSingleObject(q.process, 10000)
	if err != nil || state != uint32(windows.WAIT_OBJECT_0) {
		q.t.Fatalf("psi did not exit: wait state %v, error %v", state, err)
	}
	var code uint32
	if err := windows.GetExitCodeProcess(q.process, &code); err != nil || code != 0 {
		q.t.Fatalf("psi exit code %d, error %v", code, err)
	}
}
