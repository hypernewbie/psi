//go:build windows

package app

import (
	"errors"
	"io"
	"os"
	goruntime "runtime"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

var procCancelSynchronousIO = windows.NewLazySystemDLL("kernel32.dll").NewProc("CancelSynchronousIo")

// Cancellation only applies to I/O already in the kernel. Repeat until the
// owning operation returns, including when the first request raced its start.
// Both handles stay open until this function has returned.
func cancelRPCIO(file, thread windows.Handle, done <-chan struct{}) {
	const cancelInterval = 10 * time.Millisecond
	ticker := time.NewTicker(cancelInterval)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		default:
		}
		_ = windows.CancelIoEx(file, nil)
		_, _, _ = procCancelSynchronousIO.Call(uintptr(thread))
		select {
		case <-done:
			return
		case <-ticker.C:
		}
	}
}

// startRPCIOThread returns an owned thread handle with the access required by
// CancelSynchronousIo. The caller closes it after the loop and its canceller.
func startRPCIOThread(loop func(windows.Handle)) (windows.Handle, error) {
	type openedThread struct {
		handle windows.Handle
		err    error
	}
	ready := make(chan openedThread)
	go func() {
		goruntime.LockOSThread()
		defer goruntime.UnlockOSThread()
		thread, err := windows.OpenThread(windows.THREAD_TERMINATE, false, windows.GetCurrentThreadId())
		ready <- openedThread{thread, err}
		if err == nil {
			loop(thread)
		}
	}()
	opened := <-ready
	return opened.handle, opened.err
}

type windowsRPCRequest struct {
	p    []byte
	n    int
	err  error
	done chan struct{}
}

type windowsRPCReader struct {
	file       *os.File
	handle     windows.Handle
	thread     windows.Handle
	requests   chan *windowsRPCRequest
	stop       chan struct{}
	done       chan struct{}
	cancelDone chan struct{}
	stopOnce   sync.Once
}

func newWindowsRPCReader(file *os.File) (*windowsRPCReader, error) {
	regular, err := windowsFileIsRegular(file)
	if err != nil {
		return nil, err
	}
	r := &windowsRPCReader{file: file, stop: make(chan struct{})}
	if regular {
		return r, nil
	}
	dup, err := duplicateWindowsHandle(file)
	if err != nil {
		return nil, err
	}
	r.file, r.handle = os.NewFile(uintptr(dup), "psi-rpc-stdin"), dup
	r.requests = make(chan *windowsRPCRequest)
	r.done, r.cancelDone = make(chan struct{}), make(chan struct{})
	r.thread, err = startRPCIOThread(func(windows.Handle) { r.loop() })
	if err != nil {
		_ = r.file.Close()
		return nil, err
	}
	return r, nil
}

func (r *windowsRPCReader) loop() {
	defer func() {
		close(r.done)
		// Keep this OS thread reserved until no canceller can target it.
		<-r.cancelDone
	}()
	for {
		select {
		case <-r.stop:
			return
		case request := <-r.requests:
			request.n, request.err = r.file.Read(request.p)
			close(request.done)
		}
	}
}

func (r *windowsRPCReader) Read(p []byte) (int, error) {
	select {
	case <-r.stop:
		return 0, io.EOF
	default:
	}
	if r.requests == nil {
		return r.file.Read(p)
	}
	request := &windowsRPCRequest{p: p, done: make(chan struct{})}
	select {
	case r.requests <- request:
	case <-r.stop:
		return 0, io.EOF
	}
	<-request.done
	select {
	case <-r.stop:
		return 0, io.EOF
	default:
		return request.n, request.err
	}
}

func (r *windowsRPCReader) Interrupt() {
	r.stopOnce.Do(func() {
		close(r.stop)
		if r.cancelDone != nil {
			go func() {
				defer close(r.cancelDone)
				cancelRPCIO(r.handle, r.thread, r.done)
			}()
		}
	})
}

