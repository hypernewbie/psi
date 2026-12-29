//go:build windows

package managedproc

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	// pipeIOBufferSize is one bounded overlapped transfer chunk.
	pipeIOBufferSize = 32 * 1024
	// pipeBufferSize is the local named-pipe buffer for each direction.
	pipeBufferSize = 64 * 1024
	// pipeNameAttempts bounds retries when a random local name collides.
	pipeNameAttempts = 8
)

// ErrPipeStopped reports that Stop interrupted a managed pipe endpoint before
// its source or peer finished. Bytes completed before a stop are still handed
// to the sink.
var ErrPipeStopped = errors.New("managed pipe stopped")

type pipeDirection uint8

const (
	pipeParentReads pipeDirection = iota
	pipeParentWrites
)

// Pipe is one end of a private Windows named pipe whose parent side uses
// overlapped I/O and whose child side is a synchronous *os.File. One worker
// owns the parent handle and performs at most one outstanding operation.
type Pipe struct {
	direction     pipeDirection
	handle        windows.Handle
	stopEvent     windows.Handle
	completeEvent windows.Handle
	done          chan struct{}

	// Owned by the endpoint's single worker. A Pipe is heap-allocated, so
	// pinning these fields keeps them stable while Windows accesses them.
	buffer      [pipeIOBufferSize]byte
	overlapped  windows.Overlapped
	pendingHook func()

	mu           sync.Mutex
	started      bool
	readPending  bool
	closed       bool
	doneClosed   bool
	eventsClosed bool
	waitErr      error
}

// NewReadPipe creates a local named pipe where the parent Pipe reads and the
// returned child file is the writable end. Both original handles are
// non-inheritable; Start duplicates the child end when creating a process.
func NewReadPipe() (*Pipe, *os.File, error) { return newPipe(pipeParentReads) }

// NewWritePipe creates a local named pipe where the parent Pipe writes and the
// returned child file is the readable end. Both original handles are
// non-inheritable; Start duplicates the child end when creating a process.
func NewWritePipe() (*Pipe, *os.File, error) { return newPipe(pipeParentWrites) }

