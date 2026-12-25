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
		On map[string]struct {
			Inputs map[string]struct {
				Required bool
				Type     string
			}
		} `yaml:"on"`
		Permissions map[string]string
		Jobs        map[string]struct {
			Permissions    map[string]string
			TimeoutMinutes int `yaml:"timeout-minutes"`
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

	dispatch, ok := workflow.On["workflow_dispatch"]
	if !ok || len(workflow.On) != 1 {
		t.Fatal("release proof must run only on workflow_dispatch")
	}
	tag := dispatch.Inputs["tag"]
	if !tag.Required || tag.Type != "string" {
		t.Fatal("release proof must require a string tag input")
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
	repo   string
	parent string
	script string
	logDir string
	gitEnv []string
	env    []string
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
		repo:   filepath.Join(work, "repo"),
		parent: filepath.Join(work, "run parent"),
		script: script,
		logDir: filepath.Join(work, "go-log"),
		gitEnv: ChildEnv(home, map[string]string{"GIT_CONFIG_NOSYSTEM": "1"}),
	}
	fakeBin := filepath.Join(work, "fake-bin")
	for _, dir := range []string{f.repo, f.parent, f.logDir, fakeBin} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeReleaseProofFile(t, filepath.Join(f.repo, "main.go"), "package main\n\nvar version = \""+releaseProofTag[1:]+"\"\n", 0o644)
	f.git(t, "init", "-q")
	f.git(t, "add", "main.go")
	f.git(t, "-c", "user.name=Release Proof", "-c", "user.email=release-proof@example.invalid", "commit", "-q", "-m", "fixture")

	// One log file per command avoids concurrent appends from the two workers.
	writeReleaseProofFile(t, filepath.Join(fakeBin, "go"), `#!/bin/sh
set -eu
case "$*" in
  'env GOVERSION')
    : > "$PROOF_GO_LOG/toolchain"
    if [ "${PROOF_TOOLCHAIN_UNAVAILABLE:-}" = 1 ]; then
      echo 'toolchain download unavailable' >&2
      exit 1
    fi
    echo 'go1.27.5'
    ;;
  'build '*)
    target="$GOOS/$GOARCH"
    printf '%s GOFLAGS=[%s] GOTOOLCHAIN=%s GOWORK=%s GOENV=%s CGO_ENABLED=%s GOAMD64=%s GOARM64=%s GOEXPERIMENT=[%s] GOFIPS140=[%s]\n' \
      "$target" "$GOFLAGS" "$GOTOOLCHAIN" "$GOWORK" "$GOENV" "$CGO_ENABLED" "${GOAMD64:-}" "${GOARM64:-}" "${GOEXPERIMENT:-}" "${GOFIPS140:-}" > "$PROOF_GO_LOG/$GOOS-$GOARCH"
    [ "$target" != "${PROOF_FAIL_TARGET:-}" ] || exit 1
    while [ "$1" != -o ]; do shift; done
    printf '%s\n' "$target" > "$2"
    ;;
  *) exit 1 ;;
esac
`, 0o700)
	f.env = append(slices.Clone(f.gitEnv),
		"PATH="+fakeBin+":"+os.Getenv("PATH"),
		"PROOF_GO_LOG="+f.logDir,
		// None of these caller settings may change a candidate build.
		"GOFLAGS=-tags=acceptance", "GOTOOLCHAIN=local", "GOWORK=/synthetic/go.work", "GOENV=/synthetic/goenv",
		"GOAMD64=v4", "GOARM64=v9.5", "GOEXPERIMENT=boringcrypto", "GOFIPS140=latest",
	)
	return f
}

func writeReleaseProofFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func (f releaseProofFixture) git(t *testing.T, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = f.repo
	cmd.Env = f.gitEnv
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %q: %v\n%s", args, err, out)
	}
}

func (f releaseProofFixture) assertFailure(t *testing.T, tag, run, wantErr string, extraEnv ...string) {
	t.Helper()
	cmd := exec.Command("bash", f.script, tag, run)
	cmd.Dir = f.repo
	cmd.Env = append(slices.Clone(f.env), extraEnv...)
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

func TestReleaseProofStopsWhenToolchainUnavailable(t *testing.T) {
	f := newReleaseProofFixture(t)
	run := filepath.Join(f.parent, "run")
	f.assertFailure(t, releaseProofTag, run, "cannot select Go toolchain", "PROOF_TOOLCHAIN_UNAVAILABLE=1")
	assertDirectoryEntries(t, f.logDir, "toolchain")
	assertDirectoryEntries(t, run, "stage", "work")
	assertDirectoryEntries(t, filepath.Join(run, "stage"))
}

func TestReleaseProofPinsBuildEnvAndStopsAfterEitherWorkerFails(t *testing.T) {
	for _, tc := range []struct {
		failTarget string
		peerAsset  string
	}{
		{"linux/amd64", "psi_0.5.4_linux_arm64"},
		{"linux/arm64", "psi_0.5.4_linux_amd64"},
	} {
		t.Run(tc.failTarget, func(t *testing.T) {
			f := newReleaseProofFixture(t)
			run := filepath.Join(f.parent, "run")
			f.assertFailure(t, releaseProofTag, run, "build failed for "+tc.failTarget, "PROOF_FAIL_TARGET="+tc.failTarget)
			assertDirectoryEntries(t, f.logDir, "linux-amd64", "linux-arm64", "toolchain")
			for _, arch := range []string{"amd64", "arm64"} {
				got, err := os.ReadFile(filepath.Join(f.logDir, "linux-"+arch))
				if err != nil {
					t.Fatal(err)
				}
				want := "linux/" + arch + " GOFLAGS=[] GOTOOLCHAIN=auto GOWORK=off GOENV=off CGO_ENABLED=0 GOAMD64=v1 GOARM64=v8.0 GOEXPERIMENT=[] GOFIPS140=[]\n"
				if string(got) != want {
					t.Fatalf("go build env = %q, want %q", got, want)
				}
			}
			assertDirectoryEntries(t, run, "stage", "work")
			assertDirectoryEntries(t, filepath.Join(run, "stage"), tc.peerAsset)
			assertDirectoryEntries(t, filepath.Join(run, "work"))
		})
	}
}
