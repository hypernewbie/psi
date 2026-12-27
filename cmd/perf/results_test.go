package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/managedproc"
)

func mapLookup(values map[string]string) envLookup {
	return func(name string) (string, bool) {
		value, ok := values[name]
		return value, ok
	}
}

type fakeProcess struct {
	exit          managedproc.Exit
	release       chan struct{}
	releaseOnce   sync.Once
	terminateHook func()
	retireErr     error
	waits         atomic.Int32
	terminates    atomic.Int32
	retires       atomic.Int32
}

func readyProcess(exit managedproc.Exit) *fakeProcess {
	proc := &fakeProcess{exit: exit, release: make(chan struct{})}
	proc.releaseOnce.Do(func() { close(proc.release) })
	return proc
}

func blockedProcess(exit managedproc.Exit) *fakeProcess {
	return &fakeProcess{exit: exit, release: make(chan struct{})}
}

func (p *fakeProcess) Terminate() error {
	p.terminates.Add(1)
	if p.terminateHook != nil {
		p.terminateHook()
	}
	p.releaseOnce.Do(func() { close(p.release) })
	return nil
}

func (p *fakeProcess) Wait() managedproc.Exit {
	p.waits.Add(1)
	<-p.release
	return p.exit
}

func (p *fakeProcess) Retire() error {
	p.retires.Add(1)
	return p.retireErr
}

func successExit() managedproc.Exit {
	return managedproc.Exit{Exited: true, Code: 0}
}

func failureExit(code int) managedproc.Exit {
	return managedproc.Exit{Exited: true, Code: code, Err: errors.New("exit status failure")}
}

func writeSpecOutput(t *testing.T, spec managedproc.Spec, text string) {
	t.Helper()
	writer, ok := spec.Stdout.(io.Writer)
	if !ok || writer == nil {
		t.Fatal("starter did not receive a stdout writer")
	}
	if _, err := io.WriteString(writer, text); err != nil {
		t.Fatalf("cannot write scripted output: %v", err)
	}
}

func envValues(env []string, name string) []string {
	var values []string
	for _, entry := range env {
		key, value, found := strings.Cut(entry, "=")
		if found && strings.EqualFold(key, name) {
			values = append(values, value)
		}
	}
	return values
}

func assertEnvExact(t *testing.T, env []string, name, want string) {
	t.Helper()
	values := envValues(env, name)
	if len(values) != 1 || values[0] != want {
		t.Fatalf("%s = %q, want [%q]", name, values, want)
	}
}

func assertNoEnvValue(t *testing.T, env []string, forbidden string) {
	t.Helper()
	for _, entry := range env {
		if strings.Contains(entry, forbidden) {
			t.Fatalf("environment leaks a forbidden value")
		}
	}
}

func assertNoEnvName(t *testing.T, env []string, name string) {
	t.Helper()
	if values := envValues(env, name); len(values) != 0 {
		t.Fatalf("environment contains forbidden variable %s", name)
	}
}

const parseLeaf = "BenchmarkRenderMarkdownPlain1MiB"
const parseRow = "BenchmarkRenderMarkdownPlain1MiB-1 \t 1 \t 123456 ns/op \t 84.90 MB/s \t 100 B/op \t 2 allocs/op"

func markdownParseExpectation(samples int) outputExpectation {
	return outputExpectation{
		goos:   runtime.GOOS,
		goarch: runtime.GOARCH,
		pkg:    modulePath + "/internal/terminal",
		cpu:    expectedParallelism,
		cases: []caseExpectation{{
			leaf:    parseLeaf,
			units:   []string{"ns/op", "B/op", "allocs/op", "MB/s"},
			samples: samples,
		}},
	}
}

func sampleOutput(rows ...string) []byte {
	lines := []string{
		"goos: " + runtime.GOOS,
		"goarch: " + runtime.GOARCH,
		"pkg: " + modulePath + "/internal/terminal",
		"cpu: Test CPU",
	}
	lines = append(lines, rows...)
	lines = append(lines, "PASS", "ok  \t"+modulePath+"/internal/terminal\t0.250s")
	return []byte(strings.Join(lines, "\n") + "\n")
}

