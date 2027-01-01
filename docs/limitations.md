# Limitations

## Permanent product boundaries

psi is an inline terminal agent, not a visual Pi clone.
It has no fullscreen mode, widgets, panels, session-tree interface, or Pi TUI API.
It has no extension runtime, codemode, tool search, public SDK, or Pi JSON event mode.
The optional interactive researcher permits one assignment with `/agents on`
or up to eight with `/agents on parallel`. `/agents on files` and
`/agents on parallel files` enable explicit per-assignment `read`, `edit`, or
`write` grants for workers when the parent has those tools. Assignments have no
shell, web, MCP, skills, image reads, nested delegation, persistent history, or
automatic resume. Public RPC does not expose researcher controls.
`--mode worker` is a private transport, not a public API.
Print mode, HTML export, sharing, bug uploads, hosted services, telemetry, and automatic updates are excluded.

The MCP client supports tools over stdio and streamable HTTP only.
It does not run MCP Apps, JavaScript, codemode, `tool_search`, prompts, resources,
resource subscriptions, sampling, elicitation, roots, tasks, OAuth, or
provider-token forwarding. Legacy SSE is rejected. A tool result can contain an
embedded resource, but psi does not fetch its URI.

See [Providers](providers.md) for supported providers and protocols. Unsupported provider/API pairs and compatibility features remain unavailable.

Cloud credential discovery, routing, virtual models, and automatic catalog refresh are excluded. Google Vertex and OAuth, Kimi For Coding OAuth, OpenCode Zen, MiniMax China, and Z.AI China endpoints are not included. The CLI reads one provider. It does not discover other accounts.
Background provider jobs, cache warming, classifier models, and image/audio/video generation are excluded.
Clipboard access, image paste, external editors, prompt templates, and browser automation are excluded.
The `read` tool can read supported image files.
The `read_many` tool reads several files into one bounded text block
and summarizes image files without their payload.

Tools run with the current OS user permissions.
Project consent and workspace paths do not provide a sandbox.
Per-tool approval, a permission-policy language, and automatic Git operations are excluded.
The shell tool intentionally inherits the psi process environment.
Interactive `!command` uses the same environment and permissions. Regression
shell processes instead use an isolated environment.

Interactive shell limits: the editor admits one running shell at a time and up
to eight running plus pending results. A shell that completes during a model
run is appended only at the model boundary. The terminal preview uses bounded
plain-text rows, not Pi's exact bordered component. `!!command` exclusion is a
provider-context boundary, not secret storage: the local JSONL file still
contains the command and output. RPC streams sanitized updates, but the local
capture can hold raw bytes and is never displayed automatically.

The shell resolver differs from Pi on Unix: psi uses inherited `SHELL`, then
`sh`, rather than Bash first. `PSI_SHELL` remains a psi-specific explicit
override. On Windows, psi discovers Git Bash and creates one kill-on-close Job
Object per managed launch at process creation. Closing the job, cancellation,
timeout, output settlement, or psi exiting stops the remaining job members. An
enclosing job must accept nested jobs; if it rejects the launch or a job limit
blocks it, that command fails without an unmanaged fallback. Processes outside
the job, including processes started by an external broker or by a Linux-side
WSL layer, are not covered. Legacy WSL `System32`/`Sysnative` launchers take
the command on stdin instead of `-c`. A slow filesystem, including a network
share, can delay shell lookup or process creation. Cancellation and timeouts
do not interrupt those calls.

## Phi integration

The native Phi bridge uses a local Unix socket for lifecycle, state, and capability requests. Transcript search can return bounded excerpts of visible text to Phi; output is not streamed there. `--mode rpc` is a separate headless JSONL control interface for one session.
Windows panes stay plain because psi has no named-pipe dialer.
phi injects the endpoint and token at spawn; psi clears them before any tool runs.

## Tool execution

Tool calls from one assistant response run concurrently, like Pi's parallel default.
A `read` can overlap a `write`, `edit`, `bash`, or `powershell` call.
If one call depends on another call's result, the model must use separate turns.
`write` and `edit` serialize per file through one shared queue, in registration order; mutations to different files overlap.
A missing path keys by its resolved absolute path, matching Pi.
`read`, `bash`, and `powershell` calls never queue there.
Results settle in assistant-call order behind a barrier the next model request cannot cross.

