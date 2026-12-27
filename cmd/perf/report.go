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
	"slices"
	"strings"
)

const (
	reportSchemaVersion = 1
	// fixtureVersion changes whenever benchmark workloads or measurement
	// boundaries change, making older reports incomparable.
	fixtureVersion = 7
	maxReportBytes = 4 << 20
)

var (
	errReportInventory    = errors.New("invalid report inventory")
	errIncompatibleReport = errors.New("incompatible report settings")
)

type runtimeInfo struct {
	GoVersion   string   `json:"go_version"`
	OS          string   `json:"os"`
	Arch        string   `json:"arch"`
	CPUClass    string   `json:"cpu_class"`
	Concurrency int      `json:"concurrency"`
	CGO         bool     `json:"cgo"`
	Tags        []string `json:"tags"`
}

type reportMetric struct {
	Unit  string  `json:"unit"`
	Value float64 `json:"value"`
}

type reportSample struct {
	Index      int            `json:"index"`
	Iterations int64          `json:"iterations"`
	Metrics    []reportMetric `json:"metrics"`
}

type reportCase struct {
	Suite   string          `json:"suite"`
	Package string          `json:"package"`
	Leaf    string          `json:"leaf"`
	Policy  iterationPolicy `json:"policy"`
	Units   []string        `json:"units"`
	Samples []reportSample  `json:"samples"`
}

type report struct {
	SchemaVersion   int            `json:"schema_version"`
	FixtureVersion  int            `json:"fixture_version"`
	Suites          []string       `json:"suites"`
	Smoke           bool           `json:"smoke"`
	RevisionBefore  string         `json:"revision_before"`
	RevisionAfter   string         `json:"revision_after"`
	DirtyBefore     bool           `json:"dirty_before"`
	DirtyAfter      bool           `json:"dirty_after"`
	StrictBefore    bool           `json:"strict_before"`
	StrictAfter     bool           `json:"strict_after"`
	Candidate       *candidateInfo `json:"candidate,omitempty"`
	ReleaseEligible bool           `json:"release_eligible"`
	Runtime         runtimeInfo    `json:"runtime"`
	Cases           []reportCase   `json:"cases"`
}

type caseKey struct {
	suite string
	pkg   string
	leaf  string
}

func reportCaseKey(c reportCase) caseKey {
	return caseKey{suite: c.Suite, pkg: c.Package, leaf: c.Leaf}
}

func benchmarkCaseKey(c benchmarkCase) caseKey {
	return caseKey{suite: c.suite, pkg: c.pkg, leaf: c.leaf}
}

// validateReport validates a report against the complete current runtime
// inventory. The writer and the reader use the same validation.
func validateReport(rep *report) error {
	return validateReportInventory(rep, allRuntimeCases())
}

func validateReportInventory(rep *report, inventory []benchmarkCase) error {
	if rep.SchemaVersion != reportSchemaVersion {
		return fmt.Errorf("unknown report schema %d", rep.SchemaVersion)
	}
	if rep.FixtureVersion != fixtureVersion {
		return fmt.Errorf("report fixture version %d does not match %d: %w", rep.FixtureVersion, fixtureVersion, errIncompatibleReport)
	}
	if len(rep.Suites) == 0 {
		return fmt.Errorf("report names no suites: %w", errReportInventory)
	}
	knownSuites := make(map[string]bool)
	for _, c := range inventory {
		knownSuites[c.suite] = true
	}
	requested := make(map[string]bool, len(rep.Suites))
	for _, suite := range rep.Suites {
		if !knownSuites[suite] {
			return fmt.Errorf("report names an unknown suite: %w", errReportInventory)
		}
		if requested[suite] {
			return fmt.Errorf("report repeats a suite: %w", errReportInventory)
		}
		requested[suite] = true
	}
	expected := make(map[caseKey]benchmarkCase)
	for _, c := range inventory {
		if requested[c.suite] {
			expected[benchmarkCaseKey(c)] = c
		}
	}
	seen := make(map[caseKey]bool, len(rep.Cases))
	for _, reported := range rep.Cases {
		key := reportCaseKey(reported)
		expectedCase, ok := expected[key]
		if !ok {
			return fmt.Errorf("report contains an unexpected case: %w", errReportInventory)
		}
		if seen[key] {
			return fmt.Errorf("report repeats a case: %w", errReportInventory)
		}
		seen[key] = true
		if err := validateReportCase(reported, expectedCase, rep.Smoke); err != nil {
			return err
		}
	}
	if len(seen) != len(expected) {
		return fmt.Errorf("report is missing a case: %w", errReportInventory)
	}
	if !isGitRevision(rep.RevisionBefore) || !isGitRevision(rep.RevisionAfter) {
		return errors.New("report contains an invalid revision")
	}
	if rep.RevisionBefore != rep.RevisionAfter {
		return errors.New("report revision changed during the run")
	}
	if rep.DirtyBefore != rep.DirtyAfter {
		return errors.New("report working tree status changed during the run")
	}
	if err := validateRuntimeInfo(rep.Runtime); err != nil {
		return err
	}
	return validateReleaseMetadata(*rep)
}

