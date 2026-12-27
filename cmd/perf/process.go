package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/hypernewbie/psi/internal/managedproc"
)

const (
	// childDeadline stops a benchmark or tooling child even if the child's own
	// test timeout does not fire.
	childDeadline = 105 * time.Second
	// outputLimit bounds each captured output stream. One extra byte is read
	// to detect overflow.
	outputLimit = 4 << 20
)

type envLookup func(string) (string, bool)

// childProcess is the managed process surface the runner needs. Production
// uses managedproc.Start; tests inject scripted processes.
type childProcess interface {
	Terminate() error
	Wait() managedproc.Exit
	Retire() error
}

type startProcess func(context.Context, managedproc.Spec) (childProcess, error)

func managedStarter(ctx context.Context, spec managedproc.Spec) (childProcess, error) {
	return managedproc.Start(ctx, spec)
}

type childSpec struct {
	step string
	path string
	args []string
	dir  string
	env  []string
}

type childOutput struct {
	stdout []byte
	stderr []byte
}

// runner owns the private scratch locations and launches every child.
type runner struct {
	scratch     string
	home        string
	tmp         string
	lookup      envLookup
	start       startProcess
	deadline    time.Duration
	outputLimit int
}

func newRunner(scratch string, lookup envLookup, start startProcess) (*runner, error) {
	home := filepath.Join(scratch, "home")
	tmp := filepath.Join(scratch, "tmp")
	for _, dir := range []string{home, tmp} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return nil, errors.New("cannot create private temporary directory")
		}
	}
	return &runner{
		scratch:     scratch,
		home:        home,
		tmp:         tmp,
		lookup:      lookup,
		start:       start,
		deadline:    childDeadline,
		outputLimit: outputLimit,
	}, nil
}

var errOutputOverflow = errors.New("captured output exceeds the size limit")

// runChild launches one managed child, waits for it with a deadline, reads its
// bounded output, and retires the owned process on every path.
func (r *runner) runChild(parent context.Context, spec childSpec) (out childOutput, err error) {
	stdoutFile, tempErr := os.CreateTemp(r.scratch, "stdout-*.txt")
	if tempErr != nil {
		return childOutput{}, stepError(spec.step, "output", "cannot create private output file")
	}
	stderrFile, tempErr := os.CreateTemp(r.scratch, "stderr-*.txt")
	if tempErr != nil {
		_ = stdoutFile.Close()
		return childOutput{}, stepError(spec.step, "output", "cannot create private output file")
	}

	defer func() {
		closeFailed := false
		if closeErr := stdoutFile.Close(); closeErr != nil {
			closeFailed = true
		}
		if closeErr := stderrFile.Close(); closeErr != nil {
			closeFailed = true
		}
		if closeFailed {
			out = childOutput{}
			if err == nil {
				err = stepError(spec.step, "output", "cannot close private output file")
			}
			return
		}
		if err != nil {
			out = childOutput{}
		}
	}()

	ctx, cancel := context.WithTimeout(parent, r.deadline)
	defer cancel()

	proc, startErr := r.start(ctx, managedproc.Spec{
		Path:       spec.path,
		Args:       spec.args,
		Dir:        spec.dir,
		Env:        spec.env,
		Stdin:      nil,
		Stdout:     stdoutFile,
		Stderr:     stderrFile,
		HideWindow: true,
	})
	if startErr != nil {
		return childOutput{}, stepError(spec.step, "launch", safeLaunchCause(startErr))
	}

	// Wait is the single waiter and runs exactly once on a buffered channel.
	waitResult := make(chan managedproc.Exit, 1)
	go func() {
		waitResult <- proc.Wait()
	}()

	var exit managedproc.Exit
	select {
	case exit = <-waitResult:
	case <-ctx.Done():
		_ = proc.Terminate()
		exit = <-waitResult
	}
	retireErr := proc.Retire()

	// Cancellation or an expired deadline fails the step even when the child
	// exited with a successful status.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return childOutput{}, fmt.Errorf("%s: settlement: %w", spec.step, ctxErr)
	}
	if !exit.Exited {
		return childOutput{}, stepError(spec.step, "wait", "child exit status unavailable")
	}
	if exit.Err != nil || exit.Code != 0 {
		return childOutput{}, stepError(spec.step, "wait", fmt.Sprintf("exit code %d", exit.Code))
	}
	if exit.ProcessCloseErr != nil {
		return childOutput{}, stepError(spec.step, "process close", "cannot release process handle")
	}
	if retireErr != nil {
		return childOutput{}, stepError(spec.step, "retirement", "cannot release process ownership")
	}

	stdout, readErr := readBoundedOutput(stdoutFile, r.outputLimit)
	if readErr != nil {
		return childOutput{}, stepError(spec.step, "output", "cannot read captured output")
	}
	stderr, readErr := readBoundedOutput(stderrFile, r.outputLimit)
	if readErr != nil {
		return childOutput{}, stepError(spec.step, "output", "cannot read captured output")
	}
	return childOutput{stdout: stdout, stderr: stderr}, nil
}

