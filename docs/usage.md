# Use psi in the terminal

[简体中文](zh/usage.md)

Run `psi` from the folder you want to work in. psi uses that folder to discover
instructions, configuration, and skills, and to group saved sessions. If the
binary is not built yet, follow the [Quickstart](quickstart.md).

psi may ask whether you trust the working folder before reading
`.pi/settings.json`, project skills, project themes, or a project `SYSTEM.md`.
The prompt selects **Trust**. Pressing `Enter` saves trust for the folder.
Press `Esc` to deny without saving. See [Security](security.md).

The transcript shows your prompts, psi's responses, tool calls, tool results,
and errors. You write prompts and slash commands in the editor below it. The
footer shows the folder, session, model, and context usage.

## Read output speed

When space permits, the footer shows output tokens per second (`tok/s`) after
the input and output token counts, for example `↑110 ↓184 92 tok/s`. Cache counters and context
details follow on the left. Quota, model, and reasoning effort stay on the
right. The speed never replaces those labels or adds a row. Each model
request starts a new measurement.

- `~87 tok/s` is a live estimate. psi counts streamed text and reasoning
  bytes over the last three seconds, assuming four bytes per token. It updates
  at most four times per second and clears a stalled estimate after three
  seconds. The estimate depends on the language and how the provider groups
  output. It does not count tool arguments or hidden reasoning.
- `92 tok/s` uses the provider's final output token count, including any
  reported reasoning tokens, divided by the time from first output to response
  completion. If the provider reports reasoning tokens, output spans less than
  a quarter second, or no deltas arrive, psi times the entire successful request
  instead. This includes the initial wait because generation may have started
  before the first visible chunk. A missing count or duration leaves no rate.

Tool execution, retry delays and compaction do not count. The last completed
rate stays visible during tools, while idle, and while the next request waits
for output. A new live estimate replaces it during streaming, and a stalled
estimate reverts to the last completed rate. Switching sessions or models, or
changing the requested speed tier clears both.
The rate is local to the interactive footer. It is not saved in session history
and does not tell you which service tier the provider used.

## Read context usage

When a context estimate and window are available, the second footer row uses
the full wrap-safe row width, leaving only the last column unused for
automatic wrapping. Stored usage counters come first, then a compact estimate
such as `5.7%/1.0M`. A width-adaptive bar can sit between them.

- The footer fits the counters and context caption first, then the model and
  thinking level. It adds the quota label, output speed, and optional provider
  name in that order. If a label does not fit, psi omits it and all lower
  priority items. The meters appear only after all available labels fit.
- Each track has 4 to 10 cells between its brackets. The context and quota
  tracks shrink together and stay equal in width. If fewer than 4 cells fit
  per track, psi shows the labels without the tracks. Extra space stays
  between the left and right groups.
- Green marks less than 40%, yellow marks 40% to less than 70%, and red marks
  70% or more. Empty track cells stay dim.
- `contextUsageDisplay: "percent"` (default) shows `40.0%/200k`. Set it to
  `"tokens"` to show a compact estimate such as `80k/200k`. Both modes omit
  the `~` and use no spaces around `/`. The token count is an estimate, not an
  exact tokenizer result.
- The bar still fills and changes color by percentage in both modes. A token
  count above the window is shown without text clamping.
- Change the setting in `/settings` under `Context usage`, or in the user
  `settings.json` followed by `/reload`. A trusted project `.pi/settings.json`
  can override it. If the window is unknown or the estimate is unavailable,
  psi omits the caption.
- For example, at 80 columns, `↑57k 5.7%/1.0M (auto)` and `(anthropic) m • high`
  leave space for a 10-cell track and a 25-cell gap without quota or speed.
  At 40 columns, psi omits the provider and the track but keeps the caption
  and `m • high`.
- Counters stay first. At the full wrap-safe row width, they can use the room
  that the context label needs, so the context label can disappear.
- Sizing uses only the terminal width. psi does not request provider data to
  draw the bar.

## Inspect context composition

