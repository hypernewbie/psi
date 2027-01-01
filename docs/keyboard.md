# Keyboard and commands (matches binary)

Fixed map (no Kitty, no Shift+Enter detection; portable newline is Ctrl+J):

- `Enter` submit outside bracketed paste; pasted newlines are literal, never submit. When psi is idle, one empty `Enter` retries an unfinished turn (failed, interrupted, or recovered from a crash). Otherwise the empty submission is ignored silently.
- A bare `quit` or `exit` in the main editor asks for confirmation. The match is the exact whole word, ignoring surrounding whitespace and case; `quit now`, `exit!`, and ordinary sentences remain prompt text. The first keyword shows a one-line hint, does not reach the provider, and does not interrupt or queue anything during a run. Submit a bare keyword again (either spelling) to confirm: idle exits, busy releases the terminal first, cancels the run, and settles before exit, exactly like `/quit`. Any other submission, including empty `Enter`, clears the hint and follows its normal behavior. There is no timeout. If the viewport cannot show the full hint, psi does not arm it; resize the terminal or use `/quit`. This is local main-editor input: pickers, secret prompts, the bridge, and RPC do not use it.
- `/b` and `/bump` request another response from the current context without adding a user message. They work after a completed or output-limited answer as well as after an unfinished turn, and use the current model, thinking level, tools, system prompt, and compaction policy. `/b anything` and `/bump anything` are ordinary prompt text.
- `Ctrl+J` newline (reliable legacy binding)
- `Left/Right` move by grapheme cluster (uniseg)
- `Up/Down` first control an active completion or picker; otherwise they move through visual draft rows
- `Ctrl+P` cycles to the next available model; if the current model is no longer available, it selects the first available model
- `Home/End`, `Ctrl+A`/`Ctrl+E` logical line; `Ctrl+Home`/`Ctrl+End` document
- `Backspace/Delete` one grapheme; `Ctrl+W` previous word; `Ctrl+U`/`Ctrl+K` line
- `/command`, `/skill:name`, and existing `/ac`/`/autocompact` argument completion stays in the editor tail (up to five rows by default; `autocompleteMaxVisible` sets the limit from 3 to 20) with Pi's `→` selection pointer. A whole-token match remains eligible, and the current highlight stays when its item is still a candidate. `Up/Down` select, `Tab` applies, `Enter` applies and submits, `Esc` dismisses
- Search pickers replace the editor region, as Pi's `showSelector` does. The picker owns its border, its `> ` query row, and its bounded list. Search uses case-insensitive substring matching in the editor query; `Up/Down` select, `PageUp/PageDown` move by the visible list size (at most ten), `Enter` applies, `Esc` or `Ctrl+C` cancels and restores the prior draft
- `Ctrl+L` opens the model picker; `Shift+Tab` cycles the selected model's supported thinking levels
- In `/thinking`, `Ctrl+S` saves the highlighted level as the global `defaultThinkingLevel`. `Enter` changes only the current session. The per-model level picker in `/settings` does not use `Ctrl+S`.
- `Ctrl+T` hides or shows reasoning blocks. The toggle works during a run, repaints the transcript, and is saved as `hideThinkingBlock` in the agent `settings.json`
- `Ctrl+O` expands or collapses shell output, skill blocks, and web tool cards, also during a run. It changes only the transcript display: it does not submit a message or call a provider, and it leaves the draft and cursor position intact. The state is not saved; a restart starts collapsed. It affects retained shell output, skill blocks, and the `web_search`, `fetch_content`, and `get_search_content` cards
- Completion and picker search never scan files or call a provider; picker queries are not conversation messages
- `Ctrl+C` cancels a picker; during a run it cancels the run. When idle it clears the draft first and exits only when the draft is empty
- `!command` runs a local shell command in the session cwd; `!!command` also excludes its saved command and output from model context. Enter submits; multiline commands are allowed. Empty prefixes stay ordinary text. Output streams live; collapsed and replayed output keeps the last 20 logical lines and `Ctrl+O` shows the retained tail. Esc/`Ctrl+C` cancels a running shell
- In `/context`, the panel shows composition categories in a table when they fit; narrow terminals stack each category's token count and share below its name. Zero-token categories stay hidden unless they hold useful records (a short recorded prompt, incomplete tool-schema costs, or image-only tool results), and tiny nonzero shares show as `<0.1%`. The panel shows native auto-compaction reserve, threshold, and room when the window is known and auto-compaction is enabled. `Up/Down` select, `Enter` or `Right` opens a category, group, or entry, `Left` or `Backspace` returns to the parent and restores its selection, `PageUp/PageDown` scroll, and `Esc`, `Ctrl+C`, or `Ctrl+D` closes only the panel. Root back and leaf open do nothing; empty tool groups are not choices. Breadcrumbs and hints shorten to fit, labels are sanitized before styling, and `NO_COLOR` removes color. If the active path cannot be read, psi shows a local notice
- A running shell may overlap one ordinary model run. A second running shell, bridge admission, explicit compaction, model/settings mutation, `Ctrl+P`, `Ctrl+L`, `Shift+Tab`, and `/b`/`/bump` are refused while shell work is unsettled. `/quit`, `/session`, `/hotkeys`, `/context`, ordinary prompts, native skills, and display toggles such as `Ctrl+T` remain available
- `Ctrl+D` deletes at cursor when nonempty, exits when empty
- On Unix, `Ctrl+Z` settles cancellation, restores terminal modes, and suspends. `SIGCONT` resumes the draft without transcript replay.
- Bracketed paste: one literal bounded paste (256 KiB), CRLF→LF, no submit/cancel/exec, oversized rejected as whole edit
- Codex login panel: `Esc` cancels and `Ctrl+D` cancels and quits. In browser mode, `Enter` submits an optional masked redirect URL or code. In device-code mode, `Enter` opens the verification page.
- Secret prompt: keys are masked and never enter prompt recall. `Enter` saves, `Esc` or `Ctrl+C` cancels. Paste must fit within 256 KiB and contain no newline. `Ctrl+J` does not submit.
- Draft budget 256 KiB UTF-8, never splits grapheme

