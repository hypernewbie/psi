# Psi

[![License: MITNC-1.0](https://img.shields.io/badge/License-MITNC--1.0-red.svg)](LICENSE)

Psi is a coding agent written in Go. Its editor runs inline in the terminal.
The agent can read and edit files, run shell commands, search the web, and use
Model Context Protocol (MCP) tools. Psi stores sessions in Pi-compatible v3
JSONL files.

[Phi](https://github.com/hypernewbie/phi) is a terminal multiplexer with a
browser interface. Phi can control Psi sessions through the
[built-in Phi bridge](docs/bridge.md).

[Psionic](cmd/psionic/README.md), a Discord front end, is pre-alpha. It is not
supported for production use.

## Install

### Use a release binary

You do not need the Go toolchain to run a release binary.

1. Download the binary or archive for your system from
   [GitHub Releases](https://github.com/hypernewbie/psi/releases).
2. If you downloaded an archive, extract it.
3. If you downloaded the standalone binary, rename it to `psi` on Linux or
   macOS, or `psi.exe` on Windows.
4. If the file is not executable on Linux or macOS, make it executable.
5. Put the executable in a directory on `PATH`.
6. Run `psi --help`.

### Install Psi with `go install`

Use Go 1.27 or later to build and install the current Psi release. Run:

```sh
go install github.com/hypernewbie/psi@latest
```

Run `go env GOBIN` to find the directory that contains the binary.
If the output is empty, use `bin` under the first directory from `go env GOPATH`.
If the directory is not on `PATH`, add it.
Then run `psi --help`.

Psi v0.5.0 and later support this installation method.

## Build from a checkout

With Go 1.27 or later, run these commands from the repository root:

```sh
go build -o psi .
./psi --help
```

On Windows, run these commands instead:

```powershell
go build -o psi.exe .
.\psi.exe --help
```

## Run Psi

If you installed the binary, use `psi` in the examples. On Windows, use
`.\psi.exe` for a binary in the current directory.

```sh
./psi --help
./psi
./psi --continue
./psi --resume
```

`--continue` opens the most recent session in the current workspace.
`--resume` opens the session picker.

### Configure a provider

1. Start Psi in the workspace.
2. Enter `/login` in the editor.
3. Select a provider.
4. Use the sign-in method for your provider:
   - For OpenAI, use ChatGPT sign-in.
   - For OpenAI Codex, select browser or device-code sign-in.
   - For a supported API-key provider, enter the key in the masked field.
5. Enter `/model` to select a model for a provider with credentials.

Psi supports interactive API-key login for 16 built-in providers. It writes
Pi-compatible entries to `auth.json` without sending an API-key check to the
provider.

OpenAI Codex uses a separate OAuth grant. `/login openai-codex` opens Codex
sign-in directly. Psi never substitutes an OpenAI API key for
Codex OAuth.

Psi reads provider credentials from `auth.json`, `models.json`, or the
provider's environment variable, in that order. Psi does not support
interactive API-key login for Anthropic. This example uses an environment
variable:

```sh
export ANTHROPIC_API_KEY="..."
./psi --provider anthropic --model claude-sonnet-4-6
```

`/logout` removes the selected stored API key or OAuth credential. For OpenAI
or Codex OAuth, Psi makes one best-effort revocation request. If that request
fails, Psi still removes the local credential. `/logout` does not remove
credentials from environment variables or `models.json`.

Psi reads model metadata from its bundled catalog and Pi's local cache. It does
not refresh catalogs over the network. Models that require an unsupported API
or compatibility feature appear unavailable. OpenCode Go uses each model's
metadata to select the API and endpoint. The [provider guide](docs/providers.md)
lists the supported providers and credential rules.

### Tools and sessions

- The built-in file and shell tools are `read`, `write`, `edit`, and `bash`.
  The optional `powershell` tool is available only on Windows and is off by
  default.
- The [web tools](docs/web.md) are `web_search`, `fetch_content`, and
  `get_search_content`.
- [MCP tools](docs/mcp.md) come from servers in `<agentDir>/mcp.json` and from
  `.pi/mcp.json` in trusted projects. Psi supports stdio and Streamable HTTP.
- In the editor, `!command` runs a local shell command and shows live output.
  `!!command` also runs the command but keeps the saved command and output out
  of model context. `Ctrl+O` expands retained output.
- In [RPC mode](docs/cli.md), `bash` runs a shell command. `abort_bash` cancels
  active direct shell commands without cancelling the model run.

For more information, see the [quickstart](docs/quickstart.md),
[session guide](docs/sessions.md), or [documentation index](docs/index.md).
`psi --docs` lists the topics available in the binary.

## Developer commands

Run these commands from the repository root with Go 1.27 or later:

```sh
go tool dev build
go tool dev run [args...]
go tool dev install
go tool dev bake <new-output-directory>
go tool dev check
go tool dev gen [--verify]
```

- `build` creates the native `psi` or `psi.exe` binary in the checkout.
  `run` runs Psi from source. `install` installs Psi from the checkout to
  `GOBIN`. If `GOBIN` is empty, `install` uses Go's default install directory.
- `build`, `run`, and `install` use `go build .`, `go run .`, and `go install .`,
  respectively. Before these commands call Go, they compare the protobuf
  bindings and contract with the stamp. If the stamp does not exist or does
  not match, the commands regenerate the bindings. If regeneration fails,
  the commands stop. If the files match, the commands do not need a protobuf
  toolchain.
- `build`, `run`, and `install` do not generate catalogs. `bake` runs the
  catalog generator and needs network access. The [catalog guide](docs/config.md#catalog-bake-developer)
  gives the rules for the destination and fetch limits. The Go commands use
  standard Go rules for module downloads and verification. If a command fails,
  the developer tool reports the failure. It does not retry or run an old binary.
- `gen` regenerates the bindings in `internal/pibridge/pb` from
  `internal/pibridge/proto/bridge.proto`. It records the digests in
  `internal/pibridge/proto/bridge.stamp`.
- `gen --verify` always runs the generator. If a binding or the stamp does not
  exist or does not match the generated output, the command fails. It does not
  replace files. Linux CI uses the [pinned tool versions](docs/bridge.md#contract)
  for this check.

### Run tests

```sh
go tool dev check
```

`check` needs Git on `PATH`. It uses Git to list tracked and non-ignored
untracked files for the JavaScript and TypeScript gate. `--no-js-only` runs
only the Git file gate.

The binding check uses file digests. It does not write files or need a protobuf
toolchain. `check` also runs `gofmt` from the Go toolchain, runs `vet`, runs
standard and race tests, and builds Psi.

Race tests run by default. On Linux and Windows, they require cgo and a
compatible C compiler. If that toolchain is not available, run
`go tool dev check --skip-race`.
CI runs race tests only on Linux. The macOS and Windows CI jobs use `--skip-race`.

`./scripts/check.sh` remains available for compatibility. If you omit the
`liveprovider` build tag, the suite does not run live provider tests.

The [development guide](dev/README.md) covers contributor procedures.

When you push a new `vX.Y.Z` tag, GitHub starts the
[draft release workflow](dev/releases.md). The workflow makes sure that the
binaries, archive contents, and checksums meet the release requirements. Then
it attaches the assets to a draft. A maintainer publishes the release separately.

## License

Psi is source-available under the [MIT + NO CLAUDE License (MITNC-1.0)](LICENSE),
a custom license derived from MIT. It is not OSI Open Source. Third-party code
in this repository retains its own licenses and notices in its directories.

The project also states its [Anthropic AI-training refusal](ANTHROPIC-AI-TRAINING-REFUSAL.md).