// releaseEligibility derives eligibility from evidence stored in the report.
// A stored status label is never sufficient by itself.
func releaseEligibility(rep report) bool {
	if rep.Candidate == nil || !rep.StrictBefore || !rep.StrictAfter {
		return false
	}
	if rep.Smoke || rep.DirtyBefore || rep.DirtyAfter || rep.RevisionBefore != rep.RevisionAfter {
		return false
	}
	if rep.Runtime.CGO || rep.Runtime.Concurrency != expectedParallelism || !sameUnitSet(rep.Runtime.Tags, benchmarkTags) {
		return false
	}
	suiteSet := make(map[string]bool, len(rep.Suites))
	for _, suite := range rep.Suites {
		suiteSet[suite] = true
	}
	wantSuites := runtimeSuiteNames()
	if len(suiteSet) != len(wantSuites) {
		return false
	}
	for _, suite := range wantSuites {
		if !suiteSet[suite] {
			return false
		}
	}
	if len(rep.Cases) != len(allRuntimeCases()) {
		return false
	}
	if rep.Candidate.Revision != rep.RevisionBefore || rep.Candidate.Toolchain != rep.Runtime.GoVersion {
		return false
	}
	return isNumericVersion(rep.Candidate.Version) && validCandidateArtifacts(rep.Candidate.Artifacts)
}

func validCandidateArtifacts(artifacts []candidateArtifact) bool {
	if len(artifacts) != len(sizeTargets) {
		return false
	}
	seen := make(map[string]bool, len(artifacts))
	for _, artifact := range artifacts {
		if seen[artifact.Target] {
			return false
		}
		seen[artifact.Target] = true
		validTarget := false
		for _, target := range sizeTargets {
			if artifact.Target == target.name() {
				validTarget = true
				break
			}
		}
		if !validTarget {
			return false
		}
		if len(artifact.Digest) != 64 || !isLowerHex(artifact.Digest) || artifact.Bytes <= 0 {
			return false
		}
	}
	return len(seen) == len(sizeTargets)
}

func validateReleaseMetadata(rep report) error {
	if rep.Candidate == nil {
		if rep.StrictBefore || rep.StrictAfter {
			return fmt.Errorf("report records strict checks without candidate metadata: %w", errReportInventory)
		}
		if rep.ReleaseEligible {
			return fmt.Errorf("report release status is inconsistent: %w", errReportInventory)
		}
		return nil
	}
	if !isNumericVersion(rep.Candidate.Version) {
		return fmt.Errorf("report candidate version is invalid: %w", errReportInventory)
	}
	if !isGitRevision(rep.Candidate.Revision) || rep.Candidate.Revision != rep.RevisionBefore {
		return fmt.Errorf("report candidate revision does not match HEAD: %w", errReportInventory)
	}
	if rep.Candidate.Toolchain == "" || rep.Candidate.Toolchain != rep.Runtime.GoVersion {
		return fmt.Errorf("report candidate toolchain does not match runtime: %w", errReportInventory)
	}
	if !validCandidateArtifacts(rep.Candidate.Artifacts) {
		return fmt.Errorf("report candidate artifacts are invalid: %w", errReportInventory)
	}
	if !rep.StrictBefore || !rep.StrictAfter {
		return fmt.Errorf("release candidate report requires both strict checks: %w", errReportInventory)
	}
	if rep.ReleaseEligible != releaseEligibility(rep) {
		return fmt.Errorf("report release status is inconsistent: %w", errReportInventory)
	}
	return nil
}