func TestParseBenchmarkOutputAcceptsMetricsAndThroughput(t *testing.T) {
	parsed, err := parseBenchmarkOutput(sampleOutput(parseRow), markdownParseExpectation(1))
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if parsed.cpuClass != "Test CPU" {
		t.Fatalf("cpu class = %q", parsed.cpuClass)
	}
	if len(parsed.rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(parsed.rows))
	}
	row := parsed.rows[0]
	if row.leaf != parseLeaf || row.cpu != 1 || row.iterations != 1 {
		t.Fatalf("row identity = %+v", row)
	}
	units := map[string]float64{}
	for _, m := range row.metrics {
		units[m.unit] = m.value
	}
	if units["ns/op"] != 123456 || units["MB/s"] != 84.9 || units["B/op"] != 100 || units["allocs/op"] != 2 {
		t.Fatalf("metrics = %+v", row.metrics)
	}
}

func TestParseBenchmarkOutputAcceptsMissingCPUSuffix(t *testing.T) {
	row := "BenchmarkRenderMarkdownPlain1MiB 1 123456 ns/op 84.9 MB/s 100 B/op 2 allocs/op"
	parsed, err := parseBenchmarkOutput(sampleOutput(row), markdownParseExpectation(1))
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if parsed.rows[0].cpu != 1 {
		t.Fatalf("cpu = %d, want 1", parsed.rows[0].cpu)
	}
}

func TestParseBenchmarkOutputAcceptsMultipleSamplesInOrder(t *testing.T) {
	first := "BenchmarkRenderMarkdownPlain1MiB-1 1 100 ns/op 10 MB/s 10 B/op 1 allocs/op"
	second := "BenchmarkRenderMarkdownPlain1MiB-1 2 200 ns/op 20 MB/s 20 B/op 2 allocs/op"
	parsed, err := parseBenchmarkOutput(sampleOutput(first, second), markdownParseExpectation(2))
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if len(parsed.rows) != 2 || parsed.rows[0].iterations != 1 || parsed.rows[1].iterations != 2 {
		t.Fatalf("rows = %+v", parsed.rows)
	}
}

