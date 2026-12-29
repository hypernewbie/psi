# Skills

[简体中文](zh/skills.md)

A skill is an instruction file psi loads on demand. The description is
advertised in the system prompt; the body is read only when the task matches,
so a set of skills costs a few lines of context until one is used.

## Create a skill

A skill is a directory containing `SKILL.md`:

```text
~/.pi/agent/skills/pdf-report/SKILL.md
```

```markdown
---
name: pdf-report
description: Build a PDF report from markdown notes
---

# PDF report

1. Read the notes with the read tool.
2. Generate the report with `scripts/build.py` in this directory.
```

Frontmatter keys:

| Key | Required | Meaning |
|---|---|---|
| `name` | yes | Reference name: `/skill:pdf-report` |
| `description` | yes | One line, at most 1024 characters |
| `disable-model-invocation` | no | `true` hides it from the prompt |

Relative paths in a skill body resolve against the skill directory. When psi
loads the body it names the skill file and tells the model that references are
relative to that directory.

## Discovery

psi looks in these places, in order:

1. `<agentDir>/skills`
2. `<cwd>/.pi/skills` — after project consent
3. `<cwd>/.agents/skills` — after project consent
4. `~/.agents/skills`
5. Paths listed in the `skills` setting

A `SKILL.md` at the root of a directory makes that directory one skill;
otherwise psi walks subdirectories and also accepts top-level `*.md` files.
Symlinks are followed with a cycle guard.

Limits: 256 skills, 256 KiB per file, exclusive-use of a name. A duplicate name
keeps the first file and reports a diagnostic; an unreadable or oversized file
is skipped with a diagnostic instead of aborting startup.

## Settings

```json
{
  "skills": ["~/work/skills", "-legacy-*"],
  "enableSkillCommands": true
}
```

- A plain path adds a skill file or directory.
- A path starting with `-` or `!` excludes matching skills by path or glob.
- `enableSkillCommands` is parsed for Pi compatibility but is not wired in psi.
  `/skill:<name>` completion and prompt support do not depend on this value.

`--no-skills` disables discovery for one run. Project paths load only after you
trust the workspace.

## Use a skill

```text
Summarize notes/2026-01.md (/skill:pdf-report).
```

Put `/skill:name` at the start of a prompt, after whitespace, or after `(`,
`[`, or `{`. You can follow the name with sentence punctuation. Quotes, inline
code, fenced code, and an escaped slash keep the reference literal. Malformed
names, paths, and URLs do not load skills.

Psi sends the original prompt first. It then sends one user message with the
instructions for each available skill, in the order of the first reference.
The same name loads once per prompt. Skill bodies do not trigger new skill
loads. A leading reference works the same way: text after the name stays in
the prompt, not in a skill argument tail.

The transcript shows the original prompt, then the collapsed instructions:

```text
› Summarize notes/2026-01.md (/skill:pdf-report).
[skill] pdf-report (ctrl+o to expand)
```

`Ctrl+O` expands or collapses the skill blocks without sending a request. The
toggle also applies to shell output and web cards. A new process starts with
the blocks collapsed.

## Availability and warnings

References work in terminal prompts, steering, follow-ups, CLI positional
prompts, RPC `prompt`, and Phi attachment prompt text. Project consent and
local file limits still apply. Psi does not fetch skills over the network.
There is no extra limit on how many discovered skills one prompt can name.
The combined prompt and instructions must still fit the model context.

If a skill is unknown, unreadable, or over 256 KiB, Psi skips its instructions
and sends the original prompt with the other available skills. Psi warns once
per unavailable name. The warning stays in the host transcript or, in RPC
mode, in the response's `data.warnings` array. It is not part of model context.
Phi's separate named skill action still refuses an unavailable skill.

## History and recovery

Psi saves the original prompt and the instruction snapshots in one session
record. Each snapshot is a complete `<skill …>` block. Recall and transcript
search use the authored prompt. Replay and retries reuse the original
snapshots without reading the files again. Older readers can show the prompt but do not
necessarily load its snapshots. Psi still displays older Pi-compatible skill
blocks and the legacy psi invocation format without migrating sessions.

During a run, `Enter` queues steering and `Alt+Enter` queues a follow-up. If a queued prompt does not become durable, cancellation or a failed run can
return its original text to the draft. `/dequeue` also returns queued text.
A new submission reads the skill file again. Undelivered messages that do not
fit the 256 KiB draft limit stay in memory as whole messages for `/dequeue`.
Recover them before you switch sessions or exit.

If a matching skill is not already in context, the model can use `read` to
load it when that tool is available.

## Not supported

There is no skill installer, no package distribution, and no remote fetching.
Skills are local files. See [Limitations](limitations.md).
