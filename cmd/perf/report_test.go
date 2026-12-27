package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/managedproc"
)

func chdirToCheckoutRoot(t *testing.T) {
	t.Helper()
	current, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Clean(filepath.Join(current, "..", ".."))
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("cannot locate checkout root: %v", err)
	}
	t.Chdir(root)
}

type recordedLaunches struct {
	specs []managedproc.Spec
}

func (r *recordedLaunches) add(spec managedproc.Spec) {
	r.specs = append(r.specs, spec)
}

type suiteScript struct {
	goVersion       string
	cache           string
	modCache        string
	cpuClass        string
	revBefore       string
	revAfter        string
	statusBefore    []byte
	statusAfter     []byte
	lsFilesBefore   []byte
	lsFilesAfter    []byte
	prefixBefore    []byte
	failGitStep     string
	baseValue       float64
	adaptiveBase    int64
	cases           []benchmarkCase
	failGoEnv       bool
	failSelector    string
	checkIgnoreFail bool
}

func scriptedBenchmarkOutput(group childGroup, smoke bool, cpuClass string, base float64, adaptiveBase int64) []byte {
	if adaptiveBase <= 0 {
		adaptiveBase = 2
	}
	var builder strings.Builder
	fmt.Fprintf(&builder, "goos: %s\ngoarch: %s\npkg: %s\ncpu: %s\n", runtime.GOOS, runtime.GOARCH, group.pkg, cpuClass)
	samples := sampleCount(smoke)
	for _, c := range group.leaves {
		for sample := 0; sample < samples; sample++ {
			iterations := adaptiveBase + int64(sample)
			if smoke {
				iterations = 1
			} else if c.policy == fixedPolicy {
				iterations = fixedIterations
			}
			fmt.Fprintf(&builder, "%s-%d\t%d", c.leaf, expectedParallelism, iterations)
			for unitIndex, unit := range c.units {
				value := base + float64(sample*100+unitIndex*10)
				fmt.Fprintf(&builder, "\t%s %s", formatMetricValue(value), unit)
			}
			builder.WriteString("\n")
		}
	}
	builder.WriteString("PASS\nok  \t" + group.pkg + "\t0.100s\n")
	return []byte(builder.String())
}

func argumentValue(args []string, name string) string {
	for index := 0; index+1 < len(args); index++ {
		if args[index] == name {
			return args[index+1]
		}
	}
	return ""
}

// newSuiteStarter scripts go env, Git snapshots and benchmark children.
func newSuiteStarter(t *testing.T, script suiteScript) (startProcess, *recordedLaunches) {
	t.Helper()
	if script.cases == nil {
		script.cases = markdownCases()
	}
	groups := buildChildGroups(script.cases)
	groupsBySelector := make(map[string]childGroup, len(groups))
	for _, group := range groups {
		groupsBySelector[group.selector] = group
	}
	recorded := &recordedLaunches{}
	revCalls := 0
	prefixCalls := 0
	statusCalls := 0
	lsFilesCalls := 0
	failGit := func(step string) (childProcess, bool) {
		if script.failGitStep == step {
			return readyProcess(failureExit(1)), true
		}
		return nil, false
	}
	start := func(_ context.Context, spec managedproc.Spec) (childProcess, error) {
		recorded.add(spec)
		if spec.Path == "go" && len(spec.Args) > 0 && spec.Args[0] == "env" {
			if script.failGoEnv {
				return readyProcess(failureExit(1)), nil
			}
			version := script.goVersion
			if version == "" {
				version = runtime.Version()
			}
			writeSpecOutput(t, spec, script.cache+"\n"+script.modCache+"\n"+version+"\n")
			return readyProcess(successExit()), nil
		}
		if spec.Path == "git" && len(spec.Args) > 0 {
			switch spec.Args[0] {
			case "rev-parse":
				if len(spec.Args) > 1 && spec.Args[1] == "--show-prefix" {
					step := "prefix-before"
					if prefixCalls > 0 {
						step = "prefix-after"
					}
					prefixCalls++
					if proc, failed := failGit(step); failed {
						return proc, nil
					}
					prefix := script.prefixBefore
					if prefix == nil {
						prefix = []byte("\n")
					}
					if _, err := spec.Stdout.(io.Writer).Write(prefix); err != nil {
						t.Fatalf("cannot write scripted prefix: %v", err)
					}
					return readyProcess(successExit()), nil
				}
				step := "head-before"
				revision := script.revBefore
				if revCalls > 0 {
					step = "head-after"
					revision = script.revAfter
				}
				revCalls++
				if proc, failed := failGit(step); failed {
					return proc, nil
				}
				if revision == "" {
					revision = strings.Repeat("a", 40)
				}
				writeSpecOutput(t, spec, revision+"\n")
				return readyProcess(successExit()), nil
			case "status":
				step := "status-before"
				status := script.statusBefore
				if statusCalls > 0 {
					step = "status-after"
					status = script.statusAfter
				}
				statusCalls++
				if proc, failed := failGit(step); failed {
					return proc, nil
				}
				writer := spec.Stdout.(io.Writer)
				if _, err := writer.Write(status); err != nil {
					t.Fatalf("cannot write scripted status: %v", err)
				}
				return readyProcess(successExit()), nil
			case "ls-files":
				step := "ls-files-before"
				output := script.lsFilesBefore
				if lsFilesCalls > 0 {
					step = "ls-files-after"
					output = script.lsFilesAfter
				}
				lsFilesCalls++
				if proc, failed := failGit(step); failed {
					return proc, nil
				}
				if _, err := spec.Stdout.(io.Writer).Write(output); err != nil {
					t.Fatalf("cannot write scripted ls-files: %v", err)
				}
				return readyProcess(successExit()), nil
			case "check-ignore":
				if script.checkIgnoreFail {
					return readyProcess(failureExit(1)), nil
				}
				return readyProcess(successExit()), nil
			}
		}
		if spec.Path == "go" && len(spec.Args) > 0 && spec.Args[0] == "test" {
			selector := argumentValue(spec.Args, "-bench")
			group, ok := groupsBySelector[selector]
			if !ok {
				t.Errorf("unexpected benchmark selector %q", selector)
				return nil, errors.New("unexpected benchmark selector")
			}
			smoke := argumentValue(spec.Args, "-count") == strconv.Itoa(smokeSamples)
			cpuClass := script.cpuClass
			if cpuClass == "" {
				cpuClass = "Test CPU"
			}
			output := scriptedBenchmarkOutput(group, smoke, cpuClass, script.baseValue, script.adaptiveBase)
			writeSpecOutput(t, spec, string(output))
			if script.failSelector != "" && script.failSelector == selector {
				return readyProcess(failureExit(7)), nil
			}
			return readyProcess(successExit()), nil
		}
		t.Errorf("unexpected child launch: %s %v", spec.Path, spec.Args)
		return nil, errors.New("unexpected child launch")
	}
	return start, recorded
}