func TestParseBenchmarkOutputRejectsInvalidRows(t *testing.T) {
	cases := []struct {
		name string
		out  []byte
		want error
	}{
		{name: "empty successful selection", out: sampleOutput(), want: errMissingRow},
		{name: "malformed pair", out: sampleOutput("BenchmarkRenderMarkdownPlain1MiB-1 1 123 ns/op 100"), want: errMalformedMetricPair},
		{name: "duplicate unit", out: sampleOutput("BenchmarkRenderMarkdownPlain1MiB-1 1 1 ns/op 2 ns/op 3 B/op 4 allocs/op 5 MB/s"), want: errDuplicateMetricUnit},
		{name: "duplicate MB/s", out: sampleOutput("BenchmarkRenderMarkdownPlain1MiB-1 1 1 ns/op 2 MB/s 3 MB/s 4 B/op 5 allocs/op"), want: errDuplicateMetricUnit},
		{name: "negative metric", out: sampleOutput("BenchmarkRenderMarkdownPlain1MiB-1 1 -1 ns/op 3 B/op 4 allocs/op 5 MB/s"), want: errInvalidMetricValue},
		{name: "negative zero metric", out: sampleOutput("BenchmarkRenderMarkdownPlain1MiB-1 1 -0 ns/op 3 B/op 4 allocs/op 5 MB/s"), want: errInvalidMetricValue},
		{name: "NaN metric", out: sampleOutput("BenchmarkRenderMarkdownPlain1MiB-1 1 NaN ns/op 3 B/op 4 allocs/op 5 MB/s"), want: errInvalidMetricValue},
		{name: "infinite metric", out: sampleOutput("BenchmarkRenderMarkdownPlain1MiB-1 1 +Inf ns/op 3 B/op 4 allocs/op 5 MB/s"), want: errInvalidMetricValue},
		{name: "unknown unit", out: sampleOutput("BenchmarkRenderMarkdownPlain1MiB-1 1 1 ns/op 2 µs/op 3 B/op 4 allocs/op 5 MB/s"), want: errUnexpectedUnit},
		{name: "missing required unit", out: sampleOutput("BenchmarkRenderMarkdownPlain1MiB-1 1 1 ns/op 3 B/op 5 MB/s"), want: errMissingRequiredUnit},
		{name: "missing optional unit", out: sampleOutput("BenchmarkRenderMarkdownPlain1MiB-1 1 1 ns/op 3 B/op 4 allocs/op"), want: errMissingRequiredUnit},
		{name: "zero iterations", out: sampleOutput("BenchmarkRenderMarkdownPlain1MiB-1 0 1 ns/op 3 B/op 4 allocs/op 5 MB/s"), want: errInvalidIterations},
		{name: "negative iterations", out: sampleOutput("BenchmarkRenderMarkdownPlain1MiB-1 -1 1 ns/op 3 B/op 4 allocs/op 5 MB/s"), want: errInvalidIterations},
		{name: "fractional iterations", out: sampleOutput("BenchmarkRenderMarkdownPlain1MiB-1 1.5 1 ns/op 3 B/op 4 allocs/op 5 MB/s"), want: errInvalidIterations},
		{name: "unexpected case", out: sampleOutput("BenchmarkOther-1 1 1 ns/op 3 B/op 4 allocs/op 5 MB/s"), want: errUnexpectedCase},
		{name: "duplicate row", out: sampleOutput(parseRow, parseRow), want: errExtraRow},
		{name: "wrong parallelism", out: sampleOutput("BenchmarkRenderMarkdownPlain1MiB-2 1 1 ns/op 3 B/op 4 allocs/op 5 MB/s"), want: errUnexpectedParallelism},
		{name: "nonnumeric suffix", out: sampleOutput("BenchmarkRenderMarkdownPlain1MiB-x 1 1 ns/op 3 B/op 4 allocs/op 5 MB/s"), want: errUnexpectedCase},
		{name: "zero cpu suffix", out: sampleOutput("BenchmarkRenderMarkdownPlain1MiB-0 1 1 ns/op 3 B/op 4 allocs/op 5 MB/s"), want: errInvalidBenchmarkName},
		{name: "failure footer", out: sampleOutput(parseRow, "FAIL"), want: errSelectionFailed},
		{
			name: "valid row then malformed row",
			out:  sampleOutput(parseRow, "BenchmarkRenderMarkdownPlain1MiB-1 1 2 ns/op 3 B/op 4 allocs/op extra"),
			want: errMalformedMetricPair,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := parseBenchmarkOutput(tc.out, markdownParseExpectation(1))
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			if parsed.rows != nil {
				t.Fatalf("rows returned on failure: %+v", parsed.rows)
			}
		})
	}
}

