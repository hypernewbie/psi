package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/managedproc"
	"github.com/hypernewbie/psi/internal/testutil"
)

type syntheticAssets struct {
	dir       string
	version   string
	revision  string
	toolchain string
	sizes     map[string]int
	digests   map[string]string
}

func writeSyntheticAssets(t *testing.T, version, revision, toolchain string, sizes map[string]int) *syntheticAssets {
	t.Helper()
	return writeSyntheticAssetsTo(t, t.TempDir(), version, revision, toolchain, sizes)
}

func writeSyntheticAssetsTo(t *testing.T, dir, version, revision, toolchain string, sizes map[string]int) *syntheticAssets {
	t.Helper()
	assets := &syntheticAssets{
		dir:       dir,
		version:   version,
		revision:  revision,
		toolchain: toolchain,
		sizes:     make(map[string]int, len(sizeTargets)),
		digests:   make(map[string]string, len(sizeTargets)),
	}
	contents := make(map[string][]byte, len(expectedAssetNames(version)))
	for index, target := range sizeTargets {
		size := sizes[target.name()]
		if size <= 0 {
			size = 256 + index*16
		}
		assets.sizes[target.name()] = size
		rawName := rawAssetName(version, target)
		content := bytes.Repeat([]byte{byte('a' + index)}, size)
		copy(content, []byte(target.name()+" "+revision))
		contents[rawName] = content
		stem := strings.TrimSuffix(rawName, ".exe")
		if target.os == "windows" {
			contents[stem+".zip"] = []byte("synthetic production archive " + target.name() + " " + revision)
			contents[stem+"_debug.zip"] = []byte("synthetic debug archive " + target.name() + " " + revision)
		} else {
			contents[stem+".tar.gz"] = []byte("synthetic production archive " + target.name() + " " + revision)
			contents[stem+"_debug.tar.gz"] = []byte("synthetic debug archive " + target.name() + " " + revision)
		}
	}
	expected := expectedAssetNames(version)
	for _, name := range expected {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, contents[name], 0o600); err != nil {
			t.Fatalf("cannot write synthetic asset %s: %v", name, err)
		}
	}
	var manifest strings.Builder
	for _, name := range expected {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("cannot read synthetic asset %s: %v", name, err)
		}
		sum := sha256.Sum256(data)
		digest := hex.EncodeToString(sum[:])
		fmt.Fprintf(&manifest, "%s  %s\n", digest, name)
		if strings.HasSuffix(name, ".exe") || (!strings.Contains(name, ".tar.gz") && !strings.HasSuffix(name, ".zip")) {
			for _, target := range sizeTargets {
				if name == rawAssetName(version, target) {
					assets.digests[target.name()] = digest
				}
			}
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(manifest.String()), 0o600); err != nil {
		t.Fatalf("cannot write synthetic manifest: %v", err)
	}
	return assets
}

func syntheticBuildInfo(assets *syntheticAssets, target sizeTarget) *debug.BuildInfo {
	return &debug.BuildInfo{
		GoVersion: assets.toolchain,
		Path:      modulePath + "/cmd/psi",
		Main:      debug.Module{Path: modulePath},
		Settings: []debug.BuildSetting{
			{Key: "GOOS", Value: target.os},
			{Key: "GOARCH", Value: target.arch},
			{Key: "CGO_ENABLED", Value: "0"},
			{Key: "-trimpath", Value: "true"},
			{Key: "vcs.revision", Value: assets.revision},
			{Key: "vcs.time", Value: "2026-01-02T03:04:05Z"},
			{Key: "vcs.modified", Value: "false"},
		},
	}
}

func syntheticBuildInfoReader(assets *syntheticAssets, mutate func(target sizeTarget, info *debug.BuildInfo)) buildInfoReader {
	return func(path string) (*debug.BuildInfo, error) {
		base := filepath.Base(path)
		for _, target := range sizeTargets {
			if base != rawAssetName(assets.version, target) {
				continue
			}
			info := syntheticBuildInfo(assets, target)
			if mutate != nil {
				mutate(target, info)
			}
			return info, nil
		}
		return nil, errors.New("unexpected build metadata path")
	}
}

func syntheticCheckoutRoot(t *testing.T, version string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "cmd", "dev"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "cmd", "psi"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"go.mod":          "module " + modulePath + "\n\ngo 1.27\n",
		"cmd/psi/main.go": "package main\n\nvar version = \"" + version + "\"\n",
		"cmd/dev/main.go": "package main\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(name)), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)
	return root
}

func candidateScript(t *testing.T, revision string) suiteScript {
	t.Helper()
	cache, modCache := tempCachePair(t)
	return suiteScript{
		cache:         cache,
		modCache:      modCache,
		cases:         allRuntimeCases(),
		revBefore:     revision,
		revAfter:      revision,
		baseValue:     100,
		adaptiveBase:  2,
		lsFilesBefore: []byte("H go.mod\x00H cmd/psi/main.go\x00"),
		lsFilesAfter:  []byte("H go.mod\x00H cmd/psi/main.go\x00"),
	}
}

func runSyntheticCandidate(t *testing.T, outDir string, assets *syntheticAssets, script suiteScript, reader buildInfoReader) (int, string, string, *recordedLaunches) {
	t.Helper()
	if script.cases == nil {
		script.cases = allRuntimeCases()
	}
	if script.revBefore == "" {
		script.revBefore = assets.revision
	}
	if script.revAfter == "" {
		script.revAfter = assets.revision
	}
	start, recorded := newSuiteStarter(t, script)
	deps := commandDeps{
		lookup:    scriptLookup(),
		start:     start,
		files:     defaultReportFileOps(),
		buildInfo: reader,
	}
	var stdout, stderr bytes.Buffer
	code := runWithDeps(context.Background(), []string{"-assets", assets.dir, "-out", outDir}, &stdout, &stderr, deps)
	return code, stdout.String(), stderr.String(), recorded
}

