# How psi works

[简体中文](zh/how-psi-works.md)

psi coordinates model requests, tool execution, context assembly, and session
storage. A session records everything that happened: messages, tool calls and
results, model changes, compactions, and state entries.

Entries in a session file form a tree. Each path through that tree is a branch.
The branch ending at the current entry is the active branch, and it supplies the
history for the next model request.

## Agent loop

A submitted message is appended to the active branch. psi builds a model
request from the system prompt, the active branch, the tool definitions, and
the model settings, then sends it through the selected provider.

The provider streams a response, which can contain text, thinking, and tool
calls. psi records the response, runs each tool call, and records the results.
That completes one turn. If the tool results require another model request, the
run continues with another turn. Otherwise the run ends.

While a response streams, psi previews unfinished Markdown above the editor.
Later text can change that preview. Only settled rows enter native scrollback;
if the preview is taller than the available space, psi shows its latest rows.

Streamed reasoning appears as a separate italic block before the answer and
uses the same preview rules. `Ctrl+T` collapses it to one `Thinking...` label.
Reasoning stays in the session file either way, so you can reveal it after
resuming the session.

A prompt can name one or more [skills](skills.md). Psi sends the authored
prompt first, then each skill snapshot as a separate user message. The
transcript shows the prompt followed by collapsed skill blocks. `Ctrl+O`
expands or collapses shell output, skill blocks, and web cards in memory.

Tool calls in one assistant response run concurrently. `write` and `edit` share
one per-file queue so mutations serialize; `read`, `bash`, and `powershell` do not queue.
Results settle in call order behind a barrier the next request cannot cross.

MCP tools join the same request and batch path. A background manager publishes
an immutable snapshot; each model request captures that snapshot for both its
tool declarations and its routing records. A tool call from an older request
cannot reach a replacement connection. MCP servers never run on the terminal
loop, and startup does not wait for them.

Steering messages enter at the next turn boundary. Follow-up messages enter
after the current run ends. Cancelling stops the run, records unstarted calls as
`not_started`, and returns undelivered queued text to the editor. A new
submission reads the skill files again.

## Context

The active branch supplies conversation history. psi converts session entries
into provider messages: user, assistant, tool result, and — for providers that
accept them — system updates.

The system prompt is assembled from ordered sections:

| Section | Contents |
|---|---|
| `preamble` | psi's base sentence, `SYSTEM.md`, or `--system-prompt` |
| `tools` | one line per selected tool |
| `rules` | tool-specific guidance and the fixed response rules |
| `docs` | the `psi --docs` topic list |
| `addendum` | `APPEND_SYSTEM.md` and `--append-system-prompt` |
| `project_context` | `AGENTS.md` and ancestor instruction files |
| `skills` | skill names, descriptions, and paths |
| `cwd` | the working folder |
| `loop` | active loop guidance, omitted when no loop is active |
| `mcp` | MCP data-handling guidance, only when MCP tools are declared |

A custom preamble (`SYSTEM.md` or `--system-prompt`) suppresses `tools`,
`rules`, and `docs`. The other sections still apply. Skill bodies are not in
the `skills` prompt section. Psi stores the authored prompt and its skill
snapshots in the same user entry. Context projection sends them in order and
compaction cuts at entry boundaries, not between a prompt and its snapshots.

`language: "zh"` localizes the built-in prose in these sections, adds a
Simplified Chinese reply rule, localizes the `/settings` picker labels,
descriptions, prose value labels, and key hint, app-authored terminal notices,
command usage errors, the `error:` prefix, and login, logout, and OAuth sign-in
text; theme names and config literals stay unchanged. Section names, tool
names, argument names, XML tags, paths, and user-authored text stay unchanged.
Psi localizes tool descriptions as listed in [Configuration](config.md);
MCP tool declarations from servers are not translated. Active loop guidance,
continuation prompts, and loop tool responses use the captured run language.
RPC does not expose loop tools. Psi's MCP guidance
uses the request language, and a custom preamble suppresses that guidance.
Replay and offline headings and selected terminal labels, including notice
kinds, also use the selected language. Lower-layer error details stay as
received. A custom preamble is not translated and does
not receive the Chinese reply rule. The interactive
terminal displays reasoning text when the model emits it, unless hidden with
`Ctrl+T` or `hideThinkingBlock`. The language setting does not force the
model's reasoning language, and RPC mode does not emit thinking deltas.

Each section is stored in the session as a named entry. When configuration
changes, psi appends section values and null values for removals.

Replay uses the section order in the table, not the order of JSON object keys.
A section that returns after removal regains its position without an extra
reset record. Unknown section names in imported sessions follow the known
sections in alphabetical order. Their values are retained.

Run `/context` to inspect the current composition: system prompt sections,
recorded tool definitions split into built-in/other and MCP, message and image
categories, compaction summary, edit and hidden aggregates, and the native
auto-compaction threshold. See
[Use psi in the terminal](usage.md#inspect-context-composition).

Pi uses insertion order when it replays sections. psi deliberately uses the
fixed order instead, including after reload, restart, and compaction.

## Sessions

Sessions are JSONL files under the agent directory, grouped per workspace.
Every record has an ID and a parent ID. The current leaf defines the active
branch; sibling branches stay out of context.

Resuming reopens the file and continues the active branch. Cloning copies the
branch into a new file. Compaction inserts a summary entry that replaces older
messages in later requests while the original entries stay in the tree.

psi writes session v3 and reads v1 and v2 for diagnosis only. A future version
is refused rather than rewritten. See [Sessions](sessions.md) and
[Recovery](recovery.md).

## Interfaces

The default interface is the inline terminal. psi renders session and agent
events in the editor region and never switches to fullscreen.

`--mode rpc` adds a headless interface for one session: JSONL commands on stdin,
JSONL events on stdout, no terminal, theme, or picker. It exists for a controlling
process, not for general shell scripting.

The native Phi bridge is the other external control surface. It is a local Unix
socket that publishes lifecycle and state.

## Trust and permissions

Before loading project settings, skills, themes, or prompts, psi checks
[project trust](security.md). `--approve` and `--deny-project` override saved
decisions for this run. If prompted, `Enter` on the initial **Trust** choice
saves trust for the folder. `Esc` denies without saving.

Trust controls which project resources load. It is not a sandbox. Tools run
with the permissions of the psi process, and the `bash`, `powershell`, and
interactive `!command` path inherit its environment. Context files such as
`AGENTS.md` load without the trust prompt, matching Pi.

## Shell execution

The interactive `!command` path runs locally and makes no provider request. A
running shell can overlap one ordinary model run. Completed results wait for
the model boundary, so an unsettled tool exchange never contains a shell entry.
`!!command` excludes its saved command and output from model context but leaves
them in the local session file. Output streams live; settled and replayed blocks
use the same formatter, keep the last 20 logical lines, and expand with
`Ctrl+O`. Shell recall restores normalized `! ` and `!! ` prefixes. The shared
shell resolver is described in [Environment](env.md).
