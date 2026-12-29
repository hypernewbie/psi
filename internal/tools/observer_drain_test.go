package tools

import (
	"bytes"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBashObserverDrain(t *testing.T) {
	var clock atomic.Int64
	var spool bytes.Buffer
	observing, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	capture := tailCapture{
		write: spool.Write,
		now:   func() time.Time { return time.Unix(0, clock.Load()) },
		onWrite: func(p []byte) {
			if string(p) != "accepted" {
				t.Errorf("observer got %q", p)
			}
			close(observing)
			<-release
		},
	}
	go func() {
		defer close(done)
		_, _ = capture.Write([]byte("accepted"))
	}()
	defer func() { unblock(); <-done }()
	<-observing
	clock.Add(int64(time.Hour))
	if idle, err := capture.idle(); err != nil || idle {
		t.Fatalf("blocked observation: idle=%t err=%v; want active", idle, err)
	}
	unblock()
	<-done
	if idle, err := capture.idle(); err != nil || idle {
		t.Fatalf("after observation: idle=%t err=%v; want fresh grace period", idle, err)
	}
	clock.Add(int64(idleDrainGrace + time.Nanosecond))
	if idle, err := capture.idle(); err != nil || !idle {
		t.Fatalf("after grace period: idle=%t err=%v; want idle", idle, err)
	}
}
