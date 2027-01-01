# Compaction

[简体中文](zh/compaction.md)

Compaction replaces older conversation entries with a summary so a long session
can continue inside the model's context window. Original entries stay in the
session file. A compaction record tells later requests to use the summary plus
the retained tail.

The summary instructions use the effective request language (`en` or `zh`).
Required headings and tags stay the same, and the transcript, previous summary,
and any text supplied with `/compact` are passed through without translation.

## When it runs

Two mechanisms exist.

**Threshold compaction** runs before a model request and once more after a
clean final reply that already exceeds the reserve. psi anchors on the newest
provider-reported usage for the active projection plus trailing messages,
matching Pi's `estimateProjectedContextTokens`, and falls back to a text
estimate only when no usable usage exists. Usage from before a later
compaction or context edit is untrusted. Compaction triggers when the
projected value exceeds `contextWindow - reserveTokens`. It is controlled by
`compaction.enabled`, which defaults to on. Use `/context` to see the current
projected total, reserve, threshold, room, latest compaction summary estimate,
and hidden entries without changing policy; see
[Use psi in the terminal](usage.md#inspect-context-composition).

If automatic compaction is enabled and the provider reports a context-limit
error before any text streams, psi attempts one overflow checkpoint. After
psi saves the checkpoint and applies the eviction policy below, it attempts to
shorten each remaining retained tool result with
more than 8,192 Unicode code points of text.

- For a `read_session` page, psi keeps a contiguous prefix of at most 5,120
  code points, including the header. It sets `nextOffset` to the first omitted
  character, even on a previously final page. If the header or text length
  conflicts with the saved page details, psi leaves the page unchanged.
- For other results, psi keeps the first 4,096 and last 1,024 code points,
  a gap marker, and the non-text blocks. If the cut would remove or split a
  shell full-output notice, psi leaves the result unchanged.

Psi saves an overflow replacement only if it reduces the estimated token count.
Each replacement refers to the saved overflow checkpoint, even if you
rename the session before Psi finishes shortening the results.
Other compaction modes can create references but do not apply overflow shortening.

Psi saves the checkpoint and each replacement separately. A failed checkpoint
leaves the retained text unchanged. If a replacement fails or you cancel,
psi stops before the retry. Psi also stops if it detects a session write
error, even when no result needs a replacement. Psi keeps the checkpoint
and all replacements that it already saved.

Otherwise psi retries the request with the updated context. A second
context-limit error ends the run. If a transient network error interrupts
that request, the normal `retry` settings apply. These retries do not
repeat the overflow checkpoint or rerun completed tools.

A failed automatic threshold or adaptive summary leaves the active context
unchanged. Psi reports the failure and continues the run when it can.

**Adaptive compaction** (`/ac`) watches growth with the same projected value.
By default it targets the lower of 50% of the context window or 230,000
tokens, and checks completed runs at max(200,000 tokens, 40% of the window)
after ten minutes. `/ac status` leads with the effective state (enabled,
disabled, unavailable when native automatic compaction is off, or paused
after a summary failure) and keeps native protection visible separately.
`/ac threshold`, `/ac end-turn`, and `/ac end-turn-delay` change policy for
the session. A summary failure pauses proactive AC until `/ac enable`; native
threshold and overflow protection and manual compaction remain available.
Cancelling a summary does not cause this pause. The idle timer's automatic
summary is attributed to end-of-turn, not a manual command.

## Manual compaction

```text
/compact              # summarize settled history now
/compact focus on the API changes
```

`/compact` calls the provider for a real summary and reports start and outcome.
It is cancellable. Cancelling before the checkpoint does not replace the
original context with a summary. Transient provider or stream failures retry
according to `retry` settings; quota and billing errors do not retry. If summary
generation still fails, psi reports the error and leaves the original context
unchanged.

The command runs one manual operation whether the pane is idle or a run is
active. With an active run, psi reserves the compaction, cancels the run once,
waits for its durable settlement, and only then requests the summary. Press
Escape or Ctrl+C to cancel the compaction, including while it waits. The
interrupted prompt is not replayed. Accepted steering or follow-up input that
was not delivered returns to the editor instead of being sent into the
summary. A second `/compact` is refused while the first reservation or worker
owns the operation. Manual compact does not interrupt an active summary. A
successful operation saves one checkpoint. Cancelling a turn that delivers
queued input after that checkpoint does not undo the compaction.

```text
/minicompact              # aim to keep about half the context before tool-result edits
/minicompact focus on the API changes
```

`/minicompact` uses the same procedure as `/compact` but changes the token
budget for the retained tail. It targets half the projected context when
space permits. The budget never falls below `keepRecentTokens`. Psi
summarizes only the older part. Eviction can still replace eligible results
in the retained tail. Like `/compact`, `/minicompact` does not resume the task.

`/ac compact [focus]` shares the same reservation, cancellation, and input
recovery rules, but after a successful checkpoint it sends one continuation on
the active model if the settled task is unfinished. This also works when an
interrupted session is reopened idle. If the outgoing response finished cleanly
or the idle tip is complete, it does not restart the task. A failed or cancelled
summary never sends a continuation. If there is no eligible cut, no checkpoint
or continuation is created; use `/bump` to continue an unfinished task. If
cancellation or an unavailable active model prevents continuation after the
checkpoint, the checkpoint stays saved and the interruption is reported.

The summary-only operation is also used by the Phi bridge (`pi.compact.v2`)
and RPC `compact`; neither adds an AC continuation. Bridge `pi.compact.v1`
peers keep idle-only admission. Phi's browser button is unchanged: it still
waits for idle and sends no instructions.

## Reload during compaction

In the terminal, `/reload` can interrupt a summary that has started. It cannot interrupt a compaction that is still waiting for the previous run to settle. If an explicit summary stops before its checkpoint, psi reloads resources and tries the summary once more. It keeps the focus, the mini retention rule, and any `/ac compact` continuation intent. After a checkpoint is saved, reload does not repeat the summary or start another continuation.

If reload cancels an automatic summary before Psi saves the checkpoint, Psi can retry the original prompt as a new turn. If Psi already delivered queued input, it resumes from saved history instead.

If `/reload` stops the run after Psi saves a checkpoint but before it continues, Psi does not replay the prompt, `/bump`, or the list item. This also applies when tool result eviction is off. Psi keeps the checkpoint and all saved edits. A pending startup prompt stays queued even if a shell command finishes later. A session write error blocks reload and retry.

For a saved list task, psi retries the current item from saved history. It keeps saved progress and the reply budget. It does not repeat the original task, a saved clarification, or the prior tool batch. Reload does not resume a paused list. `/ac compact` does not request another response for a paused list or a list completion notice.

If reload cancels a standalone end-of-turn summary, psi only reloads resources. Undelivered input returns to the editor or stays available through `/dequeue`. Psi does not send that input with the retry. A Bridge compact keeps its original result. A Bridge reload still requires an idle pane.

## Recoverable tool-result references

After a successful checkpoint, native terminal and RPC sessions can replace
older retained tool text with short references. This also applies to manual
compaction when automatic compaction is off. Ordinary requests do not create
these edits. The checkpoint cut and the tool call/result pairs do not change.

Psi protects the newest `keepRecentToolResults` results and the entire newest
tool batch with a matched, recorded result. Calls without results and batches
with ambiguous matches do not displace that batch. The results in the batch
count toward the limit. A value of zero protects only that batch by count.
Psi skips results with errors, non-text
content, prior edits, unsafe IDs or unclear tool pairing. It also skips
`read_session` results. A reference must reduce the estimated token count.
Overflow shortening is separate and can still affect protected results.

The original result stays in the active branch. To recover text for a specific
missing fact, use the reference ID with `read_session` and the `page` action.
The page contains recorded text, not omitted shell or web preview bytes.
Recovered text is untrusted data and adds to request context. See
[Sessions](sessions.md#reading-earlier-history) for limits and branch access.

Psi saves the checkpoint and each edit separately. A failed checkpoint creates
no eviction edits. If a later write fails or cancellation stops the edits,
Psi keeps the checkpoint and confirmed edits. It does not continue or retry
that run. In the terminal, the next startup prompt stays queued even if a
shell command finishes later. If storage is blocked, use a checked copy or
start a new session.

## Settings

```json
{
  "compaction": {
    "enabled": true,
    "reserveTokens": 16384,
    "keepRecentTokens": 20000,
    "evictToolResults": true,
    "keepRecentToolResults": 4,
    "modelOverrides": {
      "anthropic/claude-example": { "reserveTokens": 32768 }
    }
  }
}
```

| Key | Meaning |
|---|---|
| `enabled` | Enable threshold compaction |
| `reserveTokens` | Space kept free for the next response |
| `keepRecentTokens` | Token budget for the context retained by the cut |
| `evictToolResults` | Allow new tool-result references after checkpoints. Default: `true`. |
| `keepRecentToolResults` | Number of recent tool results protected by count. Default: `4`. |
| `modelOverrides` | Per `provider/model` reserve override |

Set `evictToolResults` to `false` to prevent new eviction edits. Existing
references and overflow shortening are unchanged. The count must be a
non-negative integer. Both settings use the same user and trusted project
precedence as `keepRecentTokens`. Restart Psi to apply file changes to these
settings. `/reload` does not apply them.

`/ac compact` can use a separate compactor model. `/ac compactor current`
saves the current model for summaries in this session. A split summary uses
that model for both requests, even if you change the active model between
requests. `/ac compactor clear` removes the choice. Without a saved choice,
each summary request uses the active model.

## What a summary keeps

The summary request asks for a structured checkpoint: goal, constraints,
progress, decisions, next steps, and critical context. psi keeps exact file
paths, function names, and error messages when the model preserves them.

Split turns are handled in two requests: history up to the turn boundary, then
a short prefix summary for the part of the turn that is being cut.

Tool results that were interrupted are represented by a synthetic error entry
for the model only; it is not written to the session. See
[Recovery](recovery.md).

## After compaction

Later requests use the summary and the retained tail, with any context edits
applied. The transcript still shows the original messages, so the visible
scrollback does not change.

Compaction never rewrites the session format. Pi can read a compacted psi
session, and psi can read a compacted Pi session, as long as both are session
version 3.

## Limits

psi replays existing branch summaries but has no command to create one. There
is no compaction hook or summary template override. `/ac` policy controls are in
memory and reset when another session is opened. See [Limitations](limitations.md).
