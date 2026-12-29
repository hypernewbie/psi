# Phi bridge

[简体中文](zh/bridge.md)

psi speaks Phi's integration protocol natively when Phi provisions the pane.
No extension is loaded and no extra process runs.

## Activation

Phi sets these variables when it spawns psi:

| variable | meaning |
| --- | --- |
| `PHI_PI_BRIDGE_ENDPOINT` | `unix:<absolute socket path>` |
| `PHI_PI_BRIDGE_PANE_ID` | pane identity, sent in metadata |
| `PHI_PI_BRIDGE_PROCESS_ID` | process identity, sent in metadata |
| `PHI_PI_BRIDGE_TOKEN` | per-process token, sent in metadata only |
| `PHI_PI_ATTACHMENT_ROOT` | absolute handoff directory for staged attachments |

psi reads them once, clears all five from the process environment, and starts
the client after the first runtime generation. Absent or partial environment
means a plain pane: no client, no goroutine, and no output.

The endpoint must start with `unix:/`. Anything else is refused, so a stray
value cannot send the token off-host.

A handoff root is used only when it is an absolute, UTF-8 directory that is not
a symlink and still names the directory psi opened. An unusable root is not a
provisioning error: the bridge runs with one capability fewer.

## Capabilities

Fourteen capabilities are advertised when the handoff root opens safely;
thirteen otherwise.

- `pi.lifecycle.v1`: run start and settle edges plus a bounded 64-record
  journal that reconnects replay.
- `pi.state.v2`: state snapshots (session, leaf, model, thinking, optional
  context telemetry, optional compact readiness) and replies to
  `StateRequest`.
- `pi.models.v1`: list the live session's selectable models (usable-credential
  only, like `/model`; an eligible keyless endpoint counts as usable) and switch
  the live model.
- `pi.thinking.v1`: list the live model's advertised thinking levels and
  switch. A switch accepts any of `off`, `minimal`, `low`, `medium`, `high`,
  `xhigh`, and `max`; the provider clamps a level the model does not advertise
  and the session records the resulting level. A level the model cannot
  apply is refused.
- `pi.history.v1`: read editor recall, newest first.
- `pi.context.v1`: token/window/percent telemetry, present only when known.
- `pi.skills.v1`: list session skills and dispatch one through a structured
  request. An active run queues the expanded Pi block with invocation
  provenance. The transcript shows it collapsed. Unknown names and unreadable
  files are refused. Text prompts use separate [skill reference rules](skills.md).
- `pi.transcript-search.v2`: bounded visible-text search of the active
  branch, paginated by anchor and index.
- `pi.compact.v1`: readiness reporting and one admitted native compaction
  per request id.
- `pi.compact.v2`: manual compaction with optional summary instructions and
  an active-run or queued-input admission fence.
- `pi.reload.v1`: reload instructions, skills, and theme/display resources
  through the native reload path, with session and context checks.
- `pi.syncboard.v1`: coordinator requests through the negotiated bridge
  capability; the tool is available only while that capability is connected.
- `pi.attachments.v3`: verified image and file references, advertised only
  with a usable handoff root.
- `psi.fast-mode.v1`: psi-only session-local OpenAI Fast mode toggle
  (`SetFastModeRequest`/`SetFastModeAck`), `service_tier` + `service_tier_applies`
  in `StateSnapshot`, and `FastModeDowngraded` warnings only for standard-tier
  fallback on direct OpenAI Responses. Codex can report `default` even for Fast
  replies. The toggle works during an active run without a session mutation or
  model check and takes effect on the next provider request.

**Model and thinking changes.** Phi can change either setting while the pane
is idle or a run is active. Psi records the selection before acknowledging
it. If changing the model also changes the effective thinking level, Psi
records that level too. The next provider request uses the new selection.
An in-flight request and its transport retries keep their original settings.
This does not cancel the run or clear queued input. Psi prepares one bridge
request at a time. If another request is being prepared, a picker is open,
or the run is cancelling, Psi refuses the change rather than queueing it.
A stale candidate or a failed session write does not change the live selection.

Phi keeps its own fallbacks for the capabilities a pane does not advertise.
`pi.reload.v1` and `pi.syncboard.v1` are existing capabilities that predate
attachments; they are listed here for completeness, not as attachment
features.

