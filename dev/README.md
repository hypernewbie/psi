# Development procedures

- [Add a slash command](../.agents/skills/add-slash-command/SKILL.md) — change the command table, handlers, documentation, and tests.
- [Release proof](release-proof.md) — build, package, and verify the candidate release assets locally or on a manual Ubuntu runner.
- [Local performance review](performance.md) — run manual pre-tag benchmarks, compare diagnostic reports, validate proof assets, capture profiles, and review release candidate sizes.
- [Draft releases](releases.md) — push a version tag to prepare a verified draft, or retry manually.
- [Managed subprocesses](managed-subprocesses.md) — use the shared launch helper and follow the documented exemptions.
- [MCP OAuth conformance checks](mcp-oauth-conformance.md) — build and run the opt-in client harness.

Open the skill file directly or use `/skill:add-slash-command` when project
skills are allowed. The skill is not advertised in the model prompt. This
contributor guidance is not a `psi --docs` topic.

## String validation

Do not write a byte or rune loop solely to validate a fixed ASCII identifier
or format. Use a short, anchored regular expression instead. Compile it once
with `regexp.MustCompile` at package scope. Reuse the compiled expression for
each input.

Use a loop or parser for incremental input or to report where an error occurs.
Keep a loop on a hot path only if measurements show that it is necessary.

## Localization

- Write English and Simplified Chinese in the same change for all new or edited
  Psi-owned prose that users or models see. This rule applies to one-line edits.
- Update the affected help, docs, prompt fixtures, and regression tests. Check
  both languages before review. Check catalog entries before English fallback.
- Keep identifiers, command syntax, protocol values, and stored history intact.
  Do not translate user files, custom skills, external data, Psionic, QA reports,
  or developer-only material as part of Psi localization.
- Record any remaining gap. Do not add contributor procedures to `psi --docs`.

## Performance and resource use

1. **Keep the binary small.** Get user approval before adding any external
   dependency. Explain why the standard library or existing code is not enough.
   Account for transitive dependencies. Compare the size of the uncompressed
   executable before and after with the same target, toolchain, and build flags.
2. **Avoid repeated allocations on hot paths.** Reuse storage when the data
   lifetime permits it. The [terminal input loop](../internal/terminal/console.go#L559)
   reuses one read buffer. The [MCP stdio reader](../internal/mcp/stdio.go#L197)
   decodes each borrowed frame before the next read can overwrite it.

## CI stability and speed

- **Keep routine tests deterministic.** Wait for explicit events such as
  channel signals, child-process handshakes, or EOF. Test timeout behavior with
  a fake clock. Do not use sleeps, retries, or wall-clock deadlines to decide
  whether a test passes. Use runner timeouts only to stop hung tests. Reject
  new tests in review if host load alone can make them fail. Run host-sensitive
  checks in the [stress workflow](../.github/workflows/stress.yml), not in
  per-push CI.
- **Look for hidden timers.** Can a scheduler pause change the result even if
  the test never calls `time.Sleep`? For shell tests with finite output, hold
  the idle clock fixed and wait for EOF. For tests of idle behavior, use events
  to establish the pipe state before you advance the fake clock. Keep
  byte-for-byte assertions. If output is missing, investigate the loss. Do not
  retry the test or increase the timeout to make it pass.
- **Keep feedback fast.** Add focused regression tests. Before adding a CI step,
  look for an existing step that covers it. Remove duplicate work without
  dropping Linux, Windows, or macOS coverage.
- **Make failures easy to reproduce.** Run the affected package or test first.
  To reproduce the main [CI check](../.github/workflows/ci.yml) locally, run
  `go tool dev check` on Linux or `go tool dev check --skip-race` on macOS or Windows.

### Markdown properties

The `live-markdown` stress job requires 100 completed checks each for
`TestRapidLayout` and `TestRapidDecode`. It logs `GITHUB_RUN_ID` as the seed, so
reruns of the same workflow run use the same inputs. Run one property locally:

```sh
go test -count=1 -v -tags rapidtrial -run '^TestRapidLayout$' ./internal/terminal -args -rapid.seed=4107 -rapid.checks=100 -rapid.failfile= -rapid.nofailfile
```

To replay a failure, select the failing property and use the failing seed that
Rapid reports with `-rapid.checks=1`. Run that command directly, not through the
stress step, which rejects a run with fewer than 100 checks.
