package testutil

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func draftReleaseSteps(t *testing.T) []releaseWorkflowStep {
	t.Helper()
	workflow := readReleaseWorkflow(t, "release.yml")
	requireManualTagInput(t, workflow)
	push := workflow.On["push"]
	if len(workflow.On) != 2 || len(push.Branches) != 0 || !slices.Equal(push.Tags, []string{"v[0-9]+.[0-9]+.[0-9]+"}) {
		t.Fatal("only version tag pushes and manual dispatches should trigger release")
	}
	draft, ok := workflow.Jobs["draft"]
	if !ok || len(workflow.Jobs) != 1 || len(workflow.Permissions) != 0 ||
		!maps.Equal(draft.Permissions, map[string]string{"contents": "write"}) {
		t.Fatal("only the draft job should have release write permissions")
	}
	if !strings.Contains(draft.If, "github.event.created") || !strings.Contains(draft.If, "github.ref_type == 'tag'") {
		t.Fatal("tag updates and deletions must not start the draft job")
	}
	const tag = "${{ inputs.tag || github.ref_name }}"
	if draft.Env["TAG"] != tag || workflow.Concurrency.Group != "release-"+tag {
		t.Fatal("automatic and manual runs must share the same tag and concurrency group")
	}
	// No Actions artifact may expose the assets before the draft is published.
	if len(draft.Steps) != 5 {
		t.Fatal("expected only checkout, tag selection, setup-go, proof, and draft steps")
	}
	checkout, source, setup, proof, publish := draft.Steps[0], draft.Steps[1], draft.Steps[2], draft.Steps[3], draft.Steps[4]
	assertPinnedAction(t, checkout.Uses, "actions/checkout")
	assertPinnedAction(t, setup.Uses, "actions/setup-go")
	if checkout.With["fetch-depth"] != 0 {
		t.Fatal("tag lookup and ancestry checks require full history")
	}
	if checkout.With["persist-credentials"] != false || setup.With["cache"] != false {
		t.Fatal("draft builds must not persist checkout credentials or cache modules")
	}
	for _, step := range []releaseWorkflowStep{source, proof, publish} {
		if step.Uses != "" || strings.Contains(step.Run, "${{") || step.Env["TAG"] != "" {
			t.Fatal("shell steps must receive the tag through the environment")
		}
	}
	for _, step := range draft.Steps[:4] {
		if _, hasToken := step.Env["GH_TOKEN"]; hasToken {
			t.Fatal("only the draft step should receive GH_TOKEN")
		}
	}
	if publish.Env["GH_TOKEN"] != "${{ github.token }}" {
		t.Fatal("only the upload step should receive the release token")
	}
	return draft.Steps
}

func runDraftShellStep(t *testing.T, code, dir string, env []string) (string, error) {
	t.Helper()
	script := filepath.Join(t.TempDir(), "step.sh")
	writeReleaseProofFile(t, script, code, 0o600)
	cmd := exec.Command("bash", script)
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (f releaseProofFixture) stageReleaseOwners(t *testing.T, owners string) {
	t.Helper()
	dir := filepath.Join(f.repo, ".github")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeReleaseProofFile(t, filepath.Join(dir, "RELEASE_OWNERS"), owners, 0o600)
	f.git(t, "add", ".github/RELEASE_OWNERS")
}

func TestDraftReleaseRequiresBothActorsOnCurrentDefaultBranch(t *testing.T) {
	steps := draftReleaseSteps(t)
	f := newReleaseProofFixture(t)
	missing := f.git(t, "rev-parse", "HEAD")
	commitOwners := func(owners string) string {
		t.Helper()
		f.stageReleaseOwners(t, owners)
		f.git(t, "-c", "user.name=Release Proof", "-c", "user.email=release-proof@example.invalid", "commit", "-qm", "update owners")
		return f.git(t, "rev-parse", "HEAD")
	}
	// Both the tag and the original dispatch predate the removal of former.
	original := commitOwners("lead\nformer\n")
	f.git(t, "tag", releaseProofTag)
	current := commitOwners("lead\nformer-backup\n")
	malformed := commitOwners("lead\n*\n")
	f.git(t, "checkout", "-q", "--detach", original)
	for _, tc := range []struct {
		name, tip, ref, actor, triggeringActor string
	}{
		{"removed pusher", current, "refs/tags/" + releaseProofTag, "former", "lead"},
		{"removed dispatcher", current, "refs/heads/main", "former", "lead"},
		{"unauthorized rerun", current, "refs/heads/main", "lead", "former"},
		{"missing file", missing, "refs/heads/main", "lead", "lead"},
		{"invalid line after match", malformed, "refs/heads/main", "lead", "lead"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.git(t, "update-ref", "refs/remotes/origin/main", tc.tip)
			event := "workflow_dispatch"
			if strings.HasPrefix(tc.ref, "refs/tags/") {
				event = "push"
			}
			root := t.TempDir()
			env := append(slices.Clone(f.gitEnv), "DEFAULT_BRANCH=main", "GITHUB_SHA="+original,
				"GITHUB_EVENT_NAME="+event, "GITHUB_REF="+tc.ref, "TAG="+releaseProofTag,
				"GITHUB_ACTOR="+tc.actor, "GITHUB_TRIGGERING_ACTOR="+tc.triggeringActor,
				"RUNNER_TEMP="+root, "GITHUB_OUTPUT="+filepath.Join(root, "output"))
			out, err := runDraftShellStep(t, steps[1].Run, f.repo, env)
			if err == nil || !strings.Contains(out, "RELEASE_OWNERS") {
				t.Fatalf("expected owner check to stop release, got %v\n%s", err, out)
			}
			assertDirectoryEntries(t, root)
		})
	}
}

