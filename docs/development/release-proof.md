# Release proof

The release proof builds, packages, and verifies the candidate release assets
without publishing anything. `scripts/release-proof.sh` does the work. The
manual `release-proof` GitHub Actions workflow calls the same script on an
`ubuntu-latest` runner.

## Prerequisites

Run the script from the root of a clean Git checkout at the candidate commit.
`git status --porcelain` must be empty, including untracked files. Use a
normal clone, not a linked Git worktree or submodule: Go omits `vcs.*` metadata
when `.git` is a file, and the script rejects that checkout before building.

The host needs Bash 3.2 or newer, Git, Go 1.27 or later, awk, tar, zip,
unzip, cmp, sort, diff, and sha256sum. Cross-compilation needs no C compiler
because the script sets `CGO_ENABLED=0`.

The script pins `GOWORK=off`, `GOENV=off`, and an empty `GOFLAGS` so caller
settings cannot change the build. It sets `GOTOOLCHAIN=auto`, so Go selects the
repository toolchain (`toolchain go1.27.5`) and downloads it when the host
toolchain is older. Set `GOPROXY=https://proxy.golang.org` for a normal run.
For an offline run, populate `GOMODCACHE` first and set `GOPROXY=off`. The
script records `vcs.revision`, `vcs.time`, and `vcs.modified=false`, so a
shallow clone with a clean working tree is sufficient.

## Run the proof

Choose a strict `vX.Y.Z` tag whose version matches `var version` in `main.go`
and an absolute run directory under an existing parent owned by the current
user with no group or other write permission. Mode `0755` is allowed; a group-
or other-writable parent such as `/tmp` (mode `1777`) is rejected. The parent
must be outside the checkout, and the run directory must not exist.

```sh
bash scripts/release-proof.sh v0.5.4 /path/to/run-parent/run
```

The script checks the tag, checkout state, and version before any build. It
reserves the run directory with `mkdir` and never reuses or deletes existing
output. On success, the verified files are under `<run>/assets`.

## Targets and asset names

Five targets are built:

| Target | Standalone | Archive |
| --- | --- | --- |
| `linux/amd64` | `psi_<version>_linux_amd64` | `psi_<version>_linux_amd64.tar.gz` |
| `linux/arm64` | `psi_<version>_linux_arm64` | `psi_<version>_linux_arm64.tar.gz` |
| `darwin/arm64` | `psi_<version>_darwin_arm64` | `psi_<version>_darwin_arm64.tar.gz` |
| `windows/amd64` | `psi_<version>_windows_amd64.exe` | `psi_<version>_windows_amd64.zip` |
| `windows/arm64` | `psi_<version>_windows_arm64.exe` | `psi_<version>_windows_arm64.zip` |

`SHA256SUMS` lists those ten files in filename order. Run
`sha256sum -c SHA256SUMS` in the assets directory to verify them.

Each archive contains five files: `psi` (`psi.exe` on Windows), `LICENSE`,
`licenses/ac.LICENSE`, `licenses/loop.LICENSE`, and `licenses/pi.LICENSE`.
The license files are byte-identical to `LICENSE`, `internal/ac/LICENSE`,
`internal/loop/LICENSE`, and `cmd/catalog-bake/LICENSE.pi`.

The script verifies every executable with `go version -m`: module path
`github.com/hypernewbie/psi`, the target `GOOS` and `GOARCH`, `CGO_ENABLED=0`,
`-trimpath=true`, `vcs.revision` equal to the checkout commit, a nonempty
`vcs.time`, and `vcs.modified=false`. It checks each archive member list before
extraction, compares extracted bytes with the inputs, and checks that only the
Unix executable is executable. It does not execute the built binaries.

Two target builds run at a time. The script waits for both builds of each pair
and stops before the next pair or packaging if either build fails.

## Manual workflow

The `release-proof` workflow runs only on `workflow_dispatch` with a required
`tag` input. It has read-only permissions and keeps no cache or artifact
uploads. The runner installs the Go toolchain declared in `go.mod` through
`go-version-file`. The workflow must be on the default branch before dispatch;
select the branch that contains the approved candidate commit, with the
candidate tag as input. The step checks that `HEAD` equals `GITHUB_SHA`, logs
`uname -sm` and `go version`, and runs the same script with
`$RUNNER_TEMP/proof`.

## Failure recovery

A failed run leaves its run directory and any partial files in it. Read the
error and the named target or member, then fix the cause. Use a new run
directory for the next attempt; the script refuses an occupied path.

The script stops on any tag, version, checkout, archive inventory, build
metadata, or checksum mismatch. Do not bypass a mismatch.

## Distribution limits

The proof is a build and packaging check only. It does not publish, tag, sign,
or notarize anything, and the workflow has no write permissions. The license
files are proof inputs, not a complete third-party notice bundle: distribution
still needs the notice and rights decisions for in-tree and upstream
components, including the `internal/ac` port and the OpenRouter catalog data.
macOS executables are not Developer ID signed or notarized, and Windows
executables are not Authenticode signed.
