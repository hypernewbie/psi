package main

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// metricValue is one benchmark metric with its unit, for example 123.4 ns/op.
type metricValue struct {
	unit  string
	value float64
}

// benchmarkRow is one parsed benchmark result line.
type benchmarkRow struct {
	leaf       string
	cpu        int
	iterations int64
	metrics    []metricValue
}

// caseExpectation describes one benchmark leaf that a child must report.
type caseExpectation struct {
	leaf    string
	units   []string
	samples int
}

// outputExpectation describes the complete benchmark output of one child.
type outputExpectation struct {
	goos   string
	goarch string
	pkg    string
	cpu    int
	cases  []caseExpectation
}

// parsedOutput is validated benchmark output with its display metadata.
type parsedOutput struct {
	goos     string
	goarch   string
	pkg      string
	cpuClass string
	rows     []benchmarkRow
}

var (
	errMalformedMetricPair   = errors.New("malformed metric pair")
	errDuplicateMetricUnit   = errors.New("duplicate metric unit")
	errInvalidMetricValue    = errors.New("invalid metric value")
	errUnexpectedUnit        = errors.New("unexpected metric unit")
	errMissingRequiredUnit   = errors.New("missing required metric")
	errInvalidIterations     = errors.New("invalid iteration count")
	errInvalidBenchmarkName  = errors.New("invalid benchmark name")
	errUnexpectedCase        = errors.New("unexpected benchmark case")
	errMissingRow            = errors.New("missing benchmark row")
	errExtraRow              = errors.New("extra benchmark sample")
	errMissingHeader         = errors.New("missing benchmark header")
	errDuplicateHeader       = errors.New("duplicate benchmark header")
	errHeaderMismatch        = errors.New("benchmark header mismatch")
	errUnexpectedParallelism = errors.New("unexpected benchmark parallelism")
	errSelectionFailed       = errors.New("benchmark selection reported failure")
)

// parseBenchmarkOutput parses and validates the stdout of one benchmark child.
// Rows are returned in output order.
func parseBenchmarkOutput(stdout []byte, want outputExpectation) (parsedOutput, error) {
	var parsed parsedOutput
	var seenOS, seenArch, seenPkg, seenCPU bool

	for _, raw := range strings.Split(string(stdout), "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		switch {
		case fields[0] == "goos:", fields[0] == "goarch:", fields[0] == "pkg:":
			if len(fields) != 2 {
				return parsedOutput{}, fmt.Errorf("header %s: malformed value", fields[0])
			}
			switch fields[0] {
			case "goos:":
				if seenOS {
					return parsedOutput{}, fmt.Errorf("goos header: %w", errDuplicateHeader)
				}
				seenOS, parsed.goos = true, fields[1]
			case "goarch:":
				if seenArch {
					return parsedOutput{}, fmt.Errorf("goarch header: %w", errDuplicateHeader)
				}
				seenArch, parsed.goarch = true, fields[1]
			case "pkg:":
				if seenPkg {
					return parsedOutput{}, fmt.Errorf("pkg header: %w", errDuplicateHeader)
				}
				seenPkg, parsed.pkg = true, fields[1]
			}
		case strings.HasPrefix(line, "cpu:"):
			value := strings.TrimSpace(strings.TrimPrefix(line, "cpu:"))
			if value == "" {
				return parsedOutput{}, fmt.Errorf("cpu header: malformed value")
			}
			if seenCPU {
				return parsedOutput{}, fmt.Errorf("cpu header: %w", errDuplicateHeader)
			}
			seenCPU, parsed.cpuClass = true, value
		case fields[0] == "PASS", fields[0] == "ok":
			// The child exit status is checked separately; these are expected footers.
		case fields[0] == "FAIL":
			return parsedOutput{}, errSelectionFailed
		case strings.HasPrefix(fields[0], "Benchmark"):
			row, err := parseBenchmarkRow(fields)
			if err != nil {
				return parsedOutput{}, err
			}
			parsed.rows = append(parsed.rows, row)
		}
	}

	if !seenOS || !seenArch || !seenPkg {
		return parsedOutput{}, errMissingHeader
	}
	if parsed.goos != want.goos || parsed.goarch != want.goarch || parsed.pkg != want.pkg {
		return parsedOutput{}, errHeaderMismatch
	}
	if err := validateRows(parsed.rows, want); err != nil {
		return parsedOutput{}, err
	}
	return parsed, nil
}

