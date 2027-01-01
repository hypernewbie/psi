package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// errCPUProfilePath marks a lexical --cpu-profile operand error. The CLI
// reports the localized --cpu-profile diagnostic without repeating the value.
var errCPUProfilePath = errors.New("invalid CPU profile path")

// validateCPUProfilePath rejects empty and directory-shaped operands before
// any filesystem call or lexical cleaning. Platform-specific checks handle
// native path syntax.
func validateCPUProfilePath(path string) error {
	if path == "" || strings.IndexByte(path, 0) >= 0 {
		return errCPUProfilePath
	}
	if os.IsPathSeparator(path[len(path)-1]) {
		return errCPUProfilePath
	}
	if base := filepath.Base(path); base == "." || base == ".." {
		return errCPUProfilePath
	}
	return validateNativeCPUProfilePath(path)
}