func scriptLookup() envLookup {
	return mapLookup(map[string]string{
		"PATH":                  "/usr/bin:/bin",
		"HOME":                  "/parent/home",
		"GOCACHE":               "parent-cache",
		"GOMODCACHE":            "parent-modcache",
		"CI":                    "0",
		"GITHUB_ACTIONS":        "false",
		"HTTP_PROXY":            "http://proxy.invalid",
		"HTTPS_PROXY":           "http://proxy.invalid",
		"GOFLAGS":               "-race",
		"AWS_SECRET_ACCESS_KEY": "canary-parent-secret",
	})
}

func tempCachePair(t *testing.T) (string, string) {
	t.Helper()
	return filepath.Join(t.TempDir(), "cache"), filepath.Join(t.TempDir(), "modcache")
}

func TestSuiteRunSavesReportRawOutputAndSummary(t *testing.T) {
	chdirToCheckoutRoot(t)
	outDir := filepath.Join(t.TempDir(), "run")
	cache, modCache := tempCachePair(t)
	script := suiteScript{cache: cache, modCache: modCache}
	start, recorded := newSuiteStarter(t, script)

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"markdown", "-out", outDir}, &stdout, &stderr, scriptLookup(), start)
	if code != exitOK {
		t.Fatalf("exit code = %d, stderr = %q", code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q", stderr.String())
	}
	if !strings.Contains(stdout.String(), "wrote report") || !strings.Contains(stdout.String(), "diagnostic run") {
		t.Fatalf("stdout = %q", stdout.String())
	}

	reportPath := filepath.Join(outDir, "report.json")
	rep, err := readReportFile(reportPath)
	if err != nil {
		t.Fatalf("saved report is invalid: %v", err)
	}
	if !slices.Equal(rep.Suites, []string{"markdown"}) || rep.Smoke {
		t.Fatalf("report header = suites %v smoke %t", rep.Suites, rep.Smoke)
	}
	if rep.Runtime.GoVersion != runtime.Version() || rep.Runtime.OS != runtime.GOOS || rep.Runtime.Arch != runtime.GOARCH {
		t.Fatalf("runtime = %+v", rep.Runtime)
	}
	if rep.Runtime.CPUClass != "Test CPU" || rep.Runtime.Concurrency != 1 || rep.Runtime.CGO || !slices.Equal(rep.Runtime.Tags, benchmarkTags) {
		t.Fatalf("runtime = %+v", rep.Runtime)
	}
	if rep.RevisionBefore != strings.Repeat("a", 40) || rep.RevisionAfter != rep.RevisionBefore || rep.DirtyBefore || rep.DirtyAfter {
		t.Fatalf("snapshot fields = %+v", rep)
	}
	if len(rep.Cases) != len(markdownCases()) {
		t.Fatalf("cases = %d, want %d", len(rep.Cases), len(markdownCases()))
	}
	for _, rc := range rep.Cases {
		if len(rc.Samples) != normalSamples {
			t.Fatalf("%s samples = %d, want %d", rc.Leaf, len(rc.Samples), normalSamples)
		}
		for position, sample := range rc.Samples {
			if sample.Index != position {
				t.Fatalf("%s sample index = %d at %d", rc.Leaf, sample.Index, position)
			}
			if len(sample.Metrics) != len(rc.Units) {
				t.Fatalf("%s metrics = %+v", rc.Leaf, sample.Metrics)
			}
		}
	}

	entries, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"raw", "report.json"}) {
		t.Fatalf("output entries = %v", names)
	}
	groups := buildChildGroups(markdownCases())
	if len(groups) != 2 {
		t.Fatalf("groups = %d, want 2", len(groups))
	}
	for index, group := range groups {
		rawPath := filepath.Join(outDir, "raw", fmt.Sprintf("%02d.txt", index+1))
		raw, err := os.ReadFile(rawPath)
		if err != nil {
			t.Fatalf("raw output missing: %v", err)
		}
		parsed, err := parseBenchmarkOutput(raw, groupOutputExpectation(group, false))
		if err != nil {
			t.Fatalf("%s does not parse: %v", rawPath, err)
		}
		if len(parsed.rows) != len(group.leaves)*normalSamples {
			t.Fatalf("%s rows = %d", rawPath, len(parsed.rows))
		}
	}

	if len(recorded.specs) != 7 {
		t.Fatalf("launches = %d, want 7", len(recorded.specs))
	}
	probe := recorded.specs[0]
	if probe.Path != "go" || strings.Join(probe.Args, " ") != "env GOCACHE GOMODCACHE GOVERSION" {
		t.Fatalf("probe spec = %+v", probe)
	}
	assertEnvExact(t, probe.Env, "GOCACHE", "parent-cache")
	assertEnvExact(t, probe.Env, "GOFLAGS", "")
	assertNoEnvValue(t, probe.Env, "canary-parent-secret")
	if runtime.GOOS != "windows" {
		assertEnvExact(t, probe.Env, "HOME", "/parent/home")
	}
	revBefore := recorded.specs[1]
	if revBefore.Path != "git" || strings.Join(revBefore.Args, " ") != "rev-parse HEAD" {
		t.Fatalf("rev-parse spec = %+v", revBefore)
	}
	assertEnvExact(t, revBefore.Env, "GIT_NO_LAZY_FETCH", "1")
	assertEnvExact(t, revBefore.Env, "GIT_TERMINAL_PROMPT", "0")
	statusBefore := recorded.specs[2]
	if statusBefore.Path != "git" || strings.Join(statusBefore.Args, " ") != "status --porcelain=v1 -z --untracked-files=all" {
		t.Fatalf("status spec = %+v", statusBefore)
	}
	topGroup := recorded.specs[3]
	if topGroup.Path != "go" || !topGroup.HideWindow || topGroup.Stdin != nil {
		t.Fatalf("benchmark spec = %+v", topGroup)
	}
	wantTopArgs := []string{
		"test", "-mod=readonly", "-tags=localperf", "-run", "^$",
		"-bench", "^(BenchmarkRenderMarkdown1MiB|BenchmarkRenderMarkdownPlain1MiB|BenchmarkMarkdownStream1MiB|BenchmarkPerfMarkdownShort)$",
		"-benchmem", "-cpu=1", "-benchtime", "1s", "-count", "5", "-timeout=90s", "./internal/terminal",
	}
	if !slices.Equal(topGroup.Args, wantTopArgs) {
		t.Fatalf("top-level args = %q\nwant %q", topGroup.Args, wantTopArgs)
	}
	nestedGroup := recorded.specs[4]
	wantNestedArgs := []string{
		"test", "-mod=readonly", "-tags=localperf", "-run", "^$",
		"-bench", "^BenchmarkMarkdownStreamSingleCharacterDeltas$/^(1000|10000)$",
		"-benchmem", "-cpu=1", "-benchtime", "1s", "-count", "5", "-timeout=90s", "./internal/terminal",
	}
	if !slices.Equal(nestedGroup.Args, wantNestedArgs) {
		t.Fatalf("nested args = %q\nwant %q", nestedGroup.Args, wantNestedArgs)
	}
	benchmarkEnv := topGroup.Env
	assertEnvExact(t, benchmarkEnv, "GOCACHE", cache)
	assertEnvExact(t, benchmarkEnv, "GOMODCACHE", modCache)
	assertEnvExact(t, benchmarkEnv, "GOMAXPROCS", "1")
	assertEnvExact(t, benchmarkEnv, "CGO_ENABLED", "0")
	assertEnvExact(t, benchmarkEnv, "GOFLAGS", "")
	assertEnvExact(t, benchmarkEnv, "GIT_NO_LAZY_FETCH", "1")
	assertEnvExact(t, benchmarkEnv, "GIT_TERMINAL_PROMPT", "0")
	assertNoEnvValue(t, benchmarkEnv, "canary-parent-secret")
	assertNoEnvValue(t, benchmarkEnv, "http://proxy.invalid")
	assertNoEnvName(t, benchmarkEnv, "HTTP_PROXY")
	assertNoEnvName(t, benchmarkEnv, "HTTPS_PROXY")
	stdoutFile, ok := topGroup.Stdout.(*os.File)
	if !ok {
		t.Fatalf("stdout is not a file: %T", topGroup.Stdout)
	}
	scratch := filepath.Dir(stdoutFile.Name())
	if runtime.GOOS != "windows" {
		assertEnvExact(t, benchmarkEnv, "HOME", filepath.Join(scratch, "home"))
		assertEnvExact(t, benchmarkEnv, "TMPDIR", filepath.Join(scratch, "tmp"))
	}
	if _, err := os.Stat(scratch); !os.IsNotExist(err) {
		t.Fatalf("scratch directory was not removed: %v", err)
	}
	if strings.Join(recorded.specs[5].Args, " ") != "rev-parse HEAD" || strings.Join(recorded.specs[6].Args, " ") != "status --porcelain=v1 -z --untracked-files=all" {
		t.Fatalf("after snapshots = %+v", recorded.specs[5:])
	}
}

