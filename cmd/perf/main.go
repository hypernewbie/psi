package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

const (
	exitOK     = 0
	exitFailed = 1
	exitUsage  = 2
)

type suiteOptions struct {
	smoke     bool
	out       string
	outSet    bool
	assets    string
	assetsSet bool
}

type sizeOptions struct {
	assets string
}

type commandDeps struct {
	lookup    envLookup
	start     startProcess
	files     reportFileOps
	buildInfo buildInfoReader
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	deps := commandDeps{lookup: os.LookupEnv, start: managedStarter, files: defaultReportFileOps()}
	os.Exit(runWithDeps(ctx, os.Args[1:], os.Stdout, os.Stderr, deps))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, lookup envLookup, start startProcess) int {
	return runWithDeps(ctx, args, stdout, stderr, commandDeps{
		lookup: lookup,
		start:  start,
		files:  defaultReportFileOps(),
	})
}

func runWithDeps(ctx context.Context, args []string, stdout, stderr io.Writer, deps commandDeps) int {
	if len(args) == 0 {
		return runRuntime(ctx, runtimeSuiteNames(), suiteOptions{}, stdout, stderr, deps)
	}
	if isHelpArgument(args[0]) {
		if len(args) != 1 {
			fmt.Fprintln(stderr, "perf: help takes no other arguments")
			printUsage(stderr)
			return exitUsage
		}
		printUsage(stdout)
		return exitOK
	}

	command, operands := args[0], args[1:]
	switch command {
	case "compare":
		paths, showHelp, err := parseCompareArguments(operands)
		if err != nil {
			fmt.Fprintf(stderr, "perf: compare: %s\n", err)
			printCompareUsage(stderr)
			return exitUsage
		}
		if showHelp {
			printCompareUsage(stdout)
			return exitOK
		}
		if err := runCompare(paths[0], paths[1], stdout); err != nil {
			fmt.Fprintf(stderr, "perf: %s\n", err)
			return exitFailed
		}
		return exitOK
	case "profile":
		options, showHelp, err := parseProfileArguments(operands)
		if err != nil {
			fmt.Fprintf(stderr, "perf: profile: %s\n", err)
			printProfileUsage(stderr)
			return exitUsage
		}
		if showHelp {
			printProfileUsage(stdout)
			return exitOK
		}
		if refuseCI(deps.lookup) {
			fmt.Fprintln(stderr, "perf: measurement is disabled when CI or GITHUB_ACTIONS is set to 1 or true")
			return exitFailed
		}
		root, err := checkoutRoot()
		if err != nil {
			fmt.Fprintf(stderr, "perf: %s\n", err)
			return exitFailed
		}
		if err := runProfileCommand(ctx, options, root, deps, stdout); err != nil {
			fmt.Fprintf(stderr, "perf: %s\n", err)
			return exitFailed
		}
		return exitOK
	case "size":
		options, showHelp, err := parseSizeOptions(operands)
		if err != nil {
			fmt.Fprintf(stderr, "perf: size: %s\n", err)
			printSizeUsage(stderr)
			return exitUsage
		}
		if showHelp {
			printSizeUsage(stdout)
			return exitOK
		}
		root, err := checkoutRoot()
		if err != nil {
			fmt.Fprintf(stderr, "perf: %s\n", err)
			return exitFailed
		}
		if err := runSizeCommand(ctx, options.assets, root, deps, stdout); err != nil {
			fmt.Fprintf(stderr, "perf: %s\n", err)
			return exitFailed
		}
		return exitOK
	}

	if isRuntimeSuite(command) {
		options, showHelp, err := parseSuiteOptions(command, operands)
		if err != nil {
			fmt.Fprintf(stderr, "perf: %s: %s\n", command, err)
			printSuiteUsage(stderr, command)
			return exitUsage
		}
		if showHelp {
			printSuiteUsage(stdout, command)
			return exitOK
		}
		return runRuntime(ctx, []string{command}, options, stdout, stderr, deps)
	}
	if strings.HasPrefix(command, "-") {
		options, showHelp, err := parseRunOptions(args)
		if err != nil {
			fmt.Fprintf(stderr, "perf: %s\n", err)
			printRunUsage(stderr)
			return exitUsage
		}
		if showHelp {
			printRunUsage(stdout)
			return exitOK
		}
		return runRuntime(ctx, runtimeSuiteNames(), options, stdout, stderr, deps)
	}
	fmt.Fprintf(stderr, "perf: unknown command %q\n", command)
	printUsage(stderr)
	return exitUsage
}

