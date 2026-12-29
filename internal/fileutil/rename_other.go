//go:build !linux && !darwin && !windows

package fileutil

import "fmt"

// RenameNoReplace refuses the move on platforms without a no-overwrite primitive.
func RenameNoReplace(oldPath, newPath string) error {
	return fmt.Errorf("no-overwrite rename is not supported on this platform")
}
