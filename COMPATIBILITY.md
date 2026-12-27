# Compatibility contract (Phase 0 gate)

[简体中文](COMPATIBILITY.zh.md)

Pinned upstream reference:

- Clone URL: `https://github.com/earendil-works/pi.git`
- Revision: `c3cc91632d0a1950fb122605b190233f2aa0006e`
- Package: `packages/coding-agent/` version `1.4.0`
- Session version: `3` (`CURRENT_SESSION_VERSION`)
- Local checkout (ignored): `temp/pi-mono/`

Session compatibility is about entry shapes and projection semantics, not CLI,
configuration, or display parity. The revision above is the final reference for
field shapes and behavior; prose docs lag source.

## Session (v3) — supported

| Record | Read | Write | Notes |
|---|---|---|---|
| `session` header v3 | required | required | `type,id,timestamp,cwd,parentSession?`; refuse v1/v2 writes, refuse future versions |
| `message` (system/user/assistant/toolResult) | required | required | preserve provider replay metadata, unknown content metadata, signatures |
| `thinking_level_change` | required | required | session-local |
| `model_change` | required | required | session-local `{provider, modelId}` |
| `usage` | preserve/read totals | only if required | never invent measured values |
| `compaction` | required | required | `summary, firstKeptEntryId, tokensBefore, details?, usage?, systemMessage?`; keep boundary semantics |
| `branch_summary` | required | not written | contributes context as `branchSummary` |
| `custom` | preserve | `psi.input` provenance only | state only, no context |
| `custom_message` | required | not written | contributes context as `custom`, no extension execution |
| `context_edit` | required | limited | `replacement: {content} \| null`; latest wins; string normalized for assistant/toolResult |
| `label` | preserve | not written (first release writes labels only via explicit command if added) | metadata, not instructions |
| `session_info` | preserve/read | not written (name only if explicit) | metadata |
| historical `bashExecution` | required for supported forms | not written | respect `excludeFromContext` |
| historical extension tool call/result | preserve/read | not executable | completed history only |
| historical images | preserve/read | selected read subset | no terminal image display |
| branch graph | required (read) | append current branch only | no navigation/branch UI |
| v1/v2 sessions | diagnose | no auto-migration | use Pi migration on a copy |
| future version / unsafe unknown context | diagnose | refuse | no lossy continuation |
| deferred/background runtime | preserve | refuse continuation | no provider-job subsystem |

Additional storage rules:

- JSONL: one complete JSON record per line, `\n` terminated.
- Preserve the original file prefix byte-for-byte; never rewrite a whole file to append.
- Detect truncated-tail before append; stop, do not silently concatenate or discard.
- Refuse unsupported versions without replacing the file with an empty session.
- Persisted sessions live at `<session_id>.jsonl` (UUIDv7 for generated IDs). Persisted activation renames a legacy file to its canonical name under both writer locks; collisions and unsupported platforms fail without replacing the target. Read-only and `--no-session` opens never rename. A session opened through a symbolic link keeps its current name. Session IDs that are reserved Windows device names (`CON`, `PRN`, `AUX`, `NUL`, `COM1`-`COM9`, `LPT1`-`LPT9`) are rejected on Windows, because a file named after one resolves to a device; other platforms accept them.
- A rename moves the directory entry only; JSONL record bytes and the UUIDv7 ID format do not change. Directory durability uses the existing directory sync; Windows has no directory-fsync primitive, so only file payloads are synced there.
- Two psi processes must not mutate one session concurrently (advisory lock + generation check).
- Pi does not honor the psi lock; concurrent Pi+psi writes are out of scope (documented).

## Configuration subset