func stepError(step, phase, cause string) error {
	return fmt.Errorf("%s: %s: %s", step, phase, cause)
}

// safeLaunchCause classifies a launch failure without disclosing command
// arguments, environment values, or host paths.
func safeLaunchCause(err error) string {
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return "executable not found"
	case errors.Is(err, exec.ErrDot):
		return "executable lookup failed"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.Is(err, managedproc.ErrJobSetup):
		return "process ownership setup failed"
	case errors.Is(err, managedproc.ErrLaunch):
		return "process launch failed"
	default:
		return "process launch failed"
	}
}

// readBoundedOutput reads at most limit bytes and fails when the file is
// larger. It reads limit+1 bytes to detect overflow.
func readBoundedOutput(file *os.File, limit int) ([]byte, error) {
	if limit < 0 {
		return nil, errOutputOverflow
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, errOutputOverflow
	}
	return data, nil
}

func refuseCI(lookup envLookup) bool {
	for _, name := range []string{"CI", "GITHUB_ACTIONS"} {
		value, ok := lookup(name)
		if !ok {
			continue
		}
		if strings.EqualFold(value, "1") || strings.EqualFold(value, "true") {
			return true
		}
	}
	return false
}

func lookupValue(lookup envLookup, name string) string {
	value, _ := lookup(name)
	return value
}

func appendIfSet(env *[]string, lookup envLookup, name string) {
	if value := lookupValue(lookup, name); value != "" {
		*env = append(*env, name+"="+value)
	}
}

// windowsSystemKeys are the Windows system and executable lookup variables
// that children need to run.
var windowsSystemKeys = []string{
	"SYSTEMROOT",
	"WINDIR",
	"COMSPEC",
	"PATHEXT",
	"PROGRAMFILES",
	"PROGRAMFILES(X86)",
}

// windowsUserKeys locate user profile and cache directories before the tool
// replaces HOME with a private directory.
var windowsUserKeys = []string{
	"USERPROFILE",
	"HOMEDRIVE",
	"HOMEPATH",
	"APPDATA",
	"LOCALAPPDATA",
}

// offlineGoEnvironment keeps Go and Git children offline and disables ambient
// Go flags.
var offlineGoEnvironment = []string{
	"GOPROXY=off",
	"GONOPROXY=none",
	"GOWORK=off",
	"GOENV=off",
	"GOFLAGS=",
	"GOTOOLCHAIN=auto",
	"CGO_ENABLED=0",
	"GIT_NO_LAZY_FETCH=1",
	"GIT_TERMINAL_PROMPT=0",
}

func systemEnvironment(lookup envLookup) []string {
	if runtime.GOOS != "windows" {
		return nil
	}
	env := make([]string, 0, len(windowsSystemKeys))
	for _, name := range windowsSystemKeys {
		appendIfSet(&env, lookup, name)
	}
	return env
}