Two psi deviations from Pi stay explicit:

1. Internal calls (`loop_next`, `loop_pause`, `loop_done`, `loop_approve`, `read_session`, `syncboard`, and the web tools) serialize in call order. List controls settle after all results in the batch. Unrelated built-in calls in the same batch still overlap. A web call can run up to three fetches internally.
2. Terminal success rows commit only after the corresponding result is durable. Pi emits tool completion events when a worker finishes, before result messages join the context.

Cancellation during a batch admits nothing new, joins every started worker, records unstarted calls as `not_started`, and never labels a started call unstarted.
A storage failure stops the batch without rolling back completed mutations, and unsaved results never reach a later request.

These deviations are the only intentional differences from Pi in this area.

Measured profile on the recorded Linux host: a 200-call read batch (4 KiB files) settled all calls in 31 ms with about 10.9 MiB of total allocation.
The six Linux/macOS/Windows amd64/arm64 cross-builds pass. Native test suites were also run on macOS, Linux, and Windows; the measured batch profile above remains Linux-only.

## Authentication

Anthropic, MiniMax, OpenCode Go, DeepSeek, Z.AI, Xiaomi MiMo, Moonshot AI, Kimi For Coding, Qwen Token Plan, OpenRouter, xAI, Groq, Mistral, and Google use provider-specific API keys from `auth.json`, `models.json`, or their exact environment variable. Codex uses the separate ChatGPT OAuth credential created by `/login openai-codex`, with refresh and a Pi-compatible directory lock. Refresh preserves unrelated fields and existing permission bits. It persists credential changes through atomic replacement.

A provider that `models.json` declares uses an API key from `auth.json` or from its own `apiKey` entry. It has no environment variable, and an unsupported stored credential stops the selection.

A custom provider that uses `openai-completions`, `openai-responses`, or `anthropic-messages` can omit the API key; the request then has no generated `Authorization` or `x-api-key` header. Built-in `openai` and `anthropic` can omit it only when `models.json` sets a provider or model `baseUrl` to an explicit non-default endpoint. Explicit `headers` still apply, and `authHeader: true` still requires a key. A blank, malformed, or unsupported credential stops selection. This differs from Pi's documented dummy-key setup for local OpenAI-compatible endpoints. Google Generative AI, Mistral Conversations, and Codex still require credentials.

Interactive `/login` supports OpenAI ChatGPT sign-in, OpenAI Codex browser or device-code sign-in, and 16 built-in API-key providers. Anthropic API-key login is unavailable. `/logout` removes a selected stored built-in API key or OAuth credential. OAuth logout attempts one bounded request to OpenAI's revocation endpoint. Request failure alone does not block local deletion. API keys are removed locally and are not revoked at the provider. `/logout` never removes environment variables or `models.json` credentials. API-key login stores the key without a provider request. See [Providers](providers.md) for the supported login providers.

psi does not support Anthropic OAuth or execute `!command` credentials. OpenAI Codex sign-in is native, but device-code availability depends on the account. An OS-assigned callback port is best-effort because OpenAI can reject its redirect; use 1455/1457 or device code when possible. psi does not substitute a billed OpenAI API key for Codex OAuth. Partial streams do not permit an invisible request replay.

## Documentation topics

`psi --docs` serves the topics that describe psi: `index`, `quickstart`,
`usage`, `cli`, `config`, `web`, `mcp`, `providers`, `sessions`, `compaction`,
`skills`, `security`, `env`, `how-psi-works`, `keyboard`, `limitations`,
`recovery`, and `bridge`.

Pi topics with no psi counterpart are intentionally absent. The other Markdown
files in `docs/` are internal records and are not served by `--docs`.

## Current implementation limits

Sessions use Pi JSONL v3 without an application-level record or whole-file size cutoff.
The live store indexes offsets and small metadata without loading the whole file.
It decodes the selected context on demand and streams history one record at a time.
If a crashed writer left an interrupted interior record, psi keeps the remaining history visible and continues after the recovered gap.
A 512 MiB compacted session stays inside the 3-second and 160 MiB RSS limits on the recorded local profile.
A large active context still requires memory for its decoded payloads.

