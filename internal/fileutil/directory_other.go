//go:build !windows

package fileutil

import "os"

func statDirEntry(path string) (os.FileInfo, error) {
	return os.Lstat(path)
}
