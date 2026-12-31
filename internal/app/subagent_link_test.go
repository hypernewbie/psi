package app

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestSubagentStartWriteTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		link := newSubagentLink("worker-unresponsive")
		frame := []byte("start\n")
		started := time.Now()
		err := link.writeStart(t.Context(), frame)
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) != rpcFrameTimeout {
			t.Fatalf("stalled start write = %v after %v", err, time.Since(started))
		}
	})
}