Explicit byte wipes reduce retained secret copies in application-owned buffers.
They cannot establish complete process-memory erasure. Go runtime and
standard-library copies, provider credential strings, HTTP request/response
state, terminal mask rendering, and other required boundaries can retain data.
Memory is not locked. A hostile local process with process-inspection rights is
outside this boundary.

`auth.json` writes preserve an existing symlink by replacing the resolved
regular-file target under the logical-path lock. `/logout` also holds Pi's
resolved-target lease when it differs, for the whole read, revocation request,
and write. The lease acquisitions share a five-second budget; the revocation
request has a separate ten-second limit. The link and target identity
are rechecked before staging and immediately before replacement. A change
observed by those checks is refused. A retarget after the final check remains a
filesystem race and is not made transactional. Broader filesystem behavior,
including a hostile process that can replace paths at arbitrary times, is
outside this boundary.

Recall retains at most 200 prompts within a 4 MiB text budget.

Persistent continuation resolves symlinks to one canonical writer-lock path.
Hard-linked sessions permit read-only history but require a separate copy for persistent continuation.

The Pi JSONL v3 format retains provider/API/model identity and supported opaque signatures.
Sessions survive branches, context edits, compaction, signed reasoning, images, and state-only `psi.input` provenance.

The editor uses `uniseg` for grapheme segmentation and width, with an explicit keycap-width correction.
Word navigation groups adjacent CJK ideographs without the ICU dictionary segmentation that Pi uses.
Emoji and symbols no longer count as letters.
Session decoders use exact field names, including nested usage fields.
Prompts and bracketed pastes have a 256 KiB UTF-8 budget.
The terminal writer uses differential writes for ordinary same-size updates and bounds writes to 64 KiB. Stream output coalesces at scheduled frames and flushes at response and tool boundaries. Unfinished assistant text and visible reasoning are previews, not scrollback. The preview shows only what fits above the editor. Later text can change its layout.

The active Markdown source is limited to 64 KiB. If a block exceeds that limit before psi can settle it, psi renders the unresolved source as literal text. Markdown formatting resumes only at a verified boundary. The display ledger retains source separately from the model context, so the 64 KiB limit does not truncate the conversation.

A width or height change rebuilds the main-screen document with Pi's `CSI 2J`, home, `CSI 3J` sequence. psi rebuilds settled rows at the current width and replaces the live preview separately. Reflow can change line breaks; it does not finish an open block. An equal-size resize notification alone leaves the document and native scrollback unchanged, but it does not cancel a pending rebuild such as a theme or visibility change. A rebuild can erase earlier shell scrollback and change selection or scroll position.
Committed assistant prose, headings, lists, quotes, raw blocks, and code lines are emitted as complete logical lines and left for the terminal to wrap. This keeps copied paragraphs free of psi-inserted newlines, but the live streaming tail stays hard-wrapped, so copying while a response is still arriving can still include those breaks. Surface rows use background-color erase instead of padding spaces; terminals without BCE show the surface only behind visible text. A two-cell grapheme that does not fit in the last column can leave a one-cell unpainted notch. Tables and the oversized-source fallback stay hard-wrapped at every width.
BCE removes padding characters from psi's output, but it does not control how the terminal copies blank cells. Drag or rectangular selection can still include trailing spaces; trimming depends on the terminal and selection mode. The transcript margin and Markdown indentation also remain literal spaces.
The Markdown renderer follows Pi's marked-based output for CommonMark, GFM tables, task lists, strict strikethrough, bare URL autolinks, and backslash escapes.
It does not implement Pi's LaTeX, Mermaid, terminal-image, or OSC 8 hyperlink rendering, and it does not reproduce marked's tokenizer quirk that leaves stray `~~` markers in inputs such as `~~a ~~ and ~~b~~`.
psi keeps its own left message margin, so code blocks, quotes, and tables sit one cell right of Pi's default `outputPad` margin.
Two known differences remain. Pi keeps the source indentation of a lazy list continuation line, while psi renders the line without that space, and psi never lets a table exceed the terminal width, while Pi can overflow a table by one cell when a column is empty and the table exactly fills the line.

Linux, WSL2, and SSH sessions still require the complete platform matrix.

History hides reasoning, tool arguments, tool results, diffs, and image payloads.
Tool outcomes use explicit result flags and cancellation metadata, not guesses from output text.
An interrupted call stays unresolved in the saved transcript; API replay adds Pi's synthetic error result without saving it or rerunning the tool.