func runRuntime(ctx context.Context, suites []string, options suiteOptions, stdout, stderr io.Writer, deps commandDeps) int {
	if refuseCI(deps.lookup) {
		fmt.Fprintln(stderr, "perf: measurement is disabled when CI or GITHUB_ACTIONS is set to 1 or true")
		return exitFailed
	}
	root, err := checkoutRoot()
	if err != nil {
		fmt.Fprintf(stderr, "perf: %s\n", err)
		return exitFailed
	}
	if err := executeSuite(ctx, suites, options, root, deps, stdout); err != nil {
		fmt.Fprintf(stderr, "perf: %s\n", err)
		return exitFailed
	}
	return exitOK
}

func isRuntimeSuite(name string) bool {
	for _, suite := range runtimeSuiteNames() {
		if suite == name {
			return true
		}
	}
	return false
}

func parseSuiteOptions(name string, args []string) (suiteOptions, bool, error) {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	smoke := flags.Bool("smoke", false, "run one smoke sample per case")
	out := flags.String("out", "", "write raw output and report.json to a new directory")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return suiteOptions{}, true, nil
		}
		return suiteOptions{}, false, err
	}
	if flags.NArg() != 0 {
		return suiteOptions{}, false, errors.New("unexpected argument")
	}
	options := suiteOptions{smoke: *smoke, out: *out}
	flags.Visit(func(changed *flag.Flag) {
		if changed.Name == "out" {
			options.outSet = true
		}
	})
	if options.outSet && options.out == "" {
		return suiteOptions{}, false, errors.New("-out requires a directory")
	}
	return options, false, nil
}

func parseRunOptions(args []string) (suiteOptions, bool, error) {
	flags := flag.NewFlagSet("perf", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	smoke := flags.Bool("smoke", false, "run one smoke sample per case")
	out := flags.String("out", "", "write raw output and report.json to a new directory")
	assets := flags.String("assets", "", "read a completed local release proof from this assets directory")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return suiteOptions{}, true, nil
		}
		return suiteOptions{}, false, err
	}
	if flags.NArg() != 0 {
		return suiteOptions{}, false, errors.New("unexpected argument")
	}
	options := suiteOptions{smoke: *smoke, out: *out, assets: *assets}
	flags.Visit(func(changed *flag.Flag) {
		switch changed.Name {
		case "out":
			options.outSet = true
		case "assets":
			options.assetsSet = true
		}
	})
	if options.outSet && options.out == "" {
		return suiteOptions{}, false, errors.New("-out requires a directory")
	}
	if options.assetsSet && options.assets == "" {
		return suiteOptions{}, false, errors.New("-assets requires a directory")
	}
	if options.assetsSet && !options.outSet {
		return suiteOptions{}, false, errors.New("-assets requires -out")
	}
	if options.assetsSet && options.smoke {
		return suiteOptions{}, false, errors.New("-smoke cannot be combined with -assets")
	}
	return options, false, nil
}

func parseSizeOptions(args []string) (sizeOptions, bool, error) {
	flags := flag.NewFlagSet("size", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	assets := flags.String("assets", "", "completed local release proof assets directory")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return sizeOptions{}, true, nil
		}
		return sizeOptions{}, false, err
	}
	if flags.NArg() != 0 {
		return sizeOptions{}, false, errors.New("unexpected argument")
	}
	assetsSet := false
	flags.Visit(func(changed *flag.Flag) {
		if changed.Name == "assets" {
			assetsSet = true
		}
	})
	if !assetsSet || *assets == "" {
		return sizeOptions{}, false, errors.New("-assets requires a directory")
	}
	return sizeOptions{assets: *assets}, false, nil
}

