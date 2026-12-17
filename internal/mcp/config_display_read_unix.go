//go:build unix

package mcp

import (
	"os"
	"syscall"
)

// Keep project display reads from following a final symlink or blocking on a
// FIFO if the path changes after its metadata check.
const projectConfigReadFlags = os.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
