//go:build profile && (unix || windows)

package app

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/argv"
	"github.com/hypernewbie/psi/internal/testutil"
)

func cpuProfileVisited(fs *flag.FlagSet) bool {
	visited := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "cpu-profile" {
			visited = true
		}
	})
	return visited
}

func TestProfileCPUFlagParsing(t *testing.T) {
	_, work, agent, _ := testutil.IsolatedEnv(t)
	t.Chdir(work)
	good := filepath.Join("captures", "cpu.pprof")
	missing := filepath.Join("missing-parent-fixture", "cpu.pprof")
	for _, tc := range []struct {
		name     string
		args     []string
		cpu      string
		set      bool
		messages []string
	}{
		{name: "omitted", args: []string{"hello"}, messages: []string{"hello"}},
		{name: "separated", args: []string{"--cpu-profile", good, "hello"}, cpu: good, set: true, messages: []string{"hello"}},
		{name: "equals", args: []string{"--cpu-profile=" + good}, cpu: good, set: true},
		{name: "interspersed", args: []string{"hello", "--cpu-profile", good, "world"}, cpu: good, set: true, messages: []string{"hello", "world"}},
		{name: "option-like separated operand", args: []string{"--cpu-profile", "-demo.pprof"}, cpu: "-demo.pprof", set: true},
		{name: "option-like inline operand", args: []string{"--cpu-profile=--help"}, cpu: "--help", set: true},
		{name: "inline separator escape", args: []string{"--cpu-profile=--", "--", "tail"}, cpu: "--", set: true, messages: []string{"tail"}},
		{name: "dash boundary", args: []string{"--cpu-profile", good, "--", "--cpu-profile", "tail.pprof"}, cpu: good, set: true, messages: []string{"--cpu-profile", "tail.pprof"}},
		{name: "last value wins", args: []string{"--cpu-profile=first.pprof", "--cpu-profile", good}, cpu: good, set: true},
		{name: "missing parent is lexical", args: []string{"--cpu-profile", missing}, cpu: missing, set: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, fs, err := Parse(tc.args)
			if err != nil {
				t.Fatalf("Parse(%q): %v", tc.args, err)
			}
			if o.CPUProfile != tc.cpu || cpuProfileVisited(fs) != tc.set {
				t.Fatalf("Parse(%q): type=%q visited=%t", tc.args, o.CPUProfile, cpuProfileVisited(fs))
			}
			if !slices.Equal(o.Messages, tc.messages) {
				t.Fatalf("Parse(%q): messages=%q, want %q", tc.args, o.Messages, tc.messages)
			}
		})
	}
	if _, err := os.Stat("missing-parent-fixture"); !os.IsNotExist(err) {
		t.Fatalf("Parse created a custom parent: %v", err)
	}

	for _, tc := range []struct {
		name     string
		args     []string
		option   bool
		want     string
		contains string
		notEcho  string
	}{
		{name: "missing value", args: []string{"--cpu-profile"}, contains: "cpu-profile"},
		{name: "missing before flag", args: []string{"--cpu-profile", "--help"}, contains: "cpu-profile"},
		{name: "missing before separator", args: []string{"--cpu-profile", "--"}, contains: "cpu-profile"},
		{name: "empty inline", args: []string{"--cpu-profile="}, option: true, want: "--cpu-profile requires a valid file path"},
		{name: "empty separated", args: []string{"--cpu-profile", ""}, option: true, want: "--cpu-profile requires a valid file path"},
		{name: "trailing separator", args: []string{"--cpu-profile=" + "invalid-fixture" + string(os.PathSeparator)}, option: true, want: "--cpu-profile requires a valid file path", notEcho: "invalid-fixture"},
		{name: "final dot", args: []string{"--cpu-profile=."}, option: true, want: "--cpu-profile requires a valid file path"},
		{name: "final dotdot", args: []string{"--cpu-profile=.."}, option: true, want: "--cpu-profile requires a valid file path"},
		{name: "no alias", args: []string{"--cpu", "cpu.pprof"}, contains: "--cpu"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := Parse(tc.args)
			if err == nil {
				t.Fatalf("Parse(%q) succeeded", tc.args)
			}
			var option *cliOptionError
			if errors.As(err, &option) != tc.option {
				t.Fatalf("Parse(%q): option error=%t (%v), want %t", tc.args, errors.As(err, &option), err, tc.option)
			}
			if tc.option {
				if err.Error() != tc.want {
					t.Fatalf("Parse(%q): %q, want %q", tc.args, err, tc.want)
				}
			} else {
				var syntax *argv.SyntaxError
				if !errors.As(err, &syntax) || !strings.Contains(err.Error(), tc.contains) {
					t.Fatalf("Parse(%q): expected parser syntax error, got %v", tc.args, err)
				}
			}
			if tc.notEcho != "" && strings.Contains(err.Error(), tc.notEcho) {
				t.Fatalf("Parse(%q) echoed invalid operand: %v", tc.args, err)
			}
		})
	}

	if _, _, err := Parse([]string{"--mode", "worker", "--cpu-profile", "cpu.pprof"}); err == nil || !strings.Contains(err.Error(), "worker accepts only --mode") || !strings.Contains(err.Error(), "--cpu-profile") {
		t.Fatalf("worker mode accepted --cpu-profile: %v", err)
	}

	writeAppFile(t, filepath.Join(agent, "settings.json"), `{"language":"zh"}`)
	if err := Run([]string{"--cpu-profile="}, "test"); err == nil || err.Error() != "--cpu-profile 需要一个有效的文件路径" {
		t.Fatalf("localized invalid operand: %v", err)
	}
	if dirs := profilePaths(t, work, "psi-profile-"); len(dirs) != 0 {
		t.Fatalf("invalid operand created captures: %v", dirs)
	}
}