func TestDraftReleaseUsesOnlyAnExistingTagFromDefaultBranchHistory(t *testing.T) {
	steps := draftReleaseSteps(t)
	f := newReleaseProofFixture(t)
	candidate := f.git(t, "rev-parse", "HEAD")
	f.git(t, "-c", "user.name=Release Proof", "-c", "user.email=release-proof@example.invalid", "tag", "-a", releaseProofTag, "-m", "candidate")
	tagOID := f.git(t, "rev-parse", "refs/tags/"+releaseProofTag)
	// The tagged source predates the verifier. It must still use the proof
	// from the default branch, not the files in the working directory.
	scripts := filepath.Join(f.repo, "scripts")
	if err := os.Mkdir(scripts, 0o700); err != nil {
		t.Fatal(err)
	}
	writeReleaseProofFile(t, filepath.Join(scripts, "release-proof.sh"), `set -eu
[ "$1" = "$TAG" ]
mkdir -p "$2/assets"
bash "${0%/*}/release-proof-go.sh" > "$2/assets/SHA256SUMS"
`, 0o600)
	writeReleaseProofFile(t, filepath.Join(scripts, "release-proof-go.sh"), "git rev-parse HEAD\n", 0o600)
	f.stageReleaseOwners(t, "Lead\nsecond-owner\n")
	f.git(t, "add", "scripts")
	f.git(t, "-c", "user.name=Release Proof", "-c", "user.email=release-proof@example.invalid", "commit", "-qm", "default branch tip")
	tip := f.git(t, "rev-parse", "HEAD")
	f.git(t, "update-ref", "refs/remotes/origin/main", tip)
	f.git(t, "update-ref", "refs/heads/refs/tags/v9.1.0", candidate)
	// A later commit has a different verifier. It is not part of the
	// fetched default branch and cannot authorize its own tag.
	writeReleaseProofFile(t, filepath.Join(scripts, "release-proof.sh"), "exit 1\n", 0o600)
	f.git(t, "-c", "user.name=Release Proof", "-c", "user.email=release-proof@example.invalid", "commit", "-qam", "other verifier")
	other := f.git(t, "rev-parse", "HEAD")
	f.git(t, "tag", "v9.0.0")
	for _, tc := range []struct {
		name, event, ref, sha, tag, wantError string
	}{
		{"other branch dispatch", "workflow_dispatch", "refs/heads/other", tip, releaseProofTag, "run this workflow from the default branch"},
		{"invalid tag", "workflow_dispatch", "refs/heads/main", tip, "main", "tag must match vX.Y.Z"},
		{"branch resembling a tag ref", "workflow_dispatch", "refs/heads/main", tip, "v9.1.0", "expected a pushed tag"},
		{"unmerged dispatch", "workflow_dispatch", "refs/heads/main", tip, "v9.0.0", "not in the default branch history"},
		{"manual retry", "workflow_dispatch", "refs/heads/main", tip, releaseProofTag, ""},
		{"unmerged push", "push", "refs/tags/v9.0.0", other, "v9.0.0", "not in the default branch history"},
		{"moved before checkout", "push", "refs/tags/" + releaseProofTag, tip, releaseProofTag, "tag changed since push"},
		{"push with commit SHA", "push", "refs/tags/" + releaseProofTag, candidate, releaseProofTag, ""},
		{"push with annotated tag SHA", "push", "refs/tags/" + releaseProofTag, tagOID, releaseProofTag, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.git(t, "checkout", "-q", "--detach", other)
			root := t.TempDir()
			outputFile := filepath.Join(root, "output")
			env := append(slices.Clone(f.gitEnv), "DEFAULT_BRANCH=main", "GITHUB_SHA="+tc.sha,
				"GITHUB_EVENT_NAME="+tc.event, "RUNNER_TEMP="+root,
				"GITHUB_ACTOR=lead", "GITHUB_TRIGGERING_ACTOR=second-owner",
				"TAG="+tc.tag, "GITHUB_REF="+tc.ref, "GITHUB_OUTPUT="+outputFile)
			out, err := runDraftShellStep(t, steps[1].Run, f.repo, env)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(out, tc.wantError) {
					t.Fatalf("want failure %q, got %v\n%s", tc.wantError, err, out)
				}
				if head := f.git(t, "rev-parse", "HEAD"); head != other {
					t.Fatalf("rejected tag changed HEAD to %s", head)
				}
				return
			}
			if err != nil {
				t.Fatalf("source selection failed: %v\n%s", err, out)
			}
			if head := f.git(t, "rev-parse", "HEAD"); head != candidate {
				t.Fatalf("HEAD = %s, want tagged commit %s", head, candidate)
			}
			if got, err := os.ReadFile(outputFile); err != nil || string(got) != "tag-oid="+tagOID+"\n" {
				t.Fatalf("tag identity output = %q, %v", got, err)
			}
			shaTool, err := exec.LookPath("sha256sum")
			if err != nil {
				t.Skip("draft release requires sha256sum")
			}
			env = append(env, "PATH="+filepath.Dir(shaTool)+":/usr/bin:/bin")
			if out, err := runDraftShellStep(t, steps[3].Run, f.repo, env); err != nil {
				t.Fatalf("proof failed: %v\n%s", err, out)
			}
			// The fixture verifier writes HEAD into the manifest. Its digest
			// must bind the upload to the tagged source, not the branch tip.
			want := fmt.Sprintf("%x  SHA256SUMS\n", sha256.Sum256([]byte(candidate+"\n")))
			if got, err := os.ReadFile(filepath.Join(root, "proof", "manifest.sha256")); err != nil || string(got) != want {
				t.Fatalf("manifest digest = %q, want %q: %v", got, want, err)
			}
		})
	}
}

