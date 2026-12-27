package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/managedproc"
)

func profileBenchmarkOutput(selected benchmarkCase, iterations int64) []byte {
	var builder strings.Builder
	fmt.Fprintf(&builder, "goos: %s\ngoarch: %s\npkg: %s\ncpu: Test CPU\n",
		runtime.GOOS, runtime.GOARCH, selected.pkg)
	fmt.Fprintf(&builder, "%s-%d\t%d", selected.leaf, expectedParallelism, iterations)
	for index, unit := range selected.units {
		fmt.Fprintf(&builder, "\t%d %s", 100+index*10, unit)
	}
	builder.WriteString("\nPASS\nok  \t" + selected.pkg + "\t0.100s\n")
	return []byte(builder.String())
}

func argumentAfter(args []string, name string) string {
	for index := 0; index+1 < len(args); index++ {
		if args[index] == name {
			return args[index+1]
		}
	}
	return ""
}

type profileScript struct {
	selected       benchmarkCase
	cache          string
	modCache       string
	missingProfile bool
	extraRow       bool
}

func newProfileStarter(t *testing.T, script profileScript) (startProcess, *recordedLaunches) {
	t.Helper()
	recorded := &recordedLaunches{}
	start := func(_ context.Context, spec managedproc.Spec) (childProcess, error) {
		recorded.add(spec)
		if spec.Path == "go" && len(spec.Args) > 0 && spec.Args[0] == "env" {
			writeSpecOutput(t, spec, script.cache+"\n"+script.modCache+"\n"+runtime.Version()+"\n")
			return readyProcess(successExit()), nil
		}
		if spec.Path == "go" && len(spec.Args) > 0 && spec.Args[0] == "test" {
			binaryPath := argumentAfter(spec.Args, "-o")
			if binaryPath == "" || !filepath.IsAbs(binaryPath) {
				t.Errorf("missing absolute -o path in %v", spec.Args)
				return nil, errors.New("missing output path")
			}
			if err := os.WriteFile(binaryPath, []byte("synthetic test binary"), 0o700); err != nil {
				t.Errorf("cannot write synthetic binary: %v", err)
				return nil, err
			}
			profilePath := argumentAfter(spec.Args, "-cpuprofile")
			if profilePath == "" {
				profilePath = argumentAfter(spec.Args, "-memprofile")
			}
			if profilePath == "" || !filepath.IsAbs(profilePath) {
				t.Errorf("missing absolute profile path in %v", spec.Args)
				return nil, errors.New("missing profile path")
			}
			if !script.missingProfile || !strings.HasSuffix(profilePath, "heap.pprof") {
				if err := os.WriteFile(profilePath, []byte("synthetic profile"), 0o600); err != nil {
					t.Errorf("cannot write synthetic profile: %v", err)
					return nil, err
				}
			}
			iterations := int64(2)
			if script.selected.policy == fixedPolicy {
				iterations = fixedIterations
			}
			writeSpecOutput(t, spec, string(profileBenchmarkOutput(script.selected, iterations)))
			if script.extraRow {
				// Separate call keeps the expected row count violation explicit.
				line := fmt.Sprintf("%s-%d\t1\t1 ns/op\t1 B/op\t1 allocs/op\n", script.selected.leaf, expectedParallelism)
				writeSpecOutput(t, spec, line)
			}
			return readyProcess(successExit()), nil
		}
		t.Errorf("unexpected profile child launch: %s %v", spec.Path, spec.Args)
		return nil, errors.New("unexpected launch")
	}
	return start, recorded
}