func assetsReportFixture(t *testing.T, assets *syntheticAssets) report {
	t.Helper()
	candidate, err := readCandidateAssets(assets.dir, assets.version, assets.revision, assets.toolchain, syntheticBuildInfoReader(assets, nil))
	if err != nil {
		t.Fatalf("valid assets rejected: %v", err)
	}
	rep := buildFixtureReport(t, fixtureOptions{
		suites:   runtimeSuiteNames(),
		revision: assets.revision,
	})
	rep.StrictBefore = true
	rep.StrictAfter = true
	rep.Candidate = &candidate
	rep.ReleaseEligible = releaseEligibility(rep)
	if err := validateReport(&rep); err != nil {
		t.Fatalf("valid candidate fixture rejected: %v", err)
	}
	return rep
}

func TestSyntheticCandidateRunPublicationReloadAndReleaseComparison(t *testing.T) {
	const version = "0.6.1"
	root := syntheticCheckoutRoot(t, version)
	oldRevision := strings.Repeat("a", 40)
	newRevision := strings.Repeat("b", 40)
	oldSizes := map[string]int{
		"linux/amd64":   1200,
		"linux/arm64":   1400,
		"darwin/arm64":  1100,
		"windows/amd64": 1300,
		"windows/arm64": 1500,
	}
	newSizes := map[string]int{
		"linux/amd64":   1250,
		"linux/arm64":   1350,
		"darwin/arm64":  1100,
		"windows/amd64": 1330,
		"windows/arm64": 1470,
	}
	oldAssets := writeSyntheticAssets(t, version, oldRevision, runtime.Version(), oldSizes)
	newAssets := writeSyntheticAssets(t, version, newRevision, runtime.Version(), newSizes)
	oldOut := filepath.Join(t.TempDir(), "old")
	newOut := filepath.Join(t.TempDir(), "new")

	code, stdout, stderr, _ := runSyntheticCandidate(t, oldOut, oldAssets, candidateScript(t, oldRevision), syntheticBuildInfoReader(oldAssets, nil))
	if code != exitOK || stderr != "" {
		t.Fatalf("old candidate exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "release candidate: eligible") {
		t.Fatalf("old candidate stdout = %q", stdout)
	}
	code, stdout, stderr, _ = runSyntheticCandidate(t, newOut, newAssets, candidateScript(t, newRevision), syntheticBuildInfoReader(newAssets, nil))
	if code != exitOK || stderr != "" {
		t.Fatalf("new candidate exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	oldReport, err := readReportFile(filepath.Join(oldOut, "report.json"))
	if err != nil {
		t.Fatalf("old report reload failed: %v", err)
	}
	newReport, err := readReportFile(filepath.Join(newOut, "report.json"))
	if err != nil {
		t.Fatalf("new report reload failed: %v", err)
	}
	for name, rep := range map[string]report{"old": oldReport, "new": newReport} {
		if rep.Candidate == nil || !rep.StrictBefore || !rep.StrictAfter || !rep.ReleaseEligible {
			t.Fatalf("%s report metadata = %+v", name, rep)
		}
		if !slices.Equal(rep.Suites, []string{"context", "markdown", "provider", "submit", "terminal"}) {
			t.Fatalf("%s suites = %v", name, rep.Suites)
		}
		if len(rep.Cases) != len(allRuntimeCases()) || *rep.Smoke {
			t.Fatalf("%s cases = %d smoke=%t", name, len(rep.Cases), *rep.Smoke)
		}
		for _, c := range rep.Cases {
			if len(c.Samples) != normalSamples {
				t.Fatalf("%s case %s samples = %d", name, c.Leaf, len(c.Samples))
			}
		}
	}
	if oldReport.Candidate.Revision != oldRevision || newReport.Candidate.Revision != newRevision {
		t.Fatalf("candidate revisions = %q/%q", oldReport.Candidate.Revision, newReport.Candidate.Revision)
	}
	checkBytes := func(rep report, sizes map[string]int) {
		t.Helper()
		for _, artifact := range rep.Candidate.Artifacts {
			if artifact.Bytes != int64(sizes[artifact.Target]) {
				t.Fatalf("%s bytes = %d, want %d", artifact.Target, artifact.Bytes, sizes[artifact.Target])
			}
		}
		for target, digest := range assetsDigestMap(t, rep.Candidate) {
			if digest == "" || target == "" {
				t.Fatalf("missing digest for %s", target)
			}
		}
	}
	checkBytes(oldReport, oldSizes)
	checkBytes(newReport, newSizes)
	rawEntries, err := os.ReadDir(filepath.Join(oldOut, "raw"))
	if err != nil || len(rawEntries) == 0 {
		t.Fatalf("raw output = %v, %v", rawEntries, err)
	}
	reportBytes, err := os.ReadFile(filepath.Join(oldOut, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(reportBytes, []byte(root)) || bytes.Contains(reportBytes, []byte(oldAssets.dir)) {
		t.Fatalf("report contains private paths")
	}

	compareStart := func(context.Context, managedproc.Spec) (childProcess, error) {
		t.Fatal("compare must not launch children")
		return nil, errors.New("must not launch")
	}
	deps := commandDeps{lookup: scriptLookup(), start: compareStart, files: defaultReportFileOps()}
	var compareOut, compareErr bytes.Buffer
	code = runWithDeps(context.Background(), []string{
		"compare",
		filepath.Join(oldOut, "report.json"),
		filepath.Join(newOut, "report.json"),
	}, &compareOut, &compareErr, deps)
	if code != exitOK || compareErr.Len() != 0 {
		t.Fatalf("compare exit=%d stdout=%q stderr=%q", code, compareOut.String(), compareErr.String())
	}
	output := compareOut.String()
	for _, want := range []string{
		"Release comparison: two eligible reports",
		"linux/amd64: old bytes=1200; new bytes=1250; diff=+50 bytes (+4.17%)",
		"linux/arm64: old bytes=1400; new bytes=1350; diff=-50 bytes (-3.57%)",
		"windows/arm64: old bytes=1500; new bytes=1470; diff=-30 bytes (-2.00%)",
		"Runtime metrics (informational; no timing threshold):",
		"BenchmarkRenderMarkdownPlain1MiB [markdown]",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("release comparison missing %q:\n%s", want, output)
		}
	}
}

func assetsDigestMap(t *testing.T, candidate *candidateInfo) map[string]string {
	t.Helper()
	result := make(map[string]string, len(candidate.Artifacts))
	for _, artifact := range candidate.Artifacts {
		result[artifact.Target] = artifact.Digest
	}
	return result
}

type strictCheckoutFixture struct {
	root   string
	gitEnv []string
	runner *runner
}

func newStrictCheckoutFixture(t *testing.T, separateAdmin bool) strictCheckoutFixture {
	t.Helper()
	parent, home := t.TempDir(), t.TempDir()
	r, err := newRunner(t.TempDir(), os.LookupEnv, managedStarter)
	if err != nil {
		t.Fatal(err)
	}
	f := strictCheckoutFixture{
		root:   filepath.Join(parent, "repo"),
		gitEnv: testutil.ChildEnv(home, map[string]string{"GIT_CONFIG_NOSYSTEM": "1"}),
		runner: r,
	}
	args := []string{"init", "-q"}
	if separateAdmin {
		args = append(args, "--separate-git-dir", filepath.Join(parent, "admin"))
	}
	f.git(t, parent, append(args, f.root)...)
	if err := os.WriteFile(filepath.Join(f.root, "tracked.txt"), []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.git(t, f.root, "add", "tracked.txt")
	f.git(t, f.root, "-c", "user.name=Perf Fixture", "-c", "user.email=perf@example.invalid", "commit", "-qm", "fixture")
	return f
}

func (f strictCheckoutFixture) git(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	cmd.Env = f.gitEnv
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %q: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f strictCheckoutFixture) linked(t *testing.T, name string) string {
	t.Helper()
	root := filepath.Join(filepath.Dir(f.root), name)
	f.git(t, f.root, "worktree", "add", "--detach", "-q", root, "HEAD")
	return root
}

func (f strictCheckoutFixture) check(t *testing.T, root string) (string, error) {
	t.Helper()
	r := f.runner
	gitEnv := append(gitEnvironment(r.lookup, r.home, r.tmp), "GIT_CONFIG_NOSYSTEM=1")
	return r.strictCheckout(t.Context(), root, gitEnv)
}

func TestStrictCheckoutAdmitsLinkedWorktree(t *testing.T) {
	f := newStrictCheckoutFixture(t, false)
	root := f.linked(t, "linked with spaces")
	want := f.git(t, f.root, "rev-parse", "HEAD")
	if got, err := f.check(t, root); err != nil || got != want {
		t.Fatalf("strictCheckout = %q, %v; want %q", got, err, want)
	}

	admin, err := filepath.EvalSymlinks(f.git(t, root, "rev-parse", "--absolute-git-dir"))
	if err != nil {
		t.Fatal(err)
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(admin, filepath.Join(resolvedRoot, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(admin, "gitdir"), []byte(relative+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := f.check(t, root); err != nil || got != want {
		t.Fatalf("strictCheckout with relative backlink = %q, %v; want %q", got, err, want)
	}
}

func TestStrictCheckoutRejectsInvalidGitfileCheckouts(t *testing.T) {
	for _, tc := range []struct {
		name          string
		separateAdmin bool
		want          string
	}{
		{name: "separate Git directory", separateAdmin: true, want: "invalid linked worktree layout"},
		{name: "wrong linked admin", want: "invalid linked worktree layout"},
		{name: "unterminated backlink", want: "invalid or unreadable linked worktree gitdir backlink"},
		{name: "hidden index entry", want: "assume-unchanged or skip-worktree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStrictCheckoutFixture(t, tc.separateAdmin)
			root := f.root
			if !tc.separateAdmin {
				root = f.linked(t, "linked")
			}
			switch tc.name {
			case "wrong linked admin":
				other := f.linked(t, "other")
				gitfile, err := os.ReadFile(filepath.Join(other, ".git"))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, ".git"), gitfile, 0o600); err != nil {
					t.Fatal(err)
				}
			case "unterminated backlink":
				backlink := filepath.Join(f.git(t, root, "rev-parse", "--absolute-git-dir"), "gitdir")
				if err := os.WriteFile(backlink, []byte(filepath.Join(root, ".git")), 0o600); err != nil {
					t.Fatal(err)
				}
			case "hidden index entry":
				f.git(t, root, "update-index", "--assume-unchanged", "tracked.txt")
			}
			if _, err := f.check(t, root); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("strictCheckout error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCandidateRunRejectsChangedLinkedRegistrationBeforePublication(t *testing.T) {
	const version = "0.6.1"
	f := newStrictCheckoutFixture(t, false)
	commandDir := filepath.Join(f.root, "cmd", "psi")
	if err := os.MkdirAll(commandDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(commandDir, "main.go"), []byte("package main\n\nvar version = \""+version+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.git(t, f.root, "add", "cmd/psi/main.go")
	f.git(t, f.root, "-c", "user.name=Perf Fixture", "-c", "user.email=perf@example.invalid", "commit", "-qm", "version")
	root := f.linked(t, "linked with spaces")
	backlink := filepath.Join(f.git(t, root, "rev-parse", "--absolute-git-dir"), "gitdir")
	revision := f.git(t, root, "rev-parse", "HEAD")
	assets := writeSyntheticAssets(t, version, revision, runtime.Version(), nil)
	start, _ := newSuiteStarter(t, candidateScript(t, revision))
	changed := false
	deps := commandDeps{
		lookup:    os.LookupEnv,
		files:     defaultReportFileOps(),
		buildInfo: syntheticBuildInfoReader(assets, nil),
		start: func(ctx context.Context, spec managedproc.Spec) (childProcess, error) {
			if spec.Path == "git" {
				spec.Env = append(spec.Env, "GIT_CONFIG_NOSYSTEM=1")
				return managedStarter(ctx, spec)
			}
			if spec.Path == "go" && spec.Args[0] == "test" && !changed {
				// Change only the backlink after the first snapshot and asset checks.
				if err := os.WriteFile(backlink, []byte(filepath.Join(f.root, ".git")+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				changed = true
			}
			return start(ctx, spec)
		},
	}
	out := filepath.Join(t.TempDir(), "candidate")
	options := suiteOptions{assets: assets.dir, assetsSet: true, out: out, outSet: true}
	var stdout bytes.Buffer
	err := executeSuite(t.Context(), runtimeSuiteNames(), options, root, deps, &stdout)
	if !changed || err == nil || !strings.Contains(err.Error(), "invalid linked worktree layout") {
		t.Fatalf("candidate run: changed backlink = %t, error = %v, stdout = %q", changed, err, stdout.String())
	}
	if _, err := os.Lstat(filepath.Join(out, "report.json")); !os.IsNotExist(err) {
		t.Fatalf("report published after linked layout changed: %v", err)
	}
}

func TestCandidateRunRejectsStrictCheckoutAndFinalSnapshot(t *testing.T) {
	const version = "0.6.1"
	cases := []struct {
		name       string
		configure  func(*suiteScript)
		wantStderr string
		skipAssets bool
	}{
		{
			name: "ignored files",
			configure: func(s *suiteScript) {
				s.statusBefore = []byte("!! ignored-file\x00")
			},
			wantStderr: "clean",
			skipAssets: true,
		},
		{
			name:       "missing prefix response",
			configure:  func(s *suiteScript) { s.prefixBefore = []byte{} },
			wantStderr: "prefix",
			skipAssets: true,
		},
		{
			name:       "empty file listing",
			configure:  func(s *suiteScript) { s.lsFilesBefore = nil },
			wantStderr: "git ls-files",
			skipAssets: true,
		},
		{
			name:       "unknown index flag after measurement",
			configure:  func(s *suiteScript) { s.lsFilesAfter = []byte("X cmd/psi/main.go\x00") },
			wantStderr: "git ls-files",
		},
		{
			name: "hidden assume-unchanged flag",
			configure: func(s *suiteScript) {
				s.lsFilesBefore = []byte("h cmd/psi/main.go\x00")
			},
			wantStderr: "assume-unchanged or skip-worktree",
			skipAssets: true,
		},
		{
			name: "hidden skip-worktree flag",
			configure: func(s *suiteScript) {
				s.lsFilesBefore = []byte("S cmd/psi/main.go\x00")
			},
			wantStderr: "assume-unchanged or skip-worktree",
			skipAssets: true,
		},
		{
			name: "failed git command",
			configure: func(s *suiteScript) {
				s.failGitStep = "ls-files-before"
			},
			wantStderr: "git ls-files",
			skipAssets: true,
		},
		{
			name: "dirty final snapshot",
			configure: func(s *suiteScript) {
				s.statusAfter = []byte(" M changed.go\x00")
			},
			wantStderr: "clean",
		},
		{
			name: "changed final HEAD",
			configure: func(s *suiteScript) {
				s.revAfter = strings.Repeat("b", 40)
			},
			wantStderr: "revision changed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			revision := strings.Repeat("a", 40)
			syntheticCheckoutRoot(t, version)
			assets := writeSyntheticAssets(t, version, revision, runtime.Version(), nil)
			script := candidateScript(t, revision)
			tc.configure(&script)
			readerCalled := false
			reader := func(path string) (*debug.BuildInfo, error) {
				readerCalled = true
				return syntheticBuildInfoReader(assets, nil)(path)
			}
			outDir := filepath.Join(t.TempDir(), "candidate")
			code, stdout, stderr, recorded := runSyntheticCandidate(t, outDir, assets, script, reader)
			if code != exitFailed {
				t.Fatalf("exit code = %d, want %d (stdout=%q stderr=%q)", code, exitFailed, stdout, stderr)
			}
			if !strings.Contains(stderr, tc.wantStderr) {
				t.Fatalf("stderr = %q, want %q", stderr, tc.wantStderr)
			}
			if _, err := os.Stat(filepath.Join(outDir, "report.json")); !os.IsNotExist(err) {
				t.Fatalf("report published after strict check failure: %v", err)
			}
			if len(recorded.specs) == 0 {
				t.Fatal("no child launches recorded")
			}
			if tc.skipAssets && readerCalled {
				t.Fatal("assets were opened after an early strict check failure")
			}
		})
	}
}

func TestCandidateRunRequiresExternalOutputAndAssets(t *testing.T) {
	const version = "0.6.1"
	revision := strings.Repeat("a", 40)
	t.Run("output inside checkout", func(t *testing.T) {
		root := syntheticCheckoutRoot(t, version)
		assets := writeSyntheticAssets(t, version, revision, runtime.Version(), nil)
		outDir := filepath.Join(root, "candidate-out")
		code, _, stderr, _ := runSyntheticCandidate(t, outDir, assets, candidateScript(t, revision), syntheticBuildInfoReader(assets, nil))
		if code != exitFailed || !strings.Contains(stderr, "outside the checkout") {
			t.Fatalf("exit=%d stderr=%q", code, stderr)
		}
		if _, err := os.Stat(filepath.Join(outDir, "report.json")); !os.IsNotExist(err) {
			t.Fatal("report published inside checkout")
		}
	})
	t.Run("assets inside checkout", func(t *testing.T) {
		root := syntheticCheckoutRoot(t, version)
		assetsDir := filepath.Join(root, "proof-assets")
		if err := os.Mkdir(assetsDir, 0o700); err != nil {
			t.Fatal(err)
		}
		assets := writeSyntheticAssetsTo(t, assetsDir, version, revision, runtime.Version(), nil)
		outDir := filepath.Join(t.TempDir(), "candidate-out")
		code, _, stderr, _ := runSyntheticCandidate(t, outDir, assets, candidateScript(t, revision), syntheticBuildInfoReader(assets, nil))
		if code != exitFailed || !strings.Contains(stderr, "assets must be outside the checkout") {
			t.Fatalf("exit=%d stderr=%q", code, stderr)
		}
	})
	t.Run("output inside assets", func(t *testing.T) {
		syntheticCheckoutRoot(t, version)
		assets := writeSyntheticAssets(t, version, revision, runtime.Version(), nil)
		outDir := filepath.Join(assets.dir, "candidate-out")
		code, _, stderr, _ := runSyntheticCandidate(t, outDir, assets, candidateScript(t, revision), syntheticBuildInfoReader(assets, nil))
		if code != exitFailed || !strings.Contains(stderr, "outside the assets directory") {
			t.Fatalf("exit=%d stderr=%q", code, stderr)
		}
	})
}

func TestSizeCommandPrintsCandidateInventory(t *testing.T) {
	const version = "0.6.1"
	revision := strings.Repeat("c", 40)
	root := syntheticCheckoutRoot(t, version)
	assets := writeSyntheticAssets(t, version, revision, runtime.Version(), map[string]int{
		"linux/amd64":   700,
		"linux/arm64":   710,
		"darwin/arm64":  720,
		"windows/amd64": 730,
		"windows/arm64": 740,
	})
	launches := 0
	start := func(_ context.Context, spec managedproc.Spec) (childProcess, error) {
		launches++
		if spec.Path == "git" && slices.Equal(spec.Args, []string{"rev-parse", "HEAD"}) {
			writeSpecOutput(t, spec, revision+"\n")
			return readyProcess(successExit()), nil
		}
		t.Errorf("unexpected size child launch: %s %v", spec.Path, spec.Args)
		return nil, errors.New("unexpected launch")
	}
	deps := commandDeps{
		lookup:    scriptLookup(),
		start:     start,
		files:     defaultReportFileOps(),
		buildInfo: syntheticBuildInfoReader(assets, nil),
	}
	var stdout, stderr bytes.Buffer
	code := runWithDeps(context.Background(), []string{"size", "-assets", assets.dir}, &stdout, &stderr, deps)
	if code != exitOK || stderr.Len() != 0 {
		t.Fatalf("size exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if launches != 1 {
		t.Fatalf("launches = %d, want 1", launches)
	}
	output := stdout.String()
	if !strings.Contains(output, "version="+version+" revision="+revision+" toolchain="+runtime.Version()) {
		t.Fatalf("size header missing:\n%s", output)
	}
	for _, target := range sizeTargets {
		name := target.name()
		want := fmt.Sprintf("%s bytes=%d digest=%s\n", name, assets.sizes[name], assets.digests[name])
		if !strings.Contains(output, want) {
			t.Fatalf("size output missing %q:\n%s", want, output)
		}
	}
	if strings.Contains(output, root) || strings.Contains(output, assets.dir) {
		t.Fatalf("size output contains private path: %s", output)
	}
}

func TestSizeHelpAndRootRequirement(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"size", "--help"}, &stdout, &stderr, mapLookup(nil), nil)
	if code != exitOK || !strings.Contains(stdout.String(), "Usage: go tool perf size -assets DIR") {
		t.Fatalf("size help code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	t.Run("requires checkout root", func(t *testing.T) {
		t.Chdir(t.TempDir())
		launches := 0
		start := func(context.Context, managedproc.Spec) (childProcess, error) {
			launches++
			return nil, errors.New("must not launch")
		}
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"size", "-assets", filepath.Join(t.TempDir(), "assets")}, &stdout, &stderr, mapLookup(nil), start)
		if code != exitFailed || launches != 0 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "checkout root") {
			t.Fatalf("size root check code=%d launches=%d stdout=%q stderr=%q", code, launches, stdout.String(), stderr.String())
		}
	})
}

func TestReadCandidateAssetsRejectsInvalidInventory(t *testing.T) {
	const version = "0.6.1"
	const revision = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	rawName := func(target sizeTarget) string { return rawAssetName(version, target) }
	archiveName := func(target sizeTarget) string {
		stem := strings.TrimSuffix(rawAssetName(version, target), ".exe")
		if target.os == "windows" {
			return stem + ".zip"
		}
		return stem + ".tar.gz"
	}
	debugArchiveName := func(target sizeTarget) string {
		stem := strings.TrimSuffix(rawAssetName(version, target), ".exe")
		if target.os == "windows" {
			return stem + "_debug.zip"
		}
		return stem + "_debug.tar.gz"
	}
	manifestPath := filepath.Join
	readManifestLines := func(t *testing.T, assets *syntheticAssets) []string {
		t.Helper()
		data, err := os.ReadFile(manifestPath(assets.dir, "SHA256SUMS"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	}
	writeManifestLines := func(t *testing.T, assets *syntheticAssets, lines []string) {
		t.Helper()
		if err := os.WriteFile(manifestPath(assets.dir, "SHA256SUMS"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	replaceManifestName := func(t *testing.T, assets *syntheticAssets, oldName, newName string) {
		t.Helper()
		lines := readManifestLines(t, assets)
		for index, line := range lines {
			fields := strings.Fields(line)
			if len(fields) == 2 && fields[1] == oldName {
				lines[index] = fields[0] + "  " + newName
				writeManifestLines(t, assets, lines)
				return
			}
		}
		t.Fatalf("manifest line for %s not found", oldName)
	}
	linuxTarget := sizeTargets[0]
	cases := []struct {
		name       string
		setup      func(t *testing.T, assets *syntheticAssets)
		infoMutate func(target sizeTarget, info *debug.BuildInfo)
		wantSubstr string
	}{
		{
			name: "raw digest corruption",
			setup: func(t *testing.T, assets *syntheticAssets) {
				file, err := os.OpenFile(manifestPath(assets.dir, rawName(linuxTarget)), os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := file.Write([]byte("corrupt")); err != nil {
					t.Fatal(err)
				}
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
			},
			wantSubstr: "digest",
		},
		{
			name: "archive digest corruption",
			setup: func(t *testing.T, assets *syntheticAssets) {
				file, err := os.OpenFile(manifestPath(assets.dir, archiveName(linuxTarget)), os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := file.Write([]byte("corrupt")); err != nil {
					t.Fatal(err)
				}
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
			},
			wantSubstr: "digest",
		},
		{
			name: "wrong revision",
			infoMutate: func(target sizeTarget, info *debug.BuildInfo) {
				if target.name() == linuxTarget.name() {
					info.Settings[4].Value = strings.Repeat("c", 40)
				}
			},
			wantSubstr: "build setting",
		},
		{
			name: "wrong toolchain",
			infoMutate: func(target sizeTarget, info *debug.BuildInfo) {
				if target.name() == linuxTarget.name() {
					info.GoVersion = "go1.0.0"
				}
			},
			wantSubstr: "toolchain",
		},
		{
			name: "missing target binary",
			setup: func(t *testing.T, assets *syntheticAssets) {
				if err := os.Remove(manifestPath(assets.dir, rawName(sizeTargets[len(sizeTargets)-1]))); err != nil {
					t.Fatal(err)
				}
			},
			wantSubstr: "15 asset files",
		},
		{
			name: "extra entry",
			setup: func(t *testing.T, assets *syntheticAssets) {
				if err := os.WriteFile(manifestPath(assets.dir, "extra.txt"), []byte("extra"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantSubstr: "15 asset files",
		},
		{
			name: "nonregular expected entry",
			setup: func(t *testing.T, assets *syntheticAssets) {
				path := manifestPath(assets.dir, archiveName(linuxTarget))
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			},
			wantSubstr: "regular files",
		},
		{
			name: "symlink expected entry",
			setup: func(t *testing.T, assets *syntheticAssets) {
				path := manifestPath(assets.dir, archiveName(linuxTarget))
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(manifestPath(assets.dir, debugArchiveName(linuxTarget)), path); err != nil {
					t.Skip("symlinks unavailable")
				}
			},
			wantSubstr: "regular files",
		},
		{
			name: "unsafe manifest name",
			setup: func(t *testing.T, assets *syntheticAssets) {
				replaceManifestName(t, assets, rawName(linuxTarget), "../escaped")
			},
			wantSubstr: "unexpected asset name",
		},
		{
			name: "mixed version",
			setup: func(t *testing.T, assets *syntheticAssets) {
				replaceManifestName(t, assets, rawName(linuxTarget), "psi_0.0.0_linux_amd64")
			},
			wantSubstr: "unexpected asset name",
		},
		{
			name: "duplicate manifest row",
			setup: func(t *testing.T, assets *syntheticAssets) {
				lines := readManifestLines(t, assets)
				first := strings.Fields(lines[0])
				second := strings.Fields(lines[1])
				lines[0] = first[0] + "  " + second[1]
				writeManifestLines(t, assets, lines)
			},
			wantSubstr: "repeats",
		},
		{
			name: "archive substitution",
			setup: func(t *testing.T, assets *syntheticAssets) {
				replaceManifestName(t, assets, archiveName(linuxTarget), debugArchiveName(linuxTarget))
			},
			wantSubstr: "repeats",
		},
		{
			name: "uppercase manifest digest",
			setup: func(t *testing.T, assets *syntheticAssets) {
				lines := readManifestLines(t, assets)
				fields := strings.Fields(lines[0])
				lines[0] = strings.ToUpper(fields[0]) + "  " + fields[1]
				writeManifestLines(t, assets, lines)
			},
			wantSubstr: "invalid digest",
		},
		{
			name: "malformed manifest",
			setup: func(t *testing.T, assets *syntheticAssets) {
				if err := os.WriteFile(manifestPath(assets.dir, "SHA256SUMS"), []byte("broken\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantSubstr: "manifest",
		},
		{
			name: "oversized manifest",
			setup: func(t *testing.T, assets *syntheticAssets) {
				if err := os.WriteFile(manifestPath(assets.dir, "SHA256SUMS"), bytes.Repeat([]byte("a"), maxManifestBytes+1), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantSubstr: "size limit",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assets := writeSyntheticAssets(t, version, revision, runtime.Version(), nil)
			if tc.setup != nil {
				tc.setup(t, assets)
			}
			reader := syntheticBuildInfoReader(assets, tc.infoMutate)
			if _, err := readCandidateAssets(assets.dir, version, revision, runtime.Version(), reader); err == nil {
				t.Fatal("invalid assets accepted")
			} else if !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantSubstr)
			}
		})
	}
}

func TestReadCandidateAssetsValidInventory(t *testing.T) {
	const version = "0.6.1"
	const revision = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	assets := writeSyntheticAssets(t, version, revision, runtime.Version(), map[string]int{
		"linux/amd64":   601,
		"linux/arm64":   602,
		"darwin/arm64":  603,
		"windows/amd64": 604,
		"windows/arm64": 605,
	})
	candidate, err := readCandidateAssets(assets.dir, version, revision, runtime.Version(), syntheticBuildInfoReader(assets, nil))
	if err != nil {
		t.Fatalf("valid inventory rejected: %v", err)
	}
	if candidate.Version != version || candidate.Revision != revision || candidate.Toolchain != runtime.Version() {
		t.Fatalf("candidate header = %+v", candidate)
	}
	if len(candidate.Artifacts) != len(sizeTargets) {
		t.Fatalf("artifacts = %+v", candidate.Artifacts)
	}
	for index, artifact := range candidate.Artifacts {
		target := sizeTargets[index].name()
		if artifact.Target != target || artifact.Bytes != int64(assets.sizes[target]) || artifact.Digest != assets.digests[target] {
			t.Fatalf("artifact %d = %+v, want target=%s bytes=%d digest=%s", index, artifact, target, assets.sizes[target], assets.digests[target])
		}
	}
}

func TestCheckCandidateBuildInfoRejectsContractViolations(t *testing.T) {
	const version = "0.6.1"
	const revision = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	assets := writeSyntheticAssets(t, version, revision, runtime.Version(), nil)
	target := sizeTargets[0]
	base := func() *debug.BuildInfo {
		return syntheticBuildInfo(assets, target)
	}
	if err := checkCandidateBuildInfo(base(), target, revision, runtime.Version()); err != nil {
		t.Fatalf("valid metadata rejected: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*debug.BuildInfo)
	}{
		{name: "wrong Go version", mutate: func(i *debug.BuildInfo) { i.GoVersion = "go1.0.0" }},
		{name: "legacy root package path", mutate: func(i *debug.BuildInfo) { i.Path = modulePath }},
		{name: "wrong module path", mutate: func(i *debug.BuildInfo) { i.Main.Path = "example.invalid/other" }},
		{name: "wrong GOOS", mutate: func(i *debug.BuildInfo) { i.Settings[0].Value = "plan9" }},
		{name: "wrong GOARCH", mutate: func(i *debug.BuildInfo) { i.Settings[1].Value = "mips" }},
		{name: "cgo enabled", mutate: func(i *debug.BuildInfo) { i.Settings[2].Value = "1" }},
		{name: "trimpath disabled", mutate: func(i *debug.BuildInfo) { i.Settings[3].Value = "false" }},
		{name: "wrong revision", mutate: func(i *debug.BuildInfo) { i.Settings[4].Value = strings.Repeat("b", 40) }},
		{name: "modified stamp", mutate: func(i *debug.BuildInfo) { i.Settings[6].Value = "true" }},
		{name: "empty VCS time", mutate: func(i *debug.BuildInfo) { i.Settings[5].Value = "" }},
		{name: "duplicate setting", mutate: func(i *debug.BuildInfo) {
			i.Settings = append(i.Settings, debug.BuildSetting{Key: "GOOS", Value: target.os})
		}},
		{name: "duplicate VCS time", mutate: func(i *debug.BuildInfo) {
			i.Settings = append(i.Settings, debug.BuildSetting{Key: "vcs.time", Value: "2026-01-02T03:04:05Z"})
		}},
		{name: "missing setting", mutate: func(i *debug.BuildInfo) {
			i.Settings = i.Settings[1:]
		}},
		{name: "missing VCS time", mutate: func(i *debug.BuildInfo) {
			filtered := i.Settings[:0]
			for _, setting := range i.Settings {
				if setting.Key != "vcs.time" {
					filtered = append(filtered, setting)
				}
			}
			i.Settings = filtered
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info := base()
			tc.mutate(info)
			if err := checkCandidateBuildInfo(info, target, revision, runtime.Version()); err == nil {
				t.Fatal("invalid build metadata accepted")
			}
		})
	}
}

func TestReportReleaseStatusIsDerivedAndValidated(t *testing.T) {
	const version = "0.6.1"
	const revision = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	assets := writeSyntheticAssets(t, version, revision, runtime.Version(), nil)
	eligible := assetsReportFixture(t, assets)
	if !eligible.ReleaseEligible {
		t.Fatal("fixture report is not eligible")
	}
	cases := []struct {
		name   string
		mutate func(*report)
	}{
		{name: "diagnostic claims release", mutate: func(r *report) {
			*r = buildFixtureReport(t, fixtureOptions{})
			r.ReleaseEligible = true
		}},
		{name: "eligible label false", mutate: func(r *report) { r.ReleaseEligible = false }},
		{name: "strict check false", mutate: func(r *report) { r.StrictBefore = false }},
		{name: "candidate revision mismatch", mutate: func(r *report) { r.Candidate.Revision = strings.Repeat("b", 40) }},
		{name: "candidate toolchain mismatch", mutate: func(r *report) { r.Candidate.Toolchain = "go1.0.0" }},
		{name: "candidate invalid version", mutate: func(r *report) { r.Candidate.Version = "v0.6.1" }},
		{name: "candidate missing target", mutate: func(r *report) { r.Candidate.Artifacts = r.Candidate.Artifacts[:len(r.Candidate.Artifacts)-1] }},
		{name: "candidate duplicate target", mutate: func(r *report) {
			r.Candidate.Artifacts[1].Target = r.Candidate.Artifacts[0].Target
		}},
		{name: "candidate invalid digest", mutate: func(r *report) { r.Candidate.Artifacts[0].Digest = "ABC" }},
		{name: "candidate zero bytes", mutate: func(r *report) { r.Candidate.Artifacts[0].Bytes = 0 }},
		{name: "candidate with CGO enabled claims release", mutate: func(r *report) { r.Runtime.CGO = new(true) }},
		{name: "candidate with unexpected tags claims release", mutate: func(r *report) {
			r.Runtime.Tags = []string{"other"}
		}},
		{name: "candidate with wrong concurrency claims release", mutate: func(r *report) { r.Runtime.Concurrency = 2 }},
		{name: "candidate subset suite claims release", mutate: func(r *report) {
			*r = buildFixtureReport(t, fixtureOptions{suites: []string{"markdown"}, revision: revision})
			candidate, err := readCandidateAssets(assets.dir, version, revision, runtime.Version(), syntheticBuildInfoReader(assets, nil))
			if err != nil {
				t.Fatal(err)
			}
			r.StrictBefore, r.StrictAfter = true, true
			r.Candidate = &candidate
			r.ReleaseEligible = true
		}},
		{name: "dirty candidate claims release", mutate: func(r *report) {
			r.DirtyBefore = new(true)
			r.DirtyAfter = new(true)
			r.ReleaseEligible = true
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep := eligible
			rep.Candidate = cloneCandidate(rep.Candidate)
			rep.Cases = append([]reportCase(nil), rep.Cases...)
			rep.Suites = append([]string(nil), rep.Suites...)
			tc.mutate(&rep)
			if err := validateReport(&rep); err == nil {
				t.Fatal("invalid release report accepted")
			}
		})
	}
}

func cloneCandidate(candidate *candidateInfo) *candidateInfo {
	if candidate == nil {
		return nil
	}
	clone := *candidate
	clone.Artifacts = append([]candidateArtifact(nil), candidate.Artifacts...)
	return &clone
}

func TestCompareReportsReleaseCompatibility(t *testing.T) {
	const version = "0.6.1"
	const revision = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	assets := writeSyntheticAssets(t, version, revision, runtime.Version(), nil)
	oldReport := assetsReportFixture(t, assets)
	newReport := assetsReportFixture(t, assets)
	cases := []struct {
		name   string
		mutate func(*report, *report)
	}{
		{name: "candidate versus diagnostic", mutate: func(_, n *report) {
			n.Candidate = nil
			n.StrictBefore = false
			n.StrictAfter = false
			n.ReleaseEligible = false
		}},
		{name: "different toolchains", mutate: func(_, n *report) { n.Candidate.Toolchain = "go1.99.0" }},
		{name: "different target sets", mutate: func(_, n *report) { n.Candidate.Artifacts[0].Target = "plan9/amd64" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			oldCopy := oldReport
			newCopy := newReport
			oldCopy.Candidate = cloneCandidate(oldReport.Candidate)
			newCopy.Candidate = cloneCandidate(newReport.Candidate)
			tc.mutate(&oldCopy, &newCopy)
			var out bytes.Buffer
			err := compareReports(oldCopy, newCopy, &out)
			if !errors.Is(err, errIncompatibleReport) {
				t.Fatalf("error = %v, want incompatible report", err)
			}
			if out.Len() != 0 {
				t.Fatalf("output written before compatibility failure: %q", out.String())
			}
		})
	}
	t.Run("version and digest differences compare bytes", func(t *testing.T) {
		oldCopy := oldReport
		newCopy := newReport
		oldCopy.Candidate = cloneCandidate(oldReport.Candidate)
		newCopy.Candidate = cloneCandidate(newReport.Candidate)
		newCopy.Candidate.Version = "0.6.2"
		for index := range newCopy.Candidate.Artifacts {
			newCopy.Candidate.Artifacts[index].Digest = strings.Repeat("f", 64)
		}
		var out bytes.Buffer
		if err := compareReports(oldCopy, newCopy, &out); err != nil {
			t.Fatalf("comparison failed: %v", err)
		}
		output := out.String()
		if !strings.Contains(output, "new candidate version=0.6.2") {
			t.Fatalf("missing candidate metadata:\n%s", output)
		}
		for _, target := range sizeTargets {
			want := fmt.Sprintf("%s: old bytes=%d; new bytes=%d; diff=0 bytes (0.00%%)", target.name(), oldReport.Candidate.Artifacts[indexOfTarget(t, target.name())].Bytes, oldReport.Candidate.Artifacts[indexOfTarget(t, target.name())].Bytes)
			if !strings.Contains(output, want) {
				t.Fatalf("output missing %q:\n%s", want, output)
			}
		}
	})
}

func indexOfTarget(t *testing.T, name string) int {
	t.Helper()
	for index, target := range sizeTargets {
		if target.name() == name {
			return index
		}
	}
	t.Fatalf("unknown target %s", name)
	return -1
}

func TestRunWithoutSuiteRunsAllRuntimeSuites(t *testing.T) {
	chdirToCheckoutRoot(t)
	cache, modCache := tempCachePair(t)
	script := suiteScript{
		cache:        cache,
		modCache:     modCache,
		cases:        allRuntimeCases(),
		baseValue:    100,
		adaptiveBase: 2,
	}
	outDir := filepath.Join(t.TempDir(), "all")
	start, _ := newSuiteStarter(t, script)
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"-smoke", "-out", outDir}, &stdout, &stderr, scriptLookup(), start)
	if code != exitOK {
		t.Fatalf("all-suite smoke exit=%d stderr=%q", code, stderr.String())
	}
	rep, err := readReportFile(filepath.Join(outDir, "report.json"))
	if err != nil {
		t.Fatalf("all-suite report invalid: %v", err)
	}
	if !slices.Equal(rep.Suites, []string{"context", "markdown", "provider", "submit", "terminal"}) {
		t.Fatalf("suites = %v", rep.Suites)
	}
	if len(rep.Cases) != len(allRuntimeCases()) || !*rep.Smoke || rep.Candidate != nil || rep.ReleaseEligible {
		t.Fatalf("all-suite report = suites=%v cases=%d smoke=%t candidate=%v eligible=%t", rep.Suites, len(rep.Cases), *rep.Smoke, rep.Candidate, rep.ReleaseEligible)
	}
	for _, c := range rep.Cases {
		if len(c.Samples) != smokeSamples || c.Samples[0].Iterations != 1 {
			t.Fatalf("case %s samples = %+v", c.Leaf, c.Samples)
		}
	}
	if !strings.Contains(stdout.String(), "diagnostic run") {
		t.Fatalf("stdout = %q", stdout.String())
	}

	// With no arguments the tool also runs all five runtime suites.
	start, _ = newSuiteStarter(t, script)
	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), nil, &stdout, &stderr, scriptLookup(), start)
	if code != exitOK {
		t.Fatalf("bare run exit=%d stderr=%q", code, stderr.String())
	}
	for _, suite := range runtimeSuiteNames() {
		if !strings.Contains(stdout.String(), "["+suite) {
			t.Fatalf("bare summary missing suite %s:\n%s", suite, stdout.String())
		}
	}
}

func TestReadMainVersionRequiresSingleAnchoredDeclaration(t *testing.T) {
	cases := []struct {
		name    string
		mainGo  string
		want    string
		wantErr bool
	}{
		{name: "valid", mainGo: "package main\n\nvar version = \"1.2.3\"\n", want: "1.2.3"},
		{name: "valid with CRLF", mainGo: "package main\r\nvar version = \"1.2.3\"\r\n", want: "1.2.3"},
		{name: "missing", mainGo: "package main\n", wantErr: true},
		{name: "non-numeric", mainGo: "package main\nvar version = \"v1.2.3\"\n", wantErr: true},
		{name: "not anchored", mainGo: "package main\n// var version = \"1.2.3\"\nvar version = \"1.2.3\"\n", want: "1.2.3"},
		{name: "duplicate", mainGo: "package main\nvar version = \"1.2.3\"\nvar version = \"1.2.4\"\n", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			commandDir := filepath.Join(root, "cmd", "psi")
			if err := os.MkdirAll(commandDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(commandDir, "main.go"), []byte(tc.mainGo), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := readMainVersion(root)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("version = %q, want error", got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("version = %q, err = %v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestCandidateOutputResolvesParentSymlinksOutsideCheckout(t *testing.T) {
	const version = "0.6.1"
	revision := strings.Repeat("a", 40)
	root := syntheticCheckoutRoot(t, version)
	assets := writeSyntheticAssets(t, version, revision, runtime.Version(), nil)
	linkParent := filepath.Join(t.TempDir(), "inside-link")
	if err := os.Symlink(root, linkParent); err != nil {
		t.Skip("symlinks unavailable")
	}
	outDir := filepath.Join(linkParent, "candidate-out")
	code, _, stderr, _ := runSyntheticCandidate(t, outDir, assets, candidateScript(t, revision), syntheticBuildInfoReader(assets, nil))
	if code != exitFailed || !strings.Contains(stderr, "outside the checkout") {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
}
