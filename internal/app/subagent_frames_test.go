package app

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func BenchmarkSubagentEncodeFrame(b *testing.B) {
	start := subagentTestStart("http://127.0.0.1:12345/v1", "worker-1", 1000)
	for _, tc := range []struct {
		name  string
		frame any
	}{
		{"start", start},
		{"report", subagentReportFrame{Type: subagentFrameReport, ID: start.ID, Text: "finding"}},
		{"final", subagentFinalFrame{Type: subagentFrameFinal, ID: start.ID, Status: subagentStatusCompleted, Text: strings.Repeat("x", 512<<10)}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			want := mustEncode(b, tc.frame)
			b.SetBytes(int64(len(want)))
			for b.Loop() {
				got, err := encodeSubagentFrame(tc.frame)
				if err != nil || !bytes.Equal(got, want) {
					b.Fatal("frame encoding changed")
				}
			}
		})
	}
}

func TestSubagentChildFrames(t *testing.T) {
	ready := mustEncode(t, subagentReadyFrame{Type: subagentFrameReady, Version: subagentProtocolVersion})
	accepted := mustEncode(t, subagentAcceptedFrame{Type: subagentFrameAccepted, ID: "worker-1"})
	report := mustEncode(t, subagentReportFrame{Type: subagentFrameReport, ID: "worker-1", Text: "finding"})
	final := mustEncode(t, subagentFinalFrame{Type: subagentFrameFinal, ID: "worker-1", Status: subagentStatusCompleted, Text: "answer"})
	stream := newSubagentFrames("worker-1")
	if _, err := stream.Write(ready[:5]); err != nil {
		t.Fatalf("ready prefix: %v", err)
	}
	input := bytes.Join([][]byte{ready[5:], accepted, report, final}, nil)
	if _, err := stream.Write(input); err != nil {
		t.Fatal(err)
	}
	stream.finish(nil)
	var got []subagentFrame
	for frame := range stream.out {
		got = append(got, frame)
	}
	if len(got) != 4 || got[0].Type != subagentFrameReady || got[1].Type != subagentFrameAccepted || got[2].Text != "finding" || got[3].Text != "answer" {
		t.Fatalf("decoded frames = %+v", got)
	}
	if !errors.Is(stream.terminalErr(), io.EOF) {
		t.Fatalf("terminal error = %v", stream.terminalErr())
	}

	for _, tc := range []struct {
		name  string
		write [][]byte
	}{
		{"wrong ready version", [][]byte{mustEncode(t, subagentReadyFrame{Type: subagentFrameReady, Version: 2})}},
		{"ready out of order", [][]byte{accepted}},
		{"wrong accepted ID", [][]byte{ready, mustEncode(t, subagentAcceptedFrame{Type: subagentFrameAccepted, ID: "worker-2"})}},
		{"report before accepted", [][]byte{ready, report}},
		{"wrong report ID", [][]byte{ready, accepted, mustEncode(t, subagentReportFrame{Type: subagentFrameReport, ID: "worker-2", Text: "x"})}},
		{"wrong final ID", [][]byte{ready, accepted, bytes.Replace(final, []byte("worker-1"), []byte("worker-2"), 1)}},
		{"invalid report UTF-8", [][]byte{ready, accepted, bytes.Replace(report, []byte("finding"), []byte{0xff}, 1)}},
		{"empty report", [][]byte{ready, accepted, mustEncode(t, subagentReportFrame{Type: subagentFrameReport, ID: "worker-1", Text: " "})}},
		{"report after final", [][]byte{ready, accepted, final, report}},
		{"duplicate final", [][]byte{ready, accepted, final, final}},
		{"failed final with text", [][]byte{ready, accepted, mustEncode(t, subagentFinalFrame{Type: subagentFrameFinal, ID: "worker-1", Status: subagentStatusFailed, Text: "answer", Error: "failed"})}},
		{"failed final without error", [][]byte{ready, accepted, mustEncode(t, subagentFinalFrame{Type: subagentFrameFinal, ID: "worker-1", Status: subagentStatusFailed})}},
		{"completed final without text", [][]byte{ready, accepted, mustEncode(t, subagentFinalFrame{Type: subagentFrameFinal, ID: "worker-1", Status: subagentStatusCompleted})}},
		{"completed final with error", [][]byte{ready, accepted, mustEncode(t, subagentFinalFrame{Type: subagentFrameFinal, ID: "worker-1", Status: subagentStatusCompleted, Text: "ok", Error: "bad"})}},
		{"cancelled final with text", [][]byte{ready, accepted, mustEncode(t, subagentFinalFrame{Type: subagentFrameFinal, ID: "worker-1", Status: subagentStatusCancelled, Text: "bad"})}},
		{"unknown status", [][]byte{ready, accepted, mustEncode(t, subagentFinalFrame{Type: subagentFrameFinal, ID: "worker-1", Status: "weird"})}},
		{"unknown frame", [][]byte{ready, accepted, []byte("{\"type\":\"extra\"}\n")}},
		{"unknown child field", [][]byte{ready, accepted, []byte("{\"type\":\"final\",\"id\":\"worker-1\",\"status\":\"completed\",\"text\":\"ok\",\"secret\":\"x\"}\n")}},
		{"duplicate child field", [][]byte{ready, accepted, []byte("{\"type\":\"final\",\"id\":\"worker-1\",\"status\":\"completed\",\"text\":\"ok\",\"text\":\"other\"}\n")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoder := newSubagentFrames("worker-1")
			last := len(tc.write) - 1
			for _, data := range tc.write[:last] {
				if _, err := decoder.Write(data); err != nil {
					t.Fatalf("valid frame prefix rejected: %v", err)
				}
			}
			if _, err := decoder.Write(tc.write[last]); !errors.Is(err, errSubagentProtocol) {
				t.Fatalf("invalid frame returned %v, want protocol error", err)
			}
		})
	}

	t.Run("incomplete frame after final", func(t *testing.T) {
		decoder := newSubagentFrames("worker-1")
		// A missing final would itself cause a protocol error and mask a dropped tail.
		if _, err := decoder.Write(bytes.Join([][]byte{ready, accepted, final, []byte(`{`)}, nil)); err != nil {
			t.Fatal(err)
		}
		decoder.finish(io.EOF)
		if err := decoder.terminalErr(); !errors.Is(err, errSubagentProtocol) {
			t.Fatalf("incomplete trailing frame terminal error = %v", err)
		}
	})

	t.Run("stream ends before final", func(t *testing.T) {
		decoder := newSubagentFrames("worker-1")
		if _, err := decoder.Write(ready); err != nil {
			t.Fatal(err)
		}
		if _, err := decoder.Write(accepted); err != nil {
			t.Fatal(err)
		}
		decoder.finish(nil)
		if err := decoder.terminalErr(); !errors.Is(err, errSubagentProtocol) {
			t.Fatalf("clean EOF before final terminal error = %v", err)
		}
	})

	t.Run("queue overflow", func(t *testing.T) {
		decoder := newSubagentFrames("worker-1")
		var burst bytes.Buffer
		burst.Write(ready)
		burst.Write(accepted)
		// Ready and accepted occupy the first two slots. Only the last report overflows.
		for i := 0; i < cap(decoder.out)-1; i++ {
			burst.Write(report)
		}
		want := burst.Len() - len(report)
		n, err := decoder.Write(burst.Bytes())
		if n != want || !errors.Is(err, errSubagentProtocol) {
			t.Fatalf("queue overflow wrote %d bytes, %v; want %d and protocol error", n, err, want)
		}
		decoder.finish(io.ErrClosedPipe)
		if !errors.Is(decoder.terminalErr(), err) {
			t.Fatalf("transport shutdown replaced overflow: %v", decoder.terminalErr())
		}
	})

	t.Run("encoder limit", func(t *testing.T) {
		// The JSON alone fits exactly. Its newline must put the frame over the limit.
		frame := subagentReportFrame{Type: subagentFrameReport, ID: "worker-1"}
		frame.Text = strings.Repeat("a", subagentMaxFrameBytes+1-len(mustEncode(t, frame)))
		if _, err := encodeSubagentFrame(frame); !errors.Is(err, errSubagentFrameTooLarge) {
			t.Fatalf("oversize encode error = %v", err)
		}
	})
}