func TestProfileCaptureWritesCPUAndHeapFiles(t *testing.T) {
	chdirToCheckoutRoot(t)
	selected, err := resolveProfileCase("markdown", "BenchmarkRenderMarkdownPlain1MiB")
	if err != nil {
		t.Fatal(err)
	}
	cache, modCache := tempCachePair(t)
	start, recorded := newProfileStarter(t, profileScript{selected: selected, cache: cache, modCache: modCache})
	outDir := filepath.Join(t.TempDir(), "profile")
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"profile", "markdown", "-case", selected.leaf, "-out", outDir,
	}, &stdout, &stderr, scriptLookup(), start)
	if code != exitOK || stderr.Len() != 0 {
		t.Fatalf("profile exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	resolvedOut, err := filepath.EvalSymlinks(outDir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "wrote profiles: "+resolvedOut) {
		t.Fatalf("stdout = %q", stdout.String())
	}
	expectedNames := []string{
		profileBinaryName("cpu.test"),
		"cpu.pprof",
		profileBinaryName("heap.test"),
		"heap.pprof",
	}
	slices.Sort(expectedNames)
	entries, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	if !slices.Equal(names, expectedNames) {
		t.Fatalf("profile output entries = %v, want %v", names, expectedNames)
	}
	if _, err := os.Stat(filepath.Join(outDir, "report.json")); !os.IsNotExist(err) {
		t.Fatalf("profile wrote a report: %v", err)
	}
	if len(recorded.specs) != 3 {
		t.Fatalf("launches = %d, want go env plus two captures", len(recorded.specs))
	}
	wantSelector := "^BenchmarkRenderMarkdownPlain1MiB$"
	for index, capture := range []struct {
		flag        string
		profileName string
		binaryBase  string
	}{
		{flag: "-cpuprofile", profileName: "cpu.pprof", binaryBase: "cpu.test"},
		{flag: "-memprofile", profileName: "heap.pprof", binaryBase: "heap.test"},
	} {
		spec := recorded.specs[index+1]
		if spec.Path != "go" || len(spec.Args) == 0 || spec.Args[0] != "test" {
			t.Fatalf("capture %d spec = %+v", index, spec)
		}
		if got := argumentAfter(spec.Args, "-bench"); got != wantSelector {
			t.Fatalf("capture %d selector = %q, want %q", index, got, wantSelector)
		}
		if got := argumentAfter(spec.Args, "-count"); got != "1" {
			t.Fatalf("capture %d count = %q, want 1", index, got)
		}
		if got := argumentAfter(spec.Args, "-benchtime"); got != "1s" {
			t.Fatalf("capture %d benchtime = %q, want 1s", index, got)
		}
		if !slices.Contains(spec.Args, "-cpu=1") {
			t.Fatalf("capture %d missing -cpu=1: %q", index, spec.Args)
		}
		if got := argumentAfter(spec.Args, "-run"); got != "^$" {
			t.Fatalf("capture %d run = %q", index, got)
		}
		wantBinary := filepath.Join(resolvedOut, profileBinaryName(capture.binaryBase))
		if got := argumentAfter(spec.Args, "-o"); got != wantBinary || !filepath.IsAbs(got) {
			t.Fatalf("capture %d -o = %q, want %q", index, got, wantBinary)
		}
		if got := argumentAfter(spec.Args, capture.flag); got != filepath.Join(resolvedOut, capture.profileName) || !filepath.IsAbs(got) {
			t.Fatalf("capture %d %s = %q", index, capture.flag, got)
		}
		otherFlag := "-memprofile"
		if capture.flag == "-memprofile" {
			otherFlag = "-cpuprofile"
		}
		if got := argumentAfter(spec.Args, otherFlag); got != "" {
			t.Fatalf("capture %d unexpectedly has %s=%q", index, otherFlag, got)
		}
		if spec.Args[len(spec.Args)-1] != "./internal/terminal" {
			t.Fatalf("capture %d package = %q", index, spec.Args[len(spec.Args)-1])
		}
		if got := envValues(spec.Env, "GOMAXPROCS"); !slices.Equal(got, []string{"1"}) {
			t.Fatalf("capture %d GOMAXPROCS = %v", index, got)
		}
	}
}

