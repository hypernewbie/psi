//go:build unix || windows

package app

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestProfileCPUPathValidation(t *testing.T) {
	sep := string(os.PathSeparator)
	for _, path := range []string{
		"cpu.pprof",
		"captures" + sep + "cpu.pprof",
		"captures" + sep + ".." + sep + "cpu.pprof",
		filepath.Join(t.TempDir(), "cpu.pprof"),
	} {
		if err := validateCPUProfilePath(path); err != nil {
			t.Errorf("validateCPUProfilePath(%q) = %v, want nil", path, err)
		}
	}
	for _, path := range []string{
		"",
		"cpu\x00.pprof",
		"cpu.pprof" + sep,
		"captures" + sep,
		".",
		"..",
		"captures" + sep + ".",
		"captures" + sep + "..",
	} {
		if err := validateCPUProfilePath(path); !errors.Is(err, errCPUProfilePath) {
			t.Errorf("validateCPUProfilePath(%q) = %v, want errCPUProfilePath", path, err)
		}
	}
}