func (r *windowsRPCReader) Close() error {
	r.Interrupt()
	if r.requests == nil {
		return nil
	}
	<-r.cancelDone
	return errors.Join(r.file.Close(), windows.CloseHandle(r.thread))
}

type windowsRPCWriter struct {
	file     *os.File
	handle   windows.Handle
	thread   windows.Handle
	requests chan *windowsRPCRequest
	done     chan struct{}
	// Only the encoder touches the deadline and submits writes.
	deadline time.Time
}

func newWindowsRPCWriter(file *os.File) (*windowsRPCWriter, error) {
	regular, err := windowsFileIsRegular(file)
	if err != nil {
		return nil, err
	}
	w := &windowsRPCWriter{file: file}
	if regular {
		return w, nil
	}
	dup, err := duplicateWindowsHandle(file)
	if err != nil {
		return nil, err
	}
	w.file, w.handle = os.NewFile(uintptr(dup), "psi-rpc-stdout"), dup
	w.requests = make(chan *windowsRPCRequest)
	w.done = make(chan struct{})
	w.thread, err = startRPCIOThread(w.loop)
	if err != nil {
		_ = w.file.Close()
		return nil, err
	}
	return w, nil
}

func (w *windowsRPCWriter) loop(thread windows.Handle) {
	defer close(w.done)
	for request := range w.requests {
		request.n, request.err = w.writeFrame(thread, request.p)
		close(request.done)
	}
}

func (w *windowsRPCWriter) writeFrame(thread windows.Handle, p []byte) (int, error) {
	if w.deadline.IsZero() {
		return w.file.Write(p)
	}
	wait := time.Until(w.deadline)
	if wait <= 0 {
		return 0, os.ErrDeadlineExceeded
	}
	writeDone, cancelDone := make(chan struct{}), make(chan struct{})
	timer := time.AfterFunc(wait, func() {
		defer close(cancelDone)
		cancelRPCIO(w.handle, thread, writeDone)
	})
	n, err := w.file.Write(p)
	if !timer.Stop() {
		// Join the canceller before the next frame or endpoint shutdown.
		close(writeDone)
		<-cancelDone
		return n, os.ErrDeadlineExceeded
	}
	return n, err
}

func (w *windowsRPCWriter) Write(p []byte) (int, error) {
	if w.requests == nil {
		// Regular files use synchronous writes without a watchdog.
		return w.file.Write(p)
	}
	request := &windowsRPCRequest{p: p, done: make(chan struct{})}
	w.requests <- request
	<-request.done
	return request.n, request.err
}

func (w *windowsRPCWriter) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return nil
}

func (w *windowsRPCWriter) Close() error {
	if w.requests == nil {
		return nil
	}
	close(w.requests)
	<-w.done
	return errors.Join(w.file.Close(), windows.CloseHandle(w.thread))
}

func windowsFileIsRegular(file *os.File) (bool, error) {
	fileType, err := windows.GetFileType(windows.Handle(file.Fd()))
	if err != nil {
		return false, err
	}
	return fileType == windows.FILE_TYPE_DISK, nil
}

func duplicateWindowsHandle(file *os.File) (windows.Handle, error) {
	process := windows.CurrentProcess()
	var duplicate windows.Handle
	err := windows.DuplicateHandle(process, windows.Handle(file.Fd()), process, &duplicate, 0, false, windows.DUPLICATE_SAME_ACCESS)
	return duplicate, err
}

func openRPCTransport() (*rpcTransport, error) {
	in, err := newWindowsRPCReader(os.Stdin)
	if err != nil {
		return nil, err
	}
	out, err := newWindowsRPCWriter(os.Stdout)
	if err != nil {
		return nil, errors.Join(err, in.Close())
	}
	return &rpcTransport{
		in: in, out: out, interruptIn: in.Interrupt,
		close: func() error { return errors.Join(in.Close(), out.Close()) },
	}, nil
}