| Area | Supported | Boundary |
|---|---|---|
| `defaultProvider`, `defaultModel` | `anthropic`, `openai-codex`, `minimax`, `opencode-go`, `deepseek`, `zai`, `google`, `xiaomi`, `moonshotai`, `kimi-coding`, `qwen-token-plan`, `openrouter`, `xai`, `groq`, `mistral`, and the providers `models.json` declares | use the model's declared registered API; reject unsupported provider/API pairs |
| `defaultThinkingLevel` | `off,minimal,low,medium,high,xhigh,max` | Anthropic budget/adaptive profiles and Codex effort maps; an unadvertised level is clamped, not refused |
| `modelThinkingLevels` | object keyed by `provider/modelId`, levels `off,minimal,low,medium,high,xhigh,max` | per-model default applied at startup and on a model change; psi writes and clears entries from `/settings` and merges the project file per key; an unadvertised level is clamped |
| `sessionDir` | `PI_CODING_AGENT_SESSION_DIR` env + `--session-dir` + `sessionDir` key | Pi-compatible resolution (see below) |
| `defaultTools` | names listed under `--tools` in `psi --help`, with replacement and `+`/`-` | unknown names rejected |
| `skills` | `skills` path subset; `enableSkillCommands` is parsed but not wired | instructions only, no install/run at discovery |
| `language` | `en` (default) or `zh` (Simplified Chinese); Psi-only | built-in prompt text, skills wrapper, `/settings` UI, app-authored notices, sign-in/sign-out text, CLI help, and embedded documentation; Pi ignores and preserves the key |
| `compaction` | `compaction.enabled,reserveTokens,keepRecentTokens,modelOverrides[provider/model].reserveTokens` | compatible entries, bounded summary; model-specific reserve |
| `shell` | `shellPath`, `shellCommandPrefix` | explicit consent for project-supplied executables; shared by the `bash` tool and interactive `!`/`!!` |
| `network` | idle timeout + bounded retries | one HTTP transport |
| instructions | `AGENTS.override.md`, `AGENTS.md`, fallbacks, `SYSTEM.md`, `APPEND_SYSTEM.md` | documented discovery + consent |
| `models.json` | endpoints, model metadata and overrides for supported providers; provider IDs that models.json declares | public snapshot and Pi cache. No network refresh |
| auth | Provider API keys for built-in and custom providers, with optional keys on eligible endpoints; ChatGPT OAuth and Codex OAuth login, refresh, and best-effort revocation on `/logout`; masked `/login` for 16 built-in API-key providers | no Anthropic or custom-provider login; no credential-command execution |
| startup | `quietStartup` | no dynamic renderer |
| themes | `theme`, `themes`, `terminal.trueColor`, `--use-theme`, repeatable `--theme`, `--no-themes` | Pi theme data and local resource paths; project resources require consent |
| display | `editorPaddingX`, `outputPad`, `softWrap`, `autocompleteMaxVisible`, `markdown.codeBlockIndent` | normalized bounded inline settings |
| terminal | always inline | ignore fullscreen/rich preferences |

Unsupported package/extension declarations never trigger install or code loading.
Unknown harmless UI prefs need no per-key warning.

`/settings` changes the supported subset above in place. Persisted values merge into the user `settings.json`; unknown keys, `$schema`, nested siblings, and top-level key order stay. The Language row stores only `language`; with `--language` active it changes the stored default but not the active prompt. Malformed JSON is refused without writing. Project `.pi/settings.json` is never written and can still override a user value. Auto-compact is session-only. `quietStartup: "header"` loads as on and is written as a boolean only when that row changes. `Ctrl+T` also toggles and persists `hideThinkingBlock`. `language: "zh"` localizes the default preamble, tool snippets and guidelines, fixed rules, docs section, project-context header, and skills wrapper. It also localizes the `/settings` labels, descriptions, prose value labels, and key hint, app-authored terminal notices, command usage errors, the `error:` prefix, and login, logout, OAuth sign-in text, CLI help, and embedded documentation. See [Configuration](docs/config.md) for the localized tool and parameter descriptions. Theme names and config literals stay unchanged. Custom `SYSTEM.md` or `--system-prompt` replacement behavior is unchanged, so custom text never receives the Chinese reply rule. Tools, XML tags, paths, command names, topic names, user files, skill metadata, skill bodies, terminal chrome, replay and offline banners, compaction prompts, and error details from lower layers are not translated.

## MCP tools