func validateRuntimeInfo(info runtimeInfo) error {
	if info.GoVersion == "" || info.OS == "" || info.Arch == "" {
		return fmt.Errorf("report runtime information is incomplete: %w", errReportInventory)
	}
	if info.Concurrency <= 0 {
		return fmt.Errorf("report concurrency must be positive: %w", errReportInventory)
	}
	seen := make(map[string]bool, len(info.Tags))
	for _, tag := range info.Tags {
		if tag == "" || seen[tag] {
			return fmt.Errorf("report tags are invalid: %w", errReportInventory)
		}
		seen[tag] = true
	}
	if strings.TrimSpace(info.CPUClass) != info.CPUClass {
		return fmt.Errorf("report CPU class is malformed: %w", errReportInventory)
	}
	return nil
}

func validateReportCase(reported reportCase, expected benchmarkCase, smoke bool) error {
	if reported.Policy != expected.policy {
		return fmt.Errorf("report case policy mismatch: %w", errReportInventory)
	}
	if !sameUnitSet(reported.Units, expected.units) {
		return fmt.Errorf("report case units mismatch: %w", errReportInventory)
	}
	if len(reported.Samples) != sampleCount(smoke) {
		return fmt.Errorf("report case sample count mismatch: %w", errReportInventory)
	}
	positions := make([]bool, len(reported.Samples))
	wantIterations := fixedIterationCount(smoke)
	for _, sample := range reported.Samples {
		if sample.Index < 0 || sample.Index >= len(reported.Samples) {
			return fmt.Errorf("report sample position is out of range: %w", errReportInventory)
		}
		if positions[sample.Index] {
			return fmt.Errorf("report repeats a sample position: %w", errReportInventory)
		}
		positions[sample.Index] = true
		if sample.Iterations <= 0 {
			return fmt.Errorf("report sample iterations must be positive: %w", errReportInventory)
		}
		if expected.policy == fixedPolicy && sample.Iterations != wantIterations {
			return fmt.Errorf("report sample iteration count does not match the fixed policy: %w", errReportInventory)
		}
		if err := validateSampleMetrics(sample.Metrics, expected.units); err != nil {
			return err
		}
	}
	return nil
}

func validateSampleMetrics(metrics []reportMetric, units []string) error {
	reported := make([]string, 0, len(metrics))
	for _, metric := range metrics {
		if math.IsNaN(metric.Value) || math.IsInf(metric.Value, 0) || metric.Value < 0 || math.Signbit(metric.Value) {
			return fmt.Errorf("report metric value is invalid: %w", errReportInventory)
		}
		reported = append(reported, metric.Unit)
	}
	if !sameUnitSet(reported, units) {
		return fmt.Errorf("report sample units mismatch: %w", errReportInventory)
	}
	return nil
}

func sameUnitSet(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	seen := make(map[string]bool, len(left))
	for _, unit := range left {
		if seen[unit] {
			return false
		}
		seen[unit] = true
	}
	for _, unit := range right {
		if !seen[unit] {
			return false
		}
		delete(seen, unit)
	}
	return len(seen) == 0
}

