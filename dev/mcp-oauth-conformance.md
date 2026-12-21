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

## Run the harness

From the worktree root, use a scratch directory inside the worktree. The
example uses an existing offline npm cache. Review and approve any runner
version change or package download separately.

```sh
mkdir -p .oauth-check/home .oauth-check/tmp
GOPROXY=off GOTOOLCHAIN=local go test -c -tags mcpconformance \
  -o .oauth-check/mcp-client ./internal/mcp
HOME="$PWD/.oauth-check/home" TMPDIR="$PWD/.oauth-check/tmp" \
  npm_config_cache="$PWD/.oauth-check/npm-cache" \
  npx --offline @modelcontextprotocol/conformance@0.1.16 client --suite auth \
  --command './.oauth-check/mcp-client -test.run ^TestConformanceClient$ -test.timeout=25s' \
  --expected-failures internal/mcp/conformance-baseline.yml 2>/dev/null
```

Run `--scenario auth/metadata-default` and `--scenario auth/pre-registration`
separately in place of `--suite auth`. Omit `--expected-failures` for both.
The suite totals count checks, not successful client exits. Require both
positive runs to publish and call `test-tool` successfully. Do not use
`--verbose` or `--output-dir`; record only sanitized results and exits.
