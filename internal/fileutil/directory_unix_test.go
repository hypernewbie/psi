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
	if _, err := SnapshotDir(root + string(os.PathSeparator)); err != nil {
		t.Fatalf("real directory with a trailing separator refused: %v", err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{link, link + string(os.PathSeparator)} {
		if _, err := SnapshotDir(path); err == nil || errors.Is(err, os.ErrNotExist) {
			t.Errorf("final link %q returned %v, want a non-missing error", path, err)
		}
	}
	if _, err := SnapshotDir(filepath.Join(root, "absent")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("absent entry returned %v, want os.ErrNotExist", err)
	}
}