func TestSuiteRunSmokeAndSummaryWithoutOut(t *testing.T) {
	chdirToCheckoutRoot(t)
	cache, modCache := tempCachePair(t)
	script := suiteScript{cache: cache, modCache: modCache}
	start, _ := newSuiteStarter(t, script)
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"markdown", "-smoke"}, &stdout, &stderr, scriptLookup(), start)
	if code != exitOK {
		t.Fatalf("exit code = %d, stderr = %q", code, stderr.String())
	}
	summary := stdout.String()
	for _, want := range []string{
		"suites=markdown smoke=true samples=1",
		"revision=" + strings.Repeat("a", 40),
		"BenchmarkRenderMarkdownPlain1MiB [markdown adaptive]",
		"ns/op median=",
		"range=[",
		"MB/s median=",
		"diagnostic run: not a release reference",
	} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary missing %q:\n%s", want, summary)
		}
	}
	if strings.Contains(summary, "BenchmarkMarkdownStreamSingleCharacterDeltas/1000") == false {
		t.Fatalf("summary missing nested case:\n%s", summary)
	}

	outDir := filepath.Join(t.TempDir(), "smoke")
	start, _ = newSuiteStarter(t, script)
	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), []string{"markdown", "-smoke", "-out", outDir}, &stdout, &stderr, scriptLookup(), start)
	if code != exitOK {
		t.Fatalf("smoke -out exit code = %d, stderr = %q", code, stderr.String())
	}
	rep, err := readReportFile(filepath.Join(outDir, "report.json"))
	if err != nil {
		t.Fatalf("smoke report invalid: %v", err)
	}
	if !rep.Smoke {
		t.Fatal("smoke report is not marked smoke")
	}
	for _, rc := range rep.Cases {
		if len(rc.Samples) != 1 || rc.Samples[0].Iterations != 1 {
			t.Fatalf("smoke case %s samples = %+v", rc.Leaf, rc.Samples)
		}
	}
}

func TestSuiteRunDirtyTreeIsLabeledDiagnostic(t *testing.T) {
	chdirToCheckoutRoot(t)
	cache, modCache := tempCachePair(t)
	dirtyStatus := []byte("?? notes.txt\x00")
	script := suiteScript{cache: cache, modCache: modCache, statusBefore: dirtyStatus, statusAfter: dirtyStatus}
	outDir := filepath.Join(t.TempDir(), "dirty")
	start, _ := newSuiteStarter(t, script)
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"markdown", "-smoke", "-out", outDir}, &stdout, &stderr, scriptLookup(), start)
	if code != exitOK {
		t.Fatalf("exit code = %d, stderr = %q", code, stderr.String())
	}
	rep, err := readReportFile(filepath.Join(outDir, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !rep.DirtyBefore || !rep.DirtyAfter {
		t.Fatalf("dirty flags = %t/%t", rep.DirtyBefore, rep.DirtyAfter)
	}
	if !strings.Contains(stdout.String(), "working tree dirty") {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestSuiteRunRejectsChangedHeadAndStatus(t *testing.T) {
	chdirToCheckoutRoot(t)
	cache, modCache := tempCachePair(t)
	cases := []struct {
		name       string
		script     suiteScript
		wantStderr string
	}{
		{
			name:       "changed revision",
			script:     suiteScript{cache: cache, modCache: modCache, revBefore: strings.Repeat("a", 40), revAfter: strings.Repeat("b", 40)},
			wantStderr: "revision changed",
		},
		{
			name:       "changed status",
			script:     suiteScript{cache: cache, modCache: modCache, statusBefore: []byte{}, statusAfter: []byte(" M file.go\x00")},
			wantStderr: "status changed",
		},
		{
			name:       "malformed status",
			script:     suiteScript{cache: cache, modCache: modCache, statusBefore: []byte("?? unterminated")},
			wantStderr: "malformed output",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			outDir := filepath.Join(t.TempDir(), "run")
			start, _ := newSuiteStarter(t, tc.script)
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), []string{"markdown", "-smoke", "-out", outDir}, &stdout, &stderr, scriptLookup(), start)
			if code != exitFailed {
				t.Fatalf("exit code = %d, want %d", code, exitFailed)
			}
			if !strings.Contains(stderr.String(), tc.wantStderr) {
				t.Fatalf("stderr = %q, want %q", stderr.String(), tc.wantStderr)
			}
			if _, err := os.Stat(filepath.Join(outDir, "report.json")); !os.IsNotExist(err) {
				t.Fatalf("report published after failed run: %v", err)
			}
		})
	}
}