Commands (bounded inline completion and searchable editor pickers; no fullscreen):

- `/settings` — change supported live settings, including during a run. Display changes apply immediately. Prompt and tool language changes apply to the next run. Other request settings apply to the next request. Persisted values merge into the user `settings.json`.
- `/trust` — save a [project trust decision](security.md#project-trust) for future sessions. If the folder inherits a denial, `Enter` on the initial selection saves a local denial. `Esc` cancels. Restart psi to apply changes.
- `/login [provider]` — pick a provider; OpenAI opens ChatGPT sign-in, OpenAI Codex offers browser or device-code sign-in, and other supported providers open a masked key prompt. Anthropic API-key login is unavailable in psi
- `/logout` — remove a selected stored built-in API key or OAuth credential; OAuth removal attempts one best-effort revocation request and local deletion continues if it fails; environment variables and `models.json` stay unchanged
- `/model [provider/model]` — open the model picker or set a model directly
- `/thinking [level]` — open the supported-level picker or set a level directly; `Ctrl+S` saves the highlighted level as the global default
- `/name [name]` — show or set the session display name
- `/session` — show session information and statistics
- `/usage [provider]` — show the active or named account. Use Up/Down in Accounts. Press Enter to load a fully visible choice. For a custom inference endpoint, select **Send once** to send the credential directly to the official provider. Press Enter to confirm. Page Up/Page Down scroll the detail. Esc closes the panel.
- `/agents` — list session researchers. Use `/agents on` for one assignment or `/agents on parallel` for up to eight. Use `/agents on files` or `/agents on parallel files` to enable explicit per-assignment `read`, `edit`, or `write` grants; the parent needs `read` and `edit` or `write`. Use `/agents <id>` to inspect a run and its grant, `/agents <id> send <text>` to correct it, or repeat `/agents <id> stop` to confirm cancellation. Omit the ID for `send` or `stop` only when one assignment is active. `/agents off [finish|cancel]` blocks new assignments; leaving file mode keeps accepted writers' grants until they finish or are stopped. File tools are not a workspace sandbox: paths can escape the workspace, edits can disclose content, interrupted writes can leave partial files, and stop does not roll back changes. Assign disjoint paths or serialize changes, and check files before retrying. Completion does not submit a prompt.
- `/context` — show what is using the context window in a read-only, local snapshot panel. Up/Down select, Enter/Right open, Left/Backspace go back, PageUp/PageDown scroll, and Esc, Ctrl+C, or Ctrl+D closes the panel. The command takes no argument; `/context all` remains ordinary prompt text. Close and reopen to refresh the snapshot.
- `/hotkeys` — show keyboard shortcuts
- `/clone` — duplicate the session at the current position
- `/new` — start a session (keeps scrollback, resets recall)
- `/compact [focus]` — cancel an active run once, wait for durable settlement, then create a cancellable compact summary; idle compact uses the same operation
- `/minicompact [focus]` — target a retained tail of half the context with the same operation
- `/dequeue` — restore queued text to the editor, one or more whole messages at a time
- `/b`, `/bump` — request another response without adding a prompt. Available only while idle, outside pickers, runs, and compaction. Explicit commands bypass the unfinished-turn gate but keep storage, auth, and continuation checks. Empty `Enter` retries unfinished turns only. An explicit bump refused during a shell command returns to the draft. Other refusals stay silent; started runs report failures, cancellation, partial output, and unsaved output normally.
- `/resume` — search workspace sessions; same-session selection is a no-op
- `/reload` — reload themes, display settings, prompt inputs, skills, queue modes, and the local model catalog; interrupt an active run first
- `/mcp [status|add|remove|enable|disable|reconnect]` — open the server list and project toggle panel, print text status with `/mcp status`, or manage servers with the named forms
- `/mcp login <name>` and `/mcp logout <name>` — manage OAuth grants for user HTTP servers
- `/quit` — release the terminal first, then settle and exit
- `/ac`, `/autocompact` — control adaptive compaction
- `/loop [items] <prompt with {}>` — work through one task at a time. See [List loops](quickstart.md#list-loops) for the other modes and examples.
- `/loop-stop` — stop the active loop. `Ctrl+X` also aborts its active turn.
- `/fast [on|off|status]` — toggle OpenAI Fast mode for the session (psi's own command): OpenAI Responses and Codex requests ask for the fast tier, about twice the token price; it applies at the next request, also during a run, and the model name reads `gpt-6.3-astra fast` while the active GPT model takes it
- `/skill:name` — name a skill at the start or within a prompt. The original prompt stays first. `Ctrl+O` expands or collapses the instruction rows. See [Skills](skills.md) for reference syntax and warnings

Commands (profile builds only):

- `/heap` — save a heap profile while idle. Garbage collection and disk writes pause the editor. During a run the command returns to the draft. In default builds `/heap` is ordinary input. `/heap argument` is ordinary input in both builds.

`/help`, `/version`, and `/history` are not slash commands. Use `./psi --help` and `./psi --version` for CLI information. An unknown slash command is ordinary prompt text and is sent to the model, as in Pi. An unavailable skill produces a warning and does not block the prompt.

Busy: the editor stays active during a run, like Pi. `Enter` queues steering for the next turn boundary; `Alt+Enter` queues a follow-up until the current run ends. Both paths keep the authored text and capture any skill instructions when the prompt enters the queue. Dim `Steering: …` and `Follow-up: …` rows show pending text, and a dim `↳ /dequeue to edit all queued messages` row names the action that takes them back. During compaction, text and skills keep their order within each queue. The summary uses saved history only. Queued messages wait until compaction finishes. `/dequeue` restores the authored text of queued messages. Queues deliver one at a time in their respective modes. `Esc`/`Ctrl+C` cancel and restore undelivered queued text to the draft, without any loaded skill bodies. `/ac`, `/autocompact`, `/compact`, `/minicompact`, `/dequeue`, `/reload`, `/loop-stop`, and `/skill:` have busy-run handling. `/model`, `/thinking`, and `/settings` work during a run. `/session`, `/hotkeys`, `/name`, `/usage`, and `/context` work without cancelling the run. While the usage or context panel is open, `Esc` closes the panel instead of cancelling the run. Model and thinking changes apply to the next request. The current run keeps its original prompt and tool language. `/quit` releases the terminal first, then the run settles behind it and the process exits. Unknown slash text follows the same `Enter` and `Alt+Enter` queue rules as ordinary prompt text. Recognized commands without busy-run handling and a bare `/` return to the draft. `/b` and `/bump` are discarded during a run, never queued, steered, or restored to the draft; use them after the run settles.

**Paused list:** Psi shows the clarification reason. To resume, submit a nonempty ordinary reply from the idle editor. The reply can include an inline skill reference. Empty `Enter`, `/bump`, prompts that start with a valid skill reference, bridge input, and queued input do not resume the list. If a shell command is active, psi keeps the answer in the editor. After the command finishes, submit the answer again.

If psi rejects your reply before it tries to save it, the reply returns to the editor. If the write fails, check the session before you submit the reply again. Psi cannot tell whether the write succeeded.

When a list pauses, stops, or finishes, psi returns undelivered steering and follow-ups to the editor. If you stop the list during an `/ac compact` summary, psi can save the summary but does not resume the list. Attachments stay available for recovery in Phi. After the last item completes, empty `Enter` does not request another response. An explicit `/bump` still can.

### Reload during a run

`/reload` cancels the worker and waits for it to save the interrupted output. Then psi reloads local resources without changing the selected model. MCP settings refresh in the background.

For an ordinary interrupted prompt, psi can submit the original input once as a new turn. After psi delivers steering or a follow-up, it resumes from saved history instead. For an active list with a saved task, psi retries the current item once from saved history. It does not submit the original task or a saved clarification again. An unsaved clarification returns to the editor for deliberate resubmission.

If `/reload` stops the run after Psi saves a checkpoint but before it continues, Psi does not retry the turn. Psi also does not retry a list that paused, stopped, or completed during settlement. A retry can repeat tool effects. It does not undo them. The Phi bridge still requires an idle pane for reload. See [Compaction](compaction.md#reload-during-compaction) for summary behavior.

**Recover queued text:** The editor holds up to 256 KiB of UTF-8 text per draft. If a batch does not fit, psi keeps the remaining whole messages in order. Make room in the draft, then use `/dequeue` again. Psi never sends that retained text automatically. It keeps the text only until you switch sessions or exit.

A response that fails with a transient error is retried first, with a countdown that `Esc` cancels; the turn then reports `Retry cancelled`. See [Recovery](recovery.md).

A bump keeps visible partial output and saved answers in the transcript. The persisted failure record stays invisible and is omitted from ordinary continuation requests. Existing compaction can still summarize visible partial progress. A failed crash can hide whether a tool already ran; bump sends synthetic missing-tool results in request context and never re-executes the old batch. A retry can bill the provider again.