func TestProfileAcceptsUniquePrefixSelector(t *testing.T) {
	chdirToCheckoutRoot(t)
	selected, err := resolveProfileCase("markdown", "BenchmarkRenderMarkdownPlain1MiB")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := resolveProfileCase("provider", "BenchmarkPerfProvider/Anth"); err != nil || got.leaf != "BenchmarkPerfProvider/Anthropic" {
		t.Fatalf("nested prefix resolved to %+v, error %v", got, err)
	}
	cache, modCache := tempCachePair(t)
	start, recorded := newProfileStarter(t, profileScript{selected: selected, cache: cache, modCache: modCache})
	outDir := filepath.Join(t.TempDir(), "profile")
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"profile", "markdown", "-case", "BenchmarkRenderMarkdownPlain", "-out", outDir,
	}, &stdout, &stderr, scriptLookup(), start)
	if code != exitOK || stderr.Len() != 0 {
		t.Fatalf("profile exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if len(recorded.specs) != 3 {
		t.Fatalf("launches = %d, want go env plus two captures", len(recorded.specs))
	}
	wantSelector := exactProfileSelector(selected.leaf)
	for index, spec := range recorded.specs[1:] {
		if got := argumentAfter(spec.Args, "-bench"); got != wantSelector {
			t.Fatalf("capture %d selector = %q, want %q", index, got, wantSelector)
		}
	}
}

func TestProfileFixedCaseUsesFixedIterations(t *testing.T) {
	chdirToCheckoutRoot(t)
	selected, err := resolveProfileCase("submit", "BenchmarkPerfSubmit")
	if err != nil {
		t.Fatal(err)
	}
	cache, modCache := tempCachePair(t)
	start, recorded := newProfileStarter(t, profileScript{selected: selected, cache: cache, modCache: modCache})
	outDir := filepath.Join(t.TempDir(), "profile")
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"profile", "submit", "-case", selected.leaf, "-out", outDir,
	}, &stdout, &stderr, scriptLookup(), start)
	if code != exitOK || stderr.Len() != 0 {
		t.Fatalf("profile exit=%d stderr=%q", code, stderr.String())
	}
	for _, spec := range recorded.specs[1:] {
		if got := argumentAfter(spec.Args, "-benchtime"); got != "10x" {
			t.Fatalf("fixed profile benchtime = %q, want 10x", got)
		}
		if got := argumentAfter(spec.Args, "-count"); got != "1" {
			t.Fatalf("fixed profile count = %q, want 1", got)
		}
	}
}

func TestProfileArgumentsExactNestedSelectors(t *testing.T) {
	if got := exactProfileSelector("BenchmarkPerfProvider/Anthropic"); got != "^BenchmarkPerfProvider$/^Anthropic$" {
		t.Fatalf("nested selector = %q", got)
	}
	if got := exactProfileSelector("BenchmarkPerfSession/Cold/4"); got != "^BenchmarkPerfSession$/^Cold$/^4$" {
		t.Fatalf("deep selector = %q", got)
	}
	adaptive, err := resolveProfileCase("markdown", "BenchmarkRenderMarkdownPlain1MiB")
	if err != nil {
		t.Fatal(err)
	}
	fixed, err := resolveProfileCase("submit", "BenchmarkPerfSubmit")
	if err != nil {
		t.Fatal(err)
	}
	if got := profileArguments(adaptive, "-cpuprofile", "/abs/cpu.pprof", "/abs/cpu.test"); !slices.Contains(got, "1s") {
		t.Fatalf("adaptive args = %q", got)
	}
	if got := profileArguments(fixed, "-memprofile", "/abs/heap.pprof", "/abs/heap.test"); !slices.Contains(got, "10x") {
		t.Fatalf("fixed args = %q", got)
	}
	if runtime.GOOS == "windows" {
		if profileBinaryName("cpu.test") != "cpu.test.exe" {
			t.Fatalf("windows binary name = %q", profileBinaryName("cpu.test"))
		}
	} else if profileBinaryName("cpu.test") != "cpu.test" {
		t.Fatalf("binary name = %q", profileBinaryName("cpu.test"))
	}
}