func TestSuiteRunRejectsFailedBenchmarkAfterValidOutput(t *testing.T) {
	chdirToCheckoutRoot(t)
	cache, modCache := tempCachePair(t)
	groups := buildChildGroups(markdownCases())
	outDir := filepath.Join(t.TempDir(), "run")
	script := suiteScript{cache: cache, modCache: modCache, failSelector: groups[0].selector}
	start, recorded := newSuiteStarter(t, script)
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"markdown", "-smoke", "-out", outDir}, &stdout, &stderr, scriptLookup(), start)
	if code != exitFailed {
		t.Fatalf("exit code = %d, want %d", code, exitFailed)
	}
	if stdout.Len() != 0 {
		t.Fatalf("result printed after failure: %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "exit code 7") {
		t.Fatalf("stderr = %q", stderr.String())
	}
	if len(recorded.specs) != 4 {
		t.Fatalf("launches = %d, want go env + before snapshots + failed benchmark", len(recorded.specs))
	}
	if _, err := os.Stat(filepath.Join(outDir, "report.json")); !os.IsNotExist(err) {
		t.Fatalf("report published after failure: %v", err)
	}
	rawEntries, err := os.ReadDir(filepath.Join(outDir, "raw"))
	if err != nil {
		t.Fatal(err)
	}
	if len(rawEntries) != 0 {
		t.Fatalf("raw output saved for failed child: %v", rawEntries)
	}
}

func TestSuiteRunRejectsGoEnvFailures(t *testing.T) {
	chdirToCheckoutRoot(t)
	cache, modCache := tempCachePair(t)
	cases := []struct {
		name   string
		script suiteScript
	}{
		{name: "go env exit", script: suiteScript{failGoEnv: true}},
		{name: "version mismatch", script: suiteScript{cache: cache, modCache: modCache, goVersion: "go1.99.0"}},
		{name: "empty output", script: suiteScript{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start, recorded := newSuiteStarter(t, tc.script)
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), []string{"markdown"}, &stdout, &stderr, scriptLookup(), start)
			if code != exitFailed {
				t.Fatalf("exit code = %d, want %d", code, exitFailed)
			}
			if len(recorded.specs) != 1 {
				t.Fatalf("launches = %d, want 1", len(recorded.specs))
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout = %q", stdout.String())
			}
		})
	}
}

func TestSuiteRunRejectsExistingOutputWithoutLaunchingSnapshots(t *testing.T) {
	chdirToCheckoutRoot(t)
	cache, modCache := tempCachePair(t)
	outDir := filepath.Join(t.TempDir(), "existing")
	if err := os.Mkdir(outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := []byte("earlier evidence")
	if err := os.WriteFile(filepath.Join(outDir, "report.json"), marker, 0o600); err != nil {
		t.Fatal(err)
	}
	start, recorded := newSuiteStarter(t, suiteScript{cache: cache, modCache: modCache})
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"markdown", "-out", outDir}, &stdout, &stderr, scriptLookup(), start)
	if code != exitFailed {
		t.Fatalf("exit code = %d, want %d", code, exitFailed)
	}
	if !strings.Contains(stderr.String(), "already exists") {
		t.Fatalf("stderr = %q", stderr.String())
	}
	if len(recorded.specs) != 1 {
		t.Fatalf("launches = %d, want only go env", len(recorded.specs))
	}
	content, err := os.ReadFile(filepath.Join(outDir, "report.json"))
	if err != nil || !bytes.Equal(content, marker) {
		t.Fatalf("existing report was modified: %q %v", content, err)
	}
}

