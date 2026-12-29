//go:build unix

package fileutil

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshotDirRefusesFinalLink(t *testing.T) {
	root := t.TempDir()
	if _, err := SnapshotDir(root); err != nil {
		t.Fatalf("real directory refused: %v", err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	if _, err := SnapshotDir(link); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("final link returned %v, want a non-missing error", err)
	}
	if _, err := SnapshotDir(filepath.Join(root, "absent")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("absent entry returned %v, want os.ErrNotExist", err)
	}
}
