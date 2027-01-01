# Local performance review

`go tool perf` is a contributor-only tool for manual pre-release performance
review. It runs fixed local workloads and saves diagnostic reports for later
comparison. It is not part of the Psi CLI, system prompt, or CI. Measurements
are refused when `CI` or `GITHUB_ACTIONS` is `1` or `true`, so do not add this
procedure to workflows, scheduled jobs, or release jobs.

There are no timing thresholds and no automatic baseline updates. Compare
reports from the same host, and treat suspicious changes as a prompt for manual
review. A first reference is not a regression pass.

## Prerequisites

- Run commands from the checkout root. Cache the Go toolchain and module
  dependencies first. The provider workloads use synthetic responses and
  require no sign-in.
- Use the Go toolchain selected by `go.mod` (Go 1.27 or later). The tool
  preserves `PATH`, selected Go cache locations, and offline settings, and it
  gives children a private home and temporary directory.
- For a release candidate, complete the local [release proof](release-proof.md)
  from a clean normal clone or linked worktree. Run the candidate command from
  the same checkout and commit with that proof's assets.
- Run comparisons on the same host with the same CPU class, operating system,
  architecture, Go version, and build tags. The report records unavailable CPU
  information as a note.
- Expect local cost. A full run executes 29 cases with five samples each
  (145 samples), and the Markdown cases include 1 MiB inputs. The workload can
  take minutes. Use a suite command or `-smoke` while developing the tool.
  Profile captures run a benchmark twice, once for CPU and once for heap.

The tool starts all Go and Git children through the shared managed-subprocess
helper. It captures only benchmark stdout; it does not save request bodies,
headers, child errors, or Git status filenames.

## Runtime suites and saved reports

For diagnostics, use the ignored `temp/` directory in a development checkout.
Keep diagnostics out of the release checkout, including ignored output.

```sh
mkdir -p temp
go tool perf                       # all five suites
go tool perf markdown              # one suite
go tool perf -smoke -out temp/all  # one smoke sample per case
go tool perf -out temp/run         # all suites, five samples per case
```

Runtime suites are `markdown`, `terminal`, `context`, `provider`, and
`submit`. Without `-out`, the command prints a diagnostic summary. With
`-out NEW_DIR`, it creates a new directory, saves child stdout under `raw/`,
and publishes `report.json` last. The directory must not exist, its parent must
exist, and an output inside the checkout must be ignored by Git first. The tool
publishes the completed report with a hard link so it cannot replace an
existing report. If the filesystem does not support hard links, publication
fails. Keep the raw output and retry on a filesystem that supports hard links.

If a directory name matches a command flag or `--`, use the inline form
`-out=NAME` or `-assets=NAME`. For example, `-out -smoke` is a usage error,
not a request to save a full run in a directory named `-smoke`.

Normal runs use five samples. Fixed-iteration cases use ten iterations per
sample, and adaptive cases use a one-second benchmark target. `-smoke` uses one
sample and one iteration per case. Dirty checkouts are labeled diagnostic.
For any failure, use a fresh output directory and keep existing evidence.

Compare two saved reports from the same host:

```sh
go tool perf compare temp/old/report.json temp/new/report.json
```

The comparison rejects missing sample positions, metric values, smoke mode,
CGO settings, or checkout status. It recomputes medians, ranges, signed
differences, and percentages. It does not apply a timing threshold. When an
old value is zero, it shows the change in units and `n/a` for the percentage.
Diagnostic reports are not release references.

## Hot-path allocation checks

Before changing streaming, terminal rendering, provider parsing, or capped
reads, record allocation and output evidence from the same host with the same
Go toolchain and fixtures on both sides. Use a fresh output path for each
side and keep earlier evidence.

Terminal allocation guards and fixture tests:

```sh
go test -tags localperf -v -run '^Test(Allocation|PerfTerminal)' -count=1 ./internal/terminal ./internal/app
```

Terminal runtime report, using a fresh directory per side:

```sh
mkdir -p temp
go tool perf terminal -out temp/terminal-before
# Apply the code change before collecting the second report.
go tool perf terminal -out temp/terminal-after
go tool perf compare temp/terminal-before/report.json temp/terminal-after/report.json
```

Provider allocation benchmarks, five samples per side:

```sh
go test -tags localperf -run '^$' -bench '^BenchmarkAllocation' -benchmem -cpu=1 -count=5 ./internal/provider
```

Capped-read benchmark:

```sh
go test -run '^$' -bench '^BenchmarkReadFileTool$/^DefaultByteCap$' -benchmem -benchtime=10x -count=3 -cpu=1 ./internal/tools
```

Compare allocation medians and ranges and the related output counters or
exact results. Investigate a repeatable increase before accepting the change.
For a new benchmark, add the benchmark before editing production code. A
first measurement is a reference, not a comparison.

## Complete release candidate flow

Complete the local [release proof](release-proof.md) first from a clean normal
clone or linked worktree at the candidate commit. From that same checkout,
run all runtime suites with the proof assets:

```sh
go tool perf size -assets /path/to/proof/assets
go tool perf -assets /path/to/proof/assets -out /path/to/review/candidate
```

`size` prints the candidate version, revision, toolchain, and the five
production executable sizes and SHA-256 digests. It checks the anchored numeric
`var version` in `cmd/psi/main.go`, the exact 15-file asset inventory plus
`SHA256SUMS`, bounded lowercase checksums, regular non-symlink entries, and
each executable's `debug/buildinfo` contract. It hashes assets but never
builds, fetches, extracts, or executes them. The proof, not this command,
verifies archive contents and packaging policy.

The combined `-assets ... -out ...` command is reserved for a complete release
candidate run. It rejects `-smoke`, requires all five runtime suites, and
requires both the assets and output directory to be outside the checkout. The
output must also be outside the assets directory, and parent symlinks are
resolved before creation. Before asset checks and again before publication,
the tool requires a clean checkout (including ignored files) with a real
`.git` directory or a regular, non-symlink `.git` file for a linked worktree.
The linked registration must be under the common Git directory's `worktrees`
directory and point back to this checkout. Git must return an empty prefix
line and a nonempty list of tracked files without `assume-unchanged` or
`skip-worktree` flags. A changed HEAD or any strict check failure prevents
publication of `report.json`. These snapshots do not lock the checkout or
detect changes made and reverted between checks. Do not edit or switch the
checkout during the run. Standalone `perf size` does not take these snapshots.

The report records both strict check outcomes and candidate version, revision,
target, toolchain, digest, and byte count separately from samples. Release
eligibility is derived on write and read; the stored label alone is not
trusted. Only two eligible reports yield a release comparison, and that
comparison shows bytes per target rather than comparing digests or version
strings. The output label `release candidate: eligible` means the tool checks
passed; it is not a timing verdict.

In a dirty development worktree, use diagnostic runs without `-assets`.

## Profiles

Capture CPU and heap profiles for one runtime benchmark leaf:

```sh
mkdir -p temp
go tool perf profile markdown -case BenchmarkRenderMarkdownPlain1MiB -out temp/profile
go tool pprof -top temp/profile/cpu.test temp/profile/cpu.pprof
go tool pprof -top -alloc_space temp/profile/heap.test temp/profile/heap.pprof
go tool pprof -top -inuse_space temp/profile/heap.test temp/profile/heap.pprof
```

The `-case` value must resolve to one benchmark leaf in the suite registry.
An exact leaf is recommended; an unambiguous prefix is accepted. Unknown or
ambiguous selectors are rejected before any child starts. The
command runs separate CPU and heap captures with `-count=1` and the case's
normal iteration policy (fixed iterations or the adaptive target). On Windows,
test binaries add `.exe`. It writes `cpu.test`, `heap.test`, `cpu.pprof`, and
`heap.pprof` in a new private output directory. The output directory follows
the same no-overwrite and Git-ignore rules as diagnostic output.