psi reads `~/.pi/agent/mcp.json` and, for a trusted project, `.pi/mcp.json`.
It supports stdio and streamable HTTP, Pi tool names and schemas, direct
`codemode` declaration, `direct`/`deferred`/`hidden` exposure, `toolExposure`,
`${NAME}` and whole-value `!command` interpolation in `env`/`headers`. It
supports `psi mcp` and `psi mcp list` health checks and `psi mcp add/remove`
for user and project scopes. The interactive `/mcp` server list supports
project toggles, retry, and scoped removal. `/mcp status` prints text, and the
named enable, disable, and reconnect forms work without the panel. Project
edits do not grant trust. The standalone health check lists untrusted project
servers as `untrusted (not checked)` and never starts them. Config
`enabled:false` is a hard off for every project. A project disable is a
user-local preference in `<agentDir>/mcp-disabled.json`, keyed by exact
canonical working directory and matched case-insensitively on Windows. Both
the interactive app and the standalone health check honor these preferences.
Removal attempts to clear the preference after the config edit. The idle list
pauses REPL and bridge input, not background setup. Safe detail is limited to
fixed psi-authored messages; URLs, headers, environment values, commands, and
server text stay out. `--no-mcp` disables the client for one run.

This is not a full MCP host. Legacy SSE, prompts, resources, resource
subscriptions, sampling, elicitation, roots, tasks, MCP Apps, codemode, and
`tool_search` are absent. OAuth supports dynamic registration and preregistered
clients for user Streamable HTTP entries. Psi can refresh a saved grant and
attempts remote revocation after local logout when an endpoint was saved.
Project `!command` needs the user-only
`mcp.allowProjectCommands` opt-in. Startup never waits for a server. A malformed
file keeps the previous accepted config; an invalid entry is withdrawn. Results
are bounded, and interrupted calls are never replayed. See
[MCP servers](docs/mcp.md).

Unlike Pi's stdio environment behavior, psi passes each MCP server only the
resolved values in its configured `env` setting. The Windows stdio launcher
adds `SYSTEMROOT` if that setting omits it. Whole-value `!command`
interpolation runs in a separate shell with its normal parent environment;
only its output is used as the configured value.

## Native loop and adaptive compaction controls

Psi natively ports the installed `pi-loop-minimal` and `pi-ac` behaviors; it does not load TypeScript extensions. `/loop` and `/loop-stop` control goal/pass/forever runs. `/ac` and `/autocompact` provide adaptive thresholds, predicted-growth compaction, completed-run compaction, and a session-local summary-model choice. See `internal/ac/README.md` for `/ac` defaults and commands. `/ac` settings reset when the session changes and are not written to `settings.json`. `/fast` is psi's own command, not a Pi one: it sets OpenAI Fast mode (`service_tier: priority`) on OpenAI Responses and Codex requests for the session, reports a server-side downgrade, is not written to `settings.json`, and is also exposed over `--mode rpc` (`set_fast_mode`) and the Phi bridge (`psi.fast-mode.v1`).

## Provider



