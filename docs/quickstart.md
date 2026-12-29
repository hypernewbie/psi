# Quickstart (matches binary)

[简体中文](zh/quickstart.md)

Install with Go 1.27 or later (no Node, npm, or Pi packages). Once the latest
release includes `cmd/psi`, run:

```sh
go install github.com/hypernewbie/psi/cmd/psi@latest
psi --help
```

For an older release with the command at the module root, use its tag with
that path, for example `go install github.com/hypernewbie/psi@v0.6.3`.

The install directory must be on `PATH`. Find it with `go env GOBIN`. If that
prints nothing, use `bin` under the first directory from `go env GOPATH`.

To build from a checkout instead:

```sh
go build -o psi ./cmd/psi
./psi --help
./psi --version
./psi
```

On Windows, build and run as:

```sh
go build -o psi.exe ./cmd/psi
.\psi.exe --help
```

When an example below uses `./psi`, use `psi` if you installed the binary.

## Add a credential

For ChatGPT subscription access, start psi, enter `/login`, and select
**OpenAI**. Finish signing in in your browser. No API key or Pi is required.

For OpenAI Codex subscription access, enter `/login openai-codex` and choose
**Browser login** or **Device code login**. Browser login opens a local callback
on port 1455 (1457, then an OS-assigned port if busy); if the callback cannot
return, paste the redirect URL or code into the masked sign-in field.

For API-key setup without Pi:

1. Start `./psi`.
2. Enter `/login` and select a provider, or enter `/login deepseek` directly.
3. Enter the key at the masked prompt.
4. Press `Enter` to save, or `Escape` to cancel.

psi saves a Pi-compatible API-key entry in `<agentDir>/auth.json`. Login does
not check the key with the provider. If the session is offline and the provider
has a default model, psi selects that model and saves the defaults.

Login supports 16 built-in API-key providers, excluding Anthropic. For
Anthropic, set `ANTHROPIC_API_KEY` or configure an API key in `auth.json` or
`models.json`. OpenAI Codex uses its own OAuth sign-in, not an API key. See
[Providers](providers.md) for the supported login providers and credential
precedence.

API-key providers also accept their own environment variables. For example:

```sh
export ANTHROPIC_API_KEY="..."
./psi
```

Use `/logout` to remove a stored built-in API key or OAuth credential. OAuth
logout attempts one best-effort OpenAI revocation request; local deletion
continues if that request fails, and the status says remote revocation is
unconfirmed. This does not remove environment variables or credentials in
`models.json`. If Pi uses the same `auth.json`, its next successful read sees
the deletion.

Use `/model` to select a provider and model. The picker excludes models
with invalid credentials and models that require a key but have none. A provider that `models.json`
declares uses a key from `auth.json` or from its `apiKey` entry instead, unless
it uses an eligible keyless protocol. Custom providers may omit the key for
`openai-completions`, `openai-responses`, and `anthropic-messages`; built-in
`openai` and `anthropic` may omit it only on an explicit non-default `baseUrl`
override. The `--provider` and `--model` options accept the exact IDs shown by
`/model`.

Model lists come from the bundled public snapshot and Pi's local cache. Psi
does not fetch catalogs from the network. OpenCode Go's API and endpoint are
selected per model.

Theme selection is available at startup, for example `./psi --use-theme dark` or `./psi --theme /path/to/theme.json`. Set `theme` and optional `themes` paths in `~/.pi/agent/settings.json`; use `/reload` to apply supported display/theme changes. Project themes load only after project consent. See `docs/config.md` for settings and resource rules.

Resume (every form shows current-view history before the next prompt):

```sh
./psi --continue
./psi --resume
./psi --session ~/.pi/agent/sessions/<dir>/<file>.jsonl
./psi --no-session
```

Inline commands: `/login /logout /model /thinking /name /session /usage /context /hotkeys /clone /new /compact /minicompact /dequeue /resume /reload /quit /ac /autocompact /fast /loop /loop-stop /skill:name`.
`/context` opens a read-only local snapshot of what is using the context window. Up/Down select, Enter/Right open, Left/Backspace go back, PageUp/PageDown scroll, and Esc closes the panel; `/context all` stays ordinary prompt text.
`/name [name]` sets or shows the session display name. `/clone` copies the current branch to a new session file.
`/resume` opens the searchable workspace picker; use arrows or PageUp/PageDown, Enter to select, Escape to cancel.
`/help`, `/version`, and `/history` are not commands. Use `./psi --help` and `./psi --version` for CLI information. Unknown slash commands are sent as ordinary prompts, like Pi.
A bare `quit` or `exit` in the editor asks for confirmation; submit either word again to exit. Any other submission cancels, and `/quit` exits immediately.
`/ac status` shows adaptive compaction state, leading with paused when a summary failure latches; `/ac threshold`, `/ac end-turn`, and `/ac end-turn-delay` change session-local policy. By default, `/ac` targets the lower of 50% of context or 230K tokens, with growth forecasting, and checks completed runs at max(200K, 40%) after ten minutes. `/autocompact` is an alias. `/ac compact` cancels an active run, waits for settlement, then compacts and resumes once if the task is unfinished; an idle unfinished session can resume too. A completed tip is not restarted, and a failed or cancelled summary never resumes.