func TestCompareCommandEndToEnd(t *testing.T) {
	chdirToCheckoutRoot(t)
	cache, modCache := tempCachePair(t)
	oldDir := filepath.Join(t.TempDir(), "old")
	newDir := filepath.Join(t.TempDir(), "new")
	oldScript := suiteScript{cache: cache, modCache: modCache, baseValue: 100, adaptiveBase: 2, revBefore: strings.Repeat("a", 40), revAfter: strings.Repeat("a", 40)}
	newScript := suiteScript{cache: cache, modCache: modCache, baseValue: 200, adaptiveBase: 5, revBefore: strings.Repeat("b", 40), revAfter: strings.Repeat("b", 40), statusBefore: []byte(" M file.go\x00"), statusAfter: []byte(" M file.go\x00")}
	for _, item := range []struct {
		dir    string
		script suiteScript
	}{
		{dir: oldDir, script: oldScript},
		{dir: newDir, script: newScript},
	} {
		start, _ := newSuiteStarter(t, item.script)
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"markdown", "-out", item.dir}, &stdout, &stderr, scriptLookup(), start)
		if code != exitOK {
			t.Fatalf("save run exit code = %d, stderr = %q", code, stderr.String())
		}
	}

	start := func(context.Context, managedproc.Spec) (childProcess, error) {
		t.Fatal("compare must not launch children")
		return nil, errors.New("must not launch")
	}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"compare", filepath.Join(oldDir, "report.json"), filepath.Join(newDir, "report.json")}, &stdout, &stderr, scriptLookup(), start)
	if code != exitOK {
		t.Fatalf("compare exit code = %d, stderr = %q", code, stderr.String())
	}
	output := stdout.String()
	for _, want := range []string{
		"Diagnostic comparison: not a release reference.",
		"old revision=" + strings.Repeat("a", 40) + " dirty=false",
		"new revision=" + strings.Repeat("b", 40) + " dirty=true",
		"diag: working tree dirty",
		"BenchmarkRenderMarkdownPlain1MiB [markdown]",
		"ns/op: old median=300 range=[100, 500]; new median=400 range=[200, 600]; diff=+100 ns/op (+33.33%)",
		"diff=+100 B/op (+32.26%)",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("compare output missing %q:\n%s", want, output)
		}
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestCompareCommandRejectsUsageAndInvalidReports(t *testing.T) {
	chdirToCheckoutRoot(t)
	start := func(context.Context, managedproc.Spec) (childProcess, error) {
		t.Fatal("compare must not launch children")
		return nil, errors.New("must not launch")
	}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"compare", "only-one.json"}, &stdout, &stderr, mapLookup(nil), start)
	if code != exitUsage {
		t.Fatalf("compare usage exit code = %d, want %d", code, exitUsage)
	}
	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), []string{"compare", filepath.Join(t.TempDir(), "missing.json"), filepath.Join(t.TempDir(), "missing2.json")}, &stdout, &stderr, mapLookup(nil), start)
	if code != exitFailed {
		t.Fatalf("compare missing report exit code = %d, want %d", code, exitFailed)
	}
	if !strings.Contains(stderr.String(), "report") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestCompareHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"compare", "--help"}, &stdout, &stderr, mapLookup(nil), nil)
	if code != exitOK || !strings.Contains(stdout.String(), "Usage: go tool perf compare") {
		t.Fatalf("compare help code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), []string{"markdown", "--help"}, &stdout, &stderr, mapLookup(nil), nil)
	if code != exitOK || !strings.Contains(stdout.String(), "Usage: go tool perf markdown") {
		t.Fatalf("markdown help code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestReserveOutput(t *testing.T) {
	root := t.TempDir()
	external := filepath.Join(t.TempDir(), "out")
	runner, err := newRunner(t.TempDir(), mapLookup(nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	launches := 0
	runner.start = func(context.Context, managedproc.Spec) (childProcess, error) {
		launches++
		return readyProcess(successExit()), nil
	}
	resolved, err := runner.reserveOutput(context.Background(), root, external, nil)
	if err != nil {
		t.Fatalf("external reserve failed: %v", err)
	}
	if launches != 0 {
		t.Fatalf("external reserve launched %d children", launches)
	}
	if info, err := os.Stat(filepath.Join(resolved, "raw")); err != nil || !info.IsDir() {
		t.Fatalf("raw directory missing: %v", err)
	}

	if _, err := runner.reserveOutput(context.Background(), root, filepath.Join(t.TempDir(), "missing", "out"), nil); err == nil || !strings.Contains(err.Error(), "parent") {
		t.Fatalf("missing parent error = %v", err)
	}
	if _, err := runner.reserveOutput(context.Background(), root, external, nil); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("existing destination error = %v", err)
	}
	if launches != 0 {
		t.Fatalf("failed reserves launched %d children", launches)
	}

	inCheckout := filepath.Join(root, "temp", "out")
	if err := os.Mkdir(filepath.Join(root, "temp"), 0o700); err != nil {
		t.Fatal(err)
	}
	var ignoreArgs []string
	runner.start = func(_ context.Context, spec managedproc.Spec) (childProcess, error) {
		launches++
		ignoreArgs = append([]string(nil), spec.Args...)
		if spec.Path != "git" {
			t.Errorf("unexpected path %s", spec.Path)
		}
		return readyProcess(successExit()), nil
	}
	if _, err := runner.reserveOutput(context.Background(), root, inCheckout, []string{"GIT_NO_LAZY_FETCH=1"}); err != nil {
		t.Fatalf("ignored in-checkout reserve failed: %v", err)
	}
	wantIgnore := []string{"check-ignore", "-q", "--", "temp/out"}
	if !slices.Equal(ignoreArgs, wantIgnore) {
		t.Fatalf("check-ignore args = %q, want %q", ignoreArgs, wantIgnore)
	}
	if info, err := os.Stat(filepath.Join(inCheckout, "raw")); err != nil || !info.IsDir() {
		t.Fatalf("in-checkout raw directory missing: %v", err)
	}

	rejected := filepath.Join(root, "temp", "rejected")
	runner.start = func(context.Context, managedproc.Spec) (childProcess, error) {
		return readyProcess(failureExit(1)), nil
	}
	if _, err := runner.reserveOutput(context.Background(), root, rejected, nil); err == nil || !strings.Contains(err.Error(), "ignored") {
		t.Fatalf("non-ignored in-checkout error = %v", err)
	}
	if _, err := os.Stat(rejected); !os.IsNotExist(err) {
		t.Fatalf("rejected output created: %v", err)
	}
}

func TestReserveDestinationNeverReusesExistingPath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dest")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "report.json")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reserveDestination(dir); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("existing directory error = %v", err)
	}
	content, err := os.ReadFile(marker)
	if err != nil || string(content) != "keep" {
		t.Fatalf("existing destination modified: %q %v", content, err)
	}
	fileDest := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(fileDest, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reserveDestination(fileDest); err == nil {
		t.Fatal("existing regular file was accepted")
	}
	if err := reserveDestination(filepath.Join(t.TempDir(), "missing", "dest")); err == nil {
		t.Fatal("missing parent was accepted")
	}
}

func TestPublishReportFailureNeverPublishesOrOverwrites(t *testing.T) {
	data := []byte("{\"synthetic\":true}\n")

	t.Run("success then refuse overwrite", func(t *testing.T) {
		dir := t.TempDir()
		if err := publishReport(dir, data, nil, defaultReportFileOps()); err != nil {
			t.Fatalf("publish failed: %v", err)
		}
		content, err := os.ReadFile(filepath.Join(dir, "report.json"))
		if err != nil || !bytes.Equal(content, data) {
			t.Fatalf("published content = %q, %v", content, err)
		}
		if err := publishReport(dir, []byte("replacement"), nil, defaultReportFileOps()); err == nil || !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("overwrite error = %v", err)
		}
		content, err = os.ReadFile(filepath.Join(dir, "report.json"))
		if err != nil || !bytes.Equal(content, data) {
			t.Fatalf("published report was overwritten: %q, %v", content, err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 1 || entries[0].Name() != "report.json" {
			t.Fatalf("directory entries = %v, %v", entries, err)
		}
	})

	t.Run("another report appears before publication", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "report.json")
		recheck := func() error {
			return os.WriteFile(target, []byte("earlier evidence"), 0o600)
		}
		if err := publishReport(dir, data, recheck, defaultReportFileOps()); err == nil {
			t.Fatal("published over another report")
		}
		got, err := os.ReadFile(target)
		if err != nil || string(got) != "earlier evidence" {
			t.Fatalf("other report = %q, %v", got, err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 1 {
			t.Fatalf("unexpected temporary files: %v, %v", entries, err)
		}
	})

	t.Run("failed final write", func(t *testing.T) {
		dir := t.TempDir()
		linkCalled := false
		ops := reportFileOps{
			writeTemp: func(string, []byte) (string, error) {
				return "", errors.New("simulated write failure")
			},
			link: func(string, string) error {
				linkCalled = true
				return nil
			},
			remove: os.Remove,
		}
		if err := publishReport(dir, data, nil, ops); err == nil {
			t.Fatal("failed write was accepted")
		}
		if linkCalled {
			t.Fatal("link ran after failed write")
		}
		assertEmptyDir(t, dir)
	})

	t.Run("failed link cleans temporary file", func(t *testing.T) {
		dir := t.TempDir()
		removeCalled := 0
		ops := reportFileOps{
			writeTemp: writeTempReport,
			link: func(string, string) error {
				return errors.New("simulated link failure")
			},
			remove: func(path string) error {
				removeCalled++
				return os.Remove(path)
			},
		}
		if err := publishReport(dir, data, nil, ops); err == nil || !strings.Contains(err.Error(), "publish") {
			t.Fatalf("failed link error = %v", err)
		}
		if removeCalled != 1 {
			t.Fatalf("remove calls = %d, want 1", removeCalled)
		}
		assertEmptyDir(t, dir)
	})

	t.Run("cancelled recheck cleans temporary file", func(t *testing.T) {
		dir := t.TempDir()
		err := publishReport(dir, data, func() error { return context.Canceled }, defaultReportFileOps())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation error = %v", err)
		}
		assertEmptyDir(t, dir)
	})
}

func assertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("directory is not empty: %v", entries)
	}
}

type fixtureOptions struct {
	smoke          bool
	suites         []string
	cases          []benchmarkCase
	revision       string
	dirty          bool
	cpuClass       string
	value          func(c benchmarkCase, unit string, sample int) float64
	iterations     func(c benchmarkCase, sample int) int64
	reverseSamples bool
	shuffleIndices bool
}

func buildFixtureReport(t *testing.T, opts fixtureOptions) report {
	t.Helper()
	if opts.suites == nil {
		opts.suites = []string{"markdown"}
	}
	if opts.cases == nil {
		for _, suite := range opts.suites {
			opts.cases = append(opts.cases, casesForSuite(suite)...)
		}
	}
	if opts.revision == "" {
		opts.revision = strings.Repeat("a", 40)
	}
	if opts.cpuClass == "" {
		opts.cpuClass = "Test CPU"
	}
	sampleTotal := sampleCount(opts.smoke)
	rep := report{
		SchemaVersion:  reportSchemaVersion,
		FixtureVersion: fixtureVersion,
		Suites:         append([]string(nil), opts.suites...),
		Smoke:          opts.smoke,
		RevisionBefore: opts.revision,
		RevisionAfter:  opts.revision,
		DirtyBefore:    opts.dirty,
		DirtyAfter:     opts.dirty,
		Runtime: runtimeInfo{
			GoVersion:   runtime.Version(),
			OS:          runtime.GOOS,
			Arch:        runtime.GOARCH,
			CPUClass:    opts.cpuClass,
			Concurrency: expectedParallelism,
			CGO:         false,
			Tags:        append([]string(nil), benchmarkTags...),
		},
	}
	slices.Sort(rep.Suites)
	for _, c := range opts.cases {
		rc := reportCase{
			Suite:   c.suite,
			Package: c.pkg,
			Leaf:    c.leaf,
			Policy:  c.policy,
			Units:   append([]string(nil), c.units...),
		}
		for sample := 0; sample < sampleTotal; sample++ {
			iterations := int64(2 + sample)
			if opts.iterations != nil {
				iterations = opts.iterations(c, sample)
			} else if opts.smoke {
				iterations = 1
			} else if c.policy == fixedPolicy {
				iterations = fixedIterations
			}
			entry := reportSample{Index: sample, Iterations: iterations}
			for _, unit := range c.units {
				value := float64(100 + sample)
				if opts.value != nil {
					value = opts.value(c, unit, sample)
				}
				entry.Metrics = append(entry.Metrics, reportMetric{Unit: unit, Value: &value})
			}
			rc.Samples = append(rc.Samples, entry)
		}
		if opts.reverseSamples && len(rc.Samples) > 1 {
			slices.Reverse(rc.Samples)
		}
		if opts.shuffleIndices && len(rc.Samples) > 1 {
			for index := range rc.Samples {
				rc.Samples[index].Index = (index + 2) % len(rc.Samples)
			}
		}
		rep.Cases = append(rep.Cases, rc)
	}
	return rep
}

func TestValidateReportRejectsInvalidInventories(t *testing.T) {
	cases := []struct {
		name     string
		mutate   func(*report)
		sentinel error
		substr   string
	}{
		{name: "unknown schema", mutate: func(r *report) { r.SchemaVersion = 99 }, substr: "unknown report schema"},
		{name: "fixture mismatch", mutate: func(r *report) { r.FixtureVersion = fixtureVersion + 1 }, sentinel: errIncompatibleReport},
		{name: "no suites", mutate: func(r *report) { r.Suites = nil }, sentinel: errReportInventory},
		{name: "unknown suite", mutate: func(r *report) { r.Suites = append(r.Suites, "bogus") }, sentinel: errReportInventory},
		{name: "duplicate suite", mutate: func(r *report) { r.Suites = append(r.Suites, r.Suites[0]) }, sentinel: errReportInventory},
		{name: "missing nested leaf", mutate: func(r *report) {
			filtered := r.Cases[:0]
			for _, c := range r.Cases {
				if !strings.HasSuffix(c.Leaf, "/1000") {
					filtered = append(filtered, c)
				}
			}
			r.Cases = filtered
		}, sentinel: errReportInventory},
		{name: "duplicate case", mutate: func(r *report) { r.Cases = append(r.Cases, r.Cases[0]) }, sentinel: errReportInventory},
		{name: "duplicate sample position", mutate: func(r *report) {
			r.Cases[0].Samples[1].Index = r.Cases[0].Samples[0].Index
		}, sentinel: errReportInventory},
		{name: "sample position out of range", mutate: func(r *report) {
			r.Cases[0].Samples[0].Index = len(r.Cases[0].Samples)
		}, sentinel: errReportInventory},
		{name: "wrong sample count", mutate: func(r *report) {
			r.Cases[0].Samples = r.Cases[0].Samples[:len(r.Cases[0].Samples)-1]
		}, sentinel: errReportInventory},
		{name: "wrong policy", mutate: func(r *report) { r.Cases[0].Policy = fixedPolicy }, sentinel: errReportInventory},
		{name: "inconsistent units", mutate: func(r *report) {
			r.Cases[0].Samples[0].Metrics = r.Cases[0].Samples[0].Metrics[:len(r.Cases[0].Samples[0].Metrics)-1]
		}, sentinel: errReportInventory},
		{name: "duplicate metric unit", mutate: func(r *report) {
			r.Cases[0].Samples[0].Metrics[1].Unit = r.Cases[0].Samples[0].Metrics[0].Unit
		}, sentinel: errReportInventory},
		{name: "negative metric", mutate: func(r *report) {
			*r.Cases[0].Samples[0].Metrics[0].Value = -1
		}, sentinel: errReportInventory},
		{name: "NaN metric", mutate: func(r *report) {
			*r.Cases[0].Samples[0].Metrics[0].Value = math.NaN()
		}, sentinel: errReportInventory},
		{name: "zero iterations", mutate: func(r *report) { r.Cases[0].Samples[0].Iterations = 0 }, sentinel: errReportInventory},
		{name: "changed head", mutate: func(r *report) { r.RevisionAfter = strings.Repeat("b", 40) }, substr: "revision changed"},
		{name: "invalid revision", mutate: func(r *report) { r.RevisionBefore = "not-a-revision" }, substr: "invalid revision"},
		{name: "dirty status changed", mutate: func(r *report) { r.DirtyAfter = !r.DirtyBefore }, substr: "status changed"},
		{name: "runtime incomplete", mutate: func(r *report) { r.Runtime.GoVersion = "" }, sentinel: errReportInventory},
		{name: "zero concurrency", mutate: func(r *report) { r.Runtime.Concurrency = 0 }, sentinel: errReportInventory},
		{name: "duplicate tags", mutate: func(r *report) { r.Runtime.Tags = []string{"localperf", "localperf"} }, sentinel: errReportInventory},
		{name: "unexpected case", mutate: func(r *report) { r.Cases[0].Leaf = "BenchmarkOther" }, sentinel: errReportInventory},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep := buildFixtureReport(t, fixtureOptions{})
			if err := validateReport(&rep); err != nil {
				t.Fatalf("valid fixture rejected: %v", err)
			}
			tc.mutate(&rep)
			err := validateReport(&rep)
			if err == nil {
				t.Fatal("invalid report accepted")
			}
			if tc.sentinel != nil && !errors.Is(err, tc.sentinel) {
				t.Fatalf("error = %v, want %v", err, tc.sentinel)
			}
			if tc.substr != "" && !strings.Contains(err.Error(), tc.substr) {
				t.Fatalf("error = %v, want substring %q", err, tc.substr)
			}
		})
	}
}