- **Anthropic Messages** uses `ANTHROPIC_API_KEY`; **MiniMax** uses `MINIMAX_API_KEY` and its `/anthropic` base path. Both use the Anthropic Messages stream format. MiniMax thinking controls and OpenCode `allowEmptySignature` follow model metadata.
- **OpenCode Go** uses `OPENCODE_API_KEY`. Each model selects one registered API: Anthropic Messages, OpenAI Chat Completions, Google Generative AI, or generic OpenAI Responses. Its catalog endpoint path is model-specific: `/inference/go/anthropic`, `/inference/go/google/v1beta`, or `/inference/go/openai/v1`. Requests add `x-opencode-session` unless an explicit case-insensitive header overrides it.
- **DeepSeek** uses `DEEPSEEK_API_KEY` with OpenAI Chat Completions. **Z.AI** uses `ZAI_API_KEY` with its coding Completions endpoint. Their reasoning and tool-stream behavior follows supported model metadata.
- **Google Generative AI** uses `GEMINI_API_KEY`, `x-goog-api-key`, and the `:streamGenerateContent?alt=sse` route. Google Vertex and OAuth are not implemented.
- **Kimi For Coding** uses `KIMI_API_KEY` with OpenAI Chat Completions at `https://api.kimi.com/coding/v1`. The bundled catalog carries Pi's effort map and always-thinking behavior. The Kimi OAuth login is not implemented.
- **OpenAI Responses** for OpenCode Go uses `OPENCODE_API_KEY`, bearer authentication, `store:false`, and the generic `/responses` route. It is distinct from **ChatGPT Codex Responses**, which uses the `openai-codex` OAuth entry and `/backend-api/codex/responses`. Codex never falls back to `OPENAI_API_KEY`.
- API-key precedence is provider `auth.json`, configured `models.json` key, then that provider's exact environment variable. A provider that `models.json` declares has no environment variable: it uses its stored key or its configured key. Unsupported stored auth and `!command` credentials fail closed. Malformed JSON, invalid UTF-8, and auth documents larger than 4 MiB also fail closed.
- A custom provider using `openai-completions`, `openai-responses`, or `anthropic-messages` can omit the key; built-in `openai` and `anthropic` can omit it only on an explicit non-default `baseUrl` override. An omitted key sends no generated `Authorization` or `x-api-key` header; explicit `headers` still win, and `authHeader: true` still requires a key. A blank, malformed, or unsupported credential stops selection instead of falling back to a keyless request. This differs from Pi's documented dummy-key setup for local endpoints.
- Interactive `/login [provider]` stores a Pi-compatible escaped API key under the shared auth lease without a provider request. Login excludes Anthropic API keys and custom providers; OpenAI Codex has its own browser or device-code OAuth flow. A first login from an offline session selects and saves the provider default when available. `/logout` lists stored built-in API keys, direct OpenAI OAuth, and Codex OAuth. For OAuth it sends one best-effort revocation request with a separate ten-second limit. Request failure alone does not block local deletion. Environment variables and `models.json` credentials stay unchanged. `/logout` preserves unrelated entries and acquires Pi's resolved-target lease when it differs from the logical lease.
- A provider that `models.json` declares uses the protocol and endpoint it names, with `anthropic-messages`, `openai-completions`, `openai-responses`, `google-generative-ai`, and `mistral-conversations` allowed. The Codex protocol stays unavailable. `authHeader` sends the resolved key as a bearer header. The provider set stays inside the loaded configuration and never changes the built-in registry.
- The model selects the protocol; psi does not infer API from provider name or forward a model through an unrelated adapter. Unknown compatibility fields are refused by the Completions, Responses, Google, and Mistral adapters, and MiniMax and OpenCode Go refuse an Anthropic feature their adapter cannot replay; unsupported API pairs remain unavailable. An `openai-completions` model with `compat.cacheControlFormat: anthropic`, and an `openrouter` model whose id starts with `anthropic/`, sends Anthropic-style prompt-cache markers on the instruction message, the last tool, and the last conversation text part; no cache `ttl` is sent. The public catalog is pinned to the provenance in `internal/config/data/catalog-source.json`; Pi's cache is an offline overlay, and psi does not refresh it from the network.
- A request asks for the smaller of the model's output cap and the room left in its context window, so a model whose output cap equals its context window stays inside it. Every adapter applies the cap.
- An `anthropic-messages` request that uses a beta feature declares it in the `anthropic-beta` header: `fine-grained-tool-streaming-2025-05-14`, `interleaved-thinking-2025-05-14`, `server-side-fallback-2026-07-01`, `mid-conversation-output-config-2026-07-01`, and `thinking-binding-controls-2026-08-01`. A configured `anthropic-beta` header replaces the computed set, and an empty configured value removes the header instead of sending an empty feature list. psi does not declare the features that need native tool changes or message threads, because it does not send those features. An `anthropic-messages` request declares eager tool input streaming on every tool unless the model does not support it, and a budget thinking profile states its display. A model that lists allowed fallback models names them in the request, so the endpoint can fall back to another model when the first one is unavailable.
- A failed request reports the failure kind, the HTTP status, and the reason the server gave. The reason comes from a structured error body, stays on one line, and is bounded in length. The rest of the response body stays private, because a gateway can echo request data into it.
- Adapters translate normalized Pi context and retain supported provider/model identity, usage, reasoning signatures, text IDs/phases, and linked tool IDs in JSONL v3. Bounded retries honor `retry-after` within the configured cap. A stream that has started is not retried, and incomplete calls are never dispatched.
- Accounting separates reported usage, estimated context, and requested versus returned models. Prices remain unknown because psi does not calculate costs. No live provider request has run for PLAN6.

