//go:build profile && windows

package app

import (
	"fmt"
	"os"
	"time"
)

func profileNotice(line string) {
	// A full stderr pipe must not block startup or shutdown indefinitely.
	// Reuse RPC's interruptible writer. It leaves the original handle open.
	out, err := newWindowsRPCWriter(os.Stderr)
	if err != nil {
		return
	}
	defer out.Close()
	// Notices are best effort. Do not wait for the full RPC frame timeout.
	if err := out.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
		return
	}
	fmt.Fprintln(out, line)
}
