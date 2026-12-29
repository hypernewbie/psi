package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
)

const maxManifestBytes = 64 << 10
const maxWorktreeBacklinkBytes = 64 << 10

// sizeTarget is one release-proof build target.
type sizeTarget struct {
	os   string
	arch string
}

func (t sizeTarget) name() string {
	return t.os + "/" + t.arch
}

// sizeTargets mirrors the target order in scripts/release-proof.sh.
var sizeTargets = []sizeTarget{
	{os: "linux", arch: "amd64"},
	{os: "linux", arch: "arm64"},
	{os: "darwin", arch: "arm64"},
	{os: "windows", arch: "amd64"},
	{os: "windows", arch: "arm64"},
}

type candidateArtifact struct {
	Target string `json:"target"`
	Digest string `json:"digest"`
	Bytes  int64  `json:"bytes"`
}

type candidateInfo struct {
	Version   string              `json:"version"`
	Revision  string              `json:"revision"`
	Toolchain string              `json:"toolchain"`
	Artifacts []candidateArtifact `json:"artifacts"`
}

type buildInfoReader func(path string) (*debug.BuildInfo, error)

func readBuildInfoFile(path string) (*debug.BuildInfo, error) {
	return buildinfo.ReadFile(path)
}

func (d commandDeps) buildInfoFor() buildInfoReader {
	if d.buildInfo != nil {
		return d.buildInfo
	}
	return readBuildInfoFile
}

var (
	numericVersionPattern  = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	mainVersionLinePattern = regexp.MustCompile(`^var version = "([0-9]+\.[0-9]+\.[0-9]+)"$`)
)

func isNumericVersion(value string) bool {
	return numericVersionPattern.MatchString(value)
}

func isLowerHex(value string) bool {
	if value == "" {
		return false
	}
	for index := 0; index < len(value); index++ {
		c := value[index]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// readMainVersion mirrors the anchored version declaration check used by
// scripts/release-proof.sh.
func readMainVersion(root string) (string, error) {
	data, err := os.ReadFile(filepath.Join(root, "main.go"))
	if err != nil {
		return "", errors.New("cannot read main.go version declaration")
	}
	var version string
	count := 0
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSuffix(line, "\r")
		matches := mainVersionLinePattern.FindStringSubmatch(line)
		if matches == nil {
			continue
		}
		count++
		version = matches[1]
	}
	if count != 1 {
		return "", errors.New("main.go must declare exactly one numeric version line")
	}
	return version, nil
}

func rawAssetName(version string, target sizeTarget) string {
	stem := fmt.Sprintf("psi_%s_%s_%s", version, target.os, target.arch)
	if target.os == "windows" {
		return stem + ".exe"
	}
	return stem
}

func expectedAssetNames(version string) []string {
	names := make([]string, 0, len(sizeTargets)*3)
	for _, target := range sizeTargets {
		stem := fmt.Sprintf("psi_%s_%s_%s", version, target.os, target.arch)
		if target.os == "windows" {
			names = append(names, stem+".exe", stem+".zip", stem+"_debug.zip")
		} else {
			names = append(names, stem, stem+".tar.gz", stem+"_debug.tar.gz")
		}
	}
	slices.Sort(names)
	return names
}

func readBoundedManifest(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("asset manifest must be a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open asset manifest")
	}
	data, readErr := io.ReadAll(io.LimitReader(file, maxManifestBytes+1))
	closeErr := file.Close()
	if readErr != nil || closeErr != nil {
		return nil, errors.New("cannot read asset manifest")
	}
	if len(data) > maxManifestBytes {
		return nil, errors.New("asset manifest exceeds the size limit")
	}
	return data, nil
}

