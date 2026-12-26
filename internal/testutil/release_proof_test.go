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

type releaseWorkflowStep struct {
	Uses string
	With map[string]any
	Env  map[string]string
	Run  string
}

type releaseWorkflow struct {
	On map[string]struct {
		Tags     []string
		Branches []string
		Inputs   map[string]struct {
			Required bool
			Type     string
		}
	} `yaml:"on"`
	Concurrency struct{ Group string }
	Permissions map[string]string
	Jobs        map[string]struct {
		If             string
		Env            map[string]string
		Permissions    map[string]string
		TimeoutMinutes int `yaml:"timeout-minutes"`
		Steps          []releaseWorkflowStep
	}
}

func readReleaseWorkflow(t *testing.T, name string) releaseWorkflow {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("../../.github/workflows", name))
	if err != nil {
		t.Fatal(err)
	}
	var workflow releaseWorkflow
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	return workflow
}

func requireManualTagInput(t *testing.T, workflow releaseWorkflow) {
	t.Helper()
	tag := workflow.On["workflow_dispatch"].Inputs["tag"]
	if !tag.Required || tag.Type != "string" {
		t.Fatal("release workflow must require a string tag input")
	}
}

func TestReleaseProofWorkflowIsManualReadOnly(t *testing.T) {
	workflow := readReleaseWorkflow(t, "release-proof.yml")
	requireManualTagInput(t, workflow)
	if len(workflow.On) != 1 {
		t.Fatal("release proof must run only on workflow_dispatch")
	}
	if !maps.Equal(workflow.Permissions, map[string]string{"contents": "read"}) {
		t.Fatalf("permissions = %q, want read-only contents", workflow.Permissions)
	}
	job, ok := workflow.Jobs["release-proof"]
	if !ok || len(workflow.Jobs) != 1 || len(job.Permissions) != 0 {
		t.Fatal("expected only the release-proof job with inherited permissions")
	}
	if job.TimeoutMinutes <= 0 {
		t.Fatal("release proof must have a job timeout")
	}
	if len(job.Steps) != 3 {
		t.Fatal("expected only checkout, setup-go, and proof steps")
	}

	checkout, setup, proof := job.Steps[0], job.Steps[1], job.Steps[2]
	assertPinnedAction(t, checkout.Uses, "actions/checkout")
	assertPinnedAction(t, setup.Uses, "actions/setup-go")
	if checkout.With["persist-credentials"] != false || setup.With["cache"] != false {
		t.Fatal("release proof must not persist checkout credentials or cache modules")
	}
	// Pass the tag as quoted data, not as part of the shell source.
	if proof.Uses != "" || proof.Env["TAG"] != "${{ inputs.tag }}" || strings.Contains(proof.Run, "${{") ||
		!strings.Contains(proof.Run, `bash scripts/release-proof.sh "$TAG" `) {
		t.Fatal("release proof must invoke the script with the tag from the environment")
	}
}

func assertPinnedAction(t *testing.T, uses, action string) {
	t.Helper()
	name, ref, ok := strings.Cut(uses, "@")
	if !ok || name != action || len(ref) != 40 || strings.Trim(ref, "0123456789abcdef") != "" {
		t.Fatalf("action %q must be %s pinned to a full commit SHA", uses, action)
	}
}

const releaseProofTag = "v0.5.4"

type releaseProofFixture struct {
	repo    string
	parent  string
	script  string
	logDir  string
	fakeBin string
	gitEnv  []string
	env     []string
}

func newReleaseProofFixture(t *testing.T) releaseProofFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("release-proof.sh targets Unix hosts")
	}
	script, err := filepath.Abs("../../scripts/release-proof.sh")
	if err != nil {
		t.Fatal(err)
	}
	home, work, _, _ := IsolatedEnv(t)
	f := releaseProofFixture{
		repo:    filepath.Join(work, "repo"),
		parent:  filepath.Join(work, "run parent"),
		script:  script,
		logDir:  filepath.Join(work, "go-log"),
		fakeBin: filepath.Join(work, "fake-bin"),
		gitEnv:  ChildEnv(home, map[string]string{"GIT_CONFIG_NOSYSTEM": "1"}),
	}
	for _, dir := range []string{f.repo, f.parent, f.logDir, f.fakeBin} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeReleaseProofFile(t, filepath.Join(f.repo, "main.go"), "package main\n\nvar version = \""+releaseProofTag[1:]+"\"\n", 0o644)
	f.git(t, "init", "-q")
	f.git(t, "add", "main.go")
	f.git(t, "-c", "user.name=Release Proof", "-c", "user.email=release-proof@example.invalid", "commit", "-q", "-m", "fixture")

	// One log file per command avoids concurrent appends from the two workers.
	writeReleaseProofFile(t, filepath.Join(f.fakeBin, "go"), `#!/bin/sh
set -eu
fixtures="${0%/*}"
case "$*" in
  'env GOVERSION')
    env > "$fixtures/../go-log/toolchain"
    if [ -f "$fixtures/toolchain-unavailable" ]; then
      echo 'toolchain download unavailable' >&2
      exit 1
    fi
    echo 'go1.27.5'
    ;;
  'build '*)
    target="$GOOS-$GOARCH"
    env > "$fixtures/../go-log/$target"
    [ ! -f "$fixtures/fail-$target" ] || exit 1
    while [ "$1" != -o ]; do shift; done
    printf '%s\n' "$target" > "$2"
    ;;
  *) exit 1 ;;
esac
`, 0o700)
	f.env = append(slices.Clone(f.gitEnv),
		"PATH="+f.fakeBin+":"+os.Getenv("PATH"),
		"GOPROXY=off", "HTTPS_PROXY=http://proxy.example.invalid:8080",
		"GOCACHE="+filepath.Join(work, "build cache"), "GOMODCACHE="+filepath.Join(work, "module cache"),
		// None of these caller settings may change a candidate build.
		"GOFLAGS=-tags=acceptance", "GOTOOLCHAIN=local", "GOWORK=/synthetic/go.work", "GOENV=/synthetic/goenv",
		"GOOS=plan9", "GOARCH=386", "CGO_ENABLED=1",
		"GOAMD64=v4", "GOARM64=v9.5", "GOEXPERIMENT=boringcrypto", "GOFIPS140=latest", "GOTOOLDIR=/synthetic/tools",
	)
	return f
}

func writeReleaseProofFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func (f releaseProofFixture) git(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = f.repo
	cmd.Env = f.gitEnv
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %q: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f releaseProofFixture) assertFailure(t *testing.T, tag, run, wantErr string) {
	t.Helper()
	cmd := exec.Command("bash", f.script, tag, run)
	cmd.Dir = f.repo
	cmd.Env = f.env
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || !strings.Contains(string(out), wantErr) {
		t.Fatalf("want release proof failure %q, got %v\n%s", wantErr, err, out)
	}
}

func assertDirectoryEntries(t *testing.T, path string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(path)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if !slices.Equal(names, want) {
		t.Fatalf("%s entries = %q, want %q", path, names, want)
	}
}

func TestReleaseProofRejectsInvalidInputsBeforeBuild(t *testing.T) {
	for _, tc := range []struct {
		name    string
		wantErr string
	}{
		{"mismatched version", "does not match main.go version"},
		{"group-writable parent", "must not be group- or other-writable"},
		{"parent symlink into checkout", "must be outside the checkout"},
		{"subdirectory of checkout", "run from the Git root"},
		{"dirty tracked file", "checkout must be clean"},
		{"untracked source hidden by status config", "checkout must be clean"},
		{"untracked source hidden by ignore rules", "checkout must be clean"},
		{"assume-unchanged source", "cannot verify checkout with assume-unchanged or skip-worktree paths"},
		{"skip-worktree source", "cannot verify checkout with assume-unchanged or skip-worktree paths"},
		{"linked worktree", "must be a normal clone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReleaseProofFixture(t)
			tag := releaseProofTag
			switch tc.name {
			case "mismatched version":
				tag = "v9.0.0"
			case "group-writable parent":
				if err := os.Chmod(f.parent, 0o770); err != nil {
					t.Fatal(err)
				}
			case "parent symlink into checkout":
				link := filepath.Join(f.parent, "link")
				if err := os.Symlink(f.repo, link); err != nil {
					t.Fatal(err)
				}
				f.parent = link
			case "subdirectory of checkout":
				f.repo = filepath.Join(f.repo, "nested")
				if err := os.Mkdir(f.repo, 0o700); err != nil {
					t.Fatal(err)
				}
			case "dirty tracked file":
				writeReleaseProofFile(t, filepath.Join(f.repo, "main.go"), "package main\n", 0o644)
			case "untracked source hidden by status config":
				f.git(t, "config", "status.showUntrackedFiles", "no")
				writeReleaseProofFile(t, filepath.Join(f.repo, "extra.go"), "package main\n", 0o644)
			case "untracked source hidden by ignore rules":
				excludes := filepath.Join(filepath.Dir(f.repo), "git-excludes")
				writeReleaseProofFile(t, excludes, "/extra.go\n", 0o644)
				f.git(t, "config", "core.excludesFile", excludes)
				writeReleaseProofFile(t, filepath.Join(f.repo, "extra.go"), "package main\n", 0o644)
			case "assume-unchanged source":
				f.git(t, "update-index", "--assume-unchanged", "main.go")
			case "skip-worktree source":
				f.git(t, "update-index", "--skip-worktree", "main.go")
			case "linked worktree":
				linked := filepath.Join(filepath.Dir(f.repo), "linked")
				f.git(t, "worktree", "add", "--detach", "-q", linked, "HEAD")
				f.repo = linked
			}
			run := filepath.Join(f.parent, "run")
			f.assertFailure(t, tag, run, tc.wantErr)
			assertDirectoryEntries(t, f.logDir)
			if _, err := os.Lstat(run); !os.IsNotExist(err) {
				t.Fatalf("unexpected run directory state after rejection: %v", err)
			}
		})
	}
}