Enter `/context` for a local, read-only snapshot of what the next request can
contain. The headline matches the footer and compaction estimate. Category
counts are local estimates, not exact tokenization. When the columns fit, the
root screen shows a table of token counts and shares of the composition total.
On narrow terminals, the panel puts the values below each category name. It
omits zero-token categories unless they still hold useful records, such as a
short recorded prompt, incomplete tool-schema costs, or image-only tool
results. Those rows show `0.0%` when the composition total is nonzero. Tiny
nonzero shares show as `<0.1%` instead of `0.0%`.

The root screen shows the headline used/window total, percentages, free space,
the accounting basis, the estimated composition with shares, the native
auto-compaction reserve and threshold, edit and compaction aggregates, the
repair count, and hidden or not-sent counts. The tool basis shows whether
definitions come from recorded declarations or current configuration. An
invalid or missing schema omits the tool definition cost and marks the estimate
incomplete. Close and reopen the panel to refresh the snapshot. The command
takes no argument; `/context all` is ordinary prompt text. The panel uses the
current session language for its labels but preserves entry IDs and names. If the active path
cannot be read, psi shows a local notice.

- The headline matches the footer and compaction number for the same inputs.
  It uses the newest usable provider-reported usage plus an estimated tail, or
  the full estimate when no usable usage exists. A compaction or context edit
  makes older usage untrusted. Categories are never scaled to the provider
  headline; the screen shows the signed composition minus headline difference.
- System prompt uses floor(bytes/3) for recorded content, otherwise
  ceil(current baseline bytes/3). Tool definitions use ceil(JSON list bytes/3)
  from the last recorded declarations, or from the current configuration
  baseline when no declaration exists. The screen labels that basis. If a
  schema is missing, is not a JSON object, or cannot be encoded, the panel
  omits the tool definition cost and marks the estimate incomplete.
- Messages use UTF-8 bytes/4 with fixed overheads: +10 once for a user message
  after combining its text, +5 per assistant text or thinking block, +5 per
  tool-result text block, +20 per tool call, and 6,000 per image only under
  Images. Thinking includes its opaque signature. Compaction summaries keep
  their wrapper text. Shell, custom, and branch wrappers group under Other
  converted entries. Repairs from missing tool results count as error results;
  image-only results stay in result counts.
- Tool definitions and tool results split into built-in/other and MCP; only
  names starting with `mcp__` count as MCP. Subtotals never add to composition.
  Native auto-compaction shows reserve, threshold, and room following the
  strict `>` boundary; it says off when disabled and omits the threshold when
  the window is unknown. Adaptive policy stays in `/ac`.
- These are psi estimates, not provider tokenization or exact costs. Provider
  replay differences such as cross-model thinking conversion, cache effects,
  and Responses incremental system/tool updates are not modeled.

Navigate with Up/Down to select, Enter or Right to open, Left or Backspace to
return to the parent (restoring its selection), PageUp/PageDown to scroll, and
Esc, Ctrl+C, or Ctrl+D to close only the panel. Root back and leaf open do
nothing. Breadcrumbs and hints shorten as space permits; if only one row
fits, the panel uses it for content. Labels are sanitized and `NO_COLOR`
removes color.

Drill screens show the detail for the selected row:

- System prompt: effective base and sections with tokens, checkpoint markers,
  and the writer declaration ID in the section detail. When several legacy
  declarations contribute to the base, each has its own numbered row. A
  recorded projection without entry pairing marks its writer as not recorded.
- Tool definitions: built-in/other tools and MCP servers. Each MCP server
  shows a tool count and estimated token subtotal. Open a server to see its
  tools. Each tool shows its own estimate and its declaration entry and
  checkpoint provenance when recorded. Psi saves MCP server names as local
  session metadata. Older tools without attribution appear under
  **Server not recorded**. Reloading by itself does not change the saved
  view. The next request that uses the new catalog can update attribution
  without redeclaring an unchanged tool. Empty groups show their zero total
  without opening.
- Tool results: tool-name groups with result, error, repair, and token counts,
  then entries. Message categories open their entries with the full entry ID,
  type/tool, cost, and edited, checkpoint, error, repair, or anchor flags.
- Edits: every projected edit record and target ID, its outcome, and original to
  current standalone token sizes without synthetic repairs. If the target is
  outside the projection, the panel still counts it as a target but shows
  `Target unavailable` and its latest/superseded status without a token
  comparison. A valid replacement counts even if it keeps
  the same content. Ignored edits do not count as replacements. Only the
  latest edit per target applies.
