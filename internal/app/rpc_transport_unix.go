//go:build unix

package app

import (
	"errors"
	"io"
	"os"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

// unixRPCPollInterval bounds the wait before a stalled read notices shutdown.
const unixRPCPollInterval = 100 * time.Millisecond

type unixRPCEndpoint struct {
	file    *os.File
	fd      int
	flags   int
	regular bool
}

func inspectUnixRPCEndpoint(file *os.File) (unixRPCEndpoint, error) {
	fd := int(file.Fd())
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return unixRPCEndpoint{}, err
	}
	regular := stat.Mode&unix.S_IFMT == unix.S_IFREG
	var flags int
	if !regular {
		var err error
		flags, err = unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
		if err != nil {
			return unixRPCEndpoint{}, err
		}
	}
	return unixRPCEndpoint{file: file, fd: fd, flags: flags, regular: regular}, nil
}

func (e unixRPCEndpoint) open() (int, error) {
	if e.regular {
		return e.fd, nil
	}
	// Set close-on-exec atomically: shell, tool and MCP children must not
	// inherit the RPC connection, even if they start concurrently.
	// Leave the three standard descriptors untouched, even if stderr is closed.
	const firstNonStdioFD = 3
	fd, err := unix.FcntlInt(uintptr(e.fd), unix.F_DUPFD_CLOEXEC, firstNonStdioFD)
	if err != nil {
		return -1, err
	}
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFL, e.flags|unix.O_NONBLOCK); err != nil {
		_ = unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

func (e unixRPCEndpoint) restore(fd int) error {
	if e.regular {
		return nil
	}
	// Duplicates share file status flags with the inherited descriptor.
	_, err := unix.FcntlInt(uintptr(fd), unix.F_SETFL, e.flags)
	return err
}

type unixRPCReader struct {
	unixRPCEndpoint
	fd          int
	interrupted atomic.Bool
}

func (r *unixRPCReader) Read(p []byte) (int, error) {
	if r.interrupted.Load() {
		return 0, io.EOF
	}
	if r.regular {
		return r.file.Read(p)
	}
	for !r.interrupted.Load() {
		n, err := unix.Read(r.fd, p)
		switch {
		case n > 0:
			return n, nil
		case err == unix.EINTR:
			continue
		case err == unix.EAGAIN || err == unix.EWOULDBLOCK:
			if err := pollRPC(r.fd, unix.POLLIN, unixRPCPollInterval); err != nil {
				return 0, err
			}
		case err == nil:
			return 0, io.EOF
		default:
			return 0, err
		}
	}
	return 0, io.EOF
}

type unixRPCWriter struct {
	unixRPCEndpoint
	fd int
	// The encoder owns both the deadline and Write under its mutex.
	deadline time.Time
}

func (w *unixRPCWriter) Write(p []byte) (int, error) {
	if w.regular {
		return w.file.Write(p)
	}
	total := 0
	for len(p) > 0 {
		if !w.deadline.IsZero() && !time.Now().Before(w.deadline) {
			return total, os.ErrDeadlineExceeded
		}
		n, err := unix.Write(w.fd, p)
		switch {
		case n > 0:
			total += n
			p = p[n:]
		case err == unix.EINTR:
			continue
		case err == unix.EAGAIN || err == unix.EWOULDBLOCK:
			wait := unixRPCPollInterval
			if !w.deadline.IsZero() {
				wait = min(wait, time.Until(w.deadline))
			}
			if wait > 0 {
				if err := pollRPC(w.fd, unix.POLLOUT, wait); err != nil {
					return total, err
				}
			}
		case err == nil:
			return total, io.ErrShortWrite
		default:
			return total, err
		}
	}
	return total, nil
}

func (w *unixRPCWriter) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return nil
}

func pollRPC(fd int, events int16, wait time.Duration) error {
	// Poll takes whole milliseconds. Round up rather than spin at the deadline.
	_, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: events}}, int((wait+time.Millisecond-1)/time.Millisecond))
	if err == unix.EINTR {
		return nil
	}
	return err
}

func openRPCTransport() (*rpcTransport, error) {
	return openUnixRPCTransport(os.Stdin, os.Stdout)
}

func openUnixRPCTransport(stdin, stdout *os.File) (*rpcTransport, error) {
	// Stdin and stdout can share one open file description (e.g. a socket
	// or PTY). Read both original flag sets before enabling O_NONBLOCK.
	input, err := inspectUnixRPCEndpoint(stdin)
	if err != nil {
		return nil, err
	}
	output, err := inspectUnixRPCEndpoint(stdout)
	if err != nil {
		return nil, err
	}
	inFD, err := input.open()
	if err != nil {
		return nil, err
	}
	outFD, err := output.open()
	if err != nil {
		if !input.regular {
			return nil, errors.Join(err, input.restore(inFD), unix.Close(inFD))
		}
		return nil, err
	}
	in := &unixRPCReader{unixRPCEndpoint: input, fd: inFD}
	out := &unixRPCWriter{unixRPCEndpoint: output, fd: outFD}
	return &rpcTransport{
		in: in, out: out, interruptIn: func() { in.interrupted.Store(true) },
		close: func() error {
			err := errors.Join(input.restore(inFD), output.restore(outFD))
			if !input.regular {
				err = errors.Join(err, unix.Close(inFD))
			}
			if !output.regular {
				err = errors.Join(err, unix.Close(outFD))
			}
			return err
		},
	}, nil
}