func isGitRevision(value string) bool {
	if len(value) != 40 && len(value) != 64 {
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

// decodeReport parses a report strictly: unknown fields, trailing data,
// unknown schemas and invalid inventories are rejected.
func decodeReport(data []byte) (report, error) {
	var decoded report
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&decoded); err != nil {
		return report{}, errors.New("report is not valid JSON")
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return report{}, errors.New("report contains trailing data")
	}
	if err := validateReport(&decoded); err != nil {
		return report{}, err
	}
	return decoded, nil
}

func readReportFile(path string) (report, error) {
	file, err := os.Open(path)
	if err != nil {
		return report{}, errors.New("cannot open report file")
	}
	data, readErr := io.ReadAll(io.LimitReader(file, maxReportBytes+1))
	closeErr := file.Close()
	if readErr != nil {
		return report{}, errors.New("cannot read report file")
	}
	if closeErr != nil {
		return report{}, errors.New("cannot close report file")
	}
	if len(data) > maxReportBytes {
		return report{}, errors.New("report file exceeds the 4 MiB limit")
	}
	return decodeReport(data)
}

type metricRange struct {
	median float64
	min    float64
	max    float64
}

// summarizeMetric computes the median and range from the reported samples.
func summarizeMetric(samples []reportSample, unit string) (metricRange, bool) {
	values := make([]float64, 0, len(samples))
	for _, sample := range samples {
		for _, metric := range sample.Metrics {
			if metric.Unit == unit {
				values = append(values, metric.Value)
			}
		}
	}
	if len(values) == 0 {
		return metricRange{}, false
	}
	slices.Sort(values)
	count := len(values)
	var median float64
	if count%2 == 1 {
		median = values[count/2]
	} else {
		median = (values[count/2-1] + values[count/2]) / 2
	}
	return metricRange{median: median, min: values[0], max: values[count-1]}, true
}

func writeSummary(writer io.Writer, rep report) {
	fmt.Fprintf(writer, "suites=%s smoke=%t samples=%d revision=%s dirty=%t\n",
		strings.Join(rep.Suites, ","), rep.Smoke, sampleCount(rep.Smoke), rep.RevisionBefore, rep.DirtyBefore)
	if rep.Runtime.CPUClass == "" {
		fmt.Fprintln(writer, "note: CPU class unavailable")
	} else {
		fmt.Fprintf(writer, "runtime=%s %s/%s cpu=%q concurrency=%d cgo=%t tags=%s\n",
			rep.Runtime.GoVersion, rep.Runtime.OS, rep.Runtime.Arch, rep.Runtime.CPUClass,
			rep.Runtime.Concurrency, rep.Runtime.CGO, strings.Join(rep.Runtime.Tags, ","))
	}
	for _, c := range rep.Cases {
		fmt.Fprintf(writer, "%s [%s %s]", c.Leaf, c.Suite, c.Policy)
		for _, unit := range c.Units {
			summary, ok := summarizeMetric(c.Samples, unit)
			if !ok {
				continue
			}
			fmt.Fprintf(writer, " %s median=%s range=[%s, %s]",
				unit, formatMetricValue(summary.median), formatMetricValue(summary.min), formatMetricValue(summary.max))
		}
		fmt.Fprintln(writer)
	}
	if rep.ReleaseEligible {
		fmt.Fprintln(writer, "release candidate: eligible")
	} else if rep.DirtyBefore {
		fmt.Fprintln(writer, "diagnostic run: working tree dirty")
	} else {
		fmt.Fprintln(writer, "diagnostic run: not a release reference")
	}
}

type gitSnapshot struct {
	revision string
	status   []byte
}

// gitSnapshot records HEAD and porcelain status. Status bytes stay private and
// are never printed or stored in a report.
func (r *runner) gitSnapshot(ctx context.Context, root, label string, gitEnv []string) (gitSnapshot, error) {
	revOut, err := r.runChild(ctx, childSpec{
		step: "git rev-parse " + label,
		path: "git",
		args: []string{"rev-parse", "HEAD"},
		dir:  root,
		env:  gitEnv,
	})
	if err != nil {
		return gitSnapshot{}, err
	}
	revision := strings.TrimSpace(string(revOut.stdout))
	if !isGitRevision(revision) {
		return gitSnapshot{}, errors.New("git rev-parse returned an unexpected revision")
	}
	statusOut, err := r.runChild(ctx, childSpec{
		step: "git status " + label,
		path: "git",
		args: []string{"status", "--porcelain=v1", "-z", "--untracked-files=all"},
		dir:  root,
		env:  gitEnv,
	})
	if err != nil {
		return gitSnapshot{}, err
	}
	if len(statusOut.stdout) > 0 && statusOut.stdout[len(statusOut.stdout)-1] != 0 {
		return gitSnapshot{}, errors.New("git status returned malformed output")
	}
	return gitSnapshot{revision: revision, status: statusOut.stdout}, nil
}

// resolveDiagnosticOutput validates a new private diagnostic output directory
// without creating it. For a destination inside the checkout, Git must ignore
// it before creation.
func (r *runner) resolveDiagnosticOutput(ctx context.Context, root, requested string, gitEnv []string) (string, error) {
	outPath, err := filepath.Abs(requested)
	if err != nil {
		return "", errors.New("cannot resolve output destination")
	}
	parent := filepath.Dir(outPath)
	parentInfo, err := os.Stat(parent)
	if err != nil || !parentInfo.IsDir() {
		return "", errors.New("output parent directory does not exist")
	}
	resolvedParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return "", errors.New("cannot resolve output parent directory")
	}
	resolved := filepath.Join(resolvedParent, filepath.Base(outPath))
	if _, err := os.Lstat(resolved); err == nil {
		return "", errors.New("output destination already exists")
	} else if !os.IsNotExist(err) {
		return "", errors.New("cannot inspect output destination")
	}
	rootResolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", errors.New("cannot resolve checkout root")
	}
	if rel, relErr := filepath.Rel(rootResolved, resolved); relErr == nil &&
		rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
		if rel == "." {
			return "", errors.New("output destination already exists")
		}
		gitPath := filepath.ToSlash(rel)
		if _, err := r.runChild(ctx, childSpec{
			step: "git check-ignore",
			path: "git",
			args: []string{"check-ignore", "-q", "--", gitPath},
			dir:  root,
			env:  gitEnv,
		}); err != nil {
			return "", errors.New("output destination inside the checkout must be ignored by Git")
		}
	}
	return resolved, nil
}