func TestValidateReportFixedIterationCounts(t *testing.T) {
	synthetic := []benchmarkCase{
		benchmarkCaseRecord("synthetic", modulePath+"/internal/example", "BenchmarkFixed", fixedPolicy),
	}
	rep := buildFixtureReport(t, fixtureOptions{suites: []string{"synthetic"}, cases: synthetic})
	if err := validateReportInventory(&rep, synthetic); err != nil {
		t.Fatalf("valid fixed fixture rejected: %v", err)
	}
	bad := buildFixtureReport(t, fixtureOptions{suites: []string{"synthetic"}, cases: synthetic, iterations: func(benchmarkCase, int) int64 {
		return fixedIterations - 1
	}})
	if err := validateReportInventory(&bad, synthetic); err == nil {
		t.Fatal("wrong fixed iteration count accepted")
	}
	smoke := buildFixtureReport(t, fixtureOptions{smoke: true, suites: []string{"synthetic"}, cases: synthetic})
	if err := validateReportInventory(&smoke, synthetic); err != nil {
		t.Fatalf("valid smoke fixed fixture rejected: %v", err)
	}
	badSmoke := buildFixtureReport(t, fixtureOptions{smoke: true, suites: []string{"synthetic"}, cases: synthetic, iterations: func(benchmarkCase, int) int64 {
		return fixedIterations
	}})
	if err := validateReportInventory(&badSmoke, synthetic); err == nil {
		t.Fatal("wrong smoke fixed iteration count accepted")
	}
}

