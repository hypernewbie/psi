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

- Run commands from the root of a normal Git clone. Sign-in and module
  dependencies must already be available offline.
- Use the Go toolchain selected by `go.mod` (Go 1.27 or later). The tool
  preserves `PATH`, selected Go cache locations, and offline settings, and it
  gives children a private home and temporary directory.
- Do not use a linked worktree for the release candidate flow. Prepare a
  completed local [release proof](release-proof.md) first, and use assets from
  that proof. The proof rejects linked worktrees.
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

```sh
go tool perf                      # all five suites
go tool perf markdown             # one suite
go tool perf -smoke -out out/all  # one smoke sample per case
go tool perf -out out/run         # all suites, five samples per case
```

Runtime suites are `markdown`, `terminal`, `context`, `provider`, and
`submit`. Without `-out`, the command prints a diagnostic summary. With
`-out NEW_DIR`, it creates a new directory, saves child stdout under `raw/`,
and publishes `report.json` last. The directory must not exist, its parent must
exist, and an output inside the checkout must be ignored by Git first. The tool
never overwrites earlier evidence.

Normal runs use five samples. Fixed-iteration cases use ten iterations per
sample, and adaptive cases use a one-second benchmark target. `-smoke` uses one
sample and one iteration per case. Dirty checkouts are labeled diagnostic.
For any failure, use a fresh output directory and keep existing evidence.

Compare two saved reports from the same host:

```sh
go tool perf compare out/old/report.json out/new/report.json
```

The comparison recomputes medians, ranges, signed differences, and
percentages. It does not apply a timing threshold. When an old value is zero,
the change is shown in units with `n/a` for the percentage. Diagnostic reports
are not release references.

## Complete release candidate flow

Complete the local [release proof](release-proof.md) first from the clean
normal clone at the candidate commit, then run all runtime suites with that
proof:

```sh
go tool perf size -assets /path/to/proof/assets
go tool perf -assets /path/to/proof/assets -out /path/to/review/candidate
```

`size` prints the candidate version, revision, toolchain, and the five
production executable sizes and SHA-256 digests. It checks the anchored numeric
`var version` in `main.go`, the exact 15-file asset inventory plus
`SHA256SUMS`, bounded lowercase checksums, regular non-symlink entries, and
each executable's `debug/buildinfo` contract. It hashes assets but never
builds, fetches, extracts, or executes them. The proof, not this command,
verifies archive contents and packaging policy.

The combined `-assets ... -out ...` command is reserved for a complete release
candidate run. It rejects `-smoke`, requires all five runtime suites, and
requires both the assets and output directory to be outside the checkout. The
output must also be outside the assets directory, and parent symlinks are
resolved before creation. It checks for a real `.git` directory, an empty Git
prefix, an entirely clean checkout (including ignored files), and clean index
flags before asset checks and again before publication. A changed HEAD or any
strict check failure publishes no `report.json`.

The report records both strict check outcomes and candidate version, revision,
target, toolchain, digest, and byte count separately from samples. Release
eligibility is derived on write and read; the stored label alone is not
trusted. Only two eligible reports yield a release comparison, and that
comparison shows bytes per target rather than comparing digests or version
strings. The output label `release candidate: eligible` means the tool checks
passed; it is not a timing verdict.

Do not generate a proof from a linked worktree. Real proof ingestion and an
external output directory require the same clean normal clone used for the
proof. In a dirty development worktree, use diagnostic runs without `-assets`.

## Profiles

Capture CPU and heap profiles for one runtime benchmark leaf:

```sh
go tool perf profile markdown -case BenchmarkRenderMarkdownPlain1MiB -out out/profile
go tool pprof -top out/profile/cpu.test out/profile/cpu.pprof
go tool pprof -top -alloc_space out/profile/heap.test out/profile/heap.pprof
go tool pprof -top -inuse_space out/profile/heap.test out/profile/heap.pprof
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
   in a clean normal clone.
2. Run the complete release candidate flow above from that same clone, using
   the completed proof assets and an output directory outside the checkout.
3. Compare the candidate with an explicitly accepted prior report from the same
   host using `go tool perf compare`. Compare timing diagnostics and per-target
   production sizes.
4. Repeat suspicious changes and review the diff, profiles, and workloads
   manually. A first reference is not a regression pass.

Do not run this procedure in CI, scheduled workflows, or release workflows.