## Native compaction

`pi.compact.v1` keeps the original admission rule: Phi sends a compact only
when the published snapshot is idle, has no queued input, has no active
compaction, and has no unresolved bridge work. `pi.compact.v2` is negotiated
separately. On v2, psi also accepts a compact during an active conversation or
with queued input, fenced by the logical run id captured from the same state
snapshot. Missing run readiness, a different run id, stale session/leaf/model
identity, active compaction, preparation, or another unresolved mutation is
refused before any cancellation. A v1 peer keeps the idle path and is never
sent instructions.

`custom_instructions` is optional, at most 4096 UTF-8 bytes, and empty means
no instructions. Nonempty instructions require v2 and are rejected before
dispatch on v1. On acceptance, psi reserves one manual compaction, cancels the
active run once, waits for durable settlement, and starts one summary from the
settled context. It does not replay the interrupted prompt. Accepted but
undelivered steering or follow-up input returns to the editor. A second
`/compact` or bridge request is refused without disturbing the first. The
operation ends with one terminal `completed`, `failed`, or `cancelled`; a lost
receipt is unknown and is never resent. `completed` means Psi saved the
checkpoint. If a later tool-result edit stops or fails, Psi reports it in the
terminal and preserves confirmed writes. The bridge does not send a second
result.

The Phi browser button is unchanged: it still holds its press until the pane
reports idle and sends no instructions. The v2 path is for callers of the
existing endpoint.

## Attachments

An attachment prompt carries 1-8 references. Each reference names one basename
(`[A-Za-z0-9._-]+`, at most 128 bytes), a declared size, a MIME type, a kind,
and a lowercase SHA-256. Limits: 25 MiB per file, 50 MiB per prompt, 64 KiB of
prompt text, and 50 MiB of decoded image bytes across preparation, the running
loop's queue, an admitted prompt that has not started yet, and recovered input.

Images must be `.png` or `.jpg` with a matching `image/png` or
`image/jpeg` and a matching signature, and the live model must accept image
input. Ordinary files must declare `application/octet-stream`; psi verifies
their bytes and then keeps only a JSON-quoted absolute path text block for the
read tool. Bytes that match a PNG, JPEG, GIF, WebP, BMP, HEIC/HEIF, AVIF, or
SVG signature are refused as files.

Readiness (`attachmentReadiness`) is published only with a usable root. It
reports idle, pending messages, active compaction, bridge work, and optional
image availability. Image availability is present only when the live model is
known.

Psi scans only the attachment prompt text for [skill references](skills.md).
It does not scan generated file labels or image blocks. A valid leading
`/skill:name` is prompt text, not a command. Other leading slash and bang
commands are refused. Missing or unreadable skills warn in the host transcript
and do not change the acknowledgment or the verified attachments.

**Acknowledgments.** `REFUSED` is sent only before dispatch, with one of Phi's
fixed reasons (`unavailable`, `stale`, `busy`, `queued`, `compaction-active`,
`pending`, `command`, `unsupported-image`, `unsupported-model`, `missing-item`,
`invalid-item`, `limit`, `storage`, `error`). `DISPATCHED` reports admission,
not model receipt: an idle prompt started a run, and a prompt sent during a
running turn entered the steering queue. A lost receipt is not success; psi
never resends a prompt and never answers one request twice. If psi itself
cannot enqueue an acknowledgment (a dead stream, a full outbox), the prompt
already admitted stays admitted; Phi learns that as `UNKNOWN`, not as a
refusal that would replay it.

**Delivery and recovery.** Prepared content enters the session as text and
image blocks, so a steered image reaches the next provider request. If a run
fails, is cancelled, or exits before the prompt became durable, psi keeps the
verified content in a recovery batch, sends no further ack, and never replays
it automatically. The batch blocks new attachment prompts with `queued` and is
discarded when the session is replaced. Session replacement, shutdown, or
process exit can lose undelivered content; Phi's saved copy is the durable
fallback.

**Privacy.** Image bytes never appear on the bridge stream. The root path is
never published in hello, snapshots, acknowledgments, telemetry, or errors.
Only the ordinary-file content block carries the checked absolute path.