## Terminal

- Inline Pi regular-mode composition: native scrollback, horizontal editor borders, and a compact two-line folder/usage/model/thinking footer. The first row shows the folder, the branch of the enclosing git work tree in parentheses when its `HEAD` file is readable, and the session name; a directory outside a work tree shows no branch. The second row shows the cumulative input and output tokens, the prompt-cache read and write counters, the cache hit rate of the latest assistant message, and the context estimate. When a context estimate and window are known, the footer draws a width-adaptive inline context bar between usage and the model; the track has 4 to 16 cells (6 to 18 with brackets), and is split into three bands (success below 40%, warning from 40% to below 70%, error at 70% or above); consumed cells take the color of the band they fall in, and the compact `percent/window` caption (or `tokens/window` when `contextUsageDisplay` is `tokens`) takes the same band color. Both caption modes omit `~` and spaces around `/`. Usage, brackets, track, caption, and the ` (auto)` marker stay within the left half of the terminal; the bar falls back to the complete textual estimate, which may extend past that midpoint, when it cannot fit. Counters stay first and truncate only at the full wrap-safe width. The branch is read from the `.git/HEAD` file of the nearest enclosing work tree, found by walking up from the working directory, and is refreshed when the footer is rebuilt. A terminal width or height change reflows retained displayed source with a Pi-style main-screen rebuild (`CSI 2J`, home, `CSI 3J`). This can erase earlier shell scrollback and change native selection or scroll position. An equal-size resize notification alone does not rebuild the document or clear native scrollback; it does not cancel an already pending rebuild. No alternate screen, mouse, overlays, image protocol, or transcript viewport.
- Themes use Pi's pinned JSON schema and all 56 semantic tokens, including the dark/light built-ins, variable references, missing-only optional fallbacks, RGB/indexed/default/OKLCH/OKHSL forms, gamut mapping, and 256-color/truecolor output. `theme` selects `system` by default, a built-in, or a discovered resource; `themes` and repeatable `--theme` add local paths, while `--use-theme` selects by name. Theme data and package theme files are never executed, and schema URLs are never fetched. Project theme bodies are read only after project consent.
- Native `/reload` waits for the interrupted worker to settle, reloads local resources, and retries an interrupted prompt once as a new turn. It preserves saved history and does not undo tool effects. An explicit summary can restart before its checkpoint, but a saved checkpoint is not repeated. Bridge reload stays idle-only.
- The adaptive `system` theme uses bounded terminal-color/appearance queries, with background-only and no-reply fallback tiers. Late replies do not enter editor input. `/reload` applies a valid snapshot transactionally; invalid selected-theme reloads retain the last-good theme. `/session` reports selection, source, color mode, and diagnostics. `NO_COLOR` disables generated SGR without removing textual hierarchy.
- User submissions, live assistant streams, and history replay share Pi-style padding and a retained CommonMark plus GFM renderer (headings, emphasis, strict strikethrough, code, lists, task lists, quotes, rules, GFM tables, bare URL autolinks, backslash escapes, and visible link destinations). Table detection follows Pi's marked rules, including the delimiter row without outer pipes and the rejection of a header row whose cell count differs from the delimiter row. Table layout, column sizing, cell wrapping, and the narrow-width source fallback follow Pi's Markdown component, and `internal/terminal/testdata/pi-markdown-parity.json` pins the rendered output of 77 samples against the pinned Pi revision. psi retains the source of each displayed transcript occurrence and reflows it at the current width; active Markdown parsing remains bounded to 64 KiB, with oversized blocks using a sanitized source fallback shared with replay. `outputPad`, `editorPaddingX`, `softWrap`, `autocompleteMaxVisible`, and `markdown.codeBlockIndent` configure the bounded inline layout. With `softWrap` on (the default), committed prose, headings, lists, quotes, raw blocks, and code lines are emitted as complete logical lines and the terminal performs the wrap; copying a finished paragraph therefore does not insert newlines at psi's old wrap points, and a Markdown soft line break becomes a space while hard breaks stay. The live streaming tail, editor, picker, footer, tool row, tables, and the oversized-source fallback stay hard-wrapped. Surface rows use background-color erase (`SGR` background plus `EL`) instead of padding spaces, so a line copy has no added padding whitespace; with `NO_COLOR` or no resolved theme the fill is skipped. `softWrap=false` restores the previous hard-wrapped output while keeping the erase fill. No syntax highlighter, OSC 8 links, LaTeX, or Mermaid. Compact tool status (`read: done`, `bash: failed`) has no args, result bodies, diffs, or expand-details. The active tool row sits above the editor while the call runs and shares the message margin; the settled line replaces it without a duplicate running row, and the replayed tool row uses the same margin.
- No reasoning text by default. Status messages use Pi's dim, replace-in-place behavior; working, retry, and compaction indicators use Pi's labels and default `escape` hint.
- Keyboard (fixed): `Enter` submit, `Ctrl+J` newline, `Ctrl+C` cancels a picker/run (idle clears the draft first), `Ctrl+D`/`/quit` exit, `Ctrl+L` opens model selection, and `Shift+Tab` cycles supported thinking levels. A bare `quit` or `exit` in the native main editor asks for confirmation; a second bare keyword (either spelling) exits like `/quit`, and any other submission cancels. Phrases such as `quit now` stay prompt text; pickers, secret prompts, the bridge, and RPC inputs are unaffected.
- User skill submissions share Pi's skill invocation format: the model receives the exact `<skill name="…" location="…">` block with the References line and a trimmed argument tail. The transcript renders `[skill] name (ctrl+o to expand)` plus the arguments as a separate user row; `Ctrl+O` toggles shell output, skill blocks, and web cards in memory, and never writes settings. Replay handles psi-written and Pi-written sessions; legacy psi preambles keep their invocation rendering and sessions are never migrated. Intentional differences: unknown, unreadable, and oversized skills are refused in the TUI, RPC mode, and the bridge instead of passing through; `Ctrl+O` has no tool-output or mouse target; psi keeps its own Box geometry and custom-message spacing; cancelled or failed skill queues recover as `/skill:name args` rather than expanded text. Drafts have a 256 KiB limit; excess whole messages stay in memory for explicit `/dequeue` until session replacement or exit.
- Slash-command, skill, and existing `/ac`/`/autocompact` argument completion is editor-owned and shows up to five rows by default; `autocompleteMaxVisible` sets the limit from 3 to 20. A whole-token match remains eligible, and the current highlight stays when its item is still a candidate. `Up/Down` navigate active completion/pickers before normal draft/history movement; `Tab` applies completion; `Enter` applies and submits. psi implements only its listed Pi built-ins and embedded extensions; `/help`, `/version`, and `/history` are not slash commands. Unknown slash text is submitted as a prompt, as in Pi, except `/skill:`, which is always a skill invocation and is refused when it cannot be expanded.
- `/model`, `/resume`, and `/thinking` use case-insensitive substring search, stable selection, and at most ten visible inline picker entries. Page keys move by the visible list size. Model, thinking, and completion rows use Pi's `→` pointer and `✓` current marker; session rows keep Pi's `›` pointer. Model rows carry provider badges and only the selected model shows API/context/credential details. Session rows prioritize a name or prompt preview. Each picker uses Pi's component-specific no-match text and shows Pi's `(position/total)` indicator when the bounded window cannot show every filtered item. `--resume` uses the same session-picker presentation. Picker input is not a conversation message or recall entry.
- A picker replaces the editor region, as Pi's `showSelector` does. The picker owns its top border, its `> ` search query, the bounded list, and its closing border; the editor block is not rendered underneath it. Picker activity does not alter transcript content. An actual terminal geometry change rebuilds and reflows the retained main-screen transcript, with the native scrollback effects stated above; an equal-size resize notification alone leaves it unchanged. Picker rows are regenerated for the new width and row budget before a scheduled resize frame. A rebuild can still coincide with an unrelated explicit repaint, such as a theme or thinking-visibility change. Project-resource consent and workspace confirmation use the same region without a search query. The picker key hint stays on one row and shortens on narrow terminals.
- Project trust follows Pi: a folder is asked about only when it holds trust-requiring project resources (`.pi/settings.json`, `.pi/mcp.json`, `.pi/extensions`, `.pi/skills`, `.pi/prompts`, `.pi/themes`, `.pi/SYSTEM.md`, `.pi/APPEND_SYSTEM.md`, or `.agents/skills` in the folder or an ancestor). The user `~/.agents/skills` directory never needs trust. The inline choice offers Pi's options (`Trust`, `Trust parent folder (…)`, `Trust (this session only)`, `Do not trust`, `Do not trust (this session only)`) with `Trust` selected by default. Saved choices are stored in `<agentDir>/trust.json` and the nearest ancestor entry decides, so a folder is asked about once. The global `defaultProjectTrust` setting (`ask`, `always`, `never`) chooses the default; `--allow-project`/`--approve` and `--deny-project`/`--no-approve` remain explicit overrides.
- During an active run, `Enter` queues steering for the next turn and `Alt+Enter` queues follow-up messages until the run ends; both accept `/skill:<name> [args]` and keep invocation provenance. `steeringMode` and `followUpMode` accept Pi's `one-at-a-time` (default) and `all` values; configure them in `settings.json`. `Esc`/`Ctrl+C` cancel and restore queued text as invocations for skills. `/ac`, `/autocompact`, `/compact`, `/loop-stop`, and `/skill:` have busy-run handling. `/model`, `/thinking`, and `/settings` also work during a run. `/session`, `/hotkeys`, and `/name` run immediately without cancelling the run. Request settings apply to the next request. `/quit` releases the terminal first, then the run settles and the process exits. A bare `quit` or `exit` shows the confirmation first; a second keyword follows this same release-and-settle path. Unknown slash text uses the ordinary prompt queues; recognized commands without busy-run handling and a bare `/` return to the draft.
- Offline, interrupted, unsaved, and storage-blocked outcomes use semantic notices. Run settlement carries durable/interrupted/unsaved state; a visible response that fails persistence cannot return the app to a successful idle state.
- Idle `Ctrl+C` clears draft first, second exits (documented); repeated interrupts never create overlapping runs.
- Sanitize untrusted output (ANSI/OSC stripping); respect `NO_COLOR`.
- No Kitty keyboard, no special terminal setup; PTY-tested on xterm-compatible.