func newPipe(direction pipeDirection) (*Pipe, *os.File, error) {
	sddl, err := currentUserPipeSDDL()
	if err != nil {
		return nil, nil, fmt.Errorf("build managed pipe security descriptor: %w", err)
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, nil, fmt.Errorf("create managed pipe security descriptor: %w", err)
	}
	pipe := &Pipe{direction: direction, done: make(chan struct{})}
	var childHandle windows.Handle
	var server windows.Handle
	fail := func(err error) (*Pipe, *os.File, error) {
		if childHandle != 0 && childHandle != windows.InvalidHandle {
			_ = windows.CloseHandle(childHandle)
			childHandle = 0
		}
		if server != 0 && server != windows.InvalidHandle {
			_ = windows.CloseHandle(server)
			server = 0
		}
		if pipe.stopEvent != 0 {
			_ = windows.CloseHandle(pipe.stopEvent)
			pipe.stopEvent = 0
		}
		if pipe.completeEvent != 0 {
			_ = windows.CloseHandle(pipe.completeEvent)
			pipe.completeEvent = 0
		}
		return nil, nil, err
	}

	pipe.stopEvent, err = windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return fail(fmt.Errorf("create managed pipe stop event: %w", err))
	}
	pipe.completeEvent, err = windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return fail(fmt.Errorf("create managed pipe completion event: %w", err))
	}

	var connectPinner runtime.Pinner
	connectPinner.Pin(&pipe.overlapped)
	defer connectPinner.Unpin()

	sa := windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
		InheritHandle:      0,
	}
	var serverAccess, childAccess uint32
	if direction == pipeParentReads {
		serverAccess = windows.PIPE_ACCESS_INBOUND
		childAccess = windows.GENERIC_WRITE
	} else {
		serverAccess = windows.PIPE_ACCESS_OUTBOUND
		childAccess = windows.GENERIC_READ
	}
	openMode := serverAccess | windows.FILE_FLAG_OVERLAPPED | windows.FILE_FLAG_FIRST_PIPE_INSTANCE
	pipeMode := uint32(windows.PIPE_TYPE_BYTE | windows.PIPE_READMODE_BYTE | windows.PIPE_WAIT | windows.PIPE_REJECT_REMOTE_CLIENTS)

	created := false
	for attempt := 0; attempt < pipeNameAttempts; attempt++ {
		name, err := randomPipeName()
		if err != nil {
			return fail(fmt.Errorf("name managed pipe: %w", err))
		}
		nameUTF16, err := windows.UTF16PtrFromString(name)
		if err != nil {
			return fail(fmt.Errorf("encode managed pipe name: %w", err))
		}
		server, err = windows.CreateNamedPipe(nameUTF16, openMode, pipeMode, 1, pipeBufferSize, pipeBufferSize, 0, &sa)
		runtime.KeepAlive(nameUTF16)
		runtime.KeepAlive(&sa)
		runtime.KeepAlive(sd)
		if err != nil {
			if errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_PIPE_BUSY) {
				continue
			}
			return fail(fmt.Errorf("create managed named pipe: %w", err))
		}
		if err := windows.SetHandleInformation(server, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
			return fail(fmt.Errorf("clear managed pipe inherit flag: %w", err))
		}

		pipe.overlapped = windows.Overlapped{HEvent: pipe.completeEvent}
		if err := windows.ResetEvent(pipe.completeEvent); err != nil {
			return fail(fmt.Errorf("reset managed pipe completion event: %w", err))
		}
		connectErr := windows.ConnectNamedPipe(server, &pipe.overlapped)
		connectPending := errors.Is(connectErr, windows.ERROR_IO_PENDING)
		connectDone := connectErr == nil || errors.Is(connectErr, windows.ERROR_PIPE_CONNECTED)
		if connectErr != nil && !connectPending && !connectDone {
			return fail(fmt.Errorf("connect managed named pipe: %w", connectErr))
		}

		childHandle, err = windows.CreateFile(nameUTF16, childAccess, 0, nil, windows.OPEN_EXISTING, 0, 0)
		runtime.KeepAlive(nameUTF16)
		runtime.KeepAlive(sd)
		if err != nil {
			if connectPending {
				// The local client failed, so cancel the pending connect and
				// wait for its completion before closing the server handle.
				_ = windows.CancelIoEx(server, &pipe.overlapped)
				var done uint32
				_ = windows.GetOverlappedResult(server, &pipe.overlapped, &done, true)
			}
			return fail(fmt.Errorf("open managed pipe child end: %w", err))
		}
		if connectPending {
			var done uint32
			if err := windows.GetOverlappedResult(server, &pipe.overlapped, &done, true); err != nil {
				return fail(fmt.Errorf("complete managed pipe connection: %w", err))
			}
		}
		if err := windows.SetHandleInformation(childHandle, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
			return fail(fmt.Errorf("clear managed child pipe inherit flag: %w", err))
		}
		var clientPID uint32
		if err := windows.GetNamedPipeClientProcessId(server, &clientPID); err != nil {
			return fail(fmt.Errorf("identify managed pipe client: %w", err))
		}
		if clientPID != uint32(os.Getpid()) {
			return fail(errors.New("managed pipe client is not this process"))
		}
		created = true
		break
	}
	if !created {
		return fail(errors.New("create managed named pipe: name collision"))
	}
	child := os.NewFile(uintptr(childHandle), "managed-pipe-child")
	if child == nil {
		return fail(errors.New("wrap managed pipe child end"))
	}
	pipe.handle = server
	return pipe, child, nil
}

func currentUserPipeSDDL() (string, error) {
	tokenUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	sid := tokenUser.User.Sid.String()
	if sid == "" {
		return "", errors.New("current user SID is empty")
	}
	// Protected DACL with one full-access ACE for the current user. No
	// Everyone, authenticated-user, or inherited group ACE is present.
	return "D:P(A;;GA;;;" + sid + ")", nil
}

func randomPipeName() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return `\\.\pipe\psi-managed-` + hex.EncodeToString(raw[:]), nil
}