func parseCompareArguments(args []string) ([]string, bool, error) {
	flags := flag.NewFlagSet("compare", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, true, nil
		}
		return nil, false, err
	}
	if flags.NArg() != 2 {
		return nil, false, errors.New("compare requires exactly two report paths")
	}
	return flags.Args(), false, nil
}

func executeSuite(ctx context.Context, suites []string, options suiteOptions, root string, deps commandDeps, stdout io.Writer) error {
	cases, err := selectCases(suites)
	if err != nil {
		return err
	}
	candidateRun := options.assetsSet
	if candidateRun {
		if options.smoke {
			return errors.New("-smoke cannot be combined with -assets")
		}
		if !options.outSet {
			return errors.New("-assets requires -out")
		}
		if !sameUnitSet(suites, runtimeSuiteNames()) {
			return errors.New("release candidate run requires all runtime suites")
		}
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

	var outputDir string
	var before, after gitSnapshot
	var strictBefore, strictAfter bool
	var candidate *candidateInfo
	if candidateRun {
		assetsDir, err := resolveExistingDirectory(options.assets)
		if err != nil {
			return err
		}
		rootResolved, err := filepath.EvalSymlinks(root)
		if err != nil {
			return errors.New("cannot resolve checkout root")
		}
		if pathWithin(rootResolved, assetsDir) {
			return errors.New("release candidate assets must be outside the checkout")
		}
		outputResolved, err := resolveNewOutputDestination(options.out)
		if err != nil {
			return err
		}
		if pathWithin(rootResolved, outputResolved) {
			return errors.New("release candidate output must be outside the checkout")
		}
		if pathWithin(assetsDir, outputResolved) {
			return errors.New("release candidate output must be outside the assets directory")
		}
		if err := reserveDestination(outputResolved); err != nil {
			return err
		}
		outputDir = outputResolved
		pinnedHead, err := childRunner.strictCheckout(ctx, root, tools.gitEnv)
		if err != nil {
			return err
		}
		version, err := readMainVersion(root)
		if err != nil {
			return err
		}
		checked, err := readCandidateAssets(assetsDir, version, pinnedHead, tools.version, deps.buildInfoFor())
		if err != nil {
			return err
		}
		candidate = &checked
		strictBefore = true
		before = gitSnapshot{revision: pinnedHead}
	} else {
		if options.outSet {
			outputDir, err = childRunner.reserveOutput(ctx, root, options.out, tools.gitEnv)
			if err != nil {
				return err
			}
		}
		before, err = childRunner.gitSnapshot(ctx, root, "before", tools.gitEnv)
		if err != nil {
			return err
		}
	}

	groups := buildChildGroups(cases)
	samplesByLeaf := make(map[string][]reportSample, len(cases))
	nextPosition := make(map[string]int, len(cases))
	cpuClass := ""
	cpuMissing := false
	rawIndex := 0
	for _, group := range groups {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("settlement: %w", err)
		}
		out, err := childRunner.runChild(ctx, childSpec{
			step: "benchmark " + group.selector,
			path: "go",
			args: groupArguments(group, options.smoke),
			dir:  root,
			env:  tools.benchmarkEnv,
		})
		if err != nil {
			return err
		}
		parsed, err := parseBenchmarkOutput(out.stdout, groupOutputExpectation(group, options.smoke))
		if err != nil {
			return fmt.Errorf("benchmark output: %w", err)
		}
		switch {
		case parsed.cpuClass == "":
			cpuMissing = true
		case cpuClass == "":
			cpuClass = parsed.cpuClass
		case cpuClass != parsed.cpuClass:
			return errors.New("inconsistent CPU class across benchmark children")
		}
		byLeaf := make(map[string]benchmarkCase, len(group.leaves))
		for _, c := range group.leaves {
			byLeaf[c.leaf] = c
		}
		for _, row := range parsed.rows {
			position := nextPosition[row.leaf]
			nextPosition[row.leaf] = position + 1
			samplesByLeaf[row.leaf] = append(samplesByLeaf[row.leaf], reportSample{
				Index:      position,
				Iterations: row.iterations,
				Metrics:    canonicalMetrics(row, byLeaf[row.leaf].units),
			})
		}
		if outputDir != "" {
			rawIndex++
			if err := writeRawOutput(outputDir, rawIndex, out.stdout); err != nil {
				return err
			}
		}
	}
	if cpuMissing {
		cpuClass = ""
	}

	if candidateRun {
		afterHead, err := childRunner.strictCheckout(ctx, root, tools.gitEnv)
		if err != nil {
			return err
		}
		if afterHead != before.revision {
			return errors.New("working tree revision changed during the run")
		}
		strictAfter = true
		after = gitSnapshot{revision: afterHead}
	} else {
		after, err = childRunner.gitSnapshot(ctx, root, "after", tools.gitEnv)
		if err != nil {
			return err
		}
		if after.revision != before.revision {
			return errors.New("working tree revision changed during the run")
		}
		if !bytes.Equal(before.status, after.status) {
			return errors.New("working tree status changed during the run")
		}
	}

	suiteNames := append([]string(nil), suites...)
	slices.Sort(suiteNames)
	rep := report{
		SchemaVersion:  reportSchemaVersion,
		FixtureVersion: fixtureVersion,
		Suites:         suiteNames,
		Smoke:          options.smoke,
		RevisionBefore: before.revision,
		RevisionAfter:  after.revision,
		DirtyBefore:    len(before.status) > 0,
		DirtyAfter:     len(after.status) > 0,
		StrictBefore:   strictBefore,
		StrictAfter:    strictAfter,
		Candidate:      candidate,
		Runtime: runtimeInfo{
			GoVersion:   tools.version,
			OS:          runtime.GOOS,
			Arch:        runtime.GOARCH,
			CPUClass:    cpuClass,
			Concurrency: expectedParallelism,
			CGO:         false,
			Tags:        append([]string(nil), benchmarkTags...),
		},
		Cases: make([]reportCase, 0, len(cases)),
	}
	for _, c := range cases {
		rep.Cases = append(rep.Cases, reportCase{
			Suite:   c.suite,
			Package: c.pkg,
			Leaf:    c.leaf,
			Policy:  c.policy,
			Units:   append([]string(nil), c.units...),
			Samples: samplesByLeaf[c.leaf],
		})
	}
	rep.ReleaseEligible = releaseEligibility(rep)
	if candidateRun && !rep.ReleaseEligible {
		return errors.New("release candidate report is not eligible")
	}
	if err := validateReport(&rep); err != nil {
		return fmt.Errorf("report: %w", err)
	}

	if outputDir != "" {
		data, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return errors.New("cannot encode report")
		}
		data = append(data, '\n')
		recheck := func() error {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("settlement: %w", err)
			}
			return nil
		}
		if err := publishReport(outputDir, data, recheck, deps.files); err != nil {
			return err
		}
		label := "diagnostic run"
		if rep.ReleaseEligible {
			label = "release candidate: eligible"
		} else if rep.DirtyBefore {
			label = "diagnostic run: working tree dirty"
		}
		fmt.Fprintf(stdout, "wrote report: %s (%s)\n", filepath.Join(outputDir, "report.json"), label)
		return nil
	}
	writeSummary(stdout, rep)
	return nil
}