// reserveOutput validates and creates a new private output directory with a
// raw subdirectory for benchmark output.
func (r *runner) reserveOutput(ctx context.Context, root, requested string, gitEnv []string) (string, error) {
	resolved, err := r.resolveDiagnosticOutput(ctx, root, requested, gitEnv)
	if err != nil {
		return "", err
	}
	if err := reserveDestination(resolved); err != nil {
		return "", err
	}
	return resolved, nil
}

// reserveDestination creates a new private directory and its raw subdirectory.
// It never creates parents and never reuses an existing path.
func reserveDestination(path string) error {
	parent := filepath.Dir(path)
	parentInfo, err := os.Stat(parent)
	if err != nil || !parentInfo.IsDir() {
		return errors.New("output parent directory does not exist")
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		if os.IsExist(err) {
			return errors.New("output destination already exists")
		}
		return errors.New("cannot create output directory")
	}
	if err := os.Mkdir(filepath.Join(path, "raw"), 0o700); err != nil {
		_ = os.Remove(path)
		return errors.New("cannot create raw output directory")
	}
	return nil
}

func writeRawOutput(dir string, index int, data []byte) error {
	path := filepath.Join(dir, "raw", fmt.Sprintf("%02d.txt", index))
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return errors.New("cannot write raw benchmark output")
	}
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		return errors.New("cannot write raw benchmark output")
	}
	return nil
}

type reportFileOps struct {
	writeTemp func(dir string, data []byte) (string, error)
	rename    func(oldpath, newpath string) error
	remove    func(path string) error
}

func defaultReportFileOps() reportFileOps {
	return reportFileOps{
		writeTemp: writeTempReport,
		rename:    os.Rename,
		remove:    os.Remove,
	}
}

// canonicalMetrics orders a row's metrics by the case's declared units.
func canonicalMetrics(row benchmarkRow, units []string) []reportMetric {
	result := make([]reportMetric, 0, len(units))
	for _, unit := range units {
		for _, metric := range row.metrics {
			if metric.unit == unit {
				result = append(result, reportMetric{Unit: unit, Value: metric.value})
				break
			}
		}
	}
	return result
}

// writeTempReport creates a temporary file in the destination directory,
// writes it, and closes it before returning its path.
func writeTempReport(dir string, data []byte) (string, error) {
	file, err := os.CreateTemp(dir, ".report-*.tmp")
	if err != nil {
		return "", errors.New("cannot create temporary report file")
	}
	name := file.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(name)
		}
	}()
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return "", errors.New("cannot write temporary report file")
	}
	if err := file.Close(); err != nil {
		return "", errors.New("cannot close temporary report file")
	}
	cleanup = false
	return name, nil
}

// publishReport writes a temporary report file in the destination, rechecks
// cancellation, and renames it to report.json last. On failure no final report
// remains and earlier evidence is never replaced.
func publishReport(dir string, data []byte, recheck func() error, ops reportFileOps) error {
	target := filepath.Join(dir, "report.json")
	if _, err := os.Lstat(target); err == nil {
		return errors.New("report destination already exists")
	} else if !os.IsNotExist(err) {
		return errors.New("cannot inspect report destination")
	}
	tempName, err := ops.writeTemp(dir, data)
	if err != nil {
		return err
	}
	published := false
	defer func() {
		if !published && tempName != "" {
			_ = ops.remove(tempName)
		}
	}()
	if recheck != nil {
		if err := recheck(); err != nil {
			return err
		}
	}
	if err := ops.rename(tempName, target); err != nil {
		return errors.New("cannot publish report")
	}
	published = true
	return nil
}
