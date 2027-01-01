# Release proof

The release proof builds, packages, and verifies the candidate release assets
without publishing anything. `scripts/release-proof.sh` does the work. The
manual `release-proof` GitHub Actions workflow calls the same script on an
`ubuntu-latest` runner. To attach verified assets to a draft GitHub Release,
see [Draft GitHub Releases](releases.md).

## Prerequisites

Run the script from the root of a clean Git checkout at the candidate commit.
Do not leave untracked or ignored files in the checkout. Go can include them
as source or embed inputs even though they are not part of the commit. Use a
normal clone or a linked worktree with a complete working tree and no
`assume-unchanged` or `skip-worktree` paths. A linked checkout must have a
regular, non-symlink `.git` file that selects a worktree registration in the
common Git directory. The registration must point back to this checkout.
Submodule checkouts and separate Git directories do not qualify.

The host needs Bash 3.2 or newer, Git, Go with automatic toolchain selection
(Go 1.21 or later), env, awk, tar, zip, unzip, cmp, sort, diff, and sha256sum.
The build requires Go 1.27 or later. Cross-compilation needs no C compiler
because the script sets `CGO_ENABLED=0`.

The script starts Go with a clean environment. It keeps these non-empty
settings from the caller:

- Command and directory settings: `PATH`, `HOME`, `TMPDIR`, `XDG_CACHE_HOME`,
  `GOCACHE`, and `GOMODCACHE`.
- Go module proxy: `GOPROXY`.
- HTTP proxy and certificate settings: `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`
  (also their lowercase forms), `SSL_CERT_FILE`, and `SSL_CERT_DIR`.

Proxy settings reach Go through its environment, not through command-line
arguments. `GOWORK=off` and `GOENV=off` disable Go's workspace and saved
environment files. The selected toolchain supplies CPU and experiment
defaults. With `GOTOOLCHAIN=auto`, an older host Go can select or download the
toolchain in `go.mod` before builds start. A newer host toolchain can also
build the proof; use the declared toolchain to match the runner. For an
offline run, make the selected toolchain and required modules available
locally first, then set `GOPROXY=off`. A shallow clone is sufficient.

## Run the proof

Choose a strict `vX.Y.Z` tag whose version matches `var version` in
`cmd/psi/main.go`. For older tagged source with the command at the root,
the proof uses `main.go` instead. Choose an absolute run directory under an
existing parent owned by the current user with no group or other write
permission. Mode `0755` is allowed; a group- or other-writable parent such as
`/tmp` (mode `1777`) is rejected. The parent
must be outside the checkout, and the run directory must not exist. After
symlinks are resolved, the path must not contain a newline.

```sh
bash scripts/release-proof.sh v0.5.4 /path/to/run-parent/run
```

The script checks the tag, checkout state, and version before any build. It
checks the linked layout again, if applicable, and checks cleanliness and
HEAD before publishing. These checks do not lock the checkout or detect changes
made and reverted between checks. Do not edit or switch the checkout during the
proof. The script reserves the run directory with `mkdir` and never reuses or
deletes existing output. On success, the verified files are under `<run>/assets`.

## Targets and asset names

The proof builds a production and debug executable for each target. The
production build uses `-ldflags=-w` to omit DWARF and keep native symbols.
Use the production files for regular downloads. The debug build retains
DWARF and normal Go optimizations. It is available only as a `_debug` archive.

| Target | Production executable | Production archive | Debug archive |
| --- | --- | --- | --- |
| `linux/amd64` | `psi_<version>_linux_amd64` | `psi_<version>_linux_amd64.tar.gz` | `psi_<version>_linux_amd64_debug.tar.gz` |
| `linux/arm64` | `psi_<version>_linux_arm64` | `psi_<version>_linux_arm64.tar.gz` | `psi_<version>_linux_arm64_debug.tar.gz` |
| `darwin/arm64` | `psi_<version>_darwin_arm64` | `psi_<version>_darwin_arm64.tar.gz` | `psi_<version>_darwin_arm64_debug.tar.gz` |
| `windows/amd64` | `psi_<version>_windows_amd64.exe` | `psi_<version>_windows_amd64.zip` | `psi_<version>_windows_amd64_debug.zip` |
| `windows/arm64` | `psi_<version>_windows_arm64.exe` | `psi_<version>_windows_arm64.zip` | `psi_<version>_windows_arm64_debug.zip` |

`SHA256SUMS` lists all 15 files in filename order. Run
`sha256sum -c SHA256SUMS` in the assets directory to verify them.

Each archive contains five files: `psi` (`psi.exe` on Windows), `LICENSE`,
`licenses/ac.LICENSE`, `licenses/loop.LICENSE`, and `licenses/pi.LICENSE`.
The license files are byte-identical to `LICENSE`, `internal/ac/LICENSE`,
`internal/loop/LICENSE`, and `cmd/catalog-bake/LICENSE.pi`.

The script verifies every executable with `go version -m`: command package
path `github.com/hypernewbie/psi/cmd/psi` (the module path for older root
builds), module path `github.com/hypernewbie/psi`, the selected Go toolchain,
the target `GOOS` and `GOARCH`, `CGO_ENABLED=0`, `-trimpath=true`,
`vcs.revision` equal to the checkout commit, a nonempty `vcs.time`, and
`vcs.modified=false`. It reports the binary's CPU level when Go records it.
The script ignores caller options for tar, gzip, zip, and unzip. It checks
each archive member list before extraction, compares extracted bytes with the
inputs, and checks that only the Unix executable is executable.
It does not execute the built binaries.

Two target workers run at a time. Each worker builds production first and then
debug. The script waits for both workers before starting the next pair. If a
build fails, the script stops before the next pair or packaging.

## Manual workflow

The `release-proof` workflow runs only on `workflow_dispatch` with a required
`tag` input. It has read-only permissions and keeps no cache or artifact
uploads. The runner installs the Go toolchain declared in `go.mod` through
`go-version-file`. The workflow must be on the default branch before dispatch;
select the branch that contains the approved candidate commit, with the
candidate tag as input. The step checks that `HEAD` equals `GITHUB_SHA`, logs
`uname -sm`, and runs the same script with `$RUNNER_TEMP/proof`. The script
logs the selected Go toolchain.

## Failure recovery

A failed run leaves its run directory and any partial files in it. Read the
error and the named target or member, then fix the cause. Use a new run
directory for the next attempt; the script refuses an occupied path.

If Go cannot obtain the selected toolchain or a required dependency, the
proof fails without creating `<run>/assets`. For an offline run, supply the
missing toolchain or dependency in the local cache before trying again. The
script also stops on any tag, version, checkout, archive inventory, build
metadata, or checksum mismatch.

## Distribution limits

The proof is a build and packaging check only. It does not publish, tag, sign,
or notarize anything, and the workflow has no write permissions. The license
files are proof inputs, not a complete third-party notice bundle: distribution
still needs the notice and rights decisions for in-tree and upstream
components, including the `internal/ac` port and the OpenRouter catalog data.
macOS executables are not Developer ID signed or notarized, and Windows
executables are not Authenticode signed.
