package terminal

// PLAN3 P3-053: bounded terminal writes with error propagation. Short
// writes loop without losing or duplicating the suffix; zero progress and
// invalid counts fail instead of spinning; EPIPE and other errors propagate
// with correct byte order.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
)

type faultWriter struct {
	calls int
	mode  string // short, zero, badcount, epipe, block-then-eof(fail)
	buf   []byte
}

func (w *faultWriter) Write(p []byte) (int, error) {
	w.calls++
	switch w.mode {
	case "short":
		n := len(p) / 2
		if n == 0 && len(p) > 0 {
			n = 1
		}
		w.buf = append(w.buf, p[:n]...)
		return n, nil
	case "zero":
		return 0, nil
	case "badcount":
		return len(p) + 1, nil
	case "epipe":
		n := len(p) / 2
		w.buf = append(w.buf, p[:n]...)
		return n, errors.New("broken pipe")
	}
	w.buf = append(w.buf, p...)
	return len(p), nil
}

func TestStreamerWriteFailure(t *testing.T) {
	w := &faultWriter{mode: "epipe"}
	s := NewStreamer(w, true)
	s.Delta("abcd")
	failed := s.pending
	s.Flush()
	for _, b := range failed {
		if b != 0 {
			t.Fatal("a retired stream byte survived the write failure")
		}
	}
	firstErr := s.err
	if firstErr == nil {
		t.Fatal("flush did not save the write error")
	}

	s.Delta("next")
	suppressed := s.pending
	s.Flush()
	for _, b := range suppressed {
		if b != 0 {
			t.Fatal("a retired stream byte survived the suppressed write")
		}
	}
	s.Close()
	if string(w.buf) != "ab" || w.calls != 1 {
		t.Fatalf("writer accepted %q in %d calls, want ab in one call", w.buf, w.calls)
	}
	if s.Pending() || s.err != firstErr {
		t.Fatalf("after close: pending=%t, err=%v, want no pending bytes and %v", s.Pending(), s.err, firstErr)
	}
}

type frameWriteFault struct {
	accepted bytes.Buffer
	left     int
	fail     error
	cleanup  bool
	failed   bool
}

func (f *frameWriteFault) Write(p []byte) (int, error) {
	if f.failed {
		if f.cleanup && string(p) == "\x1b[?2026l" {
			return f.accepted.Write(p)
		}
		return 0, io.ErrUnexpectedEOF
	}
	n, _ := f.accepted.Write(p[:min(len(p), f.left)])
	f.left -= n
	if f.left == 0 && (f.fail != nil || n == 0) {
		f.failed = true
		return n, f.fail
	}
	return n, nil
}

func TestFrameScratchWipedAfterFailureAndGrowth(t *testing.T) {
	for _, large := range []bool{false, true} {
		t.Run(fmt.Sprintf("growth=%t", large), func(t *testing.T) {
			w := NewWriter(io.Discard)
			initial := Frame{Width: 80, Height: 24, Tail: []string{"original draft"}, TailCellWidth: []int{14}, CursorCol: 14}
			if err := w.Emit(initial); err != nil {
				t.Fatal(err)
			}
			old := w.frameScratch[:cap(w.frameScratch)]
			if len(old) == 0 {
				t.Fatal("small frame scratch was not retained")
			}
			w.Out = &frameWriteFault{left: 1, fail: io.ErrClosedPipe}
			update := initial
			update.Tail = []string{"new draft"}
			update.TailCellWidth, update.CursorCol = []int{9}, 9
			if large {
				update.Append = strings.Repeat("a", 8192) + "\r\n"
			}
			if err := w.Emit(update); !errors.Is(err, io.ErrClosedPipe) || !w.invalidTail || !slices.Equal(w.prevTail, initial.Tail) {
				t.Fatal("failed frame changed the last successful snapshot")
			}
			if large && cap(w.frameScratch) != 0 || !large && cap(w.frameScratch) == 0 {
				t.Fatal("incorrect scratch retention after a failed frame")
			}
			for _, data := range [][]byte{old, w.frameScratch[:cap(w.frameScratch)]} {
				for _, b := range data {
					if b != 0 {
						t.Fatal("a retired frame byte survived the write failure")
					}
				}
			}
		})
	}
}

