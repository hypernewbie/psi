# Development procedures

- [Add a slash command](../.agents/skills/add-slash-command/SKILL.md) — change the command table, handlers, documentation, and tests.
- [Release proof](release-proof.md) — build, package, and verify the candidate release assets locally or on a manual Ubuntu runner.
- [Draft releases](releases.md) — push a version tag to prepare a verified draft, or retry manually.
- [Managed subprocesses](managed-subprocesses.md) — use the shared launch helper and follow the documented exemptions.
- [MCP OAuth conformance checks](mcp-oauth-conformance.md) — build and run the opt-in client harness.

Open the skill file directly or use `/skill:add-slash-command` when project
skills are allowed. The skill is not advertised in the model prompt. This
contributor guidance is not a `psi --docs` topic.