- Hidden / not sent: reasons then IDs. Each excluded entry is assigned once to
  inactive, compacted (including older summaries), omitted by edit, excluded
  `!!`, dropped assistant, or state/other. State/other distinguishes
  superseded declarations and MCP attribution-only updates. Hidden sizes
  never add to live totals.
- Accounting details shows the provider usage anchor entry ID when anchored.
  The root shows the latest compaction `TokensBefore`, summary estimate, and
  repair count; the Compaction summary entry detail shows the full compaction
  entry ID and checkpoint flag. Panel data carries no payload previews;
  message bodies, arguments, schemas, thinking, signatures, images, and result
  details stay out.

`/context` is a snapshot taken when opened. It sends no provider or MCP request,
writes no session entry, and makes no steering, cancellation, or settings change. It
works during an active run and a running shell without cancelling them, like
`/session` and `/hotkeys`; login, settings, and picker owners still take input
precedence. Suspending, releasing the terminal, or exiting retires the panel. A
snapshot failure shows a fixed local notice and consumes the command. `/context`
is interactive only: there is no RPC or bridge breakdown, mouse input, live
refresh, masking, or history analysis.

## Check provider usage

Enter `/usage` to load the active provider's detail. **Accounts** appears below
it as soon as local credential checks finish. Use Up/Down to highlight an
account and Enter to load it in the same panel. You can also open an account
by ID with `/usage <id>`, for example `/usage deepseek`. The panel uses the
current session language for labels and notices. Provider names, currencies, and
amounts are unchanged.

Accounts lists eligible Z.AI, DeepSeek, OpenAI Codex, MiniMax, and Kimi For Coding accounts with a usable local credential.
Local discovery and moving the highlight do not send requests. After resizing,
wait until the full account name appears before pressing Enter. The active
model and footer do not change.

A custom inference endpoint requires separate confirmation. A gateway key
can belong to another service. Select **Send once** (**仅发送一次** in Chinese mode) only to send the credential
directly to the named official provider. Press Enter to confirm. The default
is **Cancel**. A clipped warning or a resize before the new selection is drawn
cancels the request. For the active account, psi checks the selected model's
effective URL. For other accounts and the CLI, psi checks the provider URL
and all configured model routes. An invalid route blocks the lookup even
with consent.

Z.AI shows the five-hour and weekly plan quota separately. DeepSeek shows
account availability when reported, plus the total and any reported granted
or topped-up amounts for each usable currency. OpenAI Codex shows its plan,
rate limits, credits, spend control, and additional limits. MiniMax shows its five-hour
and weekly quota; an unlimited window shows `unlimited`. If the `general`
model row is unavailable, psi selects one model with the least quota and marks
the title with `(lowest model)`. Kimi For Coding shows the remaining quota
for each five-hour, weekly, or monthly window with a valid `used_ratio`.
A missing or invalid ratio does not hide other windows. The footer shows only Z.AI's
five-hour reading or DeepSeek's USD balance (the first usable currency if
there is no USD balance). It shows `DeepSeek unavailable` if the account is
explicitly unavailable.

The panel makes one bounded request each time it loads an account. It does not
retry or queue another load while a request is in progress. Errors stay in the
panel. Page Up/Page Down scroll the detail. If only one row fits, Up/Down
shows the choices and Enter loads and shows the detail for the visible choice.
Use Page Up/Page Down to move between detail rows. Esc closes the panel. Opening
or closing the panel does not add a message to the session or interrupt a
running reply.

The panel and footer use separate requests. The footer also supports
OpenCode Go with all three windows and Codex with a primary window.

Codex and Z.AI use a remaining-percent track in the footer. The track starts
full and drains as quota is used. It has the same 4 to 10 cells as the context
track. If the minimum track does not fit, psi shows only the label.
OpenCode Go and DeepSeek show text labels without a track.
Zero remaining is a valid reading and draws an empty track. If the current
quota label does not fit, psi hides both tracks. A missing or expired reading
does not affect the context track.

## Query provider usage from the CLI