func TestSubagentChildFrameLimit(t *testing.T) {
	ready := mustEncode(t, subagentReadyFrame{Type: subagentFrameReady, Version: subagentProtocolVersion})
	// Padding is valid JSON whitespace; the last byte is reserved for LF.
	line := bytes.Repeat([]byte{' '}, subagentMaxFrameBytes+1)
	copy(line, ready[:len(ready)-1])
	decoder := newSubagentFrames("worker-1")
	if _, err := decoder.Write(line[:subagentMaxFrameBytes-1]); err != nil {
		t.Fatalf("valid prefix rejected: %v", err)
	}
	if _, err := decoder.Write([]byte{'\n'}); err != nil {
		t.Fatalf("exact limit rejected: %v", err)
	}
	select {
	case frame := <-decoder.out:
		if frame.Type != subagentFrameReady {
			t.Fatalf("exact-limit frame = %+v", frame)
		}
	default:
		t.Fatal("exact-limit frame not delivered")
	}
	line[subagentMaxFrameBytes] = '\n'
	decoder = newSubagentFrames("worker-1")
	if _, err := decoder.Write(line[:subagentReadChunkSize]); err != nil {
		t.Fatal(err)
	}
	if _, err := decoder.Write(line[subagentReadChunkSize:]); !errors.Is(err, errSubagentProtocol) {
		t.Fatalf("fragmented oversize frame error = %v", err)
	}
	if len(decoder.buf) >= subagentMaxFrameBytes {
		t.Fatal("buffered oversized input before rejection")
	}
}

func BenchmarkSubagentReadFrames(b *testing.B) {
	answer := strings.Repeat("x", 512<<10)
	stream := bytes.Join([][]byte{
		mustEncode(b, subagentReadyFrame{Type: subagentFrameReady, Version: subagentProtocolVersion}),
		mustEncode(b, subagentAcceptedFrame{Type: subagentFrameAccepted, ID: "worker-1"}),
		mustEncode(b, subagentFinalFrame{Type: subagentFrameFinal, ID: "worker-1", Status: subagentStatusCompleted, Text: answer}),
	}, nil)
	b.SetBytes(int64(len(stream)))
	for b.Loop() {
		decoder := newSubagentFrames("worker-1")
		for rest := stream; len(rest) > 0; {
			n := min(len(rest), subagentReadChunkSize)
			if _, err := decoder.Write(rest[:n]); err != nil {
				b.Fatal(err)
			}
			rest = rest[n:]
		}
		decoder.finish(nil)
		var final subagentFrame
		for frame := range decoder.out {
			final = frame
		}
		if decoder.terminalErr() != io.EOF || final.Text != answer {
			b.Fatal("final answer did not round trip")
		}
	}
}
