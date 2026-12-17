//go:build windows

package mcp

import "os"

// os.Root confines Windows reads to the opened project directory. Lstat and
// SameFile checks reject reparse-point redirection and non-regular targets.
const projectConfigReadFlags = os.O_RDONLY