// StartRead starts the single worker that copies pipe data into dst.
func (p *Pipe) StartRead(dst io.Writer) error {
	if dst == nil {
		return errors.New("managed pipe read destination is nil")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errors.New("managed pipe is closed")
	}
	if p.started {
		return errors.New("managed pipe is already started")
	}
	if p.direction != pipeParentReads {
		return errors.New("managed pipe is not a read pipe")
	}
	p.started = true
	hook := p.pendingHook
	go p.runRead(dst, hook)
	return nil
}

// StartWrite starts the single worker that copies src into the pipe. Closing
// the parent end after src ends delivers EOF to the child peer.
func (p *Pipe) StartWrite(src io.Reader) error {
	if src == nil {
		return errors.New("managed pipe write source is nil")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errors.New("managed pipe is closed")
	}
	if p.started {
		return errors.New("managed pipe is already started")
	}
	if p.direction != pipeParentWrites {
		return errors.New("managed pipe is not a write pipe")
	}
	p.started = true
	hook := p.pendingHook
	go p.runWrite(src, hook)
	return nil
}

// Stop asks the endpoint worker to interrupt its pending operation. It is
// idempotent and safe to call from another goroutine.
func (p *Pipe) Stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.eventsClosed || p.stopEvent == 0 {
		return
	}
	_ = windows.SetEvent(p.stopEvent)
}

// WaitingForInput reports whether a read is still waiting for the peer.
// The worker may not have run since Windows completed the read, so check
// the manual-reset event as well as the worker's submission state.
func (p *Pipe) WaitingForInput() (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.readPending {
		return false, nil
	}
	event, err := windows.WaitForSingleObject(p.completeEvent, 0)
	if err != nil {
		return false, fmt.Errorf("check managed pipe read completion: %w", err)
	}
	return event == uint32(windows.WAIT_TIMEOUT), nil
}

// Done reports worker completion.
func (p *Pipe) Done() <-chan struct{} { return p.done }

// Wait joins the worker and returns its outcome. Call Close after Wait to
// release the event handles.
func (p *Pipe) Wait() error {
	<-p.done
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.waitErr
}

// Close stops the worker, waits for it, and releases the endpoint's handles.
// It returns the worker outcome, including ErrPipeStopped for an interrupted
// transfer.
func (p *Pipe) Close() error {
	if p == nil {
		return nil
	}
	p.Stop()
	p.mu.Lock()
	p.closed = true
	started := p.started
	if !started {
		if p.handle != 0 && p.handle != windows.InvalidHandle {
			_ = windows.CloseHandle(p.handle)
			p.handle = 0
		}
		if !p.doneClosed {
			close(p.done)
			p.doneClosed = true
		}
	}
	p.mu.Unlock()
	if started {
		<-p.done
	}
	p.mu.Lock()
	if !p.eventsClosed {
		p.eventsClosed = true
		if p.stopEvent != 0 {
			_ = windows.CloseHandle(p.stopEvent)
			p.stopEvent = 0
		}
		if p.completeEvent != 0 {
			_ = windows.CloseHandle(p.completeEvent)
			p.completeEvent = 0
		}
	}
	err := p.waitErr
	p.mu.Unlock()
	return err
}

func (p *Pipe) complete(err error) {
	// The worker is the only owner that touches the parent handle while I/O is
	// active, so closing it here cannot race a pending synchronous shutdown.
	_ = windows.CloseHandle(p.handle)
	p.mu.Lock()
	p.waitErr = err
	p.mu.Unlock()
	close(p.done)
}

func (p *Pipe) stopRequested() bool {
	event, err := windows.WaitForSingleObject(p.stopEvent, 0)
	return err == nil && event == windows.WAIT_OBJECT_0
}

func (p *Pipe) runRead(dst io.Writer, hook func()) (err error) {
	defer func() { p.complete(err) }()
	var pinner runtime.Pinner
	pinner.Pin(&p.buffer[0])
	pinner.Pin(&p.overlapped)
	defer pinner.Unpin()
	call := func(buf []byte, n *uint32, ov *windows.Overlapped) error {
		return windows.ReadFile(p.handle, buf, n, ov)
	}
	for {
		n, ioErr, stopped := p.runOverlapped(p.buffer[:], call, hook)
		if n > 0 {
			if writeErr := writePipeSink(dst, p.buffer[:n]); writeErr != nil {
				return writeErr
			}
		}
		if stopped {
			return ErrPipeStopped
		}
		if ioErr != nil {
			if isPipeReadEOF(ioErr) {
				return nil
			}
			return ioErr
		}
	}
}