func TestLiveFrameWriteFailurePreservesTail(t *testing.T) {
	initial := Frame{Width: 80, Height: 10, Tail: []string{"old", "> "}, TailCellWidth: []int{3, 2}, CursorRow: 1, CursorCol: 2}
	appendFrame := Frame{Width: 80, Height: 10, Append: strings.Repeat("a", 70000) + "\r\n", Tail: []string{"new", "> edit"}, TailCellWidth: []int{3, 6}, CursorRow: 1, CursorCol: 6}
	makeWriter := func() (*Writer, *bytes.Buffer) {
		t.Helper()
		var wire bytes.Buffer
		w := NewWriter(&wire)
		if err := w.Emit(initial); err != nil {
			t.Fatal(err)
		}
		wire.Reset()
		return w, &wire
	}
	checkSnapshot := func(t *testing.T, w *Writer, invalid bool) {
		t.Helper()
		if !slices.Equal(w.prevTail, initial.Tail) || !slices.Equal(w.prevTailCellWidth, initial.TailCellWidth) || w.prevCursorRow != initial.CursorRow || w.prevCursorCol != initial.CursorCol || w.invalidTail != invalid {
			t.Fatalf("failed write changed saved tail, or invalid=%t, want %t", w.invalidTail, invalid)
		}
	}
	control, wire := makeWriter()
	if err := control.Emit(appendFrame); err != nil {
		t.Fatal(err)
	}
	for _, offset := range []int{0, 1, 11, 65536, 65537, wire.Len()} {
		for _, injected := range []error{nil, io.ErrClosedPipe} {
			if offset == wire.Len() && injected == nil {
				continue // Accepting the entire frame without error is success.
			}
			t.Run(fmt.Sprintf("append/%d/%v", offset, injected), func(t *testing.T) {
				w, _ := makeWriter()
				fault := &frameWriteFault{left: offset, fail: injected}
				w.Out = fault
				wantErr := injected
				if wantErr == nil {
					wantErr = io.ErrShortWrite
				}
				if err := w.Emit(appendFrame); !errors.Is(err, wantErr) {
					t.Fatalf("got %v, want %v", err, wantErr)
				}
				if !bytes.Equal(fault.accepted.Bytes(), wire.Bytes()[:offset]) {
					t.Fatal("accepted bytes are not the successful prefix")
				}
				checkSnapshot(t, w, offset > 0)
			})
		}
	}
	for _, mode := range []string{"zero", "badcount"} {
		t.Run(mode, func(t *testing.T) {
			w, _ := makeWriter()
			w.Out = &faultWriter{mode: mode}
			if err := w.Emit(appendFrame); !errors.Is(err, io.ErrShortWrite) {
				t.Fatalf("got %v, want ErrShortWrite", err)
			}
			checkSnapshot(t, w, mode == "badcount")
		})
	}
	redraw := Frame{FullRedraw: true, Width: 75, Height: 8, DocumentRows: []string{"history"}, Tail: []string{"next"}, TailCellWidth: []int{4}}
	fullControl, fullWire := makeWriter()
	if err := fullControl.Emit(redraw); err != nil {
		t.Fatal(err)
	}
	for _, offset := range []int{0, len("\x1b[?2026h") + 1} {
		for _, cleanup := range []bool{false, true} {
			t.Run(fmt.Sprintf("redraw/%d/cleanup=%t", offset, cleanup), func(t *testing.T) {
				w, _ := makeWriter()
				out := &frameWriteFault{left: offset, fail: io.ErrClosedPipe, cleanup: cleanup}
				w.Out = out
				if err := w.Emit(redraw); !errors.Is(err, io.ErrClosedPipe) {
					t.Fatalf("redraw did not preserve the first error: %v", err)
				}
				want := fullWire.String()[:offset]
				if cleanup {
					want += "\x1b[?2026l"
				}
				if out.accepted.String() != want {
					t.Fatalf("redraw accepted %q, want %q", out.accepted.String(), want)
				}
				checkSnapshot(t, w, offset > 0 || cleanup)
			})
		}
	}
	t.Run("failed compatibility resize keeps invalid tail", func(t *testing.T) {
		w, _ := makeWriter()
		w.InvalidateTail()
		w.SetResizeCursorPosition(2, 0)
		w.Out = &frameWriteFault{fail: io.ErrClosedPipe}
		if err := w.Emit(Frame{Width: 79, Height: 9, Tail: []string{"new"}}); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("resize failure: %v", err)
		}
		checkSnapshot(t, w, true)
	})
}

func TestF53WriterFaults(t *testing.T) {
	payload := strings.Repeat("abcdefgh", 9000) // > 64KiB forces multiple units
	if err := WriteBounded(&faultWriter{mode: "ok"}, []byte(payload)); err != nil {
		t.Fatalf("ok writer: %v", err)
	}
	// Short writes: exact bytes, correct order, no duplication.
	sw := &faultWriter{mode: "short"}
	if err := WriteBounded(sw, []byte(payload)); err != nil {
		t.Fatalf("short writes: %v", err)
	}
	if string(sw.buf) != payload {
		t.Fatal("short-write suffix lost or duplicated")
	}
	// Zero progress: fail, do not spin.
	if err := WriteBounded(&faultWriter{mode: "zero"}, []byte("x")); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("zero progress: %v", err)
	}
	// Invalid counts: fail.
	if err := WriteBounded(&faultWriter{mode: "badcount"}, []byte("x")); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("bad count: %v", err)
	}
	// EPIPE propagates after partial bytes.
	ew := &faultWriter{mode: "epipe"}
	if err := WriteBounded(ew, []byte("hello")); err == nil || !strings.Contains(err.Error(), "broken pipe") {
		t.Fatalf("epipe: %v", err)
	}
	// Partial bytes already accepted stay; the error still propagates.
	if string(ew.buf) != "he" {
		t.Fatalf("epipe prefix wrong: %q", ew.buf)
	}
}
