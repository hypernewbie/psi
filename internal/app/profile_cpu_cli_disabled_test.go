//go:build !profile && (unix || windows)

package app

import (
	"errors"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/argv"
	"github.com/hypernewbie/psi/internal/testutil"
)

func TestProfileCPUFlagDefaultBuild(t *testing.T) {
	_, work, _, _ := testutil.IsolatedEnv(t)
	t.Chdir(work)
	for _, args := range [][]string{
		{"--cpu-profile", "cpu.pprof"},
		{"--cpu-profile=cpu.pprof"},
		{"--help", "--cpu-profile=cpu.pprof"},
		{"--mode", "worker", "--cpu-profile=cpu.pprof"},
	} {
		_, _, err := Parse(args)
		if err == nil {
			t.Fatalf("default build accepted %q", args)
		}
		var syntax *argv.SyntaxError
		var option *cliOptionError
		if !errors.As(err, &syntax) || errors.As(err, &option) || !strings.Contains(err.Error(), "cpu-profile") {
			t.Fatalf("Parse(%q): expected unknown-option error, got %v", args, err)
		}
	}
	for _, language := range []string{"en", "zh"} {
		if help := localizedHelpText("test", language); strings.Contains(help, "--cpu-profile") {
			t.Fatalf("%s default help advertises --cpu-profile", language)
		}
	}
}
