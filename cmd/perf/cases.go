package main

import (
	"fmt"
	"regexp"
	"runtime"
	"strings"
)

const modulePath = "github.com/hypernewbie/psi"

const (
	// expectedParallelism is the benchmark parallelism selected with -cpu and
	// GOMAXPROCS.
	expectedParallelism = 1
	// fixedIterations is the number of iterations each sample of a fixed case
	// runs in a normal (non-smoke) run.
	fixedIterations = 10
	normalSamples   = 5
	smokeSamples    = 1
)

// benchmarkTags is the Go build tag that enables the local performance
// workloads. It is also recorded in reports.
var benchmarkTags = []string{"localperf"}

type iterationPolicy string

const (
	adaptivePolicy iterationPolicy = "adaptive"
	fixedPolicy    iterationPolicy = "fixed"
)

// benchmarkCase identifies one measured workload.
type benchmarkCase struct {
	suite  string
	pkg    string
	leaf   string
	policy iterationPolicy
	units  []string
}

// benchmarkCaseRecord builds a case whose required units are the standard
// benchmark metrics plus any workload-specific metrics.
func benchmarkCaseRecord(suite, pkg, leaf string, policy iterationPolicy, extraUnits ...string) benchmarkCase {
	units := []string{"ns/op", "B/op", "allocs/op"}
	units = append(units, extraUnits...)
	return benchmarkCase{suite: suite, pkg: pkg, leaf: leaf, policy: policy, units: units}
}

func markdownCases() []benchmarkCase {
	const pkg = modulePath + "/internal/terminal"
	return []benchmarkCase{
		benchmarkCaseRecord("markdown", pkg, "BenchmarkRenderMarkdown1MiB", adaptivePolicy, "MB/s"),
		benchmarkCaseRecord("markdown", pkg, "BenchmarkRenderMarkdownPlain1MiB", adaptivePolicy, "MB/s"),
		benchmarkCaseRecord("markdown", pkg, "BenchmarkMarkdownStream1MiB", adaptivePolicy, "MB/s"),
		benchmarkCaseRecord("markdown", pkg, "BenchmarkMarkdownStreamSingleCharacterDeltas/1000", adaptivePolicy),
		benchmarkCaseRecord("markdown", pkg, "BenchmarkMarkdownStreamSingleCharacterDeltas/10000", adaptivePolicy),
		benchmarkCaseRecord("markdown", pkg, "BenchmarkPerfMarkdownShort", adaptivePolicy),
	}
}

func terminalCases() []benchmarkCase {
	const pkg = modulePath + "/internal/terminal"
	var cases []benchmarkCase
	for _, leaf := range []string{"Text", "VisibleThinking", "HiddenThinking", "Resize"} {
		cases = append(cases, benchmarkCaseRecord("terminal", pkg, "BenchmarkPerfTerminal/"+leaf, adaptivePolicy, "frames/op", "writes/op", "output-bytes/op"))
	}
	return cases
}

func contextCases() []benchmarkCase {
	const (
		sessionPkg = modulePath + "/internal/session"
		agentPkg   = modulePath + "/internal/agent"
	)
	var cases []benchmarkCase
	for _, size := range []string{"4", "128"} {
		cases = append(cases,
			benchmarkCaseRecord("context", sessionPkg, "BenchmarkPerfSession/Cold/"+size, fixedPolicy),
			benchmarkCaseRecord("context", sessionPkg, "BenchmarkPerfSession/Warm/"+size, adaptivePolicy),
			benchmarkCaseRecord("context", sessionPkg, "BenchmarkPerfSession/Append/"+size, fixedPolicy),
			benchmarkCaseRecord("context", sessionPkg, "BenchmarkPerfSession/Compaction/"+size, fixedPolicy),
			benchmarkCaseRecord("context", agentPkg, "BenchmarkPerfAgentContext/Tokens/"+size, adaptivePolicy),
			benchmarkCaseRecord("context", agentPkg, "BenchmarkPerfAgentContext/Request/"+size, adaptivePolicy),
		)
	}
	return cases
}

func providerCases() []benchmarkCase {
	const pkg = modulePath + "/internal/provider"
	var cases []benchmarkCase
	for _, leaf := range []string{"Anthropic", "OpenAICompletions", "OpenAIResponses", "Google", "Mistral", "CodexNoAuth"} {
		cases = append(cases, benchmarkCaseRecord("provider", pkg, "BenchmarkPerfProvider/"+leaf, adaptivePolicy, "request-bytes/op"))
	}
	return cases
}

func submitCases() []benchmarkCase {
	const pkg = modulePath + "/internal/agent"
	return []benchmarkCase{
		benchmarkCaseRecord("submit", pkg, "BenchmarkPerfSubmit", fixedPolicy, "request-bytes/op"),
	}
}

// allRuntimeCases returns every runtime benchmark case in registry order.
func allRuntimeCases() []benchmarkCase {
	cases := append([]benchmarkCase(nil), markdownCases()...)
	cases = append(cases, terminalCases()...)
	cases = append(cases, contextCases()...)
	cases = append(cases, providerCases()...)
	return append(cases, submitCases()...)
}