func TestParseBenchmarkOutputRejectsHeaders(t *testing.T) {
	cases := []struct {
		name string
		out  string
		want error
	}{
		{
			name: "missing header",
			out:  "goos: " + runtime.GOOS + "\ngoarch: " + runtime.GOARCH + "\n" + parseRow + "\n",
			want: errMissingHeader,
		},
		{
			name: "duplicate header",
			out: "goos: " + runtime.GOOS + "\ngoarch: " + runtime.GOARCH + "\npkg: " + modulePath + "/internal/terminal" +
				"\npkg: " + modulePath + "/internal/terminal\n" + parseRow + "\n",
			want: errDuplicateHeader,
		},
		{
			name: "wrong os",
			out:  "goos: plan9\ngoarch: " + runtime.GOARCH + "\npkg: " + modulePath + "/internal/terminal\n" + parseRow + "\n",
			want: errHeaderMismatch,
		},
		{
			name: "wrong arch",
			out:  "goos: " + runtime.GOOS + "\ngoarch: plan9\npkg: " + modulePath + "/internal/terminal\n" + parseRow + "\n",
			want: errHeaderMismatch,
		},
		{
			name: "wrong package",
			out:  "goos: " + runtime.GOOS + "\ngoarch: " + runtime.GOARCH + "\npkg: example.test/other\n" + parseRow + "\n",
			want: errHeaderMismatch,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseBenchmarkOutput([]byte(tc.out), markdownParseExpectation(1)); !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
	t.Run("malformed cpu header", func(t *testing.T) {
		out := "goos: " + runtime.GOOS + "\ngoarch: " + runtime.GOARCH + "\npkg: " + modulePath + "/internal/terminal" +
			"\ncpu:\n" + parseRow + "\n"
		if _, err := parseBenchmarkOutput([]byte(out), markdownParseExpectation(1)); err == nil || !strings.Contains(err.Error(), "cpu header") {
			t.Fatalf("error = %v, want cpu header failure", err)
		}
	})
}

func TestRunRejectsUnknownInputWithoutLaunch(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{name: "unknown command", args: []string{"bogus"}},
		{name: "markdown extra operand", args: []string{"markdown", "extra"}},
		{name: "markdown unknown option", args: []string{"markdown", "-unknown"}},
		{name: "markdown missing flag value", args: []string{"markdown", "-out"}},
		{name: "markdown empty out", args: []string{"markdown", "-out="}},
		{name: "markdown extra flag operand", args: []string{"markdown", "-smoke", "extra"}},
		{name: "markdown assets option", args: []string{"markdown", "-assets", "dir"}},
		{name: "top-level unknown option", args: []string{"-unknown"}},
		{name: "top-level missing out", args: []string{"-out"}},
		{name: "smoke cannot supply output", args: []string{"-out", "-smoke"}},
		{name: "suite option cannot supply output", args: []string{"markdown", "-out", "--smoke=true"}},
		{name: "separator cannot supply output", args: []string{"-out", "--"}},
		{name: "help cannot supply assets", args: []string{"size", "-assets", "--help"}},
		{name: "case cannot supply profile output", args: []string{"profile", "submit", "-case", "BenchmarkPerfSubmit", "-out", "-case"}},
		{name: "top-level empty out", args: []string{"-out="}},
		{name: "top-level assets without out", args: []string{"-assets", "dir"}},
		{name: "top-level empty assets", args: []string{"-assets=", "-out", "out"}},
		{name: "top-level smoke with assets", args: []string{"-smoke", "-assets", "dir", "-out", "out"}},
		{name: "top-level assets with operand", args: []string{"-assets", "dir", "-out", "out", "markdown"}},
		{name: "size missing assets", args: []string{"size"}},
		{name: "size empty assets", args: []string{"size", "-assets="}},
		{name: "size extra operand", args: []string{"size", "-assets", "dir", "extra"}},
		{name: "size unknown option", args: []string{"size", "-unknown"}},
		{name: "compare missing path", args: []string{"compare", "one"}},
		{name: "compare extra path", args: []string{"compare", "one", "two", "three"}},
		{name: "compare unknown option", args: []string{"compare", "-x", "one", "two"}},
		{name: "help with operand", args: []string{"--help", "markdown"}},
		{name: "short help with operand", args: []string{"-h", "markdown"}},
		{name: "help command with operand", args: []string{"help", "markdown"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var launches atomic.Int32
			start := func(context.Context, managedproc.Spec) (childProcess, error) {
				launches.Add(1)
				return nil, errors.New("must not launch")
			}
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), tc.args, &stdout, &stderr, mapLookup(nil), start)
			if code != exitUsage {
				t.Fatalf("exit code = %d, want %d (stderr=%q)", code, exitUsage, stderr.String())
			}
			if launches.Load() != 0 {
				t.Fatalf("launches = %d, want 0", launches.Load())
			}
			if stdout.Len() != 0 {
				t.Fatalf("unexpected stdout: %q", stdout.String())
			}
		})
	}
}

func TestSuiteInlineValueCanNameAFlag(t *testing.T) {
	options, help, err := parseSuiteOptions("markdown", []string{"-out=-smoke"})
	if err != nil || help || options.smoke || options.out != "-smoke" {
		t.Fatalf("options = %+v, help = %t, error = %v", options, help, err)
	}
}

