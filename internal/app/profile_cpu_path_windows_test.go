//go:build windows

package app

import (
	"errors"
	"testing"
)

func TestProfileCPUPathWindows(t *testing.T) {
	for _, path := range []string{
		`cpu.pprof`,
		`captures\cpu.pprof`,
		`captures/../cpu.pprof`,
		`.\captures\cpu.pprof`,
		`..\captures\cpu.pprof`,
		`.hidden.pprof`,
		`null.txt`,
		`C:\captures\cpu.pprof`,
		`c:/captures/cpu.pprof`,
		`\\server\share\captures\cpu.pprof`,
		`//server/share/../cpu.pprof`,
	} {
		if err := validateCPUProfilePath(path); err != nil {
			t.Errorf("validateCPUProfilePath(%q) = %v, want nil", path, err)
		}
	}
	for _, path := range []string{
		`cpu.pprof\`,
		`captures/`,
		`captures\.`,
		`captures\..`,
		`\cpu.pprof`,
		`/cpu.pprof`,
		`C:cpu.pprof`,
		`C:\`,
		`\\server\share`,
		`\\server\share\`,
		`\\?\C:\cpu.pprof`,
		`\\.\NUL`,
		`\??\C:\cpu.pprof`,
		`//?/C:/cpu.pprof`,
		`cpu.pprof:stream`,
		`captures\cpu.pprof:stream`,
		`C:\captures\cpu.pprof:stream`,
		`CON`,
		`con.pprof`,
		`NUL`,
		`NUL.txt`,
		`nul.txt`,
		`CONIN$`,
		`CONIN$.txt`,
		`CONOUT$`,
		`NUL .txt`,
		`CON..txt`,
		`COM1`,
		`LPT1`,
		"COM\u00b9.pprof",
		`captures\CON`,
		`captures\NUL.txt\cpu.pprof`,
		`cpu.pprof.`,
		`cpu.pprof `,
		`captures.\cpu.pprof`,
		`captures \cpu.pprof`,
		`cpu<.pprof`,
		`cpu>.pprof`,
		`cpu|.pprof`,
		`cpu?.pprof`,
		`cpu*.pprof`,
		`cpu".pprof`,
		"cpu\x1f.pprof",
	} {
		if err := validateCPUProfilePath(path); !errors.Is(err, errCPUProfilePath) {
			t.Errorf("validateCPUProfilePath(%q) = %v, want errCPUProfilePath", path, err)
		}
	}
}
