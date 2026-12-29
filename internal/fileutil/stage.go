package fileutil

import (
	"os"
	"path/filepath"
)

// RemoveOwnedStage removes the stage only if the parent and regular file
// still match the snapshots. Pass the result of SnapshotDir for the parent
// and File.Stat on the open stage. On Windows, os.Lstat can defer file-ID
// lookup until the comparison, after the entry may have changed.
// The check and removal are not atomic. A moved stage is left alone.
func RemoveOwnedStage(path string, parentInfo, stageInfo os.FileInfo) {
	if parentInfo == nil || stageInfo == nil {
		return
	}
	parent, err := SnapshotDir(filepath.Dir(path))
	if err != nil || !os.SameFile(parentInfo, parent) {
		return
	}
	current, err := os.Lstat(path)
	if err == nil && current.Mode().IsRegular() && os.SameFile(stageInfo, current) {
		_ = os.Remove(path)
	}
}
