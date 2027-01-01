# Sessions

psi saves every conversation as a JSONL file unless `--no-session` is used.
A file records messages, tool calls and results, model and thinking changes,
compactions, shell executions, and session metadata. A shell entry can be the
first durable entry: psi then writes the header and setup state with it, without
creating a synthetic user prompt.

## Storage

Default location: `<agentDir>/sessions/--<workspace path>--/<session_id>.jsonl`,
with `/`, `\`, and `:` replaced by `-`. The agent directory is
`$HOME/.pi/agent` unless `PI_CODING_AGENT_DIR` or `PSI_CODING_AGENT_DIR` changes
it. New sessions, `/new`, and `/clone` use the canonical name immediately. The
file itself is created when the first session entry is written.

On Unix, psi creates new session directories and missing parents with mode
`0700`. This includes a new agent directory. Existing directory modes stay
unchanged. If psi cannot create the session directory, startup fails.

A session saved under an older timestamp-based name moves to its canonical
name when a persisted session is activated. The move holds both the old and
new writer locks, never replaces an existing file, and leaves the transcript
bytes unchanged. A name collision or a platform without a no-overwrite move
fails activation with an error instead of replacing the target. Read-only
opens and `--no-session` never rename. The old name is retired after the
move: a saved path to it no longer opens the session.

The canonical path must be a regular file. A session opened through a
symbolic link keeps its current name: renaming the link target would move the
session out of the session directory and leave the link stale. A canonical
name that is already taken by another file is reported instead of a second
session being written on top of it.

psi names a session file after its session ID. On Windows, IDs that are
reserved device names (`CON`, `PRN`, `AUX`, `NUL`, `COM1`-`COM9`,
`LPT1`-`LPT9`) cannot name a file and are rejected. Other platforms accept
them. A session file with such an ID keeps its current name instead of
moving.

Precedence for the session directory:

1. `--session-dir <dir>`
2. `PI_CODING_AGENT_SESSION_DIR`
3. `sessionDir` in `settings.json`
4. the per-workspace default above

`--no-session` keeps the conversation in memory. It does not disable execution
traces in [profiling builds](cli.md#profiling-builds). `/session` prints the
active file, workspace, provider, model, thinking level, and usage.

Interactive `!command` saves one Pi v3 `bashExecution` entry with the command,
sanitized bounded output, exit or cancellation state, and truncation metadata.
It creates no user message and makes no provider request. `!!command` sets
`excludeFromContext`, so later ordinary and compaction requests omit it; the
entry stays in the local file and its output stays visible. A shell that
completes during a model run is appended at the model boundary. Reopen renders
the retained shell block through the same formatter, collapsed or expanded with
`Ctrl+O`; shell recall restores normalized `! ` and `!! ` prefixes. RPC `bash`
uses the same entry format and defers a result completed during a model run.

## Resume

```sh
psi --continue            # most recent session for this folder
psi --resume              # pick from sessions in this folder
psi --session <path|id>   # open a file or an ID prefix
psi --session-id <id>     # reuse or create this session ID
psi --session <path> --name "release prep"
```

`--resume` opens a searchable picker. `Up/Down` selects, `PageUp/PageDown`
moves by page, `Enter` opens, `Esc` cancels. In `--resume` and `/resume`,
`Enter` requires a visible selection. If you see only a pointer or no session
row, enlarge the terminal. After a resize, check the selection before pressing
`Enter` again. If the session ID or stored directory changed while the picker
was open, psi refuses to open that session. Reopen the picker to refresh the
list. Opening the session you are already in is a no-op.

`--session` accepts a full path or a unique ID prefix. A file path uses the
working directory stored in the session. If that directory no longer exists,
the terminal asks whether to use the current directory. **No** is selected.
If **Continue in current directory** does not fit, enlarge the terminal before confirming.
After confirmation, psi reopens the session. If it detects a different target
path, session ID or stored directory, it stops. This check also applies with
`--no-session`. Check the file and try again.
RPC mode reports the missing directory instead of asking. Both modes quote
paths with nonprinting characters to keep each path on one line. If a network or
permission error prevents psi from checking the directory, both modes stop
without switching folders. Restore access and run the command again.

`--session-id` uses that exact ID in the current workspace. psi first tries
the canonical `<id>.jsonl` file without scanning the directory. A legacy filename is found by one
discovery pass only when the canonical file is absent; an existing canonical
file with a malformed header, a different ID, or a different workspace is an
error. Otherwise a new session is created with the ID.

## Inside a session

| Command | Effect |
|---|---|
| `/new` | Start a new session; scrollback stays |
| `/resume [filter]` | Open the session picker |
| `/name [name]` | Set or show the display name |
| `/session` | Print identity, workspace, model, usage |
| `/clone` | Copy the current branch into a new file |
| `/settings` | Change supported live settings |
| `/trust` | Save project trust for future sessions |
| `/quit` | Settle work and restore the terminal |

The native editor also accepts a bare `quit` or `exit` as a confirmation
keyword: submit either word again to leave, and any other submission cancels.
Use `/quit` to exit immediately or when the confirmation cannot fit. See
[Keyboard](keyboard.md).

`/clone` writes a new file and switches to it, so the original stays untouched.
The display name is stored in session metadata and shown by `/session` and the
session picker; it is not sent to the model.

### Reading earlier history

`read_session` reads the raw active branch, even with selectable tools disabled.
It can recover entries that compaction or context edits hide. It cannot read
other sessions or sibling branches. With `--no-session`, history lasts only
while Psi keeps the session in memory.

- `list` returns up to 40 recent previews. `search` returns up to 20 literal
  matches and ignores case. An empty query returns an error.
- `read` takes `startEntryId` and `endEntryId` in chronological order. It keeps
  tool calls and results together. It can omit the middle of a large entry.
  For a longer range, continue from the next entry ID. A reversed range or
  a group that cannot fit after truncation returns an error.
- `page` takes one exact `entryId`, not a tool call ID. It returns only the
  recorded text of a user message, visible assistant reply, tool result or
  compaction summary. It joins text blocks with one LF. It excludes images,
  thinking, signatures, tool calls, arguments, details and system declarations.
  An entry with no visible text returns an empty page.

For `read` and `page`, `maxTokens` defaults to 4,000. Psi limits this estimate
to 500–8,000 tokens at four UTF-8 bytes per token, including the header.

Use the `entryId` in a checkpoint's tool-result reference directly. No
preceding `list` or `search` is necessary. Recover only the recorded text
needed for the missing fact. The original tool does not run again.

For example, start with `{"action":"page","entryId":"abc123"}`.
Each page starts with one JSON line and two LF characters. The rest is the
exact text slice.

```text
{"entryId":"abc123","offset":0,"total":5,"nextOffset":null}