### Mid-run command parity

| Change during a run | Native TUI | Phi bridge | RPC |
|---|---|---|---|
| Model or thinking | `/model` and `/thinking`; applies on the next provider request | Model and thinking setters; applies on the next provider request | Idle only |
| Informational commands | `/session`, `/hotkeys`, and `/name` run immediately; no cancellation | Unchanged | Unchanged |
| Unknown `/text` | `Enter` queues steering; `Alt+Enter` queues follow-up | Unchanged | Unchanged |
| `/compact [focus]` | Cancels the active run once, waits for durable settlement, then summarizes; undelivered queued input returns to the draft | `pi.compact.v2` does the same through the endpoint; v1 stays idle-only; the browser button is unchanged | `compact` does the same; its terminal response follows settlement |
| `/quit` | Releases the terminal first, then settles and exits | No quit request | No quit command; use `abort` or stdin EOF |
| Other supported `/settings` options | Display changes are immediate; request settings apply to the next request | No general settings control | No general settings control |

## Platform

- Linux and WSL2 have local runtime and PTY evidence (WSLg is not required; the TUI is text-only).
- Shell for `bash` tool and `!`/`!!`: explicit `shellPath`, then `PSI_SHELL`; on Unix inherited `SHELL`, then `sh` (a deliberate Pi deviation, not Bash-first); on Windows Git Bash discovery only, then `bash.exe` on `PATH`. Bare names use PATH; relative executable paths with separators use the stored session cwd without lexical symlink cleaning. Legacy WSL `System32`/`Sysnative` launchers run command text over stdin. Unix uses process-group cleanup; Windows uses a Job Object when attachment succeeds and attempts best-effort cleanup otherwise.
- Interactive editor `!command` and `!!command` run in the session cwd, save one `bashExecution` entry, and make no provider request. `!!` excludes saved command/output from model context but not from the local JSONL file. Output streams live; collapsed and replayed views keep the last 20 logical lines, `Ctrl+O` expands the retained 50 KiB/2000-line tail, and shell recall restores normalized `! `/`!! ` prefixes. One running editor shell may overlap a model run; completed results append at the model boundary. RPC exposes `bash`/`abort_bash`, up to eight outstanding shells, ID-correlated sanitized updates, and deferred appends. Esc/Ctrl+C and every exit path cancel and join; refused admission restores the draft.
- macOS is a build target. PLAN5 cross-build and app test-binary compilation passed for amd64 and arm64; native runtime acceptance remains open.
- Windows portable and ConPTY evidence is recorded in `docs/ui-acceptance.md`. PLAN5 cross-build and app test-binary compilation passed. Unix-only coverage stays out: process-group cleanup, PTY harness tests, suspend/resume, and mode-bit tests. Windows MCP process-tree cleanup has native default-suite checks and an acceptance-tagged nested-job check; see [MCP servers](docs/mcp.md).

