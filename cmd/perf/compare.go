package main

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

func runCompare(oldPath, newPath string, stdout io.Writer) error {
	oldReport, err := readReportFile(oldPath)
	if err != nil {
		return fmt.Errorf("old report: %w", err)
	}
	newReport, err := readReportFile(newPath)
	if err != nil {
		return fmt.Errorf("new report: %w", err)
	}
	return compareReports(oldReport, newReport, stdout)
}

// compareReports compares two validated reports. It never applies a timing
// threshold; every comparison is a diagnostic description of the samples.
func compareReports(oldReport, newReport report, stdout io.Writer) error {
	if err := checkCompatibleReports(oldReport, newReport); err != nil {
		return err
	}

	releaseComparison := oldReport.ReleaseEligible && newReport.ReleaseEligible
	var out strings.Builder
	if releaseComparison {
		fmt.Fprintln(&out, "Release comparison: two eligible reports; bytes are compared per target.")
	} else {
		fmt.Fprintln(&out, "Diagnostic comparison: not a release reference.")
	}
	fmt.Fprintf(&out, "old revision=%s dirty=%t; new revision=%s dirty=%t\n",
		oldReport.RevisionBefore, *oldReport.DirtyBefore, newReport.RevisionBefore, *newReport.DirtyBefore)
	if releaseComparison {
		fmt.Fprintf(&out, "old candidate version=%s toolchain=%s; new candidate version=%s toolchain=%s\n",
			oldReport.Candidate.Version, oldReport.Candidate.Toolchain,
			newReport.Candidate.Version, newReport.Candidate.Toolchain)
		oldBytes := candidateTargetBytes(oldReport.Candidate)
		newBytes := candidateTargetBytes(newReport.Candidate)
		for _, target := range sizeTargets {
			name := target.name()
			oldSize := oldBytes[name]
			newSize := newBytes[name]
			diff := newSize - oldSize
			percent := "n/a"
			if oldSize != 0 {
				percent = formatSignedPercent(float64(diff) / float64(oldSize) * 100)
			}
			fmt.Fprintf(&out, "  %s: old bytes=%d; new bytes=%d; diff=%s bytes (%s)\n",
				name, oldSize, newSize, formatSignedInt(diff), percent)
		}
		fmt.Fprintln(&out, "Runtime metrics (informational; no timing threshold):")
	}
	if *oldReport.DirtyBefore || *newReport.DirtyBefore {
		fmt.Fprintln(&out, "diag: working tree dirty; diagnostic comparison only")
	}
	if oldReport.Runtime.CPUClass == "" || newReport.Runtime.CPUClass == "" {
		fmt.Fprintln(&out, "note: CPU class unavailable; confirm both reports came from the same host")
	}

	oldCases := make(map[caseKey]reportCase, len(oldReport.Cases))
	for _, c := range oldReport.Cases {
		oldCases[reportCaseKey(c)] = c
	}
	newCases := append([]reportCase(nil), newReport.Cases...)
	slices.SortFunc(newCases, func(a, b reportCase) int {
		return strings.Compare(a.Suite+"\x00"+a.Package+"\x00"+a.Leaf, b.Suite+"\x00"+b.Package+"\x00"+b.Leaf)
	})
	for _, newCase := range newCases {
		oldCase := oldCases[reportCaseKey(newCase)]
		fmt.Fprintf(&out, "%s [%s]\n", newCase.Leaf, newCase.Suite)
		for _, unit := range newCase.Units {
			oldSummary, ok := summarizeMetric(oldCase.Samples, unit)
			if !ok {
				return errors.New("old report is missing a metric")
			}
			newSummary, ok := summarizeMetric(newCase.Samples, unit)
			if !ok {
				return errors.New("new report is missing a metric")
			}
			diff := newSummary.median - oldSummary.median
			percent := "n/a"
			if oldSummary.median != 0 {
				percent = formatSignedPercent(diff / oldSummary.median * 100)
			}
			fmt.Fprintf(&out, "  %s: old median=%s range=[%s, %s]; new median=%s range=[%s, %s]; diff=%s %s (%s)\n",
				unit,
				formatMetricValue(oldSummary.median), formatMetricValue(oldSummary.min), formatMetricValue(oldSummary.max),
				formatMetricValue(newSummary.median), formatMetricValue(newSummary.min), formatMetricValue(newSummary.max),
				formatSignedValue(diff), unit, percent)
		}
	}
	_, err := io.WriteString(stdout, out.String())
	return err
}