**Guarantees.** Identity, session, leaf, model, root, and readiness are checked
at admission and again before dispatch. A change that happens after dispatch
is outside that preparation-time guarantee. Attachments are unavailable on
Windows.

## Failure behavior

The bridge is silent: errors never reach the TUI.

- Transient failures (unavailable, resource exhausted, internal, unknown)
  retry from 250 ms to 5 s with up to 20% upward jitter. `Close` interrupts a
  wait immediately.
- Terminal failures (unauthenticated, permission denied, failed precondition,
  cancelled, deadline exceeded) stop the client for the rest of the process.
- A missing `Accepted` within 4 s counts as transient. Phi's own hello
  deadline is 5 s, and its exceeded status is terminal, so the local timer
  fires first and keeps the retry.
- A stream that ends during the write reports the end of the stream, and the
  status that ended it comes from the next read. The client uses that status,
  so a rejection that arrives during the handshake stops the client instead
  of looking like a transient failure.
- A stream write blocked past 5 s is a local transport fault, not Phi's
  verdict: the stream is dropped and reconnected.
- Capability requests are forwarded to the host loop; a full request queue
  answers unavailable instead of blocking the stream. Replies queue in a
  bounded outbox so a Phi that stops reading cannot stall the host.
- Attachment preparation has a 10 s budget. Phi waits up to 20 s for the ack.
  A preparation that misses the budget refuses `unavailable` once and keeps the
  slot until its worker returns; the late result is discarded without another
  answer.
- Reconnects reuse the runtime id and resend the retained journal, so Phi
  merges a gap once and ignores duplicate sequences. Requests and replies
  from a lost stream are never replayed.
- A new runtime generation (new session, replay, or clone) rotates the runtime
  id, resets the journal, and rebinds the stream.

## Disabling

Unset the variables above before launching psi, or set Phi's
`pi_bridge_no_inject` option so Phi does not provision the pane. A pane is
managed only when both sides support it; otherwise it stays plain.

`pi_bridge_no_inject` controls Phi's own injection. It does not disable psi's
native bridge: a pane that inherits the five variables still connects. Clear
the variables to opt out of the native bridge.

## Limits

- Windows panes stay plain: Phi uses a named pipe and psi has no pipe dialer.
- Only the capabilities above exist. Attachments remain a Phi fallback.
- psi output is not streamed to Phi. The pane renders its own PTY.

## Contract

The wire contract, bounds, and status mappings live in Phi at
`bonus/pi-phi/PROTOCOL.md`, pinned at revision `617fe132b6749b23e832b94cf06953f6d6667c5c`. The bindings under
`internal/pibridge/pb` are generated from `internal/pibridge/proto/bridge.proto`
and must be regenerated from that same Phi revision. Run `go tool dev gen` after
copying the contract, and commit the regenerated bindings with the stamp in
`internal/pibridge/proto/bridge.stamp`. The `build`, `run`, and `install`
commands regenerate them first when the contract or a binding no longer matches
that stamp. `go tool dev check` compares the stamp without running `protoc` or
changing the bindings.

To reproduce the committed bindings, put `protoc` 36.2, `protoc-gen-go`
v1.36.12, and `protoc-gen-go-grpc` v1.6.2 on `PATH`. The generator runs locally
and does not download tools. It stages the standalone schema and requires two
nonempty, regular output files. The bindings and stamp in the checkout must
be regular files or missing. The generator checks all three destinations before
replacing any file. It replaces the stamp last. The replacements are not one
atomic operation. If a replacement fails, correct the file error and run
`go tool dev gen` again.

Run `go tool dev gen --verify` to check that the compiler reproduces the
bindings. Unlike the stamp check, this command runs the generator even when
the stamp matches. It needs write access to `internal/pibridge` for temporary
files but never replaces the bindings or stamp. A tool error, a missing file,
or a byte difference in either binding or the stamp causes a nonzero exit.

Linux CI downloads the compiler, checks the archive's SHA-256 digest and
installs both plugins at the versions listed above. It can retry the compiler
download up to three times. A digest mismatch stops the step immediately.
CI runs `gen --verify` and checks for tracked changes in the binding and
contract directories.