func isHelpArgument(argument string) bool {
	return argument == "help" || argument == "-h" || argument == "--help"
}

func printUsage(writer io.Writer) {
	fmt.Fprintln(writer, "Usage: go tool perf [options]")
	fmt.Fprintln(writer, "       go tool perf <command> [arguments]")
	fmt.Fprintln(writer, "")
	fmt.Fprintln(writer, "Commands:")
	for _, suite := range runtimeSuiteNames() {
		fmt.Fprintf(writer, "  %s [-smoke] [-out NEW_DIR]\n", suite)
	}
	fmt.Fprintln(writer, "  profile SUITE -case EXACT_NAME -out NEW_DIR")
	fmt.Fprintln(writer, "  size -assets DIR")
	fmt.Fprintln(writer, "  compare [--] OLD_REPORT NEW_REPORT")
	fmt.Fprintln(writer, "")
	fmt.Fprintln(writer, "Run without a command to measure all runtime suites.")
	fmt.Fprintln(writer, "  -smoke          Run one smoke sample per case with one iteration.")
	fmt.Fprintln(writer, "  -out NEW_DIR    Save raw child output and report.json in a new directory.")
	fmt.Fprintln(writer, "  -assets DIR     With -out, run a complete release candidate from proof assets.")
	fmt.Fprintln(writer, "Run commands from the psi checkout root. Compare reads only saved reports; size never builds or runs assets.")
	fmt.Fprintln(writer, "Measurements are disabled when CI or GITHUB_ACTIONS is 1 or true.")
}