Use `psi usage --provider <id> [--json] [--allow-custom-endpoint]` for one account.
The CLI does not discover other accounts or start a session. For a custom
inference endpoint, `--allow-custom-endpoint` gives the same permission as
**Send once**. It applies to one command. The CLI never prompts.

Both interfaces use these fixed endpoints:

| Provider | Endpoint | Report |
|---|---|---|
| `zai` | `https://api.z.ai/api/monitor/usage/quota/limit` | Five-hour and weekly model-plan windows. |
| `deepseek` | `https://api.deepseek.com/user/balance` | Account availability and validated currency balances. `available: false` is a valid result. Amounts remain decimal strings. |
| `openai-codex` | `https://chatgpt.com/backend-api/wham/usage` | Plan, primary/secondary windows, optional credits, spend control, additional limits, and reached reason. |
| `minimax` | `https://api.minimax.io/v1/token_plan/remains` | Five-hour and weekly quota. Psi prefers `general`. Otherwise it uses one model with the least quota and sets `lowestModel: true`. |
| `kimi-coding` | `https://api.kimi.com/coding/v1/usages` | Five-hour, weekly and monthly quota from `usages` ratios. |

`psi usage --provider zai` shows the percentage left in each window.
For example, if Z.AI returns only the weekly reading:

```text
Z.AI
  5 hour   unavailable
  Weekly   60% left
```

`unavailable` means the reading is missing, not that the quota is exhausted.
Text shows a positive remainder below 1% as `<1%`. JSON preserves fractional
values and omits missing windows. Unlimited MiniMax windows contain
`unlimited: true` instead of a percentage.

Codex individual spend can include both `usedPercent` and `remainingPercent`.
Codex windows include a name and `remainingPercent`. Valid window durations and
reset values are included when present. Text prefers an absolute UTC reset time,
then a relative reset.
Codex credit and individual-spend amounts are validated decimal strings; the
command does not infer missing flags or percentages. Unknown plan or reached
enums become the fixed string `unknown`. Additional-limit labels, metered
feature names, and individual-limit `source` are omitted because the service
can return account-specific text. The arbitrary `approx_local_messages` and
`approx_cloud_messages` arrays are not included.

JSON has one document with `schemaVersion`, a UTC `checkedAt`, and `providers`
keyed by the one canonical provider ID. A successful value contains `name`,
`status: "ok"`, and available readings. Optional missing or malformed fields
are omitted. A failure contains only `name`, `status: "error"`, and a fixed
`code`. The same weekly reading with `--json`:

```json
{"schemaVersion":1,"checkedAt":"2026-01-02T03:04:05Z","providers":{"zai":{"name":"Z.AI","status":"ok","windows":[{"name":"weekly","remainingPercent":60}]}}}
```

For DeepSeek, JSON includes `available` when reported and a `balances` array
when at least one currency has a usable total. Each balance has `currency` and
`total`, plus `granted` and `toppedUp` when reported and valid.

Fixed error codes are `no_credential`, `ineligible`, `auth_busy`, `rejected`,
`rate_limited`, `timeout`, `transient`, and `unreadable`. Exit status is 0 for
a usable report, 1 for a provider/report failure, and 2 for invalid arguments.
In JSON mode provider failures still produce one report on stdout and no
failure message on stderr. Text failures use stderr. For example, if the
lookup reaches its deadline or the server returns HTTP 408, the command
prints `psi usage: Z.AI: request timed out` in text mode or reports the code
`timeout` in JSON mode.

The CLI reads local configuration and credentials, makes at most one GET, and
uses a ten-second operation deadline. It does not use a proxy, follow redirects,
retry, refresh or write credentials, start a session, or require a TTY. Codex
requires a current local OAuth entry and never falls back to an API key.
Z.AI uses the normal API-key precedence. Ineligible routes
or authentication-header overrides are refused before credentials are read.

## Enter a prompt

Type a request and press `Enter`. An empty `Enter` retries an unfinished turn (failed, interrupted, or recovered from a crash) and is ignored otherwise. `/b` and `/bump` request another response from the current context, including after a completed or output-limited answer, without adding a prompt.

- `Ctrl+J` inserts a newline. psi has no Shift+Enter detection.
- Bracketed paste inserts up to 256 KiB as one literal edit; pasted newlines
  never submit.
