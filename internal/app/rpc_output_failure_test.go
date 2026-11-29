package app

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/hypernewbie/psi/internal/tools"
)

type brokenRPCOutput struct {
	err    error
	writes int
}

func (w *brokenRPCOutput) Write(p []byte) (int, error) {
	w.writes++
	return len(p) - 1, w.err
}

func TestRPCOutputFailureStopsIntakeAndSavesShell(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		cause error
	}{
		{"timeout", os.ErrDeadlineExceeded, os.ErrDeadlineExceeded},
		{"short write", nil, io.ErrShortWrite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, store, _ := newRPCTestRunner(t, nil, nil)
			s.shutdown = make(chan struct{})
			output := &brokenRPCOutput{err: tc.err}
			s.encoder = newRPCEncoder(output, s.failTransport)
			started, sendOutput := make(chan struct{}), make(chan struct{})
			s.shellRun = func(ctx context.Context, _ *tools.BashTool, _ string, feed func([]byte)) tools.BashRunResult {
				close(started)
				select {
				case <-ctx.Done():
					return tools.BashRunResult{Cancelled: true}
				case <-sendOutput:
				}
				feed([]byte("partial"))
				<-ctx.Done()
				return tools.BashRunResult{Cancelled: true}
			}
			if resp := s.handle(rpcBashCommand("first", "printf partial", nil)); resp != nil {
				t.Fatalf("admission = %+v", resp)
			}
			waitShellSignal(t, started, "shell start")
			s.mu.Lock()
			worker := s.shells[0]
			s.mu.Unlock()
			close(sendOutput)
			waitShellSignal(t, s.shutdown, "fatal output stopping intake")
			if resp := s.handle(rpcBashCommand("late", "printf late", nil)); resp == nil || resp.Success {
				t.Fatalf("fatal output failure allowed admission: %+v", resp)
			}
			waitShellSignal(t, worker.done, "shell settlement after stdout failure")
			if err := s.transportError(); !errors.Is(err, tc.cause) || output.writes != 1 {
				t.Fatalf("transport error = %v; frame writes = %d", err, output.writes)
			}
			messages := shellMessages(store)
			if len(messages) != 1 || messages[0].Output != "partial" || !messages[0].Cancelled {
				t.Fatalf("stdout failure lost partial shell output: %+v", messages)
			}
		})
	}
}
