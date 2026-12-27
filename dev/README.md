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

- **Keep routine tests deterministic.** Use explicit events or fakes instead of
  sleeps. Keep host-sensitive checks in the [stress workflow](../.github/workflows/stress.yml),
  not in per-push CI.
- **Keep feedback fast.** Add focused regression tests. Before adding a CI step,
  look for an existing step that covers it. Remove duplicate work without
  dropping Linux, Windows, or macOS coverage.
- **Make failures easy to reproduce.** Run the affected package or test first.
  To reproduce the main [CI check](../.github/workflows/ci.yml) locally, run
  `go tool dev check` on Linux or `go tool dev check --skip-race` on macOS or Windows.