## Explicit exclusions

TypeScript extensions, JS runtime, MCP Apps, codemode, tool search,
subagents, public SDK, RPC server, JSON event mode, print mode, fullscreen mode,
custom widgets, Pi TUI API, session tree/branch/fork/clone UI, HTML export,
sharing, bug uploads, hosted services, update checks, self-update, catalog
refresh, telemetry, browser automation, cloud credential discovery, unregistered
providers, cache warming, background jobs, virtual models, routing, classifier
models, generated media, clipboard, image paste, external editor, prompt
templates, sandbox, per-tool approval, permission-policy language, automatic Git
ops, visual Pi clone.

Reading excluded history (e.g. old extension result) is ordinary history; psi
never loads or reruns the extension.

## Fixture and source rules

- Only synthetic or operator-approved sanitized sessions in tests; fixtures can be inline or under `internal/**/testdata/`.
- No real credentials, private paths, private file contents, or private prompts.
- Regression subprocesses use temporary homes and an allowlisted environment;
  they do not inherit operator secrets, Pi paths, or live-test opt-in flags.
- Preserve upstream license notices for copied/adapted source or fixtures.
- Never mutate `temp/pi-mono/`; never require ignored files at build/runtime.

## Test evidence and remaining boundaries

The offline suite includes a real app subprocess in a PTY against a local HTTP
server. It covers prompt/configuration wiring, stored credentials, skill
submission, session replacement, and cancellation. A synthetic Codex OAuth
workflow checks a complete model/tool/model round trip and encrypted replay.
OAuth refresh, rotation, cancellation, and concurrent access use dummy tokens
and local HTTP servers. A former optional `PSI_PI_SESSION_MODULE` suite exercised
a configured Pi reader and writer across both continuation directions and the
supported provider/API pairs. It was retired with the Node reference harness.
The recorded run used the installed Pi 1.4.0 package adapter, not a verified
build from the pinned source revision.
The tagged MCP acceptance suite drives the delivered binary against synthetic
stdio and streamable HTTP servers; the local Chrome run used the pinned
`chrome-devtools-mcp.13.0` package and an isolated browser profile. Exact executable Pi parity remains
unclaimed. A JSON-shape test alone is not evidence of complete Pi interchange.

See `docs/limitations.md` for explicit size limits, reasoning-protocol limits,
and compaction boundaries. See `docs/ui-acceptance.md` for component, emulator,
actual-app, platform, and human evidence for this UI pass. The pinned source
remains the target, not a claim of compatibility with every newer Pi feature.
- Never test against the only copy of a real session.
