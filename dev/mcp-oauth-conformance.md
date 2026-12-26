# MCP OAuth conformance checks

The opt-in `mcpconformance` test builds a client for the 14 scenarios in
`@modelcontextprotocol/conformance@0.1.16`'s `auth` suite. The test accepts
only an HTTP loopback fixture and uses a temporary profile. It tests the
production login and tool-call paths. It does not run in `go test ./...`
and does not add unattended consent to Psi.

## Known fixture blocker

The pinned fixture returns `404` to standalone `GET /mcp`. The MCP
2025-11-25 Streamable HTTP transport requires `405` if the server does not
offer a stream. The reference run exited 1 with 151 passed checks, three
failures, and one warning. Both separate positive runs (`auth/metadata-default`
and `auth/pre-registration`) performed OAuth checks but published no tools.
`auth/scope-retry-limit` did not reach the refusal it is meant to test.
These results are not evidence of conformance. The local
`TestOAuthLoginWithoutStandaloneSSE` covers the `405` path separately.

`internal/mcp/conformance-baseline.yml` lists only two intentional gaps:
no Client ID Metadata Documents and no automatic consent or replay on a
tool scope challenge. Do not add the fixture failure to the baseline.

## Check the client locally

Run `go test -tags mcpconformance ./internal/mcp -run '^TestConformanceClientCompletion$'`.
This test runs the client against a local `405` fixture. It checks that the
client rejects interpolation in the registration and reports completion
only after a successful login and tool call. It does not require npm.

## Run the pinned suite

Run these commands in a POSIX shell at the worktree root. The example
requires the Go toolchain and modules to be available offline. It also
requires the pinned runner and its dependencies in `temp/oauth-npm-cache`.
Review and approve downloads separately. Use a new scratch directory for
each run so old results cannot count as successes.

```sh
mkdir -p temp &&
run=$(mktemp -d temp/oauth-check.XXXXXXXX) &&
mkdir "$run/home" "$run/tmp" "$run/completed" &&
GOPROXY=off go test -c -tags mcpconformance \
  -o "$run/mcp-client" ./internal/mcp &&
HOME="$PWD/$run/home" TMPDIR="$PWD/$run/tmp" \
  npm_config_cache="$PWD/temp/oauth-npm-cache" \
  npx --offline @modelcontextprotocol/conformance@0.1.16 client --suite auth \
  --command "./$run/mcp-client -test.run=^TestConformanceClient$ -test.timeout=25s -conformance-results=$run/completed" \
  --expected-failures internal/mcp/conformance-baseline.yml 2>/dev/null &&
test "$(ls -1 "$run/completed" | wc -l)" -eq 13 &&
test ! -d "$run/completed/basic-cimd"
```

Require the entire command chain to exit zero. The runner counts server
checks but ignores client exits in suite mode. Each client creates an empty
directory in `completed` only after its checks pass. Expect 13 names: all
except `basic-cimd`. `scope-step-up` must confirm that the tool call failed
without a second consent, even though the suite expects automatic escalation.

To diagnose a failure, inspect `ls "$run/completed"`. To check a positive
scenario separately, repeat the commands through `npx`. Replace `--suite auth`
with `--scenario auth/metadata-default` or `--scenario auth/pre-registration`.
Omit `--expected-failures` and the two `test` commands.
Require a zero exit and the matching directory. Keep `2>/dev/null`: the
runner prints registration data on stderr. Do not use `--verbose` or
`--output-dir`; record only sanitized results and exits.