- Positional messages on the command line are sent in order after the terminal
  starts.
- `@file` arguments are rejected. Ask psi to read the file instead; the `read`
  tool is the supported path.

## Follow psi's work

Tool calls appear as they run, followed by their result. Commands and file
changes are not approved one by one; review the transcript and the diff.

- `Esc` cancels the current run, including the wait before an automatic retry.
- `/session` prints the session file, workspace, provider, model, thinking
  level, and usage counters.

## Retry a failed turn or ask for another response

Psi retries a failed response by itself first. A transient provider or network
failure, or a stream that drops before it completes, is retried up to three
times. psi prints the cause and a countdown, and `Esc` cancels the wait. See
[Recovery](recovery.md) for the rules.

When the turn still ends without an answer, psi can retry it without adding
another prompt. Press `Enter` on an empty editor or use
`/b` or `/bump`. Explicit commands can also request another response after a
completed or output-limited answer. A successful bump uses the current
model, thinking level, tools, system prompt, and compaction policy, and keeps
saved answers in the transcript.

Bump is available only while psi is idle, with no run, picker, or compaction
active. It keeps the normal auth, storage, and continuation checks. Empty
`Enter` works only for an unfinished turn; explicit commands bypass that gate
but keep all safety checks. While a shell command is running, psi refuses an
explicit bump and restores it to the draft. Other admission refusals stay
silent and do not queue or restore the command. Once a run starts, failures,
cancellation, partial output, and unsaved output use the normal message
behavior.

Visible partial output from the failed stream stays in the transcript. The
saved failure record is hidden and omitted from ordinary continuation
requests, though existing compaction can summarize visible partial progress.
A crash can hide whether a tool already ran: the retry sends a synthetic
missing-result marker for that call and never re-executes the old tool batch.
A retry can duplicate provider work and billing. Bump is interactive-only; RPC
and the Phi bridge do not expose it.

## Change direction while psi works

The editor stays active during a run:

| What you want | Action |
|---|---|
| Adjust the current task | Type a message and press `Enter` (steering) |
| Add work after this run | Type a message and press `Alt+Enter` (follow-up) |
| Stop the run | Press `Escape` or `Ctrl+C` |

Steering is delivered at the next turn boundary, between model requests.
Follow-ups wait until the whole run ends. Pending text is shown as dim
`Steering: …` and `Follow-up: …` rows. Cancelling returns undelivered text to
the draft. `steeringMode` and `followUpMode` pick `one-at-a-time` (default,
one message per turn) or `all`.

A bare `quit` or `exit` during a run only shows the confirmation. A second bare
keyword releases the terminal first and cancels the run, like `/quit`; any other
submission cancels the confirmation and follows its normal path.

## Change the model or thinking level

- `/model` opens a searchable model picker for providers that already have a
  credential, or `/model [provider/]model` sets a session-local choice. `Ctrl+L`
  opens the same picker.
- `/thinking` opens the supported-level picker, or `/thinking <level>` sets one.
  `Shift+Tab` cycles the levels the selected model supports. `Ctrl+S` in the
  picker saves the highlighted level as the global default.
- `/settings` sets a per-model default under `Default thinking level per model`.
  The current model uses a new default at once; other models use theirs on the
  next switch.
- `/model`, `/thinking`, and `/settings` work during a run. The run is
  not cancelled. Model and thinking changes apply to the next request.
  The interface can switch languages immediately, but the current run keeps
  its original prompt and tool language. `/session`,
  `/hotkeys`, and `/name` also run immediately without cancelling the run.
  Unknown slash text queues like ordinary prompt text: `Enter` for steering
  and `Alt+Enter` for follow-up.
- An explicit CLI, restored, or `/thinking` level applies to that selection.
  A later model change applies `modelThinkingLevels[provider/modelId]` first,
  then `defaultThinkingLevel`, then the carried level. An unadvertised level
  is clamped to the nearest supported level.