func TestDraftReleaseUploadsOnlyVerifiedFilesToAnUnusedTag(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the draft shell step targets Ubuntu")
	}
	shaTool, err := exec.LookPath("sha256sum")
	if err != nil {
		t.Skip("draft release requires sha256sum")
	}
	steps := draftReleaseSteps(t)
	for _, tc := range []struct {
		name, data, existing, remoteOID, wantError string
	}{
		{"corrupt asset", "corrupt", "", "original", "FAILED"},
		{"truncated manifest", "verified", "", "original", "FAILED"},
		{"existing draft", "verified", releaseProofTag, "original", "already exists"},
		{"incomplete release list", "verified", "unavailable", "original", "could not fetch next page"},
		{"moved tag", "verified", "", "moved", "tag changed"},
		{"new draft", "verified", "v0.1.0", "original", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			assets := filepath.Join(root, "proof", "assets")
			if err := os.MkdirAll(assets, 0o700); err != nil {
				t.Fatal(err)
			}
			writeReleaseProofFile(t, filepath.Join(assets, "psi-test"), tc.data, 0o600)
			writeReleaseProofFile(t, filepath.Join(assets, "not-in-manifest"), "unverified", 0o600)
			manifest := fmt.Sprintf("%x  psi-test\n", sha256.Sum256([]byte("verified")))
			writeReleaseProofFile(t, filepath.Join(assets, "SHA256SUMS"), manifest, 0o600)
			verifiedManifest := manifest
			if tc.name == "truncated manifest" {
				// The remaining line still passes sha256sum -c by itself.
				verifiedManifest += fmt.Sprintf("%x  omitted\n", sha256.Sum256(nil))
			}
			proofSum := fmt.Sprintf("%x  SHA256SUMS\n", sha256.Sum256([]byte(verifiedManifest)))
			writeReleaseProofFile(t, filepath.Join(root, "proof", "manifest.sha256"), proofSum, 0o600)
			writeReleaseProofFile(t, filepath.Join(root, "gh"), `#!/bin/sh
set -eu
case "$1 $2" in
  'api --paginate')
    if [ "$EXISTING_TAG" = unavailable ]; then
      printf '%s\n' v0.1.0
      printf '%s\n' 'could not fetch next page' >&2
      exit 1
    fi
    printf '%s\n' "$EXISTING_TAG"
    ;;
  "api repos/$GITHUB_REPOSITORY/git/ref/tags/$TAG") printf '%s\n' "$REMOTE_TAG_OID" ;;
  'release create') printf '%s\n' "$@" > "$RUNNER_TEMP/create-args" ;;
  *) exit 1 ;;
esac
`, 0o700)
			env := append(ChildEnv(root, nil), "PATH="+root+":"+filepath.Dir(shaTool)+":/usr/bin:/bin",
				"RUNNER_TEMP="+root, "GITHUB_REPOSITORY=example/project", "TAG="+releaseProofTag,
				"TAG_OID=original", "EXISTING_TAG="+tc.existing, "REMOTE_TAG_OID="+tc.remoteOID, "LC_ALL=C")
			out, err := runDraftShellStep(t, steps[4].Run, root, env)
			created, readErr := os.ReadFile(filepath.Join(root, "create-args"))
			if tc.wantError != "" {
				if err == nil || !strings.Contains(out, tc.wantError) || !os.IsNotExist(readErr) {
					t.Fatalf("want failure %q without draft creation, got %v, create log error %v\n%s", tc.wantError, err, readErr, out)
				}
				return
			}
			if err != nil || readErr != nil {
				t.Fatalf("draft creation failed: %v, %v\n%s", err, readErr, out)
			}
			want := []string{"release", "create", releaseProofTag, "SHA256SUMS", "./psi-test", "--repo", "example/project", "--verify-tag", "--draft", "--title", releaseProofTag, "--generate-notes"}
			if got := strings.Split(strings.TrimSpace(string(created)), "\n"); !slices.Equal(got, want) {
				t.Fatalf("draft command = %q, want %q", got, want)
			}
		})
	}
}

