//go:build !windows

package fileutil

import (
	"os"
	"strings"
)

func statDirEntry(path string) (os.FileInfo, error) {
	// A trailing separator makes Lstat follow a final symlink. Remove only
	// the trailing separators, preserving roots and ancestor resolution.
	if trimmed := strings.TrimRight(path, string(os.PathSeparator)); trimmed != "" {
		path = trimmed
	}
	return os.Lstat(path)
}
