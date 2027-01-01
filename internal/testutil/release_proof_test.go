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

const releaseProofMainSource = "cmd/psi/main.go"

func newReleaseProofFixture(t *testing.T) releaseProofFixture {
	t.Helper()
	return newReleaseProofFixtureAt(t, releaseProofMainSource)
}

func newReleaseProofFixtureAt(t *testing.T, mainSource string) releaseProofFixture {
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
	mainFile := filepath.Join(f.repo, filepath.FromSlash(mainSource))
	if err := os.MkdirAll(filepath.Dir(mainFile), 0o700); err != nil {
		t.Fatal(err)
	}
	writeReleaseProofFile(t, mainFile, "package main\n\nvar version = \""+releaseProofTag[1:]+"\"\n", 0o644)
	f.git(t, "init", "-q")
	f.git(t, "add", mainSource)
	buildTarget := "./cmd/psi"
	if mainSource == "main.go" {
		buildTarget = "."
	}
	writeReleaseProofFile(t, filepath.Join(f.fakeBin, "build-target"), buildTarget+"\n", 0o600)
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
    variant=debug
    while [ "$1" != -o ]; do
      case "$1" in
        -ldflags=-w) variant=production ;;
        -ldflags*) echo "unexpected linker flag: $1" >&2; exit 1 ;;
      esac
      shift
    done
    read -r want_target < "$fixtures/build-target"
    [ "$#" -eq 3 ] && [ "$3" = "$want_target" ] || exit 1
    env > "$fixtures/../go-log/$target-$variant"
    [ ! -f "$fixtures/fail-$target-$variant" ] || exit 1
    printf '%s-%s\n' "$target" "$variant" > "$2"
    chmod +x "$2"
    ;;
  'version -m '*)
    IFS=- read -r os arch variant < "$3"
    printf '%s: go1.27.5\n' "$3"
    read -r build_target < "$fixtures/build-target"
    module=github.com/hypernewbie/psi
    package=$module
    if [ "$build_target" = ./cmd/psi ] && [ ! -f "$fixtures/report-root-package" ]; then
      package=$module/cmd/psi
    fi
    printf '\tpath\t%s\n\tmod\t%s\n' "$package" "$module"
    printf '\tbuild\tGOOS=%s\n\tbuild\tGOARCH=%s\n' "$os" "$arch"
    printf '\tbuild\tCGO_ENABLED=0\n\tbuild\t-trimpath=true\n'
    printf '\tbuild\tvcs.revision=%s\n' "$(git rev-parse HEAD)"
    printf '\tbuild\tvcs.time=2026-01-01T00:00:00Z\n\tbuild\tvcs.modified=false\n'
    # Change the registration after the last archive's metadata is read.
    if [ "$os-$arch-$variant" = windows-arm64-debug ] && [ -f "$fixtures/change-backlink" ]; then
      case "$3" in
        */extract/psi.exe)
          {
            IFS= read -r backlink
            IFS= read -r other_gitdir
          } < "$fixtures/change-backlink"
          printf '%s\n' "$other_gitdir" > "$backlink"
          ;;
      esac
    fi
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