// probeEnvironment resolves Go cache locations and the selected version with
// the parent home, so the tool can preserve them for isolated test children.
func probeEnvironment(lookup envLookup) []string {
	env := []string{"PATH=" + lookupValue(lookup, "PATH")}
	env = append(env, systemEnvironment(lookup)...)
	if runtime.GOOS == "windows" {
		for _, name := range windowsUserKeys {
			appendIfSet(&env, lookup, name)
		}
	} else {
		appendIfSet(&env, lookup, "HOME")
		appendIfSet(&env, lookup, "XDG_CACHE_HOME")
	}
	for _, name := range []string{"GOPATH", "GOCACHE", "GOMODCACHE"} {
		appendIfSet(&env, lookup, name)
	}
	return append(env, offlineGoEnvironment...)
}

// privateLocationEnvironment points a child at the tool's private home and
// temporary directories.
func privateLocationEnvironment(home, tmp string) []string {
	if runtime.GOOS == "windows" {
		volume := filepath.VolumeName(home)
		return []string{
			"USERPROFILE=" + home,
			"HOMEDRIVE=" + volume,
			"HOMEPATH=" + strings.TrimPrefix(home, volume),
			"APPDATA=" + filepath.Join(home, "AppData", "Roaming"),
			"LOCALAPPDATA=" + filepath.Join(home, "AppData", "Local"),
			"TEMP=" + tmp,
			"TMP=" + tmp,
		}
	}
	return []string{"HOME=" + home, "TMPDIR=" + tmp}
}

// benchmarkEnvironment is the allowlist for Go benchmark children.
func benchmarkEnvironment(lookup envLookup, home, tmp, cache, modCache string) []string {
	env := []string{"PATH=" + lookupValue(lookup, "PATH")}
	env = append(env, systemEnvironment(lookup)...)
	env = append(env, privateLocationEnvironment(home, tmp)...)
	env = append(env,
		"GOCACHE="+cache,
		"GOMODCACHE="+modCache,
		"GOMAXPROCS=1",
	)
	return append(env, offlineGoEnvironment...)
}

// gitEnvironment is the allowlist for Git children.
func gitEnvironment(lookup envLookup, home, tmp string) []string {
	env := []string{"PATH=" + lookupValue(lookup, "PATH")}
	env = append(env, systemEnvironment(lookup)...)
	env = append(env, privateLocationEnvironment(home, tmp)...)
	return append(env, "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0")
}

// goTools holds the resolved Go configuration for benchmark and Git children.
type goTools struct {
	cache        string
	modCache     string
	version      string
	benchmarkEnv []string
	gitEnv       []string
}

// resolveGoTools resolves the selected Go version and cache locations before
// HOME is replaced for test children.
func (r *runner) resolveGoTools(ctx context.Context, root string) (goTools, error) {
	out, err := r.runChild(ctx, childSpec{
		step: "go env",
		path: "go",
		args: []string{"env", "GOCACHE", "GOMODCACHE", "GOVERSION"},
		dir:  root,
		env:  probeEnvironment(r.lookup),
	})
	if err != nil {
		return goTools{}, err
	}
	text := strings.TrimSuffix(string(out.stdout), "\n")
	lines := strings.Split(text, "\n")
	if len(lines) != 3 {
		return goTools{}, stepError("go env", "output", "unexpected output")
	}
	for index := range lines {
		lines[index] = strings.TrimSuffix(lines[index], "\r")
	}
	cache, modCache, version := lines[0], lines[1], lines[2]
	if cache == "" || modCache == "" || version == "" {
		return goTools{}, stepError("go env", "output", "missing value")
	}
	if !filepath.IsAbs(cache) || !filepath.IsAbs(modCache) {
		return goTools{}, stepError("go env", "output", "cache location is not absolute")
	}
	if version != runtime.Version() {
		return goTools{}, stepError("go env", "version", "selected Go version does not match this tool")
	}
	return goTools{
		cache:        cache,
		modCache:     modCache,
		version:      version,
		benchmarkEnv: benchmarkEnvironment(r.lookup, r.home, r.tmp, cache, modCache),
		gitEnv:       gitEnvironment(r.lookup, r.home, r.tmp),
	}, nil
}
