//go:build profile && unix

package app

import (
	"os"

	"golang.org/x/sys/unix"
)

// A disconnected stderr reader must not kill Psi with SIGPIPE. As in the
// RPC transport, use a non-stdio descriptor and restore shared flags. Drop
// the notice instead of waiting for a full pipe to drain.
func profileNotice(line string) {
	endpoint, err := inspectUnixRPCEndpoint(os.Stderr)
	if err != nil {
		return
	}
	fd, err := endpoint.open()
	if err != nil {
		return
	}
	if !endpoint.regular {
		defer unix.Close(fd)
		defer endpoint.restore(fd)
	}
	_, _ = unix.Write(fd, []byte(line+"\n"))
}