func TestSelectReleaseDispatchesOnlyTheChosenVersionTag(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the release picker targets Unix hosts")
	}
	script, err := filepath.Abs("../../scripts/select-release.sh")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeReleaseProofFile(t, filepath.Join(root, "gh"), `#!/bin/sh
set -eu
case "$1" in
  api) printf '%s\n' v9.2.0-rc1 v9.1.0 v9.0.0 ;;
  workflow) printf '%s\n' "$*" ;;
  *) exit 1 ;;
esac
`, 0o700)
	for _, tc := range []struct {
		input, wantDispatch string
	}{
		{"3\n", ""},
		{"2\n", "workflow run release.yml --repo github.com/hypernewbie/psi --raw-field tag=v9.0.0"},
	} {
		cmd := exec.Command("bash", script)
		cmd.Env = append(ChildEnv(root, nil), "PATH="+root+":/usr/bin:/bin")
		cmd.Stdin = strings.NewReader(tc.input)
		var menu strings.Builder
		cmd.Stderr = &menu
		out, err := cmd.Output()
		if err != nil || strings.TrimSpace(string(out)) != tc.wantDispatch {
			t.Fatalf("selection %q dispatched %q with error %v\n%s", tc.input, out, err, menu.String())
		}
		if strings.Contains(menu.String(), "v9.2.0-rc1") || !strings.Contains(menu.String(), "v9.0.0") {
			t.Fatalf("unexpected tag menu:\n%s", menu.String())
		}
	}
}
