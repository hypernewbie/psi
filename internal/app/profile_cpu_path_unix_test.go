//go:build unix

package app

import "testing"

func TestProfileCPUPathUnix(t *testing.T) {
	for _, path := range []string{
		`captures\cpu.pprof`,
		`C:cpu.pprof`,
		"cpu.pprof:stream",
		"file<name>.pprof",
		"name with trailing space .pprof",
	} {
		if err := validateCPUProfilePath(path); err != nil {
			t.Errorf("validateCPUProfilePath(%q) = %v, want nil", path, err)
		}
	}
}