func TestSmokeRequiresOneIterationForAdaptiveCases(t *testing.T) {
	rep := buildFixtureReport(t, fixtureOptions{smoke: true, suites: []string{"markdown"}})
	rep.Cases[0].Samples[0].Iterations = fixedIterations
	if err := validateReport(&rep); !errors.Is(err, errReportInventory) {
		t.Fatalf("adaptive smoke sample with multiple iterations: %v", err)
	}
}

func TestDecodeReportRequiresExplicitMetricValue(t *testing.T) {
	rep := buildFixtureReport(t, fixtureOptions{smoke: true})
	*rep.Cases[0].Samples[0].Metrics[0].Value = 0
	data, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeReport(data); err != nil {
		t.Fatalf("explicit zero rejected: %v", err)
	}
	for _, replacement := range []string{``, `,"value":null`} {
		bad := bytes.Replace(data, []byte(`,"value":0`), []byte(replacement), 1)
		if _, err := decodeReport(bad); !errors.Is(err, errReportInventory) {
			t.Fatalf("metric with %q instead of explicit zero: %v", replacement, err)
		}
	}
}

func TestDecodeReportRejectsMalformedInputs(t *testing.T) {
	rep := buildFixtureReport(t, fixtureOptions{})
	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeReport(append(data, '\n')); err != nil {
		t.Fatalf("valid report rejected: %v", err)
	}
	if _, err := decodeReport(append(append([]byte(nil), data...), []byte(" {}")...)); err == nil || !strings.Contains(err.Error(), "trailing") {
		t.Fatalf("trailing data error = %v", err)
	}
	if _, err := decodeReport([]byte("{")); err == nil {
		t.Fatal("malformed JSON accepted")
	}
	var generic map[string]any
	if err := json.Unmarshal(data, &generic); err != nil {
		t.Fatal(err)
	}
	generic["unexpected_field"] = 1
	withUnknown, err := json.Marshal(generic)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeReport(withUnknown); err == nil {
		t.Fatal("unknown field accepted")
	}
	delete(generic, "unexpected_field")
	generic["schema_version"] = 99
	wrongSchema, err := json.Marshal(generic)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeReport(wrongSchema); err == nil || !strings.Contains(err.Error(), "schema") {
		t.Fatalf("unknown schema error = %v", err)
	}
}

