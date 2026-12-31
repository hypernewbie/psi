//go:build unix

package tools

import (
	"bytes"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestUnixShellDrain(t *testing.T) {
	t.Run("queued", func(t *testing.T) {
		first := make(chan struct{})
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		output, writer, err := openShellOutput()
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			unblock()
			writer.Close()
			output.Stop()
			output.Wait()
		}()

		var clock atomic.Int64
		var spool bytes.Buffer
		capture := &tailCapture{
			output: output,
			now:    func() time.Time { return time.Unix(0, clock.Load()) },
			write: func(p []byte) (int, error) {
				if spool.Len() == 0 {
					close(first)
					<-release
				}
				return spool.Write(p)
			},
		}
		if _, err := writer.WriteString("A"); err != nil {
			t.Fatal(err)
		}
		if err := output.StartPump(capture); err != nil {
			t.Fatal(err)
		}
		select {
		case <-first:
		case <-output.Done():
			t.Fatal("pump stopped before the first capture write")
		}

		// The first write holds the pump while B queues and the leader exits.
		if _, err := writer.WriteString("B"); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		capture.touch()
		clock.Add(int64(idleDrainGrace + time.Nanosecond))
		idle, err := capture.idle()
		if err != nil {
			t.Fatal(err)
		}
		if idle {
			output.Stop()
		}
		unblock()
		if err := output.Wait(); err != nil {
			t.Fatal(err)
		}
		if got := spool.String(); got != "AB" || idle {
			t.Fatalf("captured %q, idle=%t; want AB, idle=false", got, idle)
		}
	})

	t.Run("quiet_writer", func(t *testing.T) {
		output, writer, err := openShellOutput()
		if err != nil {
			t.Fatal(err)
		}
		// Keep the inherited write end open through Wait. The pump must
		// stop even though it cannot get EOF from the writer.
		defer writer.Close()
		defer output.Stop()
		if err := output.StartPump(io.Discard); err != nil {
			t.Fatal(err)
		}

		now := time.Unix(0, 0)
		capture := &tailCapture{output: output, now: func() time.Time { return now }}
		capture.touch()
		now = now.Add(idleDrainGrace + time.Nanosecond)
		if idle, err := capture.idle(); err != nil || !idle {
			t.Fatalf("quiet pipe: idle=%t, err=%v; want idle", idle, err)
		}
		output.Stop()
		if err := output.Wait(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("open_writer", func(t *testing.T) {
		output, writer, err := openShellOutput()
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			writer.Close()
			output.Stop()
			output.Wait()
		}()

		var clock atomic.Int64
		var spool bytes.Buffer
		capture := &tailCapture{
			output: output,
			now:    func() time.Time { return time.Unix(0, clock.Load()) },
			write:  spool.Write,
		}
		// Leave the writer open so readiness comes from input, not hangup.
		if _, err := writer.WriteString("A"); err != nil {
			t.Fatal(err)
		}
		capture.touch()
		clock.Add(int64(idleDrainGrace + time.Nanosecond))
		if idle, err := capture.idle(); err != nil || idle {
			t.Fatalf("idle=%t, err=%v; want queued output preserved", idle, err)
		}

		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		if err := output.StartPump(capture); err != nil {
			t.Fatal(err)
		}
		if err := output.Wait(); err != nil {
			t.Fatal(err)
		}
		if got := spool.String(); got != "A" {
			t.Fatalf("captured %q, want A", got)
		}
		output.Stop()
		if idle, err := output.CanStopForIdle(); err == nil || idle {
			t.Fatalf("closed reader: idle=%t, err=%v; want false and an error", idle, err)
		}
	})
}