func (p *Pipe) runWrite(src io.Reader, hook func()) (err error) {
	defer func() { p.complete(err) }()
	var pinner runtime.Pinner
	pinner.Pin(&p.buffer[0])
	pinner.Pin(&p.overlapped)
	defer pinner.Unpin()
	call := func(buf []byte, n *uint32, ov *windows.Overlapped) error {
		return windows.WriteFile(p.handle, buf, n, ov)
	}
	for {
		if p.stopRequested() {
			return ErrPipeStopped
		}
		readN, readErr := src.Read(p.buffer[:])
		if readN < 0 || readN > len(p.buffer) {
			return errors.New("managed pipe source returned an invalid byte count")
		}
		offset := 0
		for offset < readN {
			if p.stopRequested() {
				return ErrPipeStopped
			}
			n, ioErr, stopped := p.runOverlapped(p.buffer[offset:readN], call, hook)
			offset += int(n)
			if stopped {
				return ErrPipeStopped
			}
			if ioErr != nil {
				return ioErr
			}
			if n == 0 {
				return io.ErrShortWrite
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return readErr
		}
	}
}

// runOverlapped submits one overlapped operation and collects it. The caller
// owns the pinned Pipe buffer and OVERLAPPED storage across the call.
func (p *Pipe) runOverlapped(buf []byte, call func([]byte, *uint32, *windows.Overlapped) error, hook func()) (uint32, error, bool) {
	if p.stopRequested() {
		return 0, nil, true
	}
	if err := windows.ResetEvent(p.completeEvent); err != nil {
		return 0, fmt.Errorf("reset managed pipe completion event: %w", err), false
	}
	p.overlapped = windows.Overlapped{HEvent: p.completeEvent}
	var n uint32
	err := call(buf, &n, &p.overlapped)
	if err == nil {
		return n, nil, false
	}
	if !errors.Is(err, windows.ERROR_IO_PENDING) {
		return n, err, false
	}
	if p.direction == pipeParentReads {
		p.mu.Lock()
		p.readPending = true
		p.mu.Unlock()
		defer func() {
			p.mu.Lock()
			p.readPending = false
			p.mu.Unlock()
		}()
	}
	if hook != nil {
		hook()
	}
	event, waitErr := windows.WaitForMultipleObjects([]windows.Handle{p.stopEvent, p.completeEvent}, false, windows.INFINITE)
	if waitErr != nil {
		_ = windows.CancelIoEx(p.handle, &p.overlapped)
		var done uint32
		_ = windows.GetOverlappedResult(p.handle, &p.overlapped, &done, true)
		return done, fmt.Errorf("wait managed pipe I/O: %w", waitErr), false
	}
	switch event {
	case windows.WAIT_OBJECT_0:
		// Stop won the wait. Cancel a still-pending operation and collect it;
		// GetOverlappedResult also reports bytes that completed before stop.
		_ = windows.CancelIoEx(p.handle, &p.overlapped)
		var done uint32
		_ = windows.GetOverlappedResult(p.handle, &p.overlapped, &done, true)
		return done, nil, true
	case windows.WAIT_OBJECT_0 + 1:
		var done uint32
		getErr := windows.GetOverlappedResult(p.handle, &p.overlapped, &done, true)
		return done, getErr, false
	default:
		_ = windows.CancelIoEx(p.handle, &p.overlapped)
		var done uint32
		_ = windows.GetOverlappedResult(p.handle, &p.overlapped, &done, true)
		return done, fmt.Errorf("unexpected managed pipe wait result %d", event), false
	}
}

func isPipeReadEOF(err error) bool {
	return errors.Is(err, windows.ERROR_BROKEN_PIPE) ||
		errors.Is(err, windows.ERROR_HANDLE_EOF) ||
		errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED)
}

func writePipeSink(dst io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := dst.Write(p)
		if n > 0 {
			p = p[n:]
		}
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}