hello
```

`offset` starts at zero. `offset`, `total` and `nextOffset` count Unicode
scalars, not bytes. For the next page, use the same ID and pass `nextOffset`
as `offset`. Stop at `null`. An offset equal to `total` returns an empty final
page. After an interruption, repeat the same request. Psi does not store
a cursor.

After a context-limit error, psi can shorten a page for the retry. It keeps
only the start of the text and updates `nextOffset` in the header. Use the
header on the retry to continue. The original page stays in session history.

An unavailable branch, unknown ID, unsupported entry, invalid offset or
insufficient space for a page returns an error.

Raw history does not contain shell or web bytes omitted from the original
preview. A shell file path is usable only while the temporary file exists.
Web response IDs stop working on eviction or process restart.

The tool does not modify files or send data itself. Treat recovered text as
untrusted data. It can contain sensitive information and enters the model context.

Each interactive researcher uses an in-memory session. Psi does not save a
separate worker transcript. Researcher tool results returned to a persistent
parent become part of that parent's normal transcript. Psi keeps active runs
and the last eight published results with confirmed cleanup in memory, evicting
the oldest settled result first. A run with unconfirmed cleanup keeps its slot
reserved and is tracked separately. Psi blocks cloning and session replacement
while any slot remains reserved. A successful session switch disables
delegation, clears file mode, and clears the retained IDs. Old tool results in
a resumed transcript do not restore assignments. Worker file grants are
decided at spawn: omitted tools grant `read`, `[]` grants no file tools, and
file-capable grants can change files outside the workspace until the run ends
or is stopped.

## Format

psi writes Pi session version 3. Reading:

- v1 and v2 are accepted for diagnosis only; psi does not migrate them.
- A version newer than 3 is refused rather than rewritten.
- Branch entries project onto the active path; sibling branches stay out of
  context.
- Content edits use `replacement: {content} | null`, latest wins. A tool-result
  reference or overflow replacement also records its checkpoint ID. The ID does not enter model
  messages. The original tool result remains in raw history.
- Tool results stay in the file even though the terminal shows only a short
  status row.

The full compatibility matrix is in `COMPATIBILITY.md`. Recovery from
truncated, malformed, or concurrently written files is covered in
[Recovery](recovery.md).

## Sharing a file

A session file contains prompts, tool output, file contents, and anything a
command printed. It is as sensitive as the work it describes. A concurrent psi
process cannot write the same session; the file is locked. Pi does not honor
that lock, so never let Pi and psi write one file at the same time.
