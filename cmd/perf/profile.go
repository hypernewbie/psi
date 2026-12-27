package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

type profileOptions struct {
	suite    string
	caseName string
	out      string
	selected benchmarkCase
}

func resolveProfileCase(suite, requested string) (benchmarkCase, error) {
	var exact []benchmarkCase
	for _, c := range casesForSuite(suite) {
		if c.leaf == requested {
			exact = append(exact, c)
		}
	}
	if len(exact) == 1 {
		return exact[0], nil
	}
	if len(exact) > 1 {
		return benchmarkCase{}, errors.New("benchmark case selector is ambiguous; provide an exact leaf")
	}
	var match benchmarkCase
	matches := 0
	for _, c := range casesForSuite(suite) {
		if strings.HasPrefix(c.leaf, requested) {
			match = c
			matches++
		}
	}
	if matches == 0 {
		return benchmarkCase{}, errors.New("unknown benchmark case for suite")
	}
	if matches > 1 {
		return benchmarkCase{}, errors.New("benchmark case selector is ambiguous; provide an exact leaf")
	}
	return match, nil
}

func parseProfileArguments(args []string) (profileOptions, bool, error) {
	if len(args) == 0 {
		return profileOptions{}, false, errors.New("profile requires a suite")
	}
	if len(args) == 1 && isHelpArgument(args[0]) {
		return profileOptions{}, true, nil
	}
	suite := args[0]
	if !isRuntimeSuite(suite) {
		return profileOptions{}, false, fmt.Errorf("unknown suite %q", suite)
	}
	flags := flag.NewFlagSet("profile", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	caseName := flags.String("case", "", "benchmark leaf to profile (exact name or unambiguous prefix)")
	out := flags.String("out", "", "write profiles and test binaries to a new directory")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return profileOptions{}, true, nil
		}
		return profileOptions{}, false, err
	}
	if flags.NArg() != 0 {
		return profileOptions{}, false, errors.New("unexpected argument")
	}
	caseSet, outSet := false, false
	flags.Visit(func(changed *flag.Flag) {
		switch changed.Name {
		case "case":
			caseSet = true
		case "out":
			outSet = true
		}
	})
	if !caseSet || *caseName == "" {
		return profileOptions{}, false, errors.New("-case requires a benchmark name")
	}
	if !outSet || *out == "" {
		return profileOptions{}, false, errors.New("-out requires a directory")
	}
	selected, err := resolveProfileCase(suite, *caseName)
	if err != nil {
		return profileOptions{}, false, err
	}
	return profileOptions{suite: suite, caseName: *caseName, out: *out, selected: selected}, false, nil
}

func exactProfileSelector(leaf string) string {
	components := strings.Split(leaf, "/")
	parts := make([]string, len(components))
	for index, component := range components {
		parts[index] = "^" + regexp.QuoteMeta(component) + "$"
	}
	return strings.Join(parts, "/")
}

func profileBinaryName(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".exe"
	}
	return base
}

func profileBenchtime(policy iterationPolicy) string {
	if policy == fixedPolicy {
		return fmt.Sprintf("%dx", fixedIterations)
	}
	return "1s"
}

func profileArguments(selected benchmarkCase, profileFlag, profilePath, binaryPath string) []string {
	return []string{
		"test", "-mod=readonly",
		"-tags=" + strings.Join(benchmarkTags, ","),
		"-run", "^$",
		"-bench", exactProfileSelector(selected.leaf),
		"-benchmem",
		fmt.Sprintf("-cpu=%d", expectedParallelism),
		"-benchtime", profileBenchtime(selected.policy),
		"-count", "1",
		"-timeout=90s",
		"-o", binaryPath,
		profileFlag, profilePath,
		packageArgument(selected.pkg),
	}
}

func requireProfileFile(path, label string) error {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() <= 0 {
		return fmt.Errorf("profile capture did not produce %s", label)
	}
	return nil
}

func runProfileCommand(ctx context.Context, options profileOptions, root string, deps commandDeps, stdout io.Writer) error {
	if !isRuntimeSuite(options.suite) {
		return fmt.Errorf("unknown suite %q", options.suite)
	}
	selected, err := resolveProfileCase(options.suite, options.caseName)
	if err != nil {
		return err
	}
	scratch, err := os.MkdirTemp("", "psi-perf-")
	if err != nil {
		return errors.New("cannot create private scratch directory")
	}
	defer os.RemoveAll(scratch)
	childRunner, err := newRunner(scratch, deps.lookup, deps.start)
	if err != nil {
		return err
	}
	tools, err := childRunner.resolveGoTools(ctx, root)
	if err != nil {
		return err
	}
	outputDir, err := childRunner.resolveDiagnosticOutput(ctx, root, options.out, tools.gitEnv)
	if err != nil {
		return err
	}
	if err := os.Mkdir(outputDir, 0o700); err != nil {
		if os.IsExist(err) {
			return errors.New("output destination already exists")
		}
		return errors.New("cannot create output directory")
	}

	cpuBinary := filepath.Join(outputDir, profileBinaryName("cpu.test"))
	cpuProfile := filepath.Join(outputDir, "cpu.pprof")
	heapBinary := filepath.Join(outputDir, profileBinaryName("heap.test"))
	heapProfile := filepath.Join(outputDir, "heap.pprof")
	captures := []struct {
		name         string
		flag         string
		profilePath  string
		profileLabel string
		binaryPath   string
		binaryLabel  string
	}{
		{name: "CPU", flag: "-cpuprofile", profilePath: cpuProfile, profileLabel: "cpu.pprof", binaryPath: cpuBinary, binaryLabel: profileBinaryName("cpu.test")},
		{name: "heap", flag: "-memprofile", profilePath: heapProfile, profileLabel: "heap.pprof", binaryPath: heapBinary, binaryLabel: profileBinaryName("heap.test")},
	}
	expectation := outputExpectation{
		goos:   runtime.GOOS,
		goarch: runtime.GOARCH,
		pkg:    selected.pkg,
		cpu:    expectedParallelism,
		cases: []caseExpectation{{
			leaf:    selected.leaf,
			units:   append([]string(nil), selected.units...),
			samples: 1,
		}},
	}
	for _, capture := range captures {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("settlement: %w", err)
		}
		out, err := childRunner.runChild(ctx, childSpec{
			step: "profile " + capture.name,
			path: "go",
			args: profileArguments(selected, capture.flag, capture.profilePath, capture.binaryPath),
			dir:  root,
			env:  tools.benchmarkEnv,
		})
		if err != nil {
			return err
		}
		parsed, err := parseBenchmarkOutput(out.stdout, expectation)
		if err != nil {
			return fmt.Errorf("profile output: %w", err)
		}
		if len(parsed.rows) != 1 {
			return errors.New("profile capture must report exactly one benchmark row")
		}
		if selected.policy == fixedPolicy && parsed.rows[0].iterations != fixedIterations {
			return errors.New("profile capture did not use the fixed iteration count")
		}
		if err := requireProfileFile(capture.binaryPath, capture.binaryLabel); err != nil {
			return err
		}
		if err := requireProfileFile(capture.profilePath, capture.profileLabel); err != nil {
			return err
		}
	}
	fmt.Fprintf(stdout, "wrote profiles: %s\n", outputDir)
	return nil
}