func TestProfileRejectsInvalidAndAmbiguousSelectorsWithoutLaunch(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{name: "missing suite", args: []string{"profile"}},
		{name: "unknown suite", args: []string{"profile", "bogus", "-case", "X", "-out", "out"}},
		{name: "missing case", args: []string{"profile", "markdown", "-out", "out"}},
		{name: "empty case", args: []string{"profile", "markdown", "-case=", "-out", "out"}},
		{name: "missing out", args: []string{"profile", "markdown", "-case", "BenchmarkRenderMarkdownPlain1MiB"}},
		{name: "empty out", args: []string{"profile", "markdown", "-case", "BenchmarkRenderMarkdownPlain1MiB", "-out="}},
		{name: "unknown selector", args: []string{"profile", "markdown", "-case", "BenchmarkMissing", "-out", "out"}},
		{name: "case from other suite", args: []string{"profile", "markdown", "-case", "BenchmarkPerfProvider/Anthropic", "-out", "out"}},
		{name: "ambiguous parent selector", args: []string{"profile", "terminal", "-case", "BenchmarkPerfTerminal", "-out", "out"}},
		{name: "ambiguous prefix selector", args: []string{"profile", "provider", "-case", "BenchmarkPerfProvider/", "-out", "out"}},
		{name: "extra operand", args: []string{"profile", "markdown", "-case", "BenchmarkRenderMarkdownPlain1MiB", "-out", "out", "extra"}},
		{name: "unknown option", args: []string{"profile", "markdown", "-unknown", "-case", "BenchmarkRenderMarkdownPlain1MiB", "-out", "out"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var launches int
			start := func(context.Context, managedproc.Spec) (childProcess, error) {
				launches++
				return nil, errors.New("must not launch")
			}
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), tc.args, &stdout, &stderr, scriptLookup(), start)
			if code != exitUsage {
				t.Fatalf("exit code = %d, want %d (stderr=%q)", code, exitUsage, stderr.String())
			}
			if launches != 0 {
				t.Fatalf("launches = %d, want 0", launches)
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout = %q", stdout.String())
			}
		})
	}
}

func TestProfileRefusesCIWithoutLaunch(t *testing.T) {
	var launches int
	start := func(context.Context, managedproc.Spec) (childProcess, error) {
		launches++
		return nil, errors.New("must not launch")
	}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"profile", "markdown", "-case", "BenchmarkRenderMarkdownPlain1MiB", "-out", filepath.Join(t.TempDir(), "out"),
	}, &stdout, &stderr, mapLookup(map[string]string{"CI": "true"}), start)
	if code != exitFailed || launches != 0 || !strings.Contains(stderr.String(), "disabled") {
		t.Fatalf("CI profile code=%d launches=%d stderr=%q", code, launches, stderr.String())
	}
}

func TestProfileRejectsMissingCaptureOutput(t *testing.T) {
	chdirToCheckoutRoot(t)
	selected, err := resolveProfileCase("markdown", "BenchmarkRenderMarkdownPlain1MiB")
	if err != nil {
		t.Fatal(err)
	}
	cache, modCache := tempCachePair(t)
	start, _ := newProfileStarter(t, profileScript{selected: selected, cache: cache, modCache: modCache, missingProfile: true})
	outDir := filepath.Join(t.TempDir(), "profile")
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"profile", "markdown", "-case", selected.leaf, "-out", outDir,
	}, &stdout, &stderr, scriptLookup(), start)
	if code != exitFailed || !strings.Contains(stderr.String(), "heap.pprof") {
		t.Fatalf("missing profile exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(filepath.Join(outDir, "report.json")); !os.IsNotExist(err) {
		t.Fatalf("report published after failed profile: %v", err)
	}
}

func TestProfileRejectsExtraCaptureRow(t *testing.T) {
	chdirToCheckoutRoot(t)
	selected, err := resolveProfileCase("markdown", "BenchmarkRenderMarkdownPlain1MiB")
	if err != nil {
		t.Fatal(err)
	}
	cache, modCache := tempCachePair(t)
	start, _ := newProfileStarter(t, profileScript{selected: selected, cache: cache, modCache: modCache, extraRow: true})
	outDir := filepath.Join(t.TempDir(), "profile")
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"profile", "markdown", "-case", selected.leaf, "-out", outDir,
	}, &stdout, &stderr, scriptLookup(), start)
	if code != exitFailed || !strings.Contains(stderr.String(), "extra benchmark sample") {
		t.Fatalf("extra row exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if _, err := os.Stat(filepath.Join(outDir, "report.json")); !os.IsNotExist(err) {
		t.Fatalf("report published after failed profile: %v", err)
	}
}

func TestProfileHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"profile", "--help"}, &stdout, &stderr, mapLookup(nil), nil)
	if code != exitOK || !strings.Contains(stdout.String(), "Usage: go tool perf profile SUITE -case EXACT_NAME -out NEW_DIR") {
		t.Fatalf("profile help code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}
