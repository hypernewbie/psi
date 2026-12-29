//go:build windows

package managedproc

import (
	"bytes"
	"errors"
	"io"
	"os"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const pipeTestWatchdog = 10 * time.Second

var procGetHandleInformation = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetHandleInformation")

func assertPipeHandleNotInherited(t *testing.T, name string, handle windows.Handle) {
	t.Helper()
	if handle == 0 || handle == windows.InvalidHandle {
		t.Fatalf("%s handle is invalid", name)
	}
	var flags uint32
	ok, _, callErr := procGetHandleInformation.Call(uintptr(handle), uintptr(unsafe.Pointer(&flags)))
	if ok == 0 {
		t.Fatalf("GetHandleInformation(%s): %v", name, callErr)
	}
	if flags&windows.HANDLE_FLAG_INHERIT != 0 {
		t.Fatalf("%s handle is inheritable", name)
	}
}

func waitPipePending(t *testing.T, pending <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-pending:
	case <-time.After(pipeTestWatchdog):
		t.Fatalf("timed out waiting for %s to reach ERROR_IO_PENDING", what)
	}
}

func waitPipeWorkerDone(t *testing.T, p *Pipe) error {
	t.Helper()
	select {
	case <-p.Done():
		return p.Wait()
	case <-time.After(pipeTestWatchdog):
		t.Fatal("managed pipe worker did not complete")
		return nil
	}
}

func waitPipePeer(t *testing.T, what string, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(pipeTestWatchdog):
		t.Fatalf("timed out waiting for peer %s", what)
		return nil
	}
}

func drainPipePeerUntilEOF(file *os.File) (int64, error) {
	buf := make([]byte, 4096)
	var total int64
	for {
		n, err := file.Read(buf)
		total += int64(n)
		if n > 0 {
			continue
		}
		if err == nil {
			continue
		}
		if errors.Is(err, io.EOF) || isPipeReadEOF(err) {
			return total, nil
		}
		return total, err
	}
}

type repeatChunkReader struct {
	chunk []byte
}

func (r repeatChunkReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	return copy(p, r.chunk), nil
}

type blockingPipeWriter struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	first   chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *blockingPipeWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	_, _ = w.buf.Write(p)
	w.mu.Unlock()
	w.once.Do(func() {
		close(w.first)
		<-w.release
	})
	return len(p), nil
}