The agent reconciles authoritative final text and saves visible interrupted text.
It rejects contradictory finals and does not execute their tools.
Cancellation records known unstarted calls without executing them.
A storage failure blocks further writes until the operator opens another checked session or creates a new session.

During a run, the editor stays active and `Enter` queues a steering message, as in Pi.
`Alt+Enter` queues follow-up messages until the run ends. `steeringMode` and `followUpMode`
select `one-at-a-time` (Pi's default, one message per turn) or `all`; the
`/settings` picker does not list these values, so edit `settings.json` instead.
`/ac`, `/autocompact`, `/fast`, `/compact`, `/minicompact`, `/dequeue`, `/reload`, `/loop-stop`, and `/skill:<name>` have busy-run handling.
`/model`, `/thinking`, and `/settings` work during a run. Request settings apply to the next request.
`/session`, `/hotkeys`, and `/name` run immediately without cancelling the run.
`/quit` releases the terminal first, then the run settles behind it and the process exits.
Bare `quit` and `exit` are local main-editor keywords: the first shows a confirmation without interrupting the run, and a second one follows the busy `/quit` path. Phrases such as `quit now` remain prompt text. Pickers, secret prompts, the bridge, and RPC are unaffected.
Unknown slash text queues as ordinary prompt text. Recognized commands without
busy-run handling and a bare `/` return to the draft.

During an interactive run, `/reload` waits for cancellation and session writes before it reloads resources. An interrupted ordinary prompt can restart once as a new turn. An interrupted bump, saved list task, or turn that received queued input resumes without another user record. If `/reload` interrupts tool result edits after a checkpoint, Psi does not retry the turn. A second abort cancels the pending restart. A write failure blocks reload and retry. Reload cannot interrupt an active shell command or a compaction that has not started.

List loops share the conversation and can repeat tool effects. If a response mixes a list control with other tools, those tools can run before psi pauses the list. A pause or reload does not undo their effects. The ten-reply limit does not bound the number of tool calls. Psi ignores invalid saved list progress and does not restore an earlier item from it.

The editor limit is 256 KiB per draft. Undelivered text that does not fit stays in memory for repeated `/dequeue`. Psi keeps whole messages in order, does not send them automatically, and discards them at session replacement or exit.

Phi can also change the model or thinking level during a run. Bridge reload
still requires an idle pane. A `pi.compact.v2` bridge peer can compact an active
run or queued input; a v1 peer keeps the idle-only rule. RPC model and thinking
changes still require an idle session; RPC `compact` can interrupt an active
run.
An unknown, unreadable, or oversized skill reference in a prompt warns and
skips that skill, not the prompt. The structured Phi skill action still
refuses unavailable skills. Skill snapshots count toward model context and
do not guarantee provider cache hits. See [Skills](skills.md).

Context-limit recovery permits at most one compaction and retry before visible partial output.

An automatic retry omits each failed response from the model context. A reloaded
transcript marks every omission with
`[session] Context edited (model context updated, transcript preserved).`.
Pi shows the failed response with its error instead and prints no marker.
Pi also labels a retried response that the user cancels
`Aborted after N retry attempt(s)`; psi reports only
`Retry failed after n attempts: Retry cancelled`. The Phi bridge shows a retry
as a busy run and has no retry indicator.

Providers can omit optional fields or reject a local credential. MiniMax uses the global M Plan endpoint only. Kimi For Coding requires the `usages` ratio format. A custom inference endpoint requires consent for each manual lookup. Consent does not enable footer polling.

On `anthropic-messages`, ordinary chat can include [prompt-cache markers](providers.md#prompt-cache-markers).
Compaction summaries omit explicit markers but still use a system array.
An endpoint can reject the system array or the markers, or ignore the markers.
psi does not resend the request without markers. Cache hits and input charges
depend on the endpoint. The markers do not guarantee savings.

The Anthropic thinking budget table is psi's own ladder. It uses the same budgets as Pi for the `minimal` and `low` levels, half of Pi's budgets for `medium` and `high`, and two further budgets for the `xhigh` and `max` levels, which Pi clamps to `high`. Every catalog model that uses a budget leaves room for the largest budget in the ladder.
