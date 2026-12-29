//go:build darwin

package fileutil

import "golang.org/x/sys/unix"

// RenameNoReplace moves oldPath to newPath without replacing an existing
// target. A collision returns an error and leaves both files intact.
func RenameNoReplace(oldPath, newPath string) error {
	return unix.RenamexNp(oldPath, newPath, unix.RENAME_EXCL)
}
