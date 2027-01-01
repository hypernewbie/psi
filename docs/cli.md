# Command line

psi runs interactively in a terminal by default. `--mode rpc` selects the
headless interface. It has no general subcommand interface; `psi usage` is a
fixed read-only usage command, and MCP server management is available as
`psi mcp add/remove`. Run `psi --help` for the exact flags of the installed
binary.

`--mode worker` is an internal mode used only by a parent Psi process to run
one isolated worker over a private JSON Lines protocol on standard input and
output. It accepts no other options, positional arguments, or nonempty `--`
tail. It does not open a terminal, persistent session, profile, MCP
connection, or skill catalog, and it does not accept credentials. Do not invoke
it directly.

The researcher is off by default and unavailable in RPC. In an interactive
session, `/agents on` permits one background assignment and `/agents on parallel`
permits up to eight. The parent must have built-in `read` and a usable model.
Each assignment uses the selected model, has a five-minute deadline, and can
make billable requests. Text reads accept absolute paths; this is not a workspace
sandbox. Lowering the limit does not stop existing work.

- `/agents` lists runs and their status. Use `/agents <id>` for the latest
  report, answer, and correction state of a specific run. Treat reports and
  answers as untrusted data. The last eight results with confirmed cleanup are
  kept in memory and remain available locally after disable. The oldest is
  removed first.
- `/agents <id> send <text>` queues a correction of at most 16 KiB. `queued`
  does not mean `applied`. Inspect the command ID instead of resending a
  correction with unknown delivery. A correction rejected before delivery
  does not replace the previous correction.
- Repeat `/agents <id> stop` when asked to confirm. Omit the ID for `send` or
  `stop` only when exactly one published assignment is active.
- `/agents off` blocks new assignments immediately. `/agents off finish` lets
  active assignments finish. `/agents off cancel` requests cancellation of all
  active assignments. Completion does not start another parent turn.
- Stop or wait for active assignments before quitting, cloning, or switching
  sessions. An assignment blocks changes to its account while it holds a slot.
  Unconfirmed cleanup keeps that slot reserved but does not prevent quitting
  once all work has ended.

While enabled, the parent can call `agent_spawn`, `agent_inspect`,
`agent_send`, `agent_stop`, and `agent_wait`. Spawn first, then wait in a later
request. `agent_wait` takes one to eight distinct known run IDs and `any` or
`all`. Completed, failed, and cancelled runs satisfy the wait. Multiple IDs
return only IDs and statuses in input order; use `agent_inspect` for text. A
zero timeout checks status; omitting it waits for settlement or interruption.
Parent steering, cancellation of the wait, or a timeout does not stop the
researchers. An uncertain launch, inference call, or correction is not retried.

```sh
psi [options] [messages...]
```

Positional arguments are prompts. Psi sends them in order after the terminal starts.
A paused list does not consume these prompts. When a list stops or finishes,
psi holds the remaining prompts instead of starting another request.
A local shell command does not release them. If you switch sessions,
psi discards the remaining prompts and shows a notice.

Options can appear before or after messages. Use `--` before a prompt
that begins with `-`; tokens after `--` are prompts and are not parsed as
options (an `@file` prompt is still unsupported).

A flag that requires a value takes the next argument unless it is missing, is
`--`, or names another registered option (including an alias or an inline
assignment such as `--no-mcp=false`). Use the inline `--flag=value` form
for such values, for example `--name=--version` sets the display name to
`--version` instead of reporting a missing value. Separate dash-leading values
that do not name a registered option, such as `--name -demo`, still work. Bare
`--docs` and `--list-models` take a separate value only when it starts with
neither `-` nor `@`; inline values such as `--docs=cli`, `--docs=true`, and
`-docs=cli` pass the value unchanged, while bare `-docs` and `-list-models`
are rejected.

ChatGPT and OpenAI Codex sign-in are interactive-only: select OpenAI or
OpenAI Codex from `/login`, or enter `/login openai` / `/login openai-codex`
directly. Positional messages and RPC `prompt` commands never sign in; they
keep their existing prompt-data contract.