func parseManifest(data []byte, expected []string, expectedSet map[string]bool) (map[string]string, error) {
	if len(data) == 0 || data[len(data)-1] != '\n' || bytes.IndexByte(data, 0) >= 0 {
		return nil, errors.New("asset manifest is malformed")
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != len(expected) {
		return nil, errors.New("asset manifest must list exactly 15 asset files")
	}
	digests := make(map[string]string, len(lines))
	for _, line := range lines {
		if line == "" || strings.ContainsRune(line, '\r') {
			return nil, errors.New("asset manifest is malformed")
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return nil, errors.New("asset manifest is malformed")
		}
		digest, name := fields[0], fields[1]
		if len(digest) != sha256.Size*2 || !isLowerHex(digest) {
			return nil, errors.New("asset manifest contains an invalid digest")
		}
		rest := line[len(digest):]
		if !strings.HasSuffix(rest, name) {
			return nil, errors.New("asset manifest is malformed")
		}
		separator := rest[:len(rest)-len(name)]
		if separator == "" || strings.Trim(separator, " \t") != "" {
			return nil, errors.New("asset manifest is malformed")
		}
		if !expectedSet[name] {
			return nil, errors.New("asset manifest contains an unexpected asset name")
		}
		if _, duplicate := digests[name]; duplicate {
			return nil, errors.New("asset manifest repeats an asset name")
		}
		digests[name] = digest
	}
	if len(digests) != len(expected) {
		return nil, errors.New("asset manifest is incomplete")
	}
	for _, name := range expected {
		if _, ok := digests[name]; !ok {
			return nil, errors.New("asset manifest is incomplete")
		}
	}
	return digests, nil
}

func streamRegularFile(path string) (string, int64, error) {
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || before.Mode()&os.ModeSymlink != 0 {
		return "", 0, errors.New("asset file must be a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", 0, errors.New("cannot open asset file")
	}
	info, statErr := file.Stat()
	if statErr != nil || !info.Mode().IsRegular() || !os.SameFile(before, info) {
		_ = file.Close()
		return "", 0, errors.New("asset file changed while opening")
	}
	hasher := sha256.New()
	n, copyErr := io.Copy(hasher, file)
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil {
		return "", 0, errors.New("cannot hash asset file")
	}
	return hex.EncodeToString(hasher.Sum(nil)), n, nil
}

func checkCandidateBuildInfo(info *debug.BuildInfo, target sizeTarget, revision, toolchain string) error {
	if info == nil {
		return errors.New("asset executable has no build metadata")
	}
	if info.GoVersion != toolchain {
		return errors.New("asset executable toolchain does not match the selected Go version")
	}
	if info.Path != modulePath || info.Main.Path != modulePath {
		return errors.New("asset executable package or module path does not match")
	}
	expected := map[string]string{
		"GOOS":         target.os,
		"GOARCH":       target.arch,
		"CGO_ENABLED":  "0",
		"-trimpath":    "true",
		"vcs.revision": revision,
		"vcs.modified": "false",
	}
	seen := make(map[string]int, len(expected))
	timeCount := 0
	for _, setting := range info.Settings {
		if setting.Key == "vcs.time" {
			timeCount++
			if setting.Value == "" {
				return errors.New("asset executable VCS time is missing")
			}
			continue
		}
		want, ok := expected[setting.Key]
		if !ok {
			continue
		}
		seen[setting.Key]++
		if seen[setting.Key] > 1 {
			return errors.New("asset executable repeats a build setting")
		}
		if setting.Value != want {
			return errors.New("asset executable build setting does not match")
		}
	}
	if timeCount != 1 {
		return errors.New("asset executable must contain one VCS time")
	}
	for key := range expected {
		if seen[key] != 1 {
			return fmt.Errorf("asset executable is missing build setting %s", key)
		}
	}
	return nil
}

func readCandidateAssets(assetsDir, version, revision, toolchain string, readInfo buildInfoReader) (candidateInfo, error) {
	if !isNumericVersion(version) {
		return candidateInfo{}, errors.New("main.go version is not numeric")
	}
	if !isGitRevision(revision) {
		return candidateInfo{}, errors.New("candidate revision is invalid")
	}
	if toolchain == "" {
		return candidateInfo{}, errors.New("selected Go version is empty")
	}
	if readInfo == nil {
		readInfo = readBuildInfoFile
	}
	expected := expectedAssetNames(version)
	if len(expected) != 15 {
		return candidateInfo{}, errors.New("expected asset inventory is incomplete")
	}
	expectedSet := make(map[string]bool, len(expected))
	for _, name := range expected {
		expectedSet[name] = true
	}

	entries, err := os.ReadDir(assetsDir)
	if err != nil {
		return candidateInfo{}, errors.New("cannot read assets directory")
	}
	if len(entries) != len(expected)+1 {
		return candidateInfo{}, errors.New("assets directory must contain exactly 15 asset files and SHA256SUMS")
	}
	for _, entry := range entries {
		name := entry.Name()
		if name != "SHA256SUMS" && !expectedSet[name] {
			return candidateInfo{}, errors.New("assets directory contains an unexpected entry")
		}
		info, lstatErr := os.Lstat(filepath.Join(assetsDir, name))
		if lstatErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return candidateInfo{}, errors.New("asset entries must be regular files without symlinks")
		}
	}

	manifestData, err := readBoundedManifest(filepath.Join(assetsDir, "SHA256SUMS"))
	if err != nil {
		return candidateInfo{}, err
	}
	digests, err := parseManifest(manifestData, expected, expectedSet)
	if err != nil {
		return candidateInfo{}, err
	}

	rawNames := make(map[string]bool, len(sizeTargets))
	artifacts := make([]candidateArtifact, 0, len(sizeTargets))
	for _, target := range sizeTargets {
		name := rawAssetName(version, target)
		rawNames[name] = true
		path := filepath.Join(assetsDir, name)
		digest, size, err := streamRegularFile(path)
		if err != nil {
			return candidateInfo{}, err
		}
		if size <= 0 {
			return candidateInfo{}, errors.New("asset executable is empty")
		}
		if digest != digests[name] {
			return candidateInfo{}, errors.New("asset executable digest does not match SHA256SUMS")
		}
		info, err := readInfo(path)
		if err != nil {
			return candidateInfo{}, errors.New("cannot read asset executable build metadata")
		}
		if err := checkCandidateBuildInfo(info, target, revision, toolchain); err != nil {
			return candidateInfo{}, err
		}
		artifacts = append(artifacts, candidateArtifact{Target: target.name(), Digest: digest, Bytes: size})
	}
	// Archives are hashed only: this tool never extracts them or inspects their
	// contents. The proof verifies archive members and build policy.
	for _, name := range expected {
		if rawNames[name] {
			continue
		}
		digest, _, err := streamRegularFile(filepath.Join(assetsDir, name))
		if err != nil {
			return candidateInfo{}, err
		}
		if digest != digests[name] {
			return candidateInfo{}, errors.New("asset file digest does not match SHA256SUMS")
		}
	}
	return candidateInfo{
		Version:   version,
		Revision:  revision,
		Toolchain: toolchain,
		Artifacts: artifacts,
	}, nil
}

func (r *runner) strictCheckout(ctx context.Context, root string, gitEnv []string) (string, error) {
	dotGit, err := os.Lstat(filepath.Join(root, ".git"))
	if err != nil || dotGit.Mode()&os.ModeSymlink != 0 || (!dotGit.IsDir() && !dotGit.Mode().IsRegular()) {
		return "", errors.New("release candidate requires a real .git directory or a valid linked worktree gitfile")
	}
	prefix, err := r.runChild(ctx, childSpec{
		step: "git rev-parse prefix",
		path: "git",
		args: []string{"rev-parse", "--show-prefix"},
		dir:  root,
		env:  gitEnv,
	})
	if err != nil {
		return "", err
	}
	// At the root Git emits an empty line, not an empty response.
	if string(prefix.stdout) != "\n" && string(prefix.stdout) != "\r\n" {
		return "", errors.New("git prefix must be an empty line at the checkout root")
	}
	if dotGit.Mode().IsRegular() {
		if err := r.checkLinkedWorktree(ctx, root, gitEnv); err != nil {
			return "", err
		}
	}
	headOut, err := r.runChild(ctx, childSpec{
		step: "git rev-parse HEAD",
		path: "git",
		args: []string{"rev-parse", "HEAD"},
		dir:  root,
		env:  gitEnv,
	})
	if err != nil {
		return "", err
	}
	head := strings.TrimSpace(string(headOut.stdout))
	if !isGitRevision(head) {
		return "", errors.New("git rev-parse returned an unexpected revision")
	}
	statusOut, err := r.runChild(ctx, childSpec{
		step: "git status strict",
		path: "git",
		args: []string{"status", "--porcelain=v1", "-z", "--untracked-files=normal", "--ignored=matching"},
		dir:  root,
		env:  gitEnv,
	})
	if err != nil {
		return "", err
	}
	if len(statusOut.stdout) > 0 {
		if statusOut.stdout[len(statusOut.stdout)-1] != 0 {
			return "", errors.New("git status returned malformed output")
		}
		return "", errors.New("checkout must be clean (including ignored files)")
	}
	indexOut, err := r.runChild(ctx, childSpec{
		step: "git ls-files",
		path: "git",
		args: []string{"ls-files", "-v", "-z"},
		dir:  root,
		env:  gitEnv,
	})
	if err != nil {
		return "", err
	}
	if err := checkIndexFlags(indexOut.stdout); err != nil {
		return "", err
	}
	return head, nil
}

func (r *runner) checkLinkedWorktree(ctx context.Context, root string, gitEnv []string) error {
	query := func(flag, step string) (string, error) {
		out, err := r.runChild(ctx, childSpec{
			step: step,
			path: "git",
			args: []string{"rev-parse", flag},
			dir:  root,
			env:  gitEnv,
		})
		if err != nil {
			return "", err
		}
		path := gitPathLine(out.stdout)
		if path == "" {
			return "", stepError(step, "output", "invalid directory reply")
		}
		return path, nil
	}
	top, err := query("--show-toplevel", "git rev-parse top-level directory")
	if err != nil {
		return err
	}
	admin, err := query("--absolute-git-dir", "git rev-parse admin directory")
	if err != nil {
		return err
	}
	common, err := query("--git-common-dir", "git rev-parse common directory")
	if err != nil {
		return err
	}
	layoutErr := errors.New("invalid linked worktree layout")
	if !filepath.IsAbs(top) || !filepath.IsAbs(admin) {
		return layoutErr
	}
	if !filepath.IsAbs(common) {
		if !plainRelativeGitPath(common) {
			return layoutErr
		}
		common = root + string(filepath.Separator) + common
	}
	_, rootInfo := resolvedGitDirectory(root)
	_, topInfo := resolvedGitDirectory(top)
	admin, adminInfo := resolvedGitDirectory(admin)
	common, commonInfo := resolvedGitDirectory(common)
	if rootInfo == nil || topInfo == nil || !os.SameFile(rootInfo, topInfo) ||
		adminInfo == nil || commonInfo == nil || os.SameFile(adminInfo, commonInfo) {
		return layoutErr
	}
	_, worktreesInfo := resolvedGitDirectory(filepath.Join(common, "worktrees"))
	_, adminParentInfo := resolvedGitDirectory(filepath.Dir(admin))
	if worktreesInfo == nil || adminParentInfo == nil || !os.SameFile(worktreesInfo, adminParentInfo) {
		return layoutErr
	}

	backlink, err := readWorktreeBacklink(filepath.Join(admin, "gitdir"))
	if err != nil {
		return err
	}
	absolute := filepath.IsAbs(backlink)
	if !absolute && !plainRelativeGitPath(backlink) {
		return layoutErr
	}
	parent, name := filepath.Split(backlink)
	if name != ".git" {
		return layoutErr
	}
	if !absolute {
		// Join would collapse link/.. before the symlink is resolved.
		parent = admin + string(filepath.Separator) + parent
	}
	_, parentInfo := resolvedGitDirectory(parent)
	if parentInfo == nil || !os.SameFile(parentInfo, rootInfo) {
		return layoutErr
	}
	return nil
}

// gitPathLine removes only the record terminator, not bytes in the path.
func gitPathLine(data []byte) string {
	if len(data) == 0 || data[len(data)-1] != '\n' || bytes.IndexByte(data, 0) >= 0 {
		return ""
	}
	path := string(data[:len(data)-1])
	if runtime.GOOS == "windows" {
		path = strings.TrimSuffix(path, "\r")
	}
	return path
}

// On Windows, reject drive-relative and current-drive-rooted paths as well
// as fully qualified paths.
func plainRelativeGitPath(path string) bool {
	return path != "" && filepath.VolumeName(path) == "" && !os.IsPathSeparator(path[0])
}

func resolvedGitDirectory(path string) (string, os.FileInfo) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", nil
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", nil
	}
	return resolved, info
}

