package testutil

import (
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestReleaseProofWorkflowIsManualReadOnly(t *testing.T) {
	data, err := os.ReadFile("../../.github/workflows/release-proof.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Name string `yaml:"name"`
		On   map[string]struct {
			Inputs map[string]struct {
				Required bool
				Type     string
			}
		} `yaml:"on"`
		Permissions map[string]string
		Jobs        map[string]struct {
			RunsOn         string `yaml:"runs-on"`
			TimeoutMinutes int    `yaml:"timeout-minutes"`
			Steps          []struct {
				Uses string
				With map[string]any
				Env  map[string]string
				Run  string
			}
		}
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}

	if len(workflow.On) != 1 {
		t.Fatalf("triggers = %v, want only workflow_dispatch", workflow.On)
	}
	dispatch, ok := workflow.On["workflow_dispatch"]
	if !ok {
		t.Fatal("release-proof workflow must run only on workflow_dispatch")
	}
	tagInput, ok := dispatch.Inputs["tag"]
	if !ok || !tagInput.Required || tagInput.Type != "string" {
		t.Fatalf("tag input = %+v, want required string", tagInput)
	}
	if !maps.Equal(workflow.Permissions, map[string]string{"contents": "read"}) {
		t.Fatalf("permissions = %q, want read-only contents", workflow.Permissions)
	}

	if len(workflow.Jobs) != 1 {
		t.Fatalf("jobs = %d, want only release-proof", len(workflow.Jobs))
	}
	job, ok := workflow.Jobs["release-proof"]
	if !ok {
		t.Fatal("missing release-proof job")
	}
	if job.RunsOn != "ubuntu-latest" || job.TimeoutMinutes != 30 {
		t.Fatalf("runs-on %q timeout %d, want ubuntu-latest with a 30 minute limit", job.RunsOn, job.TimeoutMinutes)
	}
	if len(job.Steps) != 3 {
		t.Fatalf("steps = %d, want checkout, setup-go, and release-proof", len(job.Steps))
	}

	checkout := job.Steps[0]
	if !strings.HasPrefix(checkout.Uses, "actions/checkout@") {
		t.Fatalf("first step uses %q, want actions/checkout", checkout.Uses)
	}
	assertPinnedAction(t, checkout.Uses)
	if checkout.With["persist-credentials"] != false {
		t.Fatalf("checkout persist-credentials = %v, want false", checkout.With["persist-credentials"])
	}

	setup := job.Steps[1]
	if !strings.HasPrefix(setup.Uses, "actions/setup-go@") {
		t.Fatalf("second step uses %q, want actions/setup-go", setup.Uses)
	}
	assertPinnedAction(t, setup.Uses)
	setupVersionFile, ok := setup.With["go-version-file"].(string)
	if !ok || setupVersionFile != "go.mod" || setup.With["cache"] != false {
		t.Fatalf("setup-go inputs = %v, want go-version-file go.mod without cache", setup.With)
	}
	if _, hasVersion := setup.With["go-version"]; hasVersion {
		t.Fatalf("setup-go inputs = %v, go-version must not override go-version-file", setup.With)
	}

	proof := job.Steps[2]
	if proof.Uses != "" {
		t.Fatalf("proof step uses %q, want a shell step", proof.Uses)
	}
	wantEnv := map[string]string{
		"TAG":         "${{ inputs.tag }}",
		"GOTOOLCHAIN": "auto",
		"GOWORK":      "off",
		"GOPROXY":     "https://proxy.golang.org",
	}
	if !maps.Equal(proof.Env, wantEnv) {
		t.Fatalf("proof env = %q, want %q", proof.Env, wantEnv)
	}
	for _, want := range []string{
		"git rev-parse HEAD",
		`"$GITHUB_SHA"`,
		"uname -sm",
		"go version",
		`bash scripts/release-proof.sh "$TAG" "$RUNNER_TEMP/proof"`,
	} {
		if !strings.Contains(proof.Run, want) {
			t.Fatalf("proof script missing %q:\n%s", want, proof.Run)
		}
	}
	// Values reach the shell through env, never through expression interpolation.
	if strings.Contains(proof.Run, "${{") {
		t.Fatalf("proof script must not interpolate expressions:\n%s", proof.Run)
	}
}

func assertPinnedAction(t *testing.T, uses string) {
	t.Helper()
	name, ref, ok := strings.Cut(uses, "@")
	if !ok || name == "" || len(ref) != 40 {
		t.Fatalf("action %q is not pinned to a full commit SHA", uses)
	}
	for _, c := range ref {
		if !strings.ContainsRune("0123456789abcdef", c) {
			t.Fatalf("action %q ref %q is not a lowercase commit SHA", uses, ref)
		}
	}
}

type releaseProofFixture struct {
	repo    string
	parent  string
	fakeBin string
	logPath string
	home    string
}

func newReleaseProofFixture(t *testing.T) releaseProofFixture {
	t.Helper()
	home, work, _, _ := IsolatedEnv(t)
	repo := filepath.Join(work, "repo")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\n\nvar version = \"0.5.4\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitEnv := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0"}
	fixtureGit(t, repo, gitEnv, "init", "-q")
	fixtureGit(t, repo, gitEnv, "add", "main.go")
	fixtureGit(t, repo, gitEnv, "-c", "user.name=Release Proof", "-c", "user.email=release-proof@example.invalid", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "fixture")

	parent := filepath.Join(work, "parent")
	if err := os.Mkdir(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeBin := filepath.Join(work, "fake-bin")
	if err := os.Mkdir(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeGo := `#!/bin/sh
printf '%s/%s GOFLAGS=[%s] GOTOOLCHAIN=%s GOWORK=%s GOENV=%s CGO_ENABLED=%s\n' "$GOOS" "$GOARCH" "$GOFLAGS" "$GOTOOLCHAIN" "$GOWORK" "$GOENV" "$CGO_ENABLED" >> "$FAKE_GO_LOG"
exit 1
`
	if err := os.WriteFile(filepath.Join(fakeBin, "go"), []byte(fakeGo), 0o755); err != nil {
		t.Fatal(err)
	}
	return releaseProofFixture{
		repo:    repo,
		parent:  parent,
		fakeBin: fakeBin,
		logPath: filepath.Join(work, "fake-go.log"),
		home:    home,
	}
}

func (f releaseProofFixture) env() []string {
	return []string{
		"HOME=" + f.home,
		"PATH=" + f.fakeBin + ":/usr/local/bin:/usr/bin:/bin:/sbin",
		"FAKE_GO_LOG=" + f.logPath,
		// Hostile caller settings: the script must pin its own build environment.
		"GOFLAGS=-tags=acceptance",
		"GOTOOLCHAIN=local",
		"GOWORK=/synthetic/go.work",
		"GOENV=/synthetic/goenv",
		"GIT_CONFIG_NOSYSTEM=1",
	}
}

func fixtureGit(t *testing.T, dir string, env []string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func runReleaseProof(t *testing.T, script, repo string, env []string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command("bash", append([]string{script}, args...)...)
	cmd.Dir = repo
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err == nil {
		return string(out), 0
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("run release-proof.sh: %v", err)
	}
	return string(out), exitErr.ExitCode()
}

func releaseProofScriptPath(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs("../../scripts/release-proof.sh")
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func readGoLog(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

func TestReleaseProofRejectsInvalidInputsBeforeBuild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("release-proof.sh targets Unix hosts")
	}
	script := releaseProofScriptPath(t)
	tests := []struct {
		name     string
		setup    func(t *testing.T, f releaseProofFixture) []string
		wantExit int
		wantErr  string
	}{
		{
			name: "wrong argument count",
			setup: func(t *testing.T, f releaseProofFixture) []string {
				return []string{"v0.5.4"}
			},
			wantExit: 2,
			wantErr:  "usage: release-proof.sh",
		},
		{
			name: "prerelease tag",
			setup: func(t *testing.T, f releaseProofFixture) []string {
				return []string{"v0.5.4-rc1", filepath.Join(f.parent, "run")}
			},
			wantExit: 1,
			wantErr:  "tag must match vX.Y.Z",
		},
		{
			name: "tag version mismatch",
			setup: func(t *testing.T, f releaseProofFixture) []string {
				return []string{"v0.5.5", filepath.Join(f.parent, "run")}
			},
			wantExit: 1,
			wantErr:  "does not match main.go version 0.5.4",
		},
		{
			name: "group-writable parent",
			setup: func(t *testing.T, f releaseProofFixture) []string {
				if err := os.Chmod(f.parent, 0o775); err != nil {
					t.Fatal(err)
				}
				return []string{"v0.5.4", filepath.Join(f.parent, "run")}
			},
			wantExit: 1,
			wantErr:  "must not be group- or other-writable",
		},
		{
			name: "parent inside checkout",
			setup: func(t *testing.T, f releaseProofFixture) []string {
				inside := filepath.Join(f.repo, "inside")
				if err := os.Mkdir(inside, 0o755); err != nil {
					t.Fatal(err)
				}
				return []string{"v0.5.4", filepath.Join(inside, "run")}
			},
			wantExit: 1,
			wantErr:  "must be outside the checkout",
		},
		{
			name: "occupied run directory",
			setup: func(t *testing.T, f releaseProofFixture) []string {
				run := filepath.Join(f.parent, "run")
				if err := os.Mkdir(run, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(run, "keep"), []byte("keep\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				return []string{"v0.5.4", run}
			},
			wantExit: 1,
			wantErr:  "cannot create run directory",
		},
		{
			name: "dirty checkout",
			setup: func(t *testing.T, f releaseProofFixture) []string {
				mainPath := filepath.Join(f.repo, "main.go")
				if err := os.WriteFile(mainPath, []byte("package main\n\nvar version = \"0.5.4\"\n\n// dirty\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				return []string{"v0.5.4", filepath.Join(f.parent, "run")}
			},
			wantExit: 1,
			wantErr:  "checkout must be clean",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newReleaseProofFixture(t)
			args := tc.setup(t, f)
			out, exit := runReleaseProof(t, script, f.repo, f.env(), args...)
			if exit != tc.wantExit {
				t.Fatalf("exit = %d, want %d\n%s", exit, tc.wantExit, out)
			}
			if !strings.Contains(out, tc.wantErr) {
				t.Fatalf("output missing %q:\n%s", tc.wantErr, out)
			}
			if log := readGoLog(t, f.logPath); len(log) != 0 {
				t.Fatalf("go invoked before validation passed: %q", log)
			}
			run := filepath.Join(f.parent, "run")
			if tc.name == "occupied run directory" {
				if _, err := os.Stat(filepath.Join(run, "keep")); err != nil {
					t.Fatalf("occupied run directory was modified: %v", err)
				}
				return
			}
			if _, err := os.Stat(run); !os.IsNotExist(err) {
				t.Fatalf("run directory exists after rejection: %v", err)
			}
		})
	}
}

func TestReleaseProofRejectsLinkedWorktree(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("release-proof.sh targets Unix hosts")
	}
	f := newReleaseProofFixture(t)
	gitEnv := []string{"HOME=" + f.home, "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0"}
	worktree := filepath.Join(filepath.Dir(f.repo), "linked-worktree")
	fixtureGit(t, f.repo, gitEnv, "worktree", "add", "--detach", "-q", worktree, "HEAD")
	script := releaseProofScriptPath(t)
	run := filepath.Join(f.parent, "run")
	out, exit := runReleaseProof(t, script, worktree, f.env(), "v0.5.4", run)
	if exit != 1 {
		t.Fatalf("exit = %d, want 1\n%s", exit, out)
	}
	if !strings.Contains(out, "must be a normal clone") {
		t.Fatalf("output missing linked worktree rejection:\n%s", out)
	}
	if log := readGoLog(t, f.logPath); len(log) != 0 {
		t.Fatalf("go invoked before validation passed: %q", log)
	}
	if _, err := os.Stat(run); !os.IsNotExist(err) {
		t.Fatalf("run directory exists after rejection: %v", err)
	}
}

func TestReleaseProofPinsBuildEnvAndStopsAfterFailedPair(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("release-proof.sh targets Unix hosts")
	}
	script := releaseProofScriptPath(t)
	f := newReleaseProofFixture(t)
	run := filepath.Join(f.parent, "run")
	out, exit := runReleaseProof(t, script, f.repo, f.env(), "v0.5.4", run)
	if exit != 1 {
		t.Fatalf("exit = %d, want 1\n%s", exit, out)
	}
	if !strings.Contains(out, "build failed for linux/amd64") || !strings.Contains(out, "build failed for linux/arm64") {
		t.Fatalf("output missing first-pair build failures:\n%s", out)
	}
	for _, target := range []string{"darwin/arm64", "windows/amd64", "windows/arm64"} {
		if strings.Contains(out, target) {
			t.Fatalf("script continued to %s after first-pair failure:\n%s", target, out)
		}
	}

	log := readGoLog(t, f.logPath)
	slices.Sort(log)
	wantLog := []string{
		"linux/amd64 GOFLAGS=[] GOTOOLCHAIN=auto GOWORK=off GOENV=off CGO_ENABLED=0",
		"linux/arm64 GOFLAGS=[] GOTOOLCHAIN=auto GOWORK=off GOENV=off CGO_ENABLED=0",
	}
	if !slices.Equal(log, wantLog) {
		t.Fatalf("go build calls = %q, want %q", log, wantLog)
	}

	entries, err := os.ReadDir(filepath.Join(run, "stage"))
	if err != nil {
		t.Fatalf("stage directory: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("stage has entries after failed builds: %v", entries)
	}
	for _, name := range []string{"assets", "SHA256SUMS"} {
		if _, err := os.Stat(filepath.Join(run, name)); !os.IsNotExist(err) {
			t.Fatalf("run directory contains %s after failed builds: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(run, "work", "linux_amd64")); !os.IsNotExist(err) {
		t.Fatalf("packaging scratch exists after failed builds: %v", err)
	}
}
