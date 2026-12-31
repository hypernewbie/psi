package app

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func BenchmarkSubagentReadStart(b *testing.B) {
	for _, fixture := range []struct {
		name string
		size int
	}{
		{"task", 0},
		{"large context", 512 << 10},
	} {
		b.Run(fixture.name, func(b *testing.B) {
			start := subagentTestStart("http://127.0.0.1:12345/v1", "worker-1", 1000)
			start.Context[0].Content += strings.Repeat("x", fixture.size)
			frame, err := encodeSubagentFrame(start)
			if err != nil {
				b.Fatal(err)
			}
			input := bytes.NewReader(frame)
			reader := bufio.NewReaderSize(input, 64<<10)
			b.ReportAllocs()
			b.SetBytes(int64(len(frame)))
			for b.Loop() {
				input.Reset(frame)
				reader.Reset(input)
				result := readSubagentStartResult(reader)
				if result.err != nil || result.start.ID != start.ID || result.start.Context[0].Content != start.Context[0].Content {
					b.Fatal("start frame did not round trip")
				}
			}
		})
	}
}

func TestSubagentEncodeRejectsInvalidText(t *testing.T) {
	var out bytes.Buffer
	writer := subagentFrameWriter{w: &out}
	err := writer.writeJSON(subagentReportFrame{Type: subagentFrameReport, ID: "worker-1", Text: "bad\xfftext"})
	if err == nil || out.Len() != 0 {
		t.Fatalf("invalid report wrote %d bytes, error = %v", out.Len(), err)
	}
}

func TestSubagentDeadline(t *testing.T) {
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, tc := range []struct {
		name string
		now  time.Time
		ms   int64
		want time.Time
	}{
		{"remaining from receipt", started.Add(10 * time.Second), 1500, started.Add(11*time.Second + 500*time.Millisecond)},
		{"cap from startup", started.Add(4 * time.Minute), int64(5 * time.Minute / time.Millisecond), started.Add(subagentMaxDeadline)},
		{"missing deadline uses cap", started.Add(2 * time.Second), 0, started.Add(subagentMaxDeadline)},
		{"negative deadline uses cap", started.Add(2 * time.Second), -1, started.Add(subagentMaxDeadline)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := subagentDeadline(started, tc.now, tc.ms); !got.Equal(tc.want) {
				t.Fatalf("subagentDeadline = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSubagentWorkerTrailingInput(t *testing.T) {
	for _, registerFirst := range []bool{true, false} {
		name := "stop before cancellation registration"
		if registerFirst {
			name = "stop after cancellation registration"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				in, parent := io.Pipe()
				defer parent.Close()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				stop := &subagentWorkerStop{}
				if registerFirst {
					stop.setCancel(cancel)
				}
				start := subagentTestStart("http://127.0.0.1:1/v1", "worker-trailing", 1000)
				gotStart := make(chan subagentStartResult, 1)
				go readSubagentInput(in, gotStart, stop)
				if _, err := parent.Write(mustEncode(t, start)); err != nil {
					t.Fatal(err)
				}
				if result := <-gotStart; result.err != nil || result.start.ID != start.ID {
					t.Fatalf("worker rejected valid start: %v", result.err)
				}
				// Keep the pipe open and leave the second line incomplete.
				if _, err := io.WriteString(parent, "{"); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if status, reason := stop.state(); status != subagentStatusFailed || !strings.Contains(reason, "unexpected input after start") {
					t.Fatalf("trailing byte settled as %q: %q", status, reason)
				}
				if !registerFirst {
					stop.setCancel(cancel)
				}
				if !errors.Is(ctx.Err(), context.Canceled) {
					t.Fatal("trailing input did not cancel the worker context")
				}
			})
		})
	}
}