func TestReadReportFileRejectsOversizeInput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "huge.json")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(bytes.Repeat([]byte(" "), maxReportBytes+1)); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := readReportFile(path); err == nil || !strings.Contains(err.Error(), "4 MiB") {
		t.Fatalf("oversize report error = %v", err)
	}
}

func TestCompareReportsIncompatibleSettings(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(oldReport, newReport *report)
	}{
		{name: "go version", mutate: func(_, n *report) { n.Runtime.GoVersion = "go1.28.0" }},
		{name: "os", mutate: func(_, n *report) { n.Runtime.OS = "plan9" }},
		{name: "arch", mutate: func(_, n *report) { n.Runtime.Arch = "mips" }},
		{name: "concurrency", mutate: func(_, n *report) { n.Runtime.Concurrency = 2 }},
		{name: "cgo", mutate: func(_, n *report) { n.Runtime.CGO = true }},
		{name: "tags", mutate: func(_, n *report) { n.Runtime.Tags = []string{"other"} }},
		{name: "cpu class", mutate: func(_, n *report) { n.Runtime.CPUClass = "Other CPU" }},
		{name: "smoke mode", mutate: func(_, n *report) { n.Smoke = true }},
		{name: "suites", mutate: func(_, n *report) { n.Suites = append(n.Suites, "other") }},
		{name: "case inventory", mutate: func(_, n *report) { n.Cases = n.Cases[:len(n.Cases)-1] }},
		{name: "policy", mutate: func(_, n *report) { n.Cases[0].Policy = fixedPolicy }},
		{name: "units", mutate: func(_, n *report) { n.Cases[0].Units = append(n.Cases[0].Units, "extra/op") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			oldReport := buildFixtureReport(t, fixtureOptions{})
			newReport := buildFixtureReport(t, fixtureOptions{})
			tc.mutate(&oldReport, &newReport)
			var out bytes.Buffer
			err := compareReports(oldReport, newReport, &out)
			if !errors.Is(err, errIncompatibleReport) {
				t.Fatalf("error = %v, want incompatible settings", err)
			}
			if out.Len() != 0 {
				t.Fatalf("output written before compatibility failure: %q", out.String())
			}
		})
	}
}

func TestCompareReportsFlagsUnavailableCPUClass(t *testing.T) {
	oldReport := buildFixtureReport(t, fixtureOptions{})
	newReport := buildFixtureReport(t, fixtureOptions{})
	newReport.Runtime.CPUClass = ""
	var out bytes.Buffer
	if err := compareReports(oldReport, newReport, &out); err != nil {
		t.Fatalf("comparison failed: %v", err)
	}
	if !strings.Contains(out.String(), "CPU class unavailable") {
		t.Fatalf("output missing CPU note:\n%s", out.String())
	}
}

func TestCompareReportsZeroBaselineShowsUnitsAndNotApplicable(t *testing.T) {
	oldReport := buildFixtureReport(t, fixtureOptions{value: func(_ benchmarkCase, unit string, _ int) float64 {
		if unit == "B/op" {
			return 0
		}
		return 10
	}})
	newReport := buildFixtureReport(t, fixtureOptions{value: func(_ benchmarkCase, unit string, _ int) float64 {
		if unit == "B/op" {
			return 5
		}
		return 10
	}})
	var out bytes.Buffer
	if err := compareReports(oldReport, newReport, &out); err != nil {
		t.Fatalf("comparison failed: %v", err)
	}
	if !strings.Contains(out.String(), "B/op: old median=0 range=[0, 0]; new median=5 range=[5, 5]; diff=+5 B/op (n/a)") {
		t.Fatalf("zero baseline output:\n%s", out.String())
	}
}

func TestSummarizeMetricUnorderedAndEqualValues(t *testing.T) {
	metrics := func(values ...float64) []reportSample {
		var samples []reportSample
		for index, value := range values {
			samples = append(samples, reportSample{
				Index:   index,
				Metrics: []reportMetric{{Unit: "ns/op", Value: &value}},
			})
		}
		return samples
	}
	cases := []struct {
		name             string
		values           []float64
		median, min, max float64
	}{
		{name: "unordered odd", values: []float64{30, 10, 20, 20, 10}, median: 20, min: 10, max: 30},
		{name: "unordered even", values: []float64{4, 1, 3, 2}, median: 2.5, min: 1, max: 4},
		{name: "equal values", values: []float64{7, 7, 7, 7, 7}, median: 7, min: 7, max: 7},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			summary, ok := summarizeMetric(metrics(tc.values...), "ns/op")
			if !ok {
				t.Fatal("missing metric")
			}
			if summary.median != tc.median || summary.min != tc.min || summary.max != tc.max {
				t.Fatalf("summary = %+v, want median=%v range=[%v,%v]", summary, tc.median, tc.min, tc.max)
			}
		})
	}
}

func TestCompareReportsUnorderedAndEqualSamples(t *testing.T) {
	oldValues := []float64{30, 10, 20, 20, 10}
	oldReport := buildFixtureReport(t, fixtureOptions{
		reverseSamples: true,
		value: func(_ benchmarkCase, unit string, sample int) float64 {
			if unit == "ns/op" {
				return oldValues[sample]
			}
			return 20
		},
	})
	newReport := buildFixtureReport(t, fixtureOptions{
		reverseSamples: true,
		value: func(benchmarkCase, string, int) float64 {
			return 20
		},
	})
	var out bytes.Buffer
	if err := compareReports(oldReport, newReport, &out); err != nil {
		t.Fatalf("comparison failed: %v", err)
	}
	for _, want := range []string{
		"ns/op: old median=20 range=[10, 30]; new median=20 range=[20, 20]; diff=0 ns/op (0.00%)",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("output missing %q:\n%s", want, out.String())
		}
	}
}

func TestValidateReportAcceptsShuffledIndicesAndUnorderedSamples(t *testing.T) {
	rep := buildFixtureReport(t, fixtureOptions{shuffleIndices: true, reverseSamples: true})
	if err := validateReport(&rep); err != nil {
		t.Fatalf("unordered valid report rejected: %v", err)
	}
}