func checkCompatibleReports(oldReport, newReport report) error {
	if oldReport.SchemaVersion != newReport.SchemaVersion {
		return fmt.Errorf("report schema mismatch: %w", errIncompatibleReport)
	}
	if oldReport.FixtureVersion != newReport.FixtureVersion {
		return fmt.Errorf("report fixture mismatch: %w", errIncompatibleReport)
	}
	if !sameUnitSet(oldReport.Suites, newReport.Suites) {
		return fmt.Errorf("report suite sets differ: %w", errIncompatibleReport)
	}
	if *oldReport.Smoke != *newReport.Smoke {
		return fmt.Errorf("report sample modes differ: %w", errIncompatibleReport)
	}
	if oldReport.Runtime.GoVersion != newReport.Runtime.GoVersion ||
		oldReport.Runtime.OS != newReport.Runtime.OS ||
		oldReport.Runtime.Arch != newReport.Runtime.Arch ||
		oldReport.Runtime.Concurrency != newReport.Runtime.Concurrency ||
		*oldReport.Runtime.CGO != *newReport.Runtime.CGO {
		return fmt.Errorf("report runtime settings differ: %w", errIncompatibleReport)
	}
	if !sameUnitSet(oldReport.Runtime.Tags, newReport.Runtime.Tags) {
		return fmt.Errorf("report build tags differ: %w", errIncompatibleReport)
	}
	if oldReport.Runtime.CPUClass != "" && newReport.Runtime.CPUClass != "" &&
		oldReport.Runtime.CPUClass != newReport.Runtime.CPUClass {
		return fmt.Errorf("report CPU classes differ: %w", errIncompatibleReport)
	}
	if len(oldReport.Cases) != len(newReport.Cases) {
		return fmt.Errorf("report case inventories differ: %w", errIncompatibleReport)
	}
	newCases := make(map[caseKey]reportCase, len(newReport.Cases))
	for _, c := range newReport.Cases {
		newCases[reportCaseKey(c)] = c
	}
	for _, oldCase := range oldReport.Cases {
		newCase, ok := newCases[reportCaseKey(oldCase)]
		if !ok {
			return fmt.Errorf("report case inventories differ: %w", errIncompatibleReport)
		}
		if oldCase.Policy != newCase.Policy {
			return fmt.Errorf("report case policies differ: %w", errIncompatibleReport)
		}
		if !sameUnitSet(oldCase.Units, newCase.Units) {
			return fmt.Errorf("report case units differ: %w", errIncompatibleReport)
		}
	}
	if oldReport.Candidate != nil || newReport.Candidate != nil || oldReport.ReleaseEligible || newReport.ReleaseEligible {
		if oldReport.Candidate == nil || newReport.Candidate == nil || !oldReport.ReleaseEligible || !newReport.ReleaseEligible {
			return fmt.Errorf("release comparison requires two eligible reports: %w", errIncompatibleReport)
		}
		if oldReport.Candidate.Toolchain != newReport.Candidate.Toolchain {
			return fmt.Errorf("report artifact toolchains differ: %w", errIncompatibleReport)
		}
		if !sameCandidateTargets(oldReport.Candidate.Artifacts, newReport.Candidate.Artifacts) {
			return fmt.Errorf("report artifact target sets differ: %w", errIncompatibleReport)
		}
	}
	return nil
}

func candidateTargetBytes(candidate *candidateInfo) map[string]int64 {
	result := make(map[string]int64, len(candidate.Artifacts))
	for _, artifact := range candidate.Artifacts {
		result[artifact.Target] = artifact.Bytes
	}
	return result
}

func sameCandidateTargets(left, right []candidateArtifact) bool {
	if len(left) != len(right) {
		return false
	}
	seen := make(map[string]bool, len(left))
	for _, artifact := range left {
		if seen[artifact.Target] {
			return false
		}
		seen[artifact.Target] = true
	}
	for _, artifact := range right {
		if !seen[artifact.Target] {
			return false
		}
	}
	return len(seen) == len(right)
}

func formatSignedValue(value float64) string {
	text := strconv.FormatFloat(value, 'g', 10, 64)
	if value > 0 {
		return "+" + text
	}
	return text
}

func formatSignedInt(value int64) string {
	text := strconv.FormatInt(value, 10)
	if value > 0 {
		return "+" + text
	}
	return text
}

func formatSignedPercent(value float64) string {
	if value > 0 {
		return fmt.Sprintf("+%.2f%%", value)
	}
	return fmt.Sprintf("%.2f%%", value)
}