- `/reload` re-reads themes, display settings, prompt inputs (including
  context files), skills, and `steeringMode`/`followUpMode`. New queue modes
  apply to the next run. It refreshes the local model catalog, including
  `models.json`, without changing the selected model. If `models.json` is
  malformed or unreadable, psi warns and keeps the previous catalog. It also
  re-reads MCP configuration in the background unless MCP is disabled. The
  `/mcp` server list's Reload configuration row and `/mcp reconnect all` also
  perform a full MCP reload without reloading themes or skills. It
  does not change keybindings or reload built-in tool, shell, or web settings.

Startup selection uses `--provider`, `--model`, and `--thinking`; see
[Command line](cli.md). Model IDs come from the bundled catalog and Pi's local
cache; psi never refreshes it over the network.

## Read or hide reasoning

When the model streams reasoning, psi shows it as an italic block before the
answer. `Ctrl+T` hides the block behind one `Thinking...` label and shows it
again on the next press. The toggle also works during a run and is saved as
`hideThinkingBlock` in the agent `settings.json`, so the choice survives a
restart.

Reasoning stays in the session file, so a resumed or replayed session shows the
same blocks in the same order. A run that ends early keeps the reasoning that
arrived before the interruption.

## Continue or start over

Sessions are saved automatically unless `--no-session` is used.

- `/new` starts a new session and keeps the scrollback.
- `/resume [filter]` opens the workspace session picker.
- `/name [name]` sets or shows the session display name.
- `/clone` copies the current branch into a new session file.
- `/quit` releases the terminal first, then settles and exits.

The native editor also accepts a bare `quit` or `exit` as a confirmation
keyword. Submit either word again to exit; any other submission cancels the
hint. Use `/quit` to exit immediately or when the hint cannot fit. See
[Keyboard](keyboard.md).

After leaving psi, run `psi --continue` from the same folder to resume the most
recent session. See [Sessions](sessions.md).

## Run a shell command

In the editor, `!command` runs a local shell command in the session working
directory. psi trims the whole submission, consumes `!!` before `!`, and trims
the command. Quoting, internal whitespace, and newlines stay verbatim. An empty
`!` or `!!` is ordinary prompt text. `!!! ls` runs the excluded command `! ls`.
The prefix works only in the interactive editor: CLI positional prompts, RPC
prompts, and bridge requests do not parse it.

`!!command` saves the command and output locally but sets
`excludeFromContext`, so they do not enter later ordinary or compaction model
requests. The output is still visible in the terminal. The JSONL session file
is not secret storage.

An admitted command runs once, makes no provider request, and does not need
provider credentials or model-tool allowlists. The command row and output stream
live while the command runs. Settled and replayed output starts with the last 20
logical lines, capped at 20 wrapped rows. `Ctrl+O` expands the retained tail
(up to the last 50 KiB and 2000 lines). `!!` dims the header and body and uses a
plain `!!` cue when color is off. The command row and output stay visible
locally. Esc/Ctrl+C, quit, EOF, suspend, and terminal failure cancel and join the
owned process tree before psi returns. On Windows, each launch owns a
kill-on-close Job Object; quitting psi also stops remaining job members.
Processes outside the job are not covered. See [Limitations](limitations.md).

A running shell may overlap one ordinary model run. A completed result waits
for the model boundary before psi appends it, so a tool exchange never contains
a shell entry. The editor admits one running shell at a time and up to eight
running plus pending shell results. A second running shell, a bridge admission,
an explicit compaction, a model/settings mutation, or `/b`/`/bump` is refused
while the shell work is unsettled; an ordinary prompt and native skills remain
available. A refused submission restores the draft. psi keeps up to the last 50
KiB and 2000 lines of sanitized output without cutting a UTF-8 character. A
capture file is advertised only when it exists.

The command runs with the psi process environment and permissions. It can
modify files before cancellation or a storage error; psi cannot roll it back
and never retries it automatically. If the first durable append fails, psi
reports `UNSAVED`, keeps the committed leaf unchanged, and blocks later
mutations. Shell recall restores normalized `! ` and `!! ` prefixes from saved
entries; malformed imported commands that editor normalization would change are
not recalled.