### List loops

Enter this command in the idle editor:

```text
/loop [correctness, "timeouts, retries", tests] Review {} in the current diff.
```

Put a space after `/loop` and after the closing bracket. Use commas to separate items.
Do not leave items blank or add a trailing comma. Psi keeps duplicates in order.
Use double quotes around an item that contains commas or brackets.
Inside quotes, a backslash makes the next character literal. Outside quotes, a backslash is literal.
Psi trims bare items and the outer prompt whitespace. It keeps quoted spaces and line breaks inside the prompt.
The prompt must contain `{}`. Psi replaces each `{}` with the current item. Each expanded task must be at most 256 KiB.

The model receives the current task in the same conversation and can see prior history. Psi does not send future tasks in advance.
This sequence does not verify task quality or isolate tasks from one another.
Only a successful `loop_next` call by itself advances the list. There is no extra refinement pass.

A successful reply without tools stays on the current item. Psi sends a reminder after replies 1 through 9 unless a queued follow-up takes its place.
Reply 10 stops the list unfinished. Tool batches, retries, and summaries do not count as replies.
A list that stops at this limit cannot resume. Start a new `/loop` to run the remaining tasks.

If the model calls `loop_pause` for clarification, psi shows the reason. Invalid or mixed list controls also pause the list.
To resume the same item, submit a nonempty ordinary reply from the idle editor. The reply budget does not reset.
Empty `Enter`, `/bump`, and queued input do not resume the pause.

Use `/loop-stop` to stop the active loop, including a paused list. A response or summary in progress can finish, but psi does not retry the stopped list item or start the next one. Use `Ctrl+X` to also abort the active turn.
See [Keyboard](keyboard.md#reload-during-a-run) for reload and recovery.

`/loop goal <description>` repeats work until the model's completion claim passes a check.
`/loop <N> <task>` runs N passes, and `/loop forever <task>` repeats until you stop it.
A goal loop advances when the model ends its turn. A count loop also accepts `loop_next` to end a pass.
A turn end immediately after that tool call does not count the same pass twice.

### Other controls

`/fast` toggles OpenAI Fast mode for the session: GPT models on OpenAI Responses and Codex, compaction summaries
included, ask for the fast tier, which answers faster at about twice the token price. It applies at the next
request, and the model name reads `gpt-6.3-astra fast` while the active model takes it. Pi has no Fast mode command.

Initial prompts are interactive. Run `./psi "Review this change"` to start a run. Psi returns to the editor when the run ends.

Common Pi aliases include `-h`, `-v`, `-c`, `-r`, `-t`, `-nt`, `-nbt`, `-a`, and `-na`. Options can appear before or after initial prompts.

`--list-models [search]` lists models from the bundled catalog, `models.json`, and Pi's local cache. It does not use the network. `--system-prompt` and repeatable `--append-system-prompt` accept text or file paths.

Psi does not support these Pi options:

- `--print/-p`, Pi's JSON event mode, or fullscreen mode.
- `@file`, `--api-key`, `--models`, `--fork`, or `--export`.
- Extensions or prompt templates.

MCP servers use `<agentDir>/mcp.json` and trusted `.pi/mcp.json`. See
[MCP servers](mcp.md). `--no-mcp` disables the client for one run.

Keys: `Enter` submit, `Ctrl+J` newline, `Up/Down` visual rows (or completion/picker selection),
`Ctrl+P` model cycling, five-row slash completion, `Ctrl+L` model picker, `Shift+Tab` thinking cycle,
`Ctrl+S` saves the highlighted level in `/thinking`, `Ctrl+T` hide/show reasoning, `Ctrl+C` cancels a picker/run (idle clears, empty exits),
`Ctrl+D` delete/exit, paste literal, `Escape` dismisses completion or cancels a picker.

Cancel a run, then keep typing: `Ctrl+C` stops provider/tool/compact work with
settled cleanup and truthful transcript; next prompt appears after persistence.

Tool calls from one response run concurrently and settle in call order.
Same-file writes and edits serialize; unrelated calls overlap.
See `docs/limitations.md` for the execution model and Pi deviations.

Recovery: interrupted interior records are skipped and the session continues after
that gap. Truncated tails and locked sessions preserve original bytes; use a copy,
`/new`, or `/resume` when recovery is needed. See `docs/recovery.md`.

See `COMPATIBILITY.md` for the pinned baseline, `docs/keyboard.md` for key precedence, and `docs/ui-acceptance.md` for UI evidence and remaining gates.

New here? Start with [the psi doc map](index.md).
Every topic is embedded in the binary: `./psi --docs` lists them and
`./psi --docs quickstart` prints this page.