func readWorktreeBacklink(path string) (string, error) {
	backlinkErr := errors.New("invalid or unreadable linked worktree gitdir backlink")
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || before.Size() < 1 || before.Size() > maxWorktreeBacklinkBytes {
		return "", backlinkErr
	}
	file, err := os.Open(path)
	if err != nil {
		return "", backlinkErr
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(before, info) || info.Size() < 1 || info.Size() > maxWorktreeBacklinkBytes {
		_ = file.Close()
		return "", backlinkErr
	}
	data, readErr := readBoundedOutput(file, maxWorktreeBacklinkBytes)
	closeErr := file.Close()
	if readErr != nil || closeErr != nil || int64(len(data)) != info.Size() {
		return "", backlinkErr
	}
	backlink := gitPathLine(data)
	if backlink == "" {
		return "", backlinkErr
	}
	return backlink, nil
}

func checkIndexFlags(data []byte) error {
	if len(data) == 0 || data[len(data)-1] != 0 {
		return errors.New("git ls-files returned malformed output")
	}
	for _, record := range bytes.Split(data[:len(data)-1], []byte{0}) {
		if len(record) < 3 || record[1] != ' ' {
			return errors.New("git ls-files returned malformed output")
		}
		tag := record[0]
		if (tag >= 'a' && tag <= 'z') || tag == 'S' {
			return errors.New("cannot verify checkout with assume-unchanged or skip-worktree paths")
		}
		// A clean, fully populated index lists only ordinary cached entries (H).
		if tag != 'H' {
			return errors.New("git ls-files returned malformed output")
		}
	}
	return nil
}

func pathWithin(base, target string) bool {
	relative, err := filepath.Rel(base, target)
	if err != nil || filepath.IsAbs(relative) {
		return false
	}
	if relative == "." {
		return true
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func resolveExistingDirectory(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", errors.New("cannot resolve assets directory")
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", errors.New("cannot resolve assets directory")
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", errors.New("assets path is not a directory")
	}
	return resolved, nil
}

func resolveNewOutputDestination(requested string) (string, error) {
	outputPath, err := filepath.Abs(requested)
	if err != nil {
		return "", errors.New("cannot resolve output destination")
	}
	parent := filepath.Dir(outputPath)
	parentInfo, err := os.Stat(parent)
	if err != nil || !parentInfo.IsDir() {
		return "", errors.New("output parent directory does not exist")
	}
	resolvedParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return "", errors.New("cannot resolve output parent directory")
	}
	resolved := filepath.Join(resolvedParent, filepath.Base(outputPath))
	if _, err := os.Lstat(resolved); err == nil {
		return "", errors.New("output destination already exists")
	} else if !os.IsNotExist(err) {
		return "", errors.New("cannot inspect output destination")
	}
	return resolved, nil
}

// runSizeCommand validates a completed proof's assets directory and prints the
// candidate inventory. It never opens assets named by the manifest, extracts
// archives, or executes binaries.
func runSizeCommand(ctx context.Context, assets string, root string, deps commandDeps, stdout io.Writer) error {
	scratch, err := os.MkdirTemp("", "psi-perf-")
	if err != nil {
		return errors.New("cannot create private scratch directory")
	}
	defer os.RemoveAll(scratch)
	childRunner, err := newRunner(scratch, deps.lookup, deps.start)
	if err != nil {
		return err
	}
	gitEnv := gitEnvironment(childRunner.lookup, childRunner.home, childRunner.tmp)
	headOut, err := childRunner.runChild(ctx, childSpec{
		step: "git rev-parse HEAD",
		path: "git",
		args: []string{"rev-parse", "HEAD"},
		dir:  root,
		env:  gitEnv,
	})
	if err != nil {
		return err
	}
	head := strings.TrimSpace(string(headOut.stdout))
	if !isGitRevision(head) {
		return errors.New("git rev-parse returned an unexpected revision")
	}
	version, err := readMainVersion(root)
	if err != nil {
		return err
	}
	assetsDir, err := resolveExistingDirectory(assets)
	if err != nil {
		return err
	}
	candidate, err := readCandidateAssets(assetsDir, version, head, runtime.Version(), deps.buildInfoFor())
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "version=%s revision=%s toolchain=%s\n", candidate.Version, candidate.Revision, candidate.Toolchain)
	for _, artifact := range candidate.Artifacts {
		fmt.Fprintf(stdout, "%s bytes=%d digest=%s\n", artifact.Target, artifact.Bytes, artifact.Digest)
	}
	return nil
}