RPC mode exposes one explicit `bash` command and `abort_bash`. `bash` accepts
`command` (a string, including an empty string) and optional
`excludeFromContext` (a boolean). It streams nonempty sanitized
`bash_execution_update` frames with the request ID, then returns one `response`
with `output`, optional `exitCode`, `cancelled`, `truncated`, and a retained
`fullOutputPath` when truncated. A nonzero exit or cancellation is a normal
outcome. On Windows, if psi cannot determine the shell's exit status, it
stops the job and reports an infrastructure error instead of an exit code.
RPC admits up to eight outstanding shells and allows them to overlap a
model run. A shell that completes during a model run returns its execution
result first; psi appends the entry at the model boundary and reports a deferred
append failure as an `extension_error`. `abort_bash` cancels every active direct
shell without cancelling the model. `abort` remains model-only. Successful
storage settlement before an immediate response is required; infrastructure
and append failures return an error in place of success.

The `bash` tool uses the same shell selection and runs in the workspace. See
[Environment](env.md) for the shell precedence. The optional `powershell` tool
runs on Windows. These tools return up to 49,983 bytes including status and
notices. The tools keep the last 2,000 output lines for line-only truncation.
For byte truncation the preview normally shows both ends, with up to 1,000
output lines at each end. If psi cannot read the start of the capture, the
preview shows only the end. Direct shell commands and `read` keep their
existing limits.

A full-output notice identifies a temporary file with all captured bytes. The
path remains in the session even if system cleanup removes the file. If the
file still exists and `read` is available, use `offset` and `limit` to read the
needed lines without rerunning the command. A line larger than the `read` byte
limit cannot be paged within the line. A capture failure gives no recovery
path.

If the shell exits before the timeout but a background process keeps writing,
the timeout message includes the shell's exit code and elapsed time.

Streamed RPC updates are not a terminal preview. The local capture can hold raw
bytes, unlike Pi's sanitized spill, so psi never displays the capture file
automatically.

## Web access

`web_search` finds pages through SearXNG or Exa. `fetch_content` fetches a URL
or a batch of up to 20. `get_search_content` pages retained text by
`responseId`. Web tools read `web-search.json`; see [Web access](web.md) for
configuration, limits, and the network guard.

## Use MCP tools

MCP servers are configured in `<agentDir>/mcp.json` and, for a trusted
project, `.pi/mcp.json`. psi starts them in the background, so the first
request can proceed before they are ready. Run `/mcp` for the interactive
server list, `/mcp status` for text status, `/mcp add` and `/mcp remove` for
entries, and `/mcp enable|disable <name>` / `/mcp reconnect <name|all>` without
the panel. `enabled:false` in config is a hard off for every project and wins
over a project disable. Project disables are user-local preferences in
`<agentDir>/mcp-disabled.json`, keyed by the exact canonical working directory;
worktrees and child directories are separate. The idle list pauses REPL and
bridge input while open, not background setup. Enabling or disabling writes the
preference before applying it; a bad store reports a fixed warning and is never
overwritten. Another running session sees preference changes on its next
manager creation or restart. Removing a server clears its project preference
best-effort after the config edit; cleanup failure warns without undoing the
removal. Reconnect and full reload can rerun `!command` interpolation for
eligible servers and report `scheduled`, not connected. Untrusted project
edits save without activation and do not grant trust; the presence of
`.pi/mcp.json` is reported without reading its contents, and approval needs a
restart. Safe detail includes only fixed psi-authored messages; URLs, headers,
values, server text, and stderr stay out. Use `/reload` or `/mcp reconnect all`
after manual file edits. Outside the app, `psi mcp` and `psi mcp list` start
eligible servers to check health. They list disabled and untrusted servers
without starting them. `psi mcp add` and `psi mcp remove` edit files without
connecting. `--no-mcp` disables the client for one run. These are user actions,
not model capabilities. See [MCP servers](mcp.md).

For a user HTTP server with `oauth`, use `/mcp login <name>` or
`psi mcp login <name>` when status reports `auth: login-required`. The terminal
provides a masked field for pasting the full redirect URL. `/mcp logout <name>`
and `psi mcp logout <name>` remove the local grant.

## Adjust the terminal

psi is inline in the terminal by default. `--tui-mode regular` and `--mode text`
are accepted for Pi compatibility; fullscreen mode and rich display preferences
are ignored. `--mode rpc` runs the headless JSONL interface described in
[Command line](cli.md). `/hotkeys` lists the shortcuts active in this session.
See [Keyboard](keyboard.md).