func TestReleaseProofDoesNotReuseRunDirectory(t *testing.T) {
	f := newReleaseProofFixture(t)
	run := filepath.Join(f.parent, "existing run")
	if err := os.Mkdir(run, 0o700); err != nil {
		t.Fatal(err)
	}
	prior := filepath.Join(run, "prior-output")
	writeReleaseProofFile(t, prior, "do not replace\n", 0o600)
	f.assertFailure(t, releaseProofTag, run, "cannot create run directory")
	assertDirectoryEntries(t, f.logDir)
	assertDirectoryEntries(t, run, "prior-output")
	if got, err := os.ReadFile(prior); err != nil || string(got) != "do not replace\n" {
		t.Fatalf("prior output = %q, %v", got, err)
	}
}

func TestReleaseProofRejectsNewlineInResolvedRunPath(t *testing.T) {
	f := newReleaseProofFixture(t)
	parent := f.parent + "\n"
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(f.parent, "link")
	if err := os.Symlink(parent, link); err != nil {
		t.Fatal(err)
	}
	f.assertFailure(t, releaseProofTag, filepath.Join(link, "run"), "resolved run directory path must not contain a newline")
	assertDirectoryEntries(t, f.parent, "link")
	assertDirectoryEntries(t, parent)
	assertDirectoryEntries(t, f.logDir)
}

func TestReleaseProofStopsWhenToolchainUnavailable(t *testing.T) {
	f := newReleaseProofFixture(t)
	run := filepath.Join(f.parent, "run")
	writeReleaseProofFile(t, filepath.Join(f.fakeBin, "toolchain-unavailable"), "", 0o600)
	f.assertFailure(t, releaseProofTag, run, "cannot select Go toolchain")
	assertDirectoryEntries(t, f.logDir, "toolchain")
	assertDirectoryEntries(t, run, "stage", "work")
	assertDirectoryEntries(t, filepath.Join(run, "stage"))
}

func TestReleaseProofIsolatesGoEnvAndStopsAfterEitherWorkerFails(t *testing.T) {
	for _, tc := range []struct {
		failTarget string
		peerAsset  string
	}{
		{"linux/amd64", "psi_0.5.4_linux_arm64"},
		{"linux/arm64", "psi_0.5.4_linux_amd64"},
	} {
		t.Run(tc.failTarget, func(t *testing.T) {
			f := newReleaseProofFixture(t)
			// A proxy URL may carry credentials. It must reach Go through
			// the environment, never as an environment helper argument.
			writeReleaseProofFile(t, filepath.Join(f.fakeBin, "env"), `#!/bin/sh
for arg do
  case "$arg" in HTTPS_PROXY=*) : > "${0%/*}/../go-log/proxy-in-argv" ;; esac
done
exec /usr/bin/env "$@"
`, 0o700)
			run := filepath.Join(f.parent, "run")
			failureMarker := "fail-" + strings.ReplaceAll(tc.failTarget, "/", "-")
			writeReleaseProofFile(t, filepath.Join(f.fakeBin, failureMarker), "", 0o600)
			f.assertFailure(t, releaseProofTag, run, "build failed for "+tc.failTarget)
			assertDirectoryEntries(t, f.logDir, "linux-amd64", "linux-arm64", "toolchain")
			work := filepath.Dir(f.repo)
			for _, call := range []string{"linux-amd64", "linux-arm64", "toolchain"} {
				want := map[string]string{
					"GOTOOLCHAIN": "auto", "GOWORK": "off", "GOENV": "off",
					"GOPROXY": "off", "HTTPS_PROXY": "http://proxy.example.invalid:8080",
					"GOCACHE": filepath.Join(work, "build cache"), "GOMODCACHE": filepath.Join(work, "module cache"),
				}
				if arch, isBuild := strings.CutPrefix(call, "linux-"); isBuild {
					want["GOOS"], want["GOARCH"], want["CGO_ENABLED"] = "linux", arch, "0"
				}
				assertProofGoEnv(t, filepath.Join(f.logDir, call), want)
			}
			assertDirectoryEntries(t, run, "stage", "work")
			assertDirectoryEntries(t, filepath.Join(run, "stage"), tc.peerAsset)
			assertDirectoryEntries(t, filepath.Join(run, "work"))
		})
	}
}

func assertProofGoEnv(t *testing.T, path string, want map[string]string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]string)
	for line := range strings.SplitSeq(string(data), "\n") {
		name, value, ok := strings.Cut(line, "=")
		if ok && (strings.HasPrefix(name, "GO") || name == "CGO_ENABLED" || name == "HTTPS_PROXY") {
			got[name] = value
		}
	}
	if !maps.Equal(got, want) {
		t.Fatalf("%s Go environment = %q, want %q", filepath.Base(path), got, want)
	}
}
