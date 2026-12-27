//go:build localperf

package terminal

import (
	"fmt"
	"strings"
	"testing"
)

type previewSink struct {
	writes int
	bytes  int
}

func (w *previewSink) Write(p []byte) (int, error) {
	w.writes++
	w.bytes += len(p)
	return len(p), nil
}

func writePreviewBytes(c *Console, payload []byte, thinking bool) error {
	for i := range payload {
		var (
			n   int
			err error
		)
		if thinking {
			n, err = c.ThinkingWrite(payload[i : i+1])
		} else {
			n, err = c.MarkdownWrite(payload[i : i+1])
		}
		if err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("write length = %d, want 1", n)
		}
	}
	if thinking {
		return c.CloseThinking()
	}
	return c.CloseMarkdown()
}

func BenchmarkConsolePreview(b *testing.B) {
	payload := []byte(strings.Repeat("abcd", 64))
	if len(payload) != 256 {
		b.Fatalf("payload length = %d, want 256", len(payload))
	}
	cases := []struct {
		name     string
		thinking bool
		hide     bool
	}{
		{name: "Text"},
		{name: "Thinking", thinking: true},
		{name: "Hidden", thinking: true, hide: true},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var totalWrites, totalBytes int
			b.StopTimer()
			for i := 0; i < b.N; i++ {
				sink := &previewSink{}
				c := &Console{
					Editor:   NewEditor(),
					Out:      sink,
					writer:   NewWriter(sink),
					SizeFunc: func() (int, int) { return 80, 24 },
				}
				c.SetPresentation(PresentationSnapshot{NoColor: true, Display: DisplaySettings{HideThinking: tc.hide}})
				b.StartTimer()
				err := writePreviewBytes(c, payload, tc.thinking)
				b.StopTimer()
				if err != nil {
					b.Fatalf("writes failed: %v", err)
				}
				if err := c.Err(); err != nil {
					b.Fatalf("Console.Err = %v", err)
				}
				if sink.bytes == 0 {
					b.Fatal("console produced no output")
				}
				totalWrites += sink.writes
				totalBytes += sink.bytes
				c.Close()
			}
			b.StopTimer()
			b.ReportMetric(float64(totalBytes)/float64(b.N), "output-bytes/op")
			b.ReportMetric(float64(totalWrites)/float64(b.N), "writes/op")
		})
	}
}