When space remains, the interactive footer shows [output speed](usage.md#read-output-speed).
`~87 tok/s` is a live estimate. A final rate such as `92 tok/s` uses the
provider's reported output count and stays visible while idle and while the
next request waits for output. No setting or extra request is needed.

For eligible built-in `openai-codex`, `zai`, and `opencode-go` models, the
interactive footer periodically shows best-effort remaining quota when space
is available. Codex shows its primary window, GLM its token window, and Go
shows `R` (rolling), `W` (weekly), and `M` (monthly) percentages. Readings use
the active credential, back off after failures, and do not change inference.
See [providers](providers.md) for endpoints, eligibility, and limits.

## Provider usage

```sh
psi usage --provider zai
psi usage --provider openai-codex --json
psi usage --help
```

`psi usage --provider <id> [--json] [--allow-custom-endpoint] [--help]` runs
before terminal and session setup. Select one provider: `zai`, `deepseek`, `openai-codex`, `minimax`, `kimi-coding`.
The ID is case-insensitive. The report uses the canonical ID. The command
does not discover accounts, query every provider, or accept a model argument.
`psi -- usage` still sends `usage` as a prompt. Flags before `usage` keep their
normal prompt-mode meaning.

The command loads provider configuration from `<agentDir>/models.json` and
uses the local credential. Except for Codex, the API key has this
precedence: stored `auth.json`, configured `models.json`, then the provider
environment variable. A malformed stored credential does not fall back.
Codex requires an unexpired local OAuth entry. It never uses an API key.

**Custom inference endpoints:** A gateway key can belong to another service.
Use `--allow-custom-endpoint` only to send the credential directly to the
named official provider, not the gateway. This option applies to one lookup.
Without the option, the command refuses the request without a prompt.
The option cannot override authentication headers or an incompatible API.

The command makes at most one bounded GET to the provider's fixed endpoint. It
uses a ten-second operation deadline, a 64 KiB response-body limit, no proxy,
no redirects, and no retry. Rejected response bodies are not read. It never
starts the TUI, creates a session, performs sign-in, or writes auth data. See
[Usage](usage.md#query-provider-usage-from-the-cli) for endpoint and report
details.

Text success goes to stdout. Text failures use a fixed stderr diagnostic.
`--json` writes one document to stdout on success or provider failure, with no
duplicate stderr diagnostic. Its top level has `schemaVersion: 1`, one UTC
`checkedAt`, and a `providers` object with exactly the requested canonical ID.
Success entries contain `name`, `status: "ok"`, and validated readings;
optional missing readings are omitted. Error entries contain only `name`,
`status: "error"`, and a fixed `code`.

| Outcome | Exit status |
|---|---:|
| Valid report | 0 |
| Provider, report, or output failure | 1 |
| Invalid command arguments | 2 |

If a write to stdout fails, including when a pipe closes, the command reports
`psi usage: output failed` on stderr if possible. It does not retry the write.
Discard partial output.

Run `psi usage --help` for the supported IDs and syntax. `--help` does not read
configuration or credentials or contact a provider.

## Invocation

```sh
psi
psi "review the diff in this folder"
psi --continue
psi --mode rpc
```

psi has two modes. The default is interactive, inline, and needs a terminal on
stdin; redirected stdin fails with `noninteractive input: psi needs a terminal
(no print/RPC mode)`. `--mode rpc` runs headless, reading JSONL commands on
stdin and writing JSONL events on stdout: `prompt`, `bash`, `abort_bash`,
`abort`, `get_state`, `get_available_models`, `set_model`,
`get_available_thinking_levels`, `set_thinking_level`, `set_fast_mode`,
`compact`, `get_session_stats`, and `extension_ui_response`. `get_available_models` lists
only providers with a usable credential, the same rule as `/model`; an eligible
keyless endpoint counts as usable. `get_available_thinking_levels`
lists the live model's advertised levels; `set_thinking_level` accepts any
level the model can apply and clamps it when the model does not advertise it.
`bash` accepts `command` and optional `excludeFromContext`; it streams
`bash_execution_update` frames, then returns `output`, optional `exitCode`,
`cancelled`, `truncated`, and a retained `fullOutputPath` when truncated. A
nonzero exit or cancellation is an outcome, not a protocol failure. RPC admits
up to eight outstanding direct shells and lets them overlap a model run; a
result that completes during a run is appended at the model boundary. A
deferred append failure is reported as `extension_error`. `abort_bash` cancels
all active direct shells and leaves the model running; `abort` stays model-only.
RPC clients must keep draining stdout. On a supported stream, psi allows up
to 10 seconds to write one JSONL frame. A failed or timed-out write stops
command intake and cancels active work; psi still attempts to save partial
results. Redirecting stdout to a regular file uses synchronous writes without
this timeout. End the last command with a newline or close stdin cleanly. If
an input error occurs, psi does not dispatch an unterminated command.
`compact` admits one manual operation; `customInstructions` is optional and at
most 4096 UTF-8 bytes. During an active run it cancels the run once, waits for
durable settlement, then summarizes without replaying the interrupted prompt.
The terminal command response is emitted when the operation ends, while reads
and `abort` stay responsive. A second `compact` is refused until the first
terminal response.
A response that fails with a transient error is retried like in the terminal
UI: clients receive `auto_retry_start` before each wait and one
`auto_retry_end` with `success`, `attempt`, and, on failure, `finalError`.
`abort` cancels a wait and ends the retry with `Retry cancelled`.

A successful `compaction_end` or `compact` response means that Psi saved
the checkpoint. Edits to retained tool results can still fail. If a write fails
during these edits or while Psi records their interruption, Psi sends
`extension_error` before `agent_settled`, even if `aborted` is `true`.
Cancellation alone does not cause an `extension_error`.

`set_fast_mode` turns the session's OpenAI Fast mode on or off with a required
boolean `on`, the same setting as `/fast` (see [providers.md](providers.md));
it is accepted during a run and reaches the next request. Its response and
`get_state` report `fastMode` as `{enabled, applies}`: `enabled` is the
setting, `applies` is false while the active model takes no tier, in which
case the setting is kept but not sent. Clients receive `fast_mode_downgraded`
with `message` only when direct OpenAI Responses reports `default` for a Fast
request. The Codex response does not reliably identify the tier used.
`prompt` supports [skill references](skills.md) in the message text. User
message events carry the authored text only. The provider receives the text
followed by any loaded skill instructions. When a skill is unavailable, a
successful `started` or `queued` response includes a `data.warnings` array of
strings next to `data.disposition`. A prompt without warnings omits the array.
RPC mode has no terminal UI, theme, or picker.

Print mode (`--print/-p`), Pi's JSON event mode, HTML export, and `@file`
arguments are not supported.

`--session-id <id>` reuses the session with that ID in this workspace, or
creates it. `--session <path|id>` opens an existing file or ID prefix.

## Models

```sh
psi --provider anthropic --model claude-sonnet-4-6:high
psi --list-models sonnet
```

- `--provider <name>` selects a provider. Without `--model` the configured
  default model for that provider is used. A provider that `models.json`
  declares works here too.
- `--model <id|provider/id>` selects a model ID or a qualified ID. An optional
  `:<thinking>` suffix overrides saved thinking defaults for the initial
  selection.
- `--thinking <level>` accepts `off`, `minimal`, `low`, `medium`, `high`,
  `xhigh`, or `max`. It overrides saved thinking defaults for the initial
  selection; a later model change resolves the per-model and global defaults
  again.
- `--list-models [search]` prints the bundled, cached, and configured models,
  optionally filtered by fuzzy search, and exits. It never touches the network
  and does not filter by credential.

Provider credentials come from `auth.json`, `models.json`, or the provider's
environment variable. A custom provider using `openai-completions`,
`openai-responses`, or `anthropic-messages` can omit the key. Built-in `openai`
and `anthropic` can omit it only on an explicit non-default `baseUrl` override.
An omitted key sends no generated auth header. See
[Providers](providers.md#optional-keys).

## Interactive login

Login and logout require an interactive terminal and a writable active session.
They are unavailable during a run, picker, compaction, or reload. RPC and
noninteractive clients must use environment variables or pre-written credentials.

Use `/login [provider]` in an interactive session. With no provider argument,
psi opens a searchable provider picker. Select OpenAI (or enter `/login openai`)
to sign in with a ChatGPT subscription. Select OpenAI Codex (or enter
`/login openai-codex`) to choose **Browser login (default)** or **Device code
login (headless)** with the arrow keys and `Enter`. The login panel replaces
the editor until the attempt finishes or you cancel.

Codex browser login tries `127.0.0.1:1455`, then `127.0.0.1:1457`, then one
OS-assigned port. It tries the next port only if the previous one is busy.
If the browser does not open, open the link in the panel. Enlarge the
terminal if the panel cannot show the complete link.
If the browser cannot return to psi, paste the redirect URL, `code#state`,
query string, or bare code into the masked field. The paste must be one line
of at most 8 KiB. If it includes a state value, that value must match the
current attempt. The paste never
enters chat or recall. An OS-assigned port is a best-effort fallback: OpenAI
can reject that redirect. If it does, close the tab, cancel, and choose
device code. The device-code panel shows a user code and
`https://auth.openai.com/codex/device`. Press `Enter` to open the page, or
visit it on another device. psi does not copy the code to the clipboard.
Availability depends on the account. Press `Esc` to cancel sign-in or
`Ctrl+D` to cancel and quit psi.

For other supported providers, the prompt masks the API key; do not put keys
in command arguments. API-key login supports `deepseek`, `google`, `groq`,
`kimi-coding`, `minimax`, `mistral`, `moonshotai`, `opencode-go`, `openrouter`,
`qwen-token-plan`, `xai`, `xiaomi`, `xiaomi-token-plan-ams`,
`xiaomi-token-plan-cn`, `xiaomi-token-plan-sgp`, and `zai`. It does not support
Anthropic API-key login. Use an environment variable or `models.json` for
Anthropic. OpenAI Codex has no API-key fallback.

API-key login stores the key in `<agentDir>/auth.json`. The agent directory is
`PSI_CODING_AGENT_DIR`, then `PI_CODING_AGENT_DIR`, then
`~/.pi/agent`. A stored key takes precedence over a `models.json` key and the
provider's environment variable. An existing `auth.json` symlink is preserved:
psi locks the logical path and atomically replaces the resolved regular-file
target. Broken or nonregular targets fail. `/logout` also acquires Pi's
resolved-target lease when it differs from the logical lease. The two lease
acquisitions share a five-second budget. See [Security](security.md) for
target-race and memory-cleanup limits. psi does not validate the key during
login; the first provider request can still fail. If the session is offline and
the provider has a default model, login selects it and saves the default
provider and model. Otherwise, the key is saved without changing the current
model. If model selection or defaults persistence fails after the key is saved,
psi reports the failure and keeps the saved key.

Use `/logout` to select and remove a stored built-in credential from
`auth.json`. The picker lists stored API keys, direct OpenAI ChatGPT OAuth, and
OpenAI Codex OAuth. For OAuth, logout sends one best-effort POST to
`https://auth.openai.com/oauth/revoke` with a ten-second limit and no redirects.
A rejected, timed-out, or failed request does not block local deletion. The
notice reports the two outcomes separately: a concurrent file change can stop
local deletion even after OpenAI accepts the request. An accepted request is
not proof that already-issued access tokens or other clients' copies stopped
working. If the entry is shared, Pi sees the deletion on its next successful
read.

`/logout` does not remove environment variables or `models.json` credentials.
An API-key logout cannot revoke the provider-side key. If the credential
belongs to the active provider, psi reloads that provider from the remaining
credential sources. If none is available, an eligible keyless override can
stay online; otherwise, psi goes offline until you configure a credential.
`/logout` does not accept an argument.

## Sessions

```sh
psi --continue
psi --resume
psi --session ~/.pi/agent/sessions/--work-proj--/0193f2b1-7c4a-7d1e-9f0a-3b6c8d2e5a01.jsonl
```

- `-c`, `--continue` resumes the most recent session for this folder. If no
  session matches, interactive and RPC startup both stop and report the session
  directory in the effective language. They do not create a new session.
- `-r`, `--resume` opens the session picker for this folder. If you cannot
  see any text on the selected row, enlarge the terminal before pressing `Enter`.
  If the session ID or stored directory changes, reopen the picker and select again.
- `--session <path|id>` opens a session file or an ID prefix. If psi cannot
  check the file's stored working directory because of an I/O or permission
  error, startup stops. See [Sessions](sessions.md).
- `--session-id <id>` reuses that session ID in this workspace or creates it.
- `--session-dir <dir>` overrides the session directory for this run.
- `--no-session` keeps the conversation in memory. It does not disable
  execution traces in [profiling builds](#profiling-builds).
- `-n`, `--name <name>` sets the session display name.

Forking and session export are not supported. Use `/clone` to copy a session.
See [Sessions](sessions.md).

## Tools

```sh
psi --tools read,bash
psi --exclude-tools bash
psi --no-tools
```

- `-t`, `--tools <list>` replaces the default selection with a comma-separated
  allowlist. Run `psi --help` to see the names under `--tools`.
- `-xt`, `--exclude-tools <list>` removes names from whatever is selected.
- `-nt`, `--no-tools` disables all selectable tools.
- `-nbt`, `--no-builtin-tools` behaves like `--no-tools`.

These flags apply only to the tools listed under `--tools`. `powershell` is an
optional Windows-only shell tool that is off by default; select it with `--tools`
or `defaultTools` (for example `["-bash", "+powershell"]`). `read_many` needs
`read`; a selection without `read` drops it. One
`read_many` call reads 1 to 26 files in
the listed order, with per-file `offset` and `limit`, and returns one text block
that shares read's 2000-line / 50 KiB limit across the files. An image file is
summarized in text without its payload, and a failed file is reported inside the
block instead of failing the call unless `stopOnError` is set. Use `read` for a
single file or for an image payload. Web tools honor the
`web-search.json` switches described in [Web access](web.md). Excluding
`fetch_content` also blocks `web_search` with `includeContent: true` before any
network request; metadata-only search remains available. A readable
`fetch_content` call may use a configured Crawl4AI fallback (`crawl4aiBaseUrl`)
after a direct failure. `raw` mode is direct HTTP only. Loop controls do not
follow the tool-selection flags:

- A goal loop exposes `loop_done`. A count loop also exposes `loop_next`.
- While psi checks a completion claim, only `loop_approve` is available.
- A runnable list item exposes `loop_next` and `loop_pause`. Neither is available
  while the list is paused. See [List loops](quickstart.md#list-loops) for syntax.
- An inactive loop or a forever loop exposes no loop controls.

`read_session` is always available, independently of these flags, and reads bounded excerpts from
the raw active branch, including entries hidden by compaction or context edits.
Use an ID from a tool-result reference directly. Otherwise use `list` or
`search` to find an ID. Use `read` for a range or `page` with
`entryId` for one entry. To continue, pass `nextOffset` as `offset` until
`nextOffset` is `null`. After overflow, use the header on the retry page.
See `psi --docs sessions` for limits. For checkpoint eviction settings, see
`psi --docs compaction`.
`syncboard` remains available while the connected Phi bridge accepts that capability.

Shell tools and web tools return up to 49,983 bytes of text per result.
The limit includes status and notices. Direct shell commands and the `read`
tool keep their existing limits. For recovery paths and paging, see
[Run a shell command](usage.md#run-a-shell-command) and [Web access](web.md).

`defaultTools` in `settings.json` accepts the same names, plus `+name` and
`-name` entries that add to or remove from the default set.

## Resources

```sh
psi --theme ./themes/custom.json --use-theme custom
psi --no-skills --no-context-files
```

- `--theme <path>` loads an extra theme file or directory. Repeatable.
- `--use-theme <name>` selects the initial theme.
- `--no-themes` disables configured and discovered themes.
- `-ns`, `--no-skills` disables skill discovery. Positional prompts otherwise
  load [skill references](skills.md) when each prompt starts, not at startup.
- `-nc`, `--no-context-files` disables instruction discovery entirely:
  `AGENTS.md`, `AGENTS.override.md`, `CLAUDE.md`, `SYSTEM.md`, and
  `APPEND_SYSTEM.md`, including the agent-directory copies.

Project skills, themes, settings, and `.pi/SYSTEM.md` / `.pi/APPEND_SYSTEM.md`
load only after project consent. Context files such as `AGENTS.md` load without
consent. psi has no extension runtime, skill-file flag, or prompt templates,
so the Pi flags that load them do not exist. MCP servers use
`<agentDir>/mcp.json` and trusted `.pi/mcp.json`; `--no-mcp` disables the
client for one run. Use `psi mcp` or `psi mcp list` to list saved servers and
check their health. The check does not start servers disabled for the current
project. Use `psi mcp add/remove` to edit a selected scope without
connecting from the CLI. Use `--name=-demo` in place of the positional name
for names that begin with a hyphen. In the interactive app, `/mcp` opens the
server list, `/mcp status` always prints text, `/mcp add` and `/mcp remove`
manage entries, and `/mcp enable|disable <name>` or `/mcp reconnect <name|all>`
work without the panel. Project disables are stored per exact canonical working
directory in `<agentDir>/mcp-disabled.json`; `enabled:false` in `mcp.json`
remains a hard off for every project. Removing a server also attempts to clear
its project preference best-effort. Project edits do not grant trust. See
[MCP servers](mcp.md).

Use `--oauth` with a user HTTP add to enable dynamic client registration.
Run `psi mcp login <name>` or `/mcp login <name>` in a terminal to sign in.
Run `psi mcp logout <name>` or `/mcp logout <name>` to remove the local
grant. Logout needs neither a browser nor a ready connection. If the grant
has a validated revocation endpoint, psi attempts remote revocation after
local removal. Set common deadlines with `timeouts.mcpOAuth` in user
`settings.json`.

## Prompts and process

- `--language en|zh` selects the language for built-in prompts and supported interface text for this run.
  `en` is the default; `zh` means Simplified Chinese. The flag overrides
  project and user settings, survives `/reload`, and applies to a resumed
  session instead of its stored prompt. It localizes prompt text, supported
  Psi tool and parameter descriptions (see [Configuration](config.md)), the
  `/settings` labels, descriptions, prose value labels, and key hints,
  command-completion descriptions, selected terminal notices and command errors,
  the `error:` prefix, login, logout, OAuth sign-in text, CLI help, and model-list
  labels. It also applies to `/hotkeys`, `/ac`, `/fast`, editor limits, and
  the thinking and automatic compaction labels. It does not change
  user files, skill metadata or bodies, protocol fields, or lower-layer error details.
  If option parsing fails before a valid `--language` takes effect, errors use
  the saved user language or English. Project settings do not select this language.
  Pi has no such flag; it is Psi-only.
- `--system-prompt <text|file>` replaces the base preamble. A path that exists
  is read as a file. Custom prompt text suppresses the built-in tools, rules,
  and docs, so it does not receive the Chinese reply rule; project-context and
  skills wrappers can still change language.
- `--append-system-prompt <text|file>` appends a section, repeatable.
- `-a`, `--approve` trusts project-local resources for this run. Psi must
  verify the folder at startup. If the folder is replaced, `/reload` does
  not apply this run's approval to the replacement.
- `-na`, `--no-approve` denies them. Escape and `Ctrl+C` at the startup prompt
  deny without saving. The initial **Trust** choice saves trust for the folder.
  Only startup offers session-only choices. `/trust` changes saved decisions
  for future sessions. Enlarge the terminal if the selected label does not fit.
  If psi receives a shutdown signal or cannot redraw the terminal while closing
  a trust or startup session picker, it stops without saving the choice or
  opening the selected session.
  Both trust prompts show the resolved folder. If psi cannot verify the
  folder or detects that it changed before confirmation, it rejects the choice.
  Saving a decision requires a UTF-8 folder path.
  If `trust.json` is unreadable or invalid, startup stops unless you specify
  a trust override. Use `--deny-project` to start without project resources.
  See [Project trust](security.md#project-trust).
- `--offline` is accepted and does nothing; psi never refreshes catalogs.
- `-h`, `--help` prints help without loading project settings or resources. It
  uses an explicit `--language`, otherwise the saved user setting. Missing,
  nonregular, unreadable, or invalid user settings fall back to English.
  If psi cannot write the help text to stdout, it exits unsuccessfully.
  Discard partial output.
  `--list-models` uses the same language order for its labels and leaves model
  identifiers unchanged.
  `-v`, `--version` prints three lines: the release,
  the commit stamp Go embeds at build time, and the build toolchain with platform.
  A build with no stamp, for example one made in a Git worktree where `.git` is a
  file rather than a directory, prints `commit unknown (no VCS stamp)`.

## Profiling builds

Build with `go build -tags profile -o psi-profile ./cmd/psi` to enable these captures. The default build does not register `/heap` or `--cpu-profile`, rejects `--cpu-profile` as an unknown option, and does not record profiles.

The tagged build starts one execution trace and one CPU profile after the editor checks for a terminal or after RPC validates its arguments. Both modes need a working directory. A later startup failure can leave a capture.

Help, version, documentation, model lists, `psi usage` and MCP management commands do not start a trace or CPU profile. A valid `--cpu-profile` path is accepted without opening captures.

Psi reports the `psi-profile-*` directory on stderr. It creates this directory under the launch directory, even for a session from another directory. Session changes do not restart captures or move them. RPC stdout stays JSONL. RPC has no heap command.

### CPU profiles

The tagged build also samples CPU until orderly shutdown. Omission writes `cpu.pprof` in the `psi-profile-*` directory. `--cpu-profile <file>` or `--cpu-profile=<file>` selects another destination without changing the trace or heap location. Sampling adds overhead. The CPU capture has no time or size limit.

Relative paths use the launch directory, not the session directory or the directory that contains a session file. The parent directory must already exist; Psi does not create it. Use a private parent directory. On Unix Psi creates the file with mode `0600`. On Windows access controls come from the parent directory.

The path uses native platform syntax. An empty operand, a trailing separator, a final `.` or `..`, or invalid Windows syntax is a CLI error. Before any filesystem access, Windows rejects device namespaces, drive-relative and drive-less rooted paths, reserved device names, alternate data stream syntax, and components with trailing dots or spaces. Psi never overwrites an existing destination, symlink or `<file>.partial`. A collision, invalid parent or other capture I/O error is nonfatal.

The CPU profile stops before the trace on orderly shutdown. A trace or CPU failure does not disable the other capture. Failed captures remain as adjacent `.partial` files. Writes and collection can pause or delay shutdown. Check free space; see `--docs security` for the identity checks and limits.

To inspect a CPU profile locally:

```sh
go tool pprof -top -cum BIN CPU
go tool pprof -http=127.0.0.1:8080 -no_browser BIN CPU
```

Use the captured executable as `BIN` and the `.pprof` path as `CPU`. Choose a free loopback port, open the printed `127.0.0.1` address and select **Flame Graph**. Do not bind the viewer to a non-loopback address. Psi does not start a viewer automatically.

### Compare two heap profiles

1. Start the tagged executable in a private directory. Keep that exact executable for analysis.
2. Enter `/heap` in the idle editor. Record the reported path as `BEFORE`.
3. Run the workload. Wait for the editor to become idle.
4. Enter `/heap` again in the same process. Record the new path as `AFTER`.
5. Enter `/quit`. Use the executable path for `BIN` and the two paths in capture order below.

```sh
go tool pprof -top -inuse_space BIN BEFORE
go tool pprof -top -inuse_space BIN AFTER
go tool pprof -top -inuse_space -base=BEFORE BIN AFTER
go tool pprof -tree -inuse_space -base=BEFORE BIN AFTER
go tool pprof -top -alloc_space -base=BEFORE BIN AFTER
```

`-inuse_space` shows sampled live bytes by allocation stack. Its difference is a net change and can be negative. `-alloc_space` estimates bytes allocated between captures, including objects that Go later freed. Neither view identifies the references that retain objects or proves a leak.

Each accepted `/heap` forces one garbage collection before writing `heap-*.pprof`. Collection and disk writes can pause the editor. Psi keeps Go's sampling rate. Accounting can lag by two collection cycles. Background work and profiling affect the whole process, not just the selected task.

During a run, `/heap` returns to the draft. In the default build, `/heap` is ordinary input. In both builds, `/heap argument` is ordinary input. Ordinary input can reach the model.

### Files and failures

Psi stops the trace at shutdown or requests a stop after writing 64 MiB. The final flush can make `trace.out` larger. The trace never restarts. The CPU profile stops at orderly shutdown and never restarts after a failure. A trace or CPU failure or stop does not prevent manual saves if the directory remains usable.

A `psi-profile-*` directory creation failure disables the trace and automatic CPU profile. A custom CPU path failure leaves the trace and manual heaps running. Capture errors do not end the session or change the exit status. Psi reports startup errors on stderr and heap errors in the editor. Late trace and CPU errors go to RPC stderr or redirected editor stderr, not a released terminal.

A full or disconnected stderr pipe can lose notices without stopping the session. Unix uses a nonblocking write. On Windows, Psi requests cancellation of a stalled pipe write after one second.

Only successful captures lose the `.partial` suffix. Blocked storage can delay shutdown. Abrupt termination can lose data. Psi sets no count or size limit on CPU profiles and manual heaps and does not rotate or delete captures. Check free space and protect these files as described in `--docs security`.

## Documentation

```sh
psi --docs             # list every topic
psi --docs cli         # print one topic
psi --docs=cli         # same
```

`--docs` reads the documentation embedded in the binary. It needs no settings
file, no terminal, and no network. An unknown topic fails with the topic list.