A profile capture is a diagnostic aid, not a release reference. Profiling
overhead changes timing, and the tool does not publish `report.json` or a
comparison for profiles. Require readable profiles, not specific sample
counts. `-alloc_space` shows cumulative allocations, while `-inuse_space`
shows retained heap; neither exit profile proves peak memory. If a capture
fails, inspect the named error and use a fresh output directory; partial files
are preserved.

## Check Psi's profiling build

Psi's `profile` build tag is separate from `go tool perf`. Run these checks
locally when changing capture handling or the startup and shutdown paths.
They are not part of CI. From the checkout root:

```sh
mkdir -p temp
go build -o temp/psi-default ./cmd/psi
go build -tags profile -o temp/psi-profile ./cmd/psi
go test -v -count=1 -run '^(TestProfile|TestHelpLanguage|TestActualLiveReplay|TestActualAppQuitReleasesTTYAndPersistsPartial$)' ./internal/app -psi-test-binary="$PWD/temp/psi-default"
go test -v -count=1 -tags profile -run '^(TestProfile|TestHelpLanguage|TestActualLiveReplay|TestActualAppQuitReleasesTTYAndPersistsPartial$)' ./internal/app -psi-test-binary="$PWD/temp/psi-profile"
go test -run '^Test(CommandDocsParity|Profile)' ./internal/terminal
go test -tags profile -run '^Test(CommandDocsParity|Profile)' ./internal/terminal
```

The tagged build also samples CPU until orderly shutdown. Omission writes
`cpu.pprof` in `psi-profile-*`; `--cpu-profile <file>` writes to an existing
parent directory without changing trace or heap locations. Check readable
short-run CPU profiles and traces for both destinations, not a sample count or
duration. Inspect locally with a loopback viewer and select **Flame Graph**:

```sh
BIN="$PWD/temp/psi-profile"
go tool pprof -top -cum "$BIN" CPU
go tool pprof -http=127.0.0.1:8080 -no_browser "$BIN" CPU
```

Choose a free loopback port and do not expose the viewer beyond loopback. CPU
sampling adds overhead and has no time or size limit. Captures can reveal
paths, stacks and timing; use private directories and keep captures private.
A custom destination's parent must already exist. Psi never overwrites an
existing file or `.partial` file; failed stages remain as `.partial` files.

On Windows, build with `.exe` suffixes and pass absolute Windows paths to
`-psi-test-binary`. Run Windows-sensitive checks on a native Windows host.
The RPC tests run on Linux, macOS, and Windows. The PTY and signal cases run
only on Linux and macOS. Without `-psi-test-binary`, the delivered-binary
cases skip; check the named results when validating a binary.

## Offline and failure recovery

Measurements work offline when the selected Go toolchain and module
dependencies are already cached. The tool passes explicit offline environment
settings to Go and Git children; it does not use a shell or inherit ambient Go
flags, proxies, credentials, or secret variables. A missing toolchain,
dependency, or Git checkout stops the run with a step-specific error.

Failed runs leave no final `report.json`; reserved directories, raw benchmark
output, or partial profile files may remain for inspection. Never reuse or
delete existing evidence. Fix the cause and choose a new output name. Release
proof failures follow the recovery procedure in
[release proof](release-proof.md).

## Pre-tag review

Before tagging a release:

1. Complete the local [release proof](release-proof.md) on the release commit
   in a clean normal clone or linked worktree.
2. Run the complete release candidate flow above from that same checkout, using
   the completed proof assets and an output directory outside the checkout.
3. Compare the candidate with an explicitly accepted prior report from the same
   host using `go tool perf compare`. Compare timing diagnostics and per-target
   production sizes.
4. Repeat suspicious changes and review the diff, profiles, and workloads
   manually. A first reference is not a regression pass.

Do not run this procedure in CI, scheduled workflows, or release workflows.