func TestRunHelp(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"-h"}, {"help"}, {"markdown", "-h"}, {"profile", "provider", "--help"}} {
		var launches atomic.Int32
		start := func(context.Context, managedproc.Spec) (childProcess, error) {
			launches.Add(1)
			return nil, errors.New("must not launch")
		}
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), args, &stdout, &stderr, mapLookup(nil), start)
		if code != exitOK {
			t.Fatalf("%v exit code = %d, want %d", args, code, exitOK)
		}
		if !strings.Contains(stdout.String(), "Usage: go tool perf") {
			t.Fatalf("%v usage missing: %q", args, stdout.String())
		}
		if stderr.Len() != 0 || launches.Load() != 0 {
			t.Fatalf("%v stderr=%q launches=%d", args, stderr.String(), launches.Load())
		}
	}
}

func TestRunRefusesCIWithoutLaunch(t *testing.T) {
	envs := []map[string]string{
		{"CI": "1"},
		{"CI": "true"},
		{"CI": "TRUE"},
		{"GITHUB_ACTIONS": "1"},
		{"GITHUB_ACTIONS": "TrUe"},
		{"CI": "0", "GITHUB_ACTIONS": "true"},
	}
	for _, env := range envs {
		var launches atomic.Int32
		start := func(context.Context, managedproc.Spec) (childProcess, error) {
			launches.Add(1)
			return nil, errors.New("must not launch")
		}
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"markdown"}, &stdout, &stderr, mapLookup(env), start)
		if code != exitFailed {
			t.Fatalf("env %v exit code = %d, want %d", env, code, exitFailed)
		}
		if launches.Load() != 0 {
			t.Fatalf("env %v launches = %d, want 0", env, launches.Load())
		}
		if stdout.Len() != 0 || !strings.Contains(stderr.String(), "disabled") {
			t.Fatalf("env %v stdout=%q stderr=%q", env, stdout.String(), stderr.String())
		}
	}
}

