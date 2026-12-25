# Native pi-ac port

`internal/ac` is a native Go port of the session-local policy in `hypernewbie/pi-ac` revision `96e92f5fcfe046466366bc5bc2972b813c03b09a`. This Psi-owned port is licensed under the same [MIT + NO CLAUDE License (MITNC-1.0)](../../LICENSE) terms as Psi's root license; see also `internal/ac/LICENSE`.

Psi exposes the controls through `/ac` and the `/autocompact` alias:

- `/ac status` leads with the effective state (enabled, disabled, unavailable, or paused after an error), then reports projected context, targets, growth forecast, compactor model, and last compaction.
- `/ac compact [focus]` cancels an active run and waits for settlement before compacting. After a successful checkpoint it resumes once if the durable task is unfinished, including when a session is reopened idle; a completed tip stays idle. No-work, cancelled, and failed summaries never resume. `/compact`, Bridge, and RPC `compact` remain summary-only.
- `/ac threshold <default|1-100|off>` controls the adaptive target. The default is `min(50% of the model window, 230,000 tokens)`, capped by psi's native threshold and adjusted by the largest of the last five positive turn-growth samples.
- `/ac end-turn <default|off|token-count|percent%>` controls the completed-run threshold. The default is `max(200,000 tokens, 40% of the model window)`.
- `/ac end-turn-delay <minutes>` sets the session timer. The default is ten minutes; zero means immediate.
- `/ac compactor current|clear` uses or clears a session-local summary-model override.
- `/ac enable` and `/ac disable` toggle proactive compaction. A summary failure pauses proactive AC until `/ac enable`, while cancellation does not. Psi's configured native compaction remains independent.

Controls reset when psi opens a different session. They do not change `settings.json`. Context use is the projected value: newest provider-reported usage for the active projection plus trailing messages, matching Pi's `estimateProjectedContextTokens`, with a text-estimate fallback. Full behavioral source and tests are identified in `ac.go` and `ac_test.go`.