// runtimeSuiteNames returns the implemented runtime suites in canonical order.
func runtimeSuiteNames() []string {
	return []string{"markdown", "terminal", "context", "provider", "submit"}
}

// casesForSuite returns the cases of one known suite.
func casesForSuite(name string) []benchmarkCase {
	var selected []benchmarkCase
	for _, c := range allRuntimeCases() {
		if c.suite == name {
			selected = append(selected, c)
		}
	}
	return selected
}

// selectCases validates suite names and returns their cases in canonical order.
func selectCases(names []string) ([]benchmarkCase, error) {
	known := make(map[string]bool)
	for _, name := range runtimeSuiteNames() {
		known[name] = true
	}
	requested := make(map[string]bool)
	for _, name := range names {
		if !known[name] {
			return nil, fmt.Errorf("unknown suite %q", name)
		}
		requested[name] = true
	}
	var selected []benchmarkCase
	for _, c := range allRuntimeCases() {
		if requested[c.suite] {
			selected = append(selected, c)
		}
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("no benchmark cases selected")
	}
	return selected, nil
}

func sampleCount(smoke bool) int {
	if smoke {
		return smokeSamples
	}
	return normalSamples
}

func fixedIterationCount(smoke bool) int64 {
	if smoke {
		return 1
	}
	return fixedIterations
}

// childGroup is one go test invocation. Cases are grouped by package, filter
// depth (parent path) and iteration policy so each name component can be
// anchored and nested selectors stay separate from top-level selectors.
type childGroup struct {
	pkg      string
	policy   iterationPolicy
	parent   string
	leaves   []benchmarkCase
	selector string
}

func buildChildGroups(cases []benchmarkCase) []childGroup {
	type groupKey struct {
		pkg    string
		policy iterationPolicy
		parent string
	}
	var order []groupKey
	byKey := make(map[groupKey]*childGroup)
	for _, c := range cases {
		components := strings.Split(c.leaf, "/")
		parent := strings.Join(components[:len(components)-1], "/")
		key := groupKey{pkg: c.pkg, policy: c.policy, parent: parent}
		group, ok := byKey[key]
		if !ok {
			group = &childGroup{pkg: c.pkg, policy: c.policy, parent: parent}
			byKey[key] = group
			order = append(order, key)
		}
		group.leaves = append(group.leaves, c)
	}
	groups := make([]childGroup, 0, len(order))
	for _, key := range order {
		group := byKey[key]
		group.selector = groupSelector(group.parent, group.leaves)
		groups = append(groups, *group)
	}
	return groups
}

// groupSelector anchors every benchmark name component. Nested cases keep one
// regex component per benchmark path level.
func groupSelector(parent string, cases []benchmarkCase) string {
	var tail []string
	seen := make(map[string]bool)
	for _, c := range cases {
		components := strings.Split(c.leaf, "/")
		last := components[len(components)-1]
		if !seen[last] {
			seen[last] = true
			tail = append(tail, last)
		}
	}
	var parts []string
	if parent != "" {
		for _, component := range strings.Split(parent, "/") {
			parts = append(parts, "^"+regexp.QuoteMeta(component)+"$")
		}
	}
	parts = append(parts, anchoredAlternation(tail))
	return strings.Join(parts, "/")
}

// groupOutputExpectation builds the parser expectation for one child group.
func groupOutputExpectation(group childGroup, smoke bool) outputExpectation {
	expected := outputExpectation{
		goos:   runtime.GOOS,
		goarch: runtime.GOARCH,
		pkg:    group.pkg,
		cpu:    expectedParallelism,
	}
	for _, c := range group.leaves {
		expected.cases = append(expected.cases, caseExpectation{
			leaf:    c.leaf,
			units:   append([]string(nil), c.units...),
			samples: sampleCount(smoke),
		})
	}
	return expected
}

func anchoredAlternation(names []string) string {
	quoted := make([]string, len(names))
	for index, name := range names {
		quoted[index] = regexp.QuoteMeta(name)
	}
	if len(quoted) == 1 {
		return "^" + quoted[0] + "$"
	}
	return "^(" + strings.Join(quoted, "|") + ")$"
}

func groupArguments(group childGroup, smoke bool) []string {
	args := benchmarkArguments(group.selector, group.policy, sampleCount(smoke), smoke)
	return append(args, packageArgument(group.pkg))
}

// Profiles use a single sample but the same iteration policy as a normal run.
func benchmarkArguments(selector string, policy iterationPolicy, count int, smoke bool) []string {
	benchtime := "1s"
	if smoke || policy == fixedPolicy {
		benchtime = fmt.Sprintf("%dx", fixedIterationCount(smoke))
	}
	return []string{
		"test", "-mod=readonly",
		"-tags=" + strings.Join(benchmarkTags, ","),
		"-run", "^$",
		"-bench", selector,
		"-benchmem",
		fmt.Sprintf("-cpu=%d", expectedParallelism),
		"-benchtime", benchtime,
		"-count", fmt.Sprintf("%d", count),
		"-timeout=90s",
	}
}

func packageArgument(pkg string) string {
	prefix := modulePath + "/"
	if strings.HasPrefix(pkg, prefix) {
		return "./" + strings.TrimPrefix(pkg, prefix)
	}
	return pkg
}
