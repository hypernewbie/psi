package fileutil

import (
	"errors"
	"os"
	"runtime"
)

// StatIdentity captures the identity of the object that path resolves to.
// Windows os.Stat defers file-ID lookup until os.SameFile, so use an open
// handle there. Other platforms retain os.Stat and its permission requirements.
func StatIdentity(path string) (os.FileInfo, error) {
	if runtime.GOOS != "windows" {
		return os.Stat(path)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return file.Stat()
}

// SnapshotDir captures directory identity without following a link at the
// final entry. The snapshot does not pin the directory or make later path
// operations atomic.
func SnapshotDir(path string) (os.FileInfo, error) {
	info, err := statDirEntry(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("not a regular directory")
	}
	return info, nil
}