func (f releaseProofFixture) assertFailure(t *testing.T, tag, run, wantErr string) string {
	t.Helper()
	cmd := exec.Command("bash", f.script, tag, run)
	cmd.Dir = f.repo
	cmd.Env = f.env
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || !strings.Contains(string(out), wantErr) {
		t.Fatalf("want release proof failure %q, got %v\n%s", wantErr, err, out)
	}
	return string(out)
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
		{"mismatched version", "does not match cmd/psi/main.go version"},
		{"group-writable parent", "must not be group- or other-writable"},
		{"parent symlink into checkout", "must be outside the checkout"},
		{"subdirectory of checkout", "run from the Git root"},
		{"dirty tracked file", "checkout must be clean"},
		{"untracked source hidden by status config", "checkout must be clean"},
		{"untracked source hidden by ignore rules", "checkout must be clean"},
		{"untracked linked source hidden by ignore rules", "checkout must be clean"},
		{"assume-unchanged source", "cannot verify checkout with assume-unchanged or skip-worktree paths"},
		{"skip-worktree source", "cannot verify checkout with assume-unchanged or skip-worktree paths"},
		{"missing linked prefix reply", "run from the Git root"},
		{"missing linked admin", "release-proof: not inside a Git work tree"},
		{"wrong linked admin", "invalid linked worktree layout"},
		{"linked backlink with symlink and dot-dot", "invalid linked worktree layout"},
		{"NUL in linked backlink", "invalid or unreadable linked worktree gitdir backlink"},
		{"linked backlink disappears before read", "invalid or unreadable linked worktree gitdir backlink"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReleaseProofFixture(t)
			tag := releaseProofTag
			var movedBacklink string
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
				writeReleaseProofFile(t, filepath.Join(f.repo, releaseProofMainSource), "package main\n", 0o644)
			case "untracked source hidden by status config":
				f.git(t, "config", "status.showUntrackedFiles", "no")
				writeReleaseProofFile(t, filepath.Join(f.repo, "extra.go"), "package main\n", 0o644)
			case "untracked source hidden by ignore rules", "untracked linked source hidden by ignore rules":
				excludes := filepath.Join(filepath.Dir(f.repo), "git-excludes")
				writeReleaseProofFile(t, excludes, "/extra.go\n", 0o644)
				f.git(t, "config", "core.excludesFile", excludes)
				if tc.name == "untracked linked source hidden by ignore rules" {
					f = f.linkedWorktree(t, "linked")
				}
				writeReleaseProofFile(t, filepath.Join(f.repo, "extra.go"), "package main\n", 0o644)
			case "assume-unchanged source":
				f.git(t, "update-index", "--assume-unchanged", releaseProofMainSource)
			case "skip-worktree source":
				f.git(t, "update-index", "--skip-worktree", releaseProofMainSource)
			case "missing linked prefix reply":
				f = f.linkedWorktree(t, "linked")
				writeReleaseProofFile(t, filepath.Join(f.fakeBin, "git"), `#!/bin/sh
if [ "$*" = 'rev-parse --show-prefix' ]; then
  exit 0
fi
PATH=${PATH#*:} exec git "$@"
`, 0o700)
				writeReleaseProofFile(t, filepath.Join(f.fakeBin, "toolchain-unavailable"), "", 0o600)
			case "missing linked admin":
				f = f.linkedWorktree(t, "linked")
				missing := filepath.Join(filepath.Dir(f.repo), "missing admin")
				writeReleaseProofFile(t, filepath.Join(f.repo, ".git"), "gitdir: "+missing+"\n", 0o644)
			case "wrong linked admin":
				other := f.linkedWorktree(t, "other")
				f = f.linkedWorktree(t, "linked")
				gitfile, err := os.ReadFile(filepath.Join(other.repo, ".git"))
				if err != nil {
					t.Fatal(err)
				}
				writeReleaseProofFile(t, filepath.Join(f.repo, ".git"), string(gitfile), 0o644)
			case "linked backlink with symlink and dot-dot":
				other := f.linkedWorktree(t, "other")
				f = f.linkedWorktree(t, "linked")
				child := filepath.Join(other.repo, "child")
				if err := os.Mkdir(child, 0o700); err != nil {
					t.Fatal(err)
				}
				link := filepath.Join(f.repo, "link")
				if err := os.Symlink(child, link); err != nil {
					t.Fatal(err)
				}
				// Keep the symlink out of the clean-tree check so only layout can reject it.
				f.git(t, "add", "link")
				f.git(t, "-c", "user.name=Release Proof", "-c", "user.email=release-proof@example.invalid", "commit", "-qm", "fixture symlink")
				backlink := filepath.Join(f.git(t, "rev-parse", "--absolute-git-dir"), "gitdir")
				// Cleaning link/.. first would point back to f.repo instead of other.repo.
				writeReleaseProofFile(t, backlink, link+"/../.git\n", 0o644)
			case "NUL in linked backlink":
				f = f.linkedWorktree(t, "linked")
				backlink := filepath.Join(f.git(t, "rev-parse", "--absolute-git-dir"), "gitdir")
				data, err := os.ReadFile(backlink)
				if err != nil {
					t.Fatal(err)
				}
				writeReleaseProofFile(t, backlink, string(data)+"\x00", 0o644)
			case "linked backlink disappears before read":
				f = f.linkedWorktree(t, "linked")
				admin := f.git(t, "rev-parse", "--absolute-git-dir")
				movedBacklink = filepath.Join(admin, "gitdir.unavailable")
				// Remove the backlink after a successful stat, before Bash opens it.
				writeReleaseProofFile(t, filepath.Join(f.fakeBin, "stat"), `#!/bin/sh
set -eu
PATH=${PATH#*:} stat "$@"
for path do :; done
case "$path" in
  */gitdir) mv "$path" "$path.unavailable" ;;
esac
`, 0o700)
			}
			run := filepath.Join(f.parent, "run")
			out := f.assertFailure(t, tag, run, tc.wantErr)
			if tc.name == "missing linked admin" && out != tc.wantErr+"\n" {
				t.Fatalf("expected only the fixed diagnostic, got %q", out)
			}
			if movedBacklink != "" {
				if _, err := os.Lstat(movedBacklink); err != nil {
					t.Fatalf("fixture did not move the backlink after stat: %v", err)
				}
			}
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

func (f releaseProofFixture) linkedWorktree(t *testing.T, name string) releaseProofFixture {
	t.Helper()
	linked := filepath.Join(filepath.Dir(f.repo), name)
	f.git(t, "worktree", "add", "--detach", "-q", linked, "HEAD")
	f.repo = linked
	return f
}

func TestReleaseProofStopsWhenToolchainUnavailable(t *testing.T) {
	for _, checkout := range []string{"normal clone", "linked worktree with Git overrides"} {
		t.Run(checkout, func(t *testing.T) {
			f := newReleaseProofFixture(t)
			if checkout == "linked worktree with Git overrides" {
				f = f.linkedWorktree(t, "linked with spaces")
				// Admission must use the linked checkout even when the caller's
				// Git environment names a different repository and index.
				missing := filepath.Join(filepath.Dir(f.repo), "missing")
				f.env = append(f.env,
					"GIT_DIR="+filepath.Join(missing, ".git"),
					"GIT_WORK_TREE="+missing,
					"GIT_INDEX_FILE="+filepath.Join(missing, "index"),
				)
			}
			run := filepath.Join(f.parent, "run")
			writeReleaseProofFile(t, filepath.Join(f.fakeBin, "toolchain-unavailable"), "", 0o600)
			f.assertFailure(t, releaseProofTag, run, "cannot select Go toolchain")
			assertDirectoryEntries(t, f.logDir, "toolchain")
			assertDirectoryEntries(t, run, "stage", "work")
			assertDirectoryEntries(t, filepath.Join(run, "stage"))
		})
	}
}

func (f releaseProofFixture) addLicenseFixtures(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"tar", "zip", "unzip", "sha256sum"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("release packaging requires %s", tool)
		}
	}
	for _, path := range []string{"LICENSE", "internal/ac/LICENSE", "internal/loop/LICENSE", "cmd/catalog-bake/LICENSE.pi"} {
		file := filepath.Join(f.repo, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		writeReleaseProofFile(t, file, path+"\n", 0o600)
	}
	f.git(t, "add", ".")
	f.git(t, "-c", "user.name=Release Proof", "-c", "user.email=release-proof@example.invalid", "commit", "-qm", "licenses")
}

