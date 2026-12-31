package app

import (
	"context"
	"io"
	"sync"
)

type subagentLink struct {
	decoder *subagentFrames

	// The launcher sends exactly one start frame, after ready. The pipe
	// writer keeps stdin open after delivery so the worker can detect EOF.
	start          chan []byte
	startWritten   chan struct{}
	inputClosed    chan struct{}
	closeInputOnce sync.Once
	inputDone      chan struct{}
	inputErr       error // published when inputDone closes
}

func newSubagentLink(id string) *subagentLink {
	return &subagentLink{
		decoder:      newSubagentFrames(id),
		start:        make(chan []byte, 1),
		startWritten: make(chan struct{}),
		inputClosed:  make(chan struct{}),
		inputDone:    make(chan struct{}),
	}
}

// writeStart waits for pipe delivery, not for the worker's accepted frame.
// An error is terminal for this launch; the caller must reap, not resend.
func (l *subagentLink) writeStart(ctx context.Context, data []byte) error {
	ctx, cancel := context.WithTimeout(ctx, rpcFrameTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	l.start <- data
	select {
	case <-l.startWritten:
		return ctx.Err()
	case <-l.inputDone:
		if l.inputErr != nil {
			return l.inputErr
		}
		return io.ErrClosedPipe
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *subagentLink) finishInput(err error) {
	l.inputErr = err
	close(l.inputDone)
}

func (l *subagentLink) closeInput() {
	l.closeInputOnce.Do(func() { close(l.inputClosed) })
}