func TestRunChildCancelAfterLaunchTerminatesAndRetiresOnce(t *testing.T) {
	runner, err := newRunner(t.TempDir(), mapLookup(nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	proc := blockedProcess(successExit())
	launched := make(chan struct{})
	runner.start = func(context.Context, managedproc.Spec) (childProcess, error) {
		close(launched)
		return proc, nil
	}
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		out childOutput
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := runner.runChild(parent, childSpec{step: "test child", path: "go", dir: runner.scratch})
		done <- result{out: out, err: err}
	}()
	<-launched
	cancel()
	got := <-done
	if !errors.Is(got.err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", got.err)
	}
	if got.out.stdout != nil || got.out.stderr != nil {
		t.Fatalf("output returned on cancellation: %+v", got.out)
	}
	if proc.waits.Load() != 1 || proc.terminates.Load() != 1 || proc.retires.Load() != 1 {
		t.Fatalf("waits=%d terminates=%d retires=%d", proc.waits.Load(), proc.terminates.Load(), proc.retires.Load())
	}
}

func TestRunChildExpiredDeadlineTerminatesAndRetiresOnce(t *testing.T) {
	runner, err := newRunner(t.TempDir(), mapLookup(nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	proc := blockedProcess(successExit())
	launches := 0
	runner.start = func(context.Context, managedproc.Spec) (childProcess, error) {
		launches++
		return proc, nil
	}
	parent, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel()
	out, err := runner.runChild(parent, childSpec{step: "test child", path: "go", dir: runner.scratch})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want context.DeadlineExceeded", err)
	}
	if out.stdout != nil || out.stderr != nil {
		t.Fatalf("output returned on deadline: %+v", out)
	}
	if proc.waits.Load() != 1 || proc.terminates.Load() != 1 || proc.retires.Load() != 1 {
		t.Fatalf("waits=%d terminates=%d retires=%d", proc.waits.Load(), proc.terminates.Load(), proc.retires.Load())
	}
	if launches != 1 {
		t.Fatalf("launches = %d, want 1", launches)
	}
}

type gatedProcess struct {
	*fakeProcess
	waitEntered chan struct{}
	returnGate  chan struct{}
}

func (p *gatedProcess) Wait() managedproc.Exit {
	p.waits.Add(1)
	close(p.waitEntered)
	<-p.returnGate
	return p.exit
}

func TestRunChildLateSuccessfulExitCannotOverrideCancellation(t *testing.T) {
	runner, err := newRunner(t.TempDir(), mapLookup(nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	proc := blockedProcess(successExit())
	waitEntered := make(chan struct{})
	returnGate := make(chan struct{})
	runner.start = func(context.Context, managedproc.Spec) (childProcess, error) {
		return &gatedProcess{fakeProcess: proc, waitEntered: waitEntered, returnGate: returnGate}, nil
	}
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := runner.runChild(parent, childSpec{step: "test child", path: "go", dir: runner.scratch})
		done <- err
	}()
	<-waitEntered
	cancel()
	close(returnGate)
	err = <-done
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if proc.waits.Load() != 1 || proc.retires.Load() != 1 {
		t.Fatalf("waits=%d retires=%d", proc.waits.Load(), proc.retires.Load())
	}
}

func TestRunChildRejectsLaunchFailureWithoutFallback(t *testing.T) {
	runner, err := newRunner(t.TempDir(), mapLookup(nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	launches := 0
	runner.start = func(context.Context, managedproc.Spec) (childProcess, error) {
		launches++
		return nil, errors.Join(managedproc.ErrLaunch, errors.New("simulated"))
	}
	_, err = runner.runChild(context.Background(), childSpec{step: "test child", path: "go", dir: runner.scratch})
	if err == nil || !strings.Contains(err.Error(), "process launch failed") {
		t.Fatalf("error = %v", err)
	}
	if launches != 1 {
		t.Fatalf("launches = %d, want 1", launches)
	}
}

func TestRunChildRequiresCleanProcessAndOutputSettlement(t *testing.T) {
	cases := []struct {
		name string
		exit managedproc.Exit
		proc func() *fakeProcess
		want string
	}{
		{
			name: "wait error",
			exit: failureExit(3),
			want: "exit code 3",
		},
		{
			name: "missing exit status",
			exit: managedproc.Exit{},
			want: "exit status unavailable",
		},
		{
			name: "process close error",
			exit: managedproc.Exit{Exited: true, ProcessCloseErr: errors.New("close failed")},
			want: "process close",
		},
		{
			name: "retirement error",
			exit: successExit(),
			proc: func() *fakeProcess {
				p := readyProcess(successExit())
				p.retireErr = errors.New("retire failed")
				return p
			},
			want: "retirement",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner, err := newRunner(t.TempDir(), mapLookup(nil), nil)
			if err != nil {
				t.Fatal(err)
			}
			proc := readyProcess(tc.exit)
			if tc.proc != nil {
				proc = tc.proc()
			}
			runner.start = func(context.Context, managedproc.Spec) (childProcess, error) {
				return proc, nil
			}
			out, err := runner.runChild(context.Background(), childSpec{step: "test child", path: "go", dir: runner.scratch})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
			if out.stdout != nil || out.stderr != nil {
				t.Fatalf("output returned on failure: %+v", out)
			}
			if proc.waits.Load() != 1 || proc.retires.Load() != 1 {
				t.Fatalf("waits=%d retires=%d", proc.waits.Load(), proc.retires.Load())
			}
		})
	}
}

func TestRunChildBoundsCapturedOutput(t *testing.T) {
	cases := []struct {
		name    string
		size    int
		limit   int
		wantErr bool
	}{
		{name: "exact limit", size: 16, limit: 16},
		{name: "one byte over limit", size: 17, limit: 16, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner, err := newRunner(t.TempDir(), mapLookup(nil), nil)
			if err != nil {
				t.Fatal(err)
			}
			runner.outputLimit = tc.limit
			runner.start = func(_ context.Context, spec managedproc.Spec) (childProcess, error) {
				writeSpecOutput(t, spec, strings.Repeat("a", tc.size))
				return readyProcess(successExit()), nil
			}
			out, err := runner.runChild(context.Background(), childSpec{step: "test child", path: "go", dir: runner.scratch})
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "output") {
					t.Fatalf("error = %v, want output failure", err)
				}
				if out.stdout != nil {
					t.Fatalf("output returned on overflow: %q", out.stdout)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(out.stdout) != tc.size {
				t.Fatalf("stdout length = %d, want %d", len(out.stdout), tc.size)
			}
		})
	}
}