func TestReleaseProofPackagesProductionAndDebug(t *testing.T) {
	f := newReleaseProofFixture(t)
	f.addLicenseFixtures(t)

	// Like the draft workflow, invoke a copy of the proof and its helper
	// outside the checkout while building from the checkout root.
	proofDir := t.TempDir()
	for _, name := range []string{"release-proof.sh", "release-proof-go.sh"} {
		data, err := os.ReadFile(filepath.Join(filepath.Dir(f.script), name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(proofDir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := filepath.Join(f.parent, "both builds")
	cmd := exec.Command("bash", filepath.Join(proofDir, filepath.Base(f.script)), releaseProofTag, run)
	cmd.Dir = f.repo
	// Info-ZIP normally takes these options from the caller. In particular,
	// UNZIP=-p sends file contents to stdout instead of extracting the archive.
	cmd.Env = append(slices.Clone(f.env), "TAR_OPTIONS=--invalid-option", "ZIPOPT=-j", "UNZIP=-p")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("release proof with inherited archive options: %v\n%s", err, out)
	}
	assets := filepath.Join(run, "assets")
	want := []string{
		"psi_0.5.4_darwin_arm64", "psi_0.5.4_darwin_arm64.tar.gz", "psi_0.5.4_darwin_arm64_debug.tar.gz",
		"psi_0.5.4_linux_amd64", "psi_0.5.4_linux_amd64.tar.gz", "psi_0.5.4_linux_amd64_debug.tar.gz",
		"psi_0.5.4_linux_arm64", "psi_0.5.4_linux_arm64.tar.gz", "psi_0.5.4_linux_arm64_debug.tar.gz",
		"psi_0.5.4_windows_amd64.exe", "psi_0.5.4_windows_amd64.zip", "psi_0.5.4_windows_amd64_debug.zip",
		"psi_0.5.4_windows_arm64.exe", "psi_0.5.4_windows_arm64.zip", "psi_0.5.4_windows_arm64_debug.zip",
	}
	assertDirectoryEntries(t, assets, append([]string{"SHA256SUMS"}, want...)...)
	manifest, err := os.ReadFile(filepath.Join(assets, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	var manifestNames []string
	for line := range strings.SplitSeq(strings.TrimSuffix(string(manifest), "\n"), "\n") {
		_, name, _ := strings.Cut(line, "  ")
		manifestNames = append(manifestNames, name)
	}
	if !slices.Equal(manifestNames, want) {
		t.Fatalf("manifest assets = %q, want %q", manifestNames, want)
	}
	// The fixture writes a marker based on the actual linker flags, not the filename.
	for _, tc := range []struct{ asset, variant string }{
		{"psi_0.5.4_darwin_arm64.tar.gz", "production"},
		{"psi_0.5.4_darwin_arm64_debug.tar.gz", "debug"},
	} {
		cmd := exec.Command("tar", "-xOzf", filepath.Join(assets, tc.asset), "psi")
		cmd.Env = f.env
		want := "darwin-arm64-" + tc.variant + "\n"
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != want {
			t.Fatalf("%s contains %q, want %q (error: %v)", tc.asset, out, want, err)
		}
	}

	t.Run("linked registration changes before publication", func(t *testing.T) {
		linked := f.linkedWorktree(t, "linked with spaces")
		backlink := filepath.Join(linked.git(t, "rev-parse", "--absolute-git-dir"), "gitdir")
		writeReleaseProofFile(t, filepath.Join(f.fakeBin, "change-backlink"), backlink+"\n"+filepath.Join(f.repo, ".git")+"\n", 0o600)
		run := filepath.Join(f.parent, "linked build")
		linked.assertFailure(t, releaseProofTag, run, "invalid linked worktree layout")
		if info, err := os.Lstat(filepath.Join(run, "stage", "SHA256SUMS")); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("expected staged SHA256SUMS before rejection: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(run, "assets")); !os.IsNotExist(err) {
			t.Fatalf("unexpected assets state after rejection: %v", err)
		}
	})
}

func TestReleaseProofAcceptsOlderTaggedSourceWithRootCommand(t *testing.T) {
	f := newReleaseProofFixtureAt(t, "main.go")
	f.addLicenseFixtures(t)
	run := filepath.Join(f.parent, "legacy")
	cmd := exec.Command("bash", f.script, releaseProofTag, run)
	cmd.Dir, cmd.Env = f.repo, f.env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("release proof for the root command: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(run, "assets", "SHA256SUMS")); err != nil {
		t.Fatal(err)
	}
}

func TestReleaseProofRejectsRootPackageMetadataForNewCommand(t *testing.T) {
	f := newReleaseProofFixture(t)
	f.addLicenseFixtures(t)
	writeReleaseProofFile(t, filepath.Join(f.fakeBin, "report-root-package"), "", 0o600)
	run := filepath.Join(f.parent, "wrong metadata")
	f.assertFailure(t, releaseProofTag, run, "build metadata check failed")
	if _, err := os.Lstat(filepath.Join(run, "assets")); !os.IsNotExist(err) {
		t.Fatalf("unexpected assets state after rejection: %v", err)
	}
}

func TestReleaseProofIsolatesGoEnvAndStopsAfterEitherWorkerFails(t *testing.T) {
	for _, tc := range []struct {
		failTarget  string
		failVariant string
		wantLogs    []string
		wantStage   []string
	}{
		{
			failTarget: "linux/amd64", failVariant: "production",
			wantLogs:  []string{"linux-amd64-production", "linux-arm64-debug", "linux-arm64-production"},
			wantStage: []string{"psi_0.5.4_linux_arm64"},
		},
		{
			failTarget: "linux/arm64", failVariant: "production",
			wantLogs:  []string{"linux-amd64-debug", "linux-amd64-production", "linux-arm64-production"},
			wantStage: []string{"psi_0.5.4_linux_amd64"},
		},
		{
			failTarget: "linux/amd64", failVariant: "debug",
			wantLogs:  []string{"linux-amd64-debug", "linux-amd64-production", "linux-arm64-debug", "linux-arm64-production"},
			wantStage: []string{"psi_0.5.4_linux_amd64", "psi_0.5.4_linux_arm64"},
		},
	} {
		t.Run(tc.failTarget+"/"+tc.failVariant, func(t *testing.T) {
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
			failureMarker := "fail-" + strings.ReplaceAll(tc.failTarget, "/", "-") + "-" + tc.failVariant
			writeReleaseProofFile(t, filepath.Join(f.fakeBin, failureMarker), "", 0o600)
			f.assertFailure(t, releaseProofTag, run, "build failed for "+tc.failTarget+" ("+tc.failVariant+")")
			logs := append(slices.Clone(tc.wantLogs), "toolchain")
			assertDirectoryEntries(t, f.logDir, logs...)
			work := filepath.Dir(f.repo)
			for _, call := range logs {
				want := map[string]string{
					"GOTOOLCHAIN": "auto", "GOWORK": "off", "GOENV": "off",
					"GOPROXY": "off", "HTTPS_PROXY": "http://proxy.example.invalid:8080",
					"GOCACHE": filepath.Join(work, "build cache"), "GOMODCACHE": filepath.Join(work, "module cache"),
				}
				if target, isBuild := strings.CutPrefix(call, "linux-"); isBuild {
					arch, _, _ := strings.Cut(target, "-")
					want["GOOS"], want["GOARCH"], want["CGO_ENABLED"] = "linux", arch, "0"
				}
				assertProofGoEnv(t, filepath.Join(f.logDir, call), want)
			}
			assertDirectoryEntries(t, run, "stage", "work")
			assertDirectoryEntries(t, filepath.Join(run, "stage"), tc.wantStage...)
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