func (w *blockingPipeWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func TestWinManagedPipe(t *testing.T) {
	t.Run("read pending stop releases endpoint", func(t *testing.T) {
		read, child, err := NewReadPipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = child.Close() })
		t.Cleanup(func() { _ = read.Close() })
		assertPipeHandleNotInherited(t, "parent read", read.handle)
		assertPipeHandleNotInherited(t, "child write", windows.Handle(child.Fd()))

		pending := make(chan struct{})
		var once sync.Once
		read.pendingHook = func() { once.Do(func() { close(pending) }) }
		var dst bytes.Buffer
		if err := read.StartRead(&dst); err != nil {
			t.Fatal(err)
		}
		waitPipePending(t, pending, "read")
		read.Stop()
		if err := waitPipeWorkerDone(t, read); !errors.Is(err, ErrPipeStopped) {
			t.Fatalf("read worker = %v; want ErrPipeStopped", err)
		}
		if err := read.Close(); !errors.Is(err, ErrPipeStopped) {
			t.Fatalf("close read pipe = %v; want ErrPipeStopped", err)
		}
		if dst.Len() != 0 {
			t.Fatalf("stopped read delivered %q; want no bytes", dst.String())
		}
		if _, err := child.Write([]byte("after-close")); err == nil {
			t.Fatal("child write succeeded after parent read endpoint closed")
		}
	})

	t.Run("failed completion check is not a busy reader", func(t *testing.T) {
		// A null event forces a wait error without invalidating a live handle.
		read := &Pipe{readPending: true}
		if waiting, err := read.WaitingForInput(); waiting || !errors.Is(err, windows.ERROR_INVALID_HANDLE) {
			t.Fatalf("waiting=%t err=%v; want false and invalid handle", waiting, err)
		}
	})

	t.Run("completed read is not waiting for input", func(t *testing.T) {
		read, child, err := NewReadPipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = child.Close() })
		t.Cleanup(func() { _ = read.Close() })
		pending, resume := make(chan struct{}), make(chan struct{})
		read.pendingHook = sync.OnceFunc(func() {
			close(pending)
			<-resume
		})
		release := sync.OnceFunc(func() { close(resume) })
		defer release()
		var dst bytes.Buffer
		if err := read.StartRead(&dst); err != nil {
			t.Fatal(err)
		}
		waitPipePending(t, pending, "read")
		if waiting, err := read.WaitingForInput(); err != nil || !waiting {
			t.Fatalf("quiet pipe: waiting=%t err=%v; want waiting", waiting, err)
		}
		// Let Windows complete the read without letting the pump collect it.
		if _, err := child.WriteString("ready"); err != nil {
			t.Fatal(err)
		}
		event, err := windows.WaitForSingleObject(read.completeEvent, uint32(pipeTestWatchdog/time.Millisecond))
		if err != nil || event != windows.WAIT_OBJECT_0 {
			t.Fatalf("wait for read completion = %#x, %v", event, err)
		}
		if waiting, err := read.WaitingForInput(); err != nil || waiting {
			t.Fatalf("completed read: waiting=%t err=%v; want not waiting", waiting, err)
		}
		// The probe must leave the completion signal for the worker. Let it
		// reach EOF without a Stop that could mask a lost wakeup.
		if err := child.Close(); err != nil {
			t.Fatal(err)
		}
		release()
		if err := waitPipeWorkerDone(t, read); err != nil {
			t.Fatal(err)
		}
		if got := dst.String(); got != "ready" {
			t.Fatalf("completed read delivered %q; want ready", got)
		}
	})

	t.Run("read stop before submission", func(t *testing.T) {
		read, child, err := NewReadPipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = child.Close() })
		t.Cleanup(func() { _ = read.Close() })
		pending := make(chan struct{})
		read.pendingHook = func() { close(pending) }
		read.Stop()
		var dst bytes.Buffer
		if err := read.StartRead(&dst); err != nil {
			t.Fatal(err)
		}
		if err := waitPipeWorkerDone(t, read); !errors.Is(err, ErrPipeStopped) {
			t.Fatalf("read worker = %v; want ErrPipeStopped", err)
		}
		select {
		case <-pending:
			t.Fatal("stopped read submitted pipe I/O")
		default:
		}
		if err := read.Close(); !errors.Is(err, ErrPipeStopped) {
			t.Fatalf("close read pipe = %v; want ErrPipeStopped", err)
		}
		if _, err := child.Write([]byte("after-close")); err == nil {
			t.Fatal("child write succeeded after parent read endpoint closed")
		}
	})

	t.Run("read keeps completed bytes on stop", func(t *testing.T) {
		read, child, err := NewReadPipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = child.Close() })
		t.Cleanup(func() { _ = read.Close() })
		sink := &blockingPipeWriter{first: make(chan struct{}), release: make(chan struct{})}
		releaseOnce := sync.Once{}
		t.Cleanup(func() { releaseOnce.Do(func() { close(sink.release) }) })
		if err := read.StartRead(sink); err != nil {
			t.Fatal(err)
		}
		writeDone := make(chan error, 1)
		go func() {
			_, err := child.Write([]byte("kept"))
			writeDone <- err
		}()
		if err := waitPipePeer(t, "write", writeDone); err != nil {
			t.Fatalf("peer write: %v", err)
		}
		select {
		case <-sink.first:
		case <-time.After(pipeTestWatchdog):
			t.Fatal("read worker did not deliver completed bytes")
		}
		read.Stop()
		releaseOnce.Do(func() { close(sink.release) })
		if err := waitPipeWorkerDone(t, read); !errors.Is(err, ErrPipeStopped) {
			t.Fatalf("read worker = %v; want ErrPipeStopped", err)
		}
		if err := read.Close(); !errors.Is(err, ErrPipeStopped) {
			t.Fatalf("close read pipe = %v; want ErrPipeStopped", err)
		}
		if got := sink.String(); got != "kept" {
			t.Fatalf("completed bytes = %q; want %q", got, "kept")
		}
	})

	t.Run("read round trip and EOF", func(t *testing.T) {
		read, child, err := NewReadPipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = child.Close() })
		t.Cleanup(func() { _ = read.Close() })
		var dst bytes.Buffer
		if err := read.StartRead(&dst); err != nil {
			t.Fatal(err)
		}
		payload := bytes.Repeat([]byte("0123456789abcdef"), 8192)
		writeDone := make(chan error, 1)
		go func() {
			n, err := child.Write(payload)
			if err == nil && n != len(payload) {
				err = io.ErrShortWrite
			}
			if closeErr := child.Close(); err == nil {
				err = closeErr
			}
			writeDone <- err
		}()
		if err := waitPipeWorkerDone(t, read); err != nil {
			t.Fatalf("read worker: %v", err)
		}
		if err := waitPipePeer(t, "write", writeDone); err != nil {
			t.Fatalf("peer write: %v", err)
		}
		if err := read.Close(); err != nil {
			t.Fatalf("close read pipe: %v", err)
		}
		if !bytes.Equal(dst.Bytes(), payload) {
			t.Fatalf("read %d bytes; want %d", dst.Len(), len(payload))
		}
	})

	t.Run("write pending stop releases endpoint", func(t *testing.T) {
		write, child, err := NewWritePipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = child.Close() })
		t.Cleanup(func() { _ = write.Close() })
		assertPipeHandleNotInherited(t, "parent write", write.handle)
		assertPipeHandleNotInherited(t, "child read", windows.Handle(child.Fd()))

		pending := make(chan struct{})
		var once sync.Once
		write.pendingHook = func() { once.Do(func() { close(pending) }) }
		source := repeatChunkReader{chunk: make([]byte, 4096)}
		if err := write.StartWrite(source); err != nil {
			t.Fatal(err)
		}
		waitPipePending(t, pending, "write")
		write.Stop()
		if err := waitPipeWorkerDone(t, write); !errors.Is(err, ErrPipeStopped) {
			t.Fatalf("write worker = %v; want ErrPipeStopped", err)
		}
		if err := write.Close(); !errors.Is(err, ErrPipeStopped) {
			t.Fatalf("close write pipe = %v; want ErrPipeStopped", err)
		}
		drained := make(chan struct {
			total int64
			err   error
		}, 1)
		go func() {
			total, err := drainPipePeerUntilEOF(child)
			drained <- struct {
				total int64
				err   error
			}{total, err}
		}()
		select {
		case got := <-drained:
			if got.err != nil {
				t.Fatalf("peer drain after write endpoint release: %v", got.err)
			}
			if got.total == 0 {
				t.Fatal("write endpoint stopped before any bounded chunk was written")
			}
		case <-time.After(pipeTestWatchdog):
			t.Fatal("write endpoint did not release the peer before teardown")
		}
	})

	t.Run("write stop before submission", func(t *testing.T) {
		write, child, err := NewWritePipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = child.Close() })
		t.Cleanup(func() { _ = write.Close() })
		pending := make(chan struct{})
		write.pendingHook = func() { close(pending) }
		write.Stop()
		if err := write.StartWrite(bytes.NewReader([]byte("never-written"))); err != nil {
			t.Fatal(err)
		}
		if err := waitPipeWorkerDone(t, write); !errors.Is(err, ErrPipeStopped) {
			t.Fatalf("write worker = %v; want ErrPipeStopped", err)
		}
		select {
		case <-pending:
			t.Fatal("stopped write submitted pipe I/O")
		default:
		}
		if err := write.Close(); !errors.Is(err, ErrPipeStopped) {
			t.Fatalf("close write pipe = %v; want ErrPipeStopped", err)
		}
		drained := make(chan struct {
			total int64
			err   error
		}, 1)
		go func() {
			total, err := drainPipePeerUntilEOF(child)
			drained <- struct {
				total int64
				err   error
			}{total, err}
		}()
		select {
		case got := <-drained:
			if got.err != nil {
				t.Fatalf("peer drain after write endpoint release: %v", got.err)
			}
			if got.total != 0 {
				t.Fatalf("stopped write delivered %d bytes; want 0", got.total)
			}
		case <-time.After(pipeTestWatchdog):
			t.Fatal("write endpoint did not release the peer before teardown")
		}
	})

	t.Run("write round trip and EOF", func(t *testing.T) {
		write, child, err := NewWritePipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = child.Close() })
		t.Cleanup(func() { _ = write.Close() })
		payload := bytes.Repeat([]byte("fedcba9876543210"), 8192)
		readDone := make(chan struct {
			data []byte
			err  error
		}, 1)
		go func() {
			data, err := io.ReadAll(child)
			readDone <- struct {
				data []byte
				err  error
			}{data, err}
		}()
		if err := write.StartWrite(bytes.NewReader(payload)); err != nil {
			t.Fatal(err)
		}
		if err := waitPipeWorkerDone(t, write); err != nil {
			t.Fatalf("write worker: %v", err)
		}
		if err := write.Close(); err != nil {
			t.Fatalf("close write pipe: %v", err)
		}
		select {
		case got := <-readDone:
			if got.err != nil {
				t.Fatalf("peer read: %v", got.err)
			}
			if !bytes.Equal(got.data, payload) {
				t.Fatalf("peer read %d bytes; want %d", len(got.data), len(payload))
			}
		case <-time.After(pipeTestWatchdog):
			t.Fatal("peer read did not receive EOF after write endpoint completion")
		}
	})
}