func parseBenchmarkRow(fields []string) (benchmarkRow, error) {
	if len(fields) < 2 {
		return benchmarkRow{}, errInvalidIterations
	}
	leaf, cpu, err := splitBenchmarkName(fields[0])
	if err != nil {
		return benchmarkRow{}, err
	}
	iterations, err := parsePositiveInteger(fields[1])
	if err != nil {
		return benchmarkRow{}, errInvalidIterations
	}
	metricFields := fields[2:]
	if len(metricFields)%2 != 0 {
		return benchmarkRow{}, errMalformedMetricPair
	}
	seen := make(map[string]bool, len(metricFields)/2)
	metrics := make([]metricValue, 0, len(metricFields)/2)
	for index := 0; index < len(metricFields); index += 2 {
		value, err := strconv.ParseFloat(metricFields[index], 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || math.Signbit(value) {
			return benchmarkRow{}, errInvalidMetricValue
		}
		unit := metricFields[index+1]
		if seen[unit] {
			return benchmarkRow{}, errDuplicateMetricUnit
		}
		seen[unit] = true
		metrics = append(metrics, metricValue{unit: unit, value: value})
	}
	return benchmarkRow{leaf: leaf, cpu: cpu, iterations: iterations, metrics: metrics}, nil
}

// splitBenchmarkName removes an optional numeric CPU suffix. A name without a
// suffix ran with the default parallelism of one.
func splitBenchmarkName(token string) (string, int, error) {
	dash := strings.LastIndexByte(token, '-')
	if dash <= 0 {
		return token, 1, nil
	}
	suffix := token[dash+1:]
	if suffix == "" || !isDigits(suffix) {
		return token, 1, nil
	}
	cpu, err := parsePositiveInteger(suffix)
	if err != nil {
		return "", 0, errInvalidBenchmarkName
	}
	return token[:dash], int(cpu), nil
}

func parsePositiveInteger(token string) (int64, error) {
	if !isDigits(token) {
		return 0, errInvalidIterations
	}
	value, err := strconv.ParseInt(token, 10, 64)
	if err != nil || value <= 0 {
		return 0, errInvalidIterations
	}
	return value, nil
}

func isDigits(token string) bool {
	if token == "" {
		return false
	}
	for index := 0; index < len(token); index++ {
		if token[index] < '0' || token[index] > '9' {
			return false
		}
	}
	return true
}

func validateRows(rows []benchmarkRow, want outputExpectation) error {
	expected := make(map[string]caseExpectation, len(want.cases))
	for _, c := range want.cases {
		if _, exists := expected[c.leaf]; exists {
			return fmt.Errorf("duplicate case record: %w", errUnexpectedCase)
		}
		expected[c.leaf] = c
	}
	counts := make(map[string]int, len(want.cases))
	for _, row := range rows {
		c, ok := expected[row.leaf]
		if !ok {
			return errUnexpectedCase
		}
		if row.cpu != want.cpu {
			return errUnexpectedParallelism
		}
		counts[row.leaf]++
		if counts[row.leaf] > c.samples {
			return errExtraRow
		}
		if err := validateMetrics(row.metrics, c); err != nil {
			return err
		}
	}
	for _, c := range want.cases {
		if counts[c.leaf] != c.samples {
			return errMissingRow
		}
	}
	return nil
}

func validateMetrics(metrics []metricValue, want caseExpectation) error {
	expected := make(map[string]bool, len(want.units))
	for _, unit := range want.units {
		expected[unit] = true
	}
	present := make(map[string]bool, len(metrics))
	for _, m := range metrics {
		if !expected[m.unit] {
			return errUnexpectedUnit
		}
		present[m.unit] = true
	}
	for unit := range expected {
		if !present[unit] {
			return errMissingRequiredUnit
		}
	}
	return nil
}

func formatMetricValue(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}

func formatBenchmarkRow(row benchmarkRow) string {
	var builder strings.Builder
	fmt.Fprintf(&builder, "%s: iterations=%d", row.leaf, row.iterations)
	for _, m := range row.metrics {
		fmt.Fprintf(&builder, " %s=%s", m.unit, formatMetricValue(m.value))
	}
	return builder.String()
}