func printRunUsage(writer io.Writer) {
	fmt.Fprintln(writer, "Usage: go tool perf [options]")
	fmt.Fprintln(writer, "Run all runtime suites and print a diagnostic summary without -out.")
	fmt.Fprintln(writer, "  -smoke          Run one smoke sample per case with one iteration.")
	fmt.Fprintln(writer, "  -out NEW_DIR    Save raw child output and report.json in a new directory.")
	fmt.Fprintln(writer, "  -assets DIR     With -out, run a complete release candidate from proof assets.")
	fmt.Fprintln(writer, "Measurements are disabled when CI or GITHUB_ACTIONS is 1 or true.")
}

func printSuiteUsage(writer io.Writer, suite string) {
	fmt.Fprintf(writer, "Usage: go tool perf %s [-smoke] [-out NEW_DIR]\n", suite)
	fmt.Fprintln(writer, "Run the benchmark suite and print a diagnostic summary without -out.")
	fmt.Fprintln(writer, "  -smoke          Run one smoke sample per case with one iteration.")
	fmt.Fprintln(writer, "  -out NEW_DIR    Save raw child output and report.json in a new directory.")
	fmt.Fprintln(writer, "Measurements are disabled when CI or GITHUB_ACTIONS is 1 or true.")
}

func printProfileUsage(writer io.Writer) {
	fmt.Fprintln(writer, "Usage: go tool perf profile SUITE -case EXACT_NAME -out NEW_DIR")
	fmt.Fprintln(writer, "Capture one CPU and one heap profile for a runtime benchmark leaf (exact name or unambiguous prefix).")
	fmt.Fprintln(writer, "Uses -count=1 with the case's normal iteration policy and never writes report.json.")
	fmt.Fprintln(writer, "Profiles are diagnostic aids, not release references; measurements are disabled in CI.")
}

func printSizeUsage(writer io.Writer) {
	fmt.Fprintln(writer, "Usage: go tool perf size -assets DIR")
	fmt.Fprintln(writer, "Validate a completed local release proof's assets and print candidate sizes.")
	fmt.Fprintln(writer, "Never builds, fetches, extracts, or executes assets.")
}

func printCompareUsage(writer io.Writer) {
	fmt.Fprintln(writer, "Usage: go tool perf compare [--] OLD_REPORT NEW_REPORT")
	fmt.Fprintln(writer, "Compare two saved reports. Eligible release candidate reports also compare binary sizes per target.")
	fmt.Fprintln(writer, "No timing threshold is applied.")
}

// checkoutRoot matches the cmd/dev root checks without importing that command.
func checkoutRoot() (string, error) {
	root, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("cannot determine the current directory: %w", err)
	}

	for _, expectedFile := range []string{"go.mod", "main.go", "cmd/dev/main.go"} {
		info, err := os.Stat(filepath.Join(root, expectedFile))
		if err != nil || !info.Mode().IsRegular() {
			return "", fmt.Errorf("run this command from the psi checkout root (missing expected file %s)", expectedFile)
		}
	}
	return root, nil
}
