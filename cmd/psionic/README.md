# Psionic

> **Stage: pre-alpha.** Psionic is a work in progress, not a supported
> deployment. It is not hardened enough to run against a real bot token, and
> it is not covered by the security guarantees this README describes. Do not
> point it at a production bot. Run it against a separate Discord application
> with a throwaway token, in a scratch workspace, until the hardening work
> listed at the end of this file is done.

Psionic is a Discord front end for Psi. One process runs one bot and one selected
agent. It reads an existing settings file and workspace in place, and uses
Psi's agent loop, sessions, model catalogue, credentials, compaction, and
skills.

## Build and run

```sh
go install ./cmd/psionic
psionic
```

Running `psionic` with no flag is the normal case. It reads
`~/.config/psionic/config.json5`, or the file named by `PSIONIC_CONFIG`, and
starts the bot. Every flag below is an override for one run.

A minimal configuration file:

```json5
{
  // The Discord channel settings stay where the operator keeps them. Only
  // channels.discord is read from the referenced file.
  discordConfig: "~/.openclaw/openclaw.json",

  // The workspace with the prompt files and the memory.
  agents: { defaults: { workspace: "~/.openclaw/workspace" } },

  // Psi owns the model. This directory holds the service's settings.json, and
  // the shared directory holds the catalogue and the credentials.
  psi: {
    agentDir: "~/.pi/psionic-agent",
    sharedAgentDir: "~/.pi/agent",
  },

  // The transcripts live here.
  stateDir: "~/.local/state/psionic",
}
```

`psionic --check` reads the same file, resolves the bot token, and prints a
privacy-safe summary without configured IDs or values. It does not connect,
register commands, write state, or create a directory. An `exec` token
provider is run during resolution;
use only a trusted command with known side effects.

After successful validation, startup and `--check` warn on stderr about open
DM or guild policy and wildcard access entries, including entries in disabled
scopes. The warnings name the setting and scope without printing IDs, paths,
or secrets. They describe what is configured, not who can actually gain
access. Warnings do not change the `--check` summary on stdout or turn valid
settings into errors. Invalid settings still fail validation.

Flags:

| Flag | Meaning |
| --- | --- |
| `--config PATH` | Settings file to use instead of the discovered one. |
| `--agent ID` | Select one configured agent entry. Required when more than one entry exists. |
| `--workspace DIR` | Override the selected agent's workspace for this process. |
| `--state-dir DIR` | Psionic's private state directory. Overrides the settings file; defaults to `~/.local/state/psionic`. |
| `--agent-dir DIR` | Psi agent directory for `settings.json`. Overrides the settings file; defaults to Psi's normal agent directory. |
| `--shared-agent-dir DIR` | Psi agent directory for `models.json` and `auth.json`. Overrides the settings file; defaults to the agent directory. Use it to keep a service's own `settings.json` while sharing one catalogue and one credential file with the main Psi installation. No file is copied or linked. |
| `--secret-store-db PATH` | Existing SQLite database for `store` token references. Opened read-only; overrides automatic lookup beside the settings file. |
| `--check` | Validate configuration and resolve credentials without connecting to Discord. It can run a configured `exec` provider. |
| `--version` | Print the version. |

## Supported settings

Psionic reads the JSON5 settings file directly. Unknown optional features are
ignored. A known policy it cannot honor blocks startup instead of widening
access.

| Area | Supported |
| --- | --- |
| Agent | `agents.defaults` and one `agents.entries` profile: workspace, identity, and `tools` filters. |
| Model | Psi's `settings.json` selects the model; Psi's catalogue and credentials configure its provider. Model settings in the input file are ignored. |
| Discord | `channels.discord`: token, `dmPolicy`, `allowFrom`, `dm.enabled`, group policy, `contextVisibility`, guild and channel entries, sender and role lists, mention overrides, history limit, text chunk limit, line limit, reply mode, embed suppression, inbound run timeout. |
| Discord group DMs | `channels.discord.dm.groupEnabled` and `channels.discord.dm.groupChannels`, both opt-in; `allowFrom` is the shared trusted-user list. |
| Replies | `messages.visibleReplies` and `messages.groupChat.visibleReplies`, including the older boolean form. |
| Sessions | `session.dmScope`, `session.reset`, `session.resetByType`, and `session.resetByChannel` for Discord. |
| Commands | `commands.ownerAllowFrom` for owner-only controls. |
| Tools | The shared `tools` filters plus `tools.exec` for the bounded shell tool. |
| Locations | `discordConfig` for the Discord block of another file, `psi.agentDir` and `psi.sharedAgentDir` for the Psi directories, and `stateDir` for the transcripts. |
| Presence | `presence.status` (`online`, `dnd`, `idle`, `invisible`) and `presence.activity`, the custom status text shown next to the bot's name. |

`channels.discord.token` accepts a literal or an environment, file, exec, or
store reference. `DISCORD_BOT_TOKEN` is used only when that field is absent; an
invalid explicit reference does not fall back. Environment references enforce
configured provider aliases and allowlists. Whole-value `$NAME` and `${NAME}` shorthand uses the same
checks; embedded `${NAME}` templates use configuration substitution, while
embedded `$NAME` is literal. Provider aliases start with a lowercase letter
and contain up to 64 lowercase letters, digits, `_` or `-`. Environment and
store IDs start with an uppercase letter and contain up to 128 uppercase
letters, digits or `_`.

File references use a `source: "file"` provider, JSON-pointer selection or
`singleValue` mode, and a private unlinked regular file. Reads use the configured
byte bound and timeout; unsupported ACL verification fails closed. Exec
references use a manually configured absolute command, isolated environment,
JSON request/response protocol, bounded output and timeouts. The executable
must pass platform trust checks; timeout or invalid output blocks startup.
Plugin-managed exec providers are not supported. Store references read only a
live team-scoped value from `--secret-store-db` or `PSIONIC_SECRET_STORE_DB`.
Without either, the CLI looks only in a `state/` directory beside the supplied
settings file and uses a database only when exactly one private SQLite file
contains the secret-store table. Reads are read-only. Missing, ambiguous, or
unavailable databases and missing values block startup.

`channels.discord.dmPolicy` applies to 1:1 direct messages. `pairing` keeps
static `allowFrom` entries working, but Psionic does not implement the pairing
workflow; unknown senders stay denied. `allowlist` requires at least one
`allowFrom` entry. `open` requires a `"*"` entry in `allowFrom`. `disabled`
denies 1:1 direct messages. A wildcard `allowFrom: ["*"]` is accepted only with
`dmPolicy: "open"`; startup rejects it under any other policy. An empty ID
entry in `allowFrom` or `commands.ownerAllowFrom` is rejected.
`channels.discord.dm.enabled: false` disables 1:1 direct messages without
affecting group direct messages. Group direct messages have their own
`dm.groupEnabled` and `dm.groupChannels` switches and share `allowFrom` as the
trusted-user list.
`commands.ownerAllowFrom` is the only owner source. `allowFrom` never
bootstraps an owner. Without `commands.ownerAllowFrom`, owner commands,
private memory, and the exec tool are unavailable; `--check` reports this.
Multiple Discord accounts and `$include` are not supported. A
`session.dmScope` of `"main"` is accepted only when 1:1 direct messages are
disabled (`dmPolicy: "disabled"` or `dm.enabled: false`), or the single allowed
direct-message peer is also listed in `commands.ownerAllowFrom`; otherwise
Psionic requires peer isolation.
`discordConfig` names a file whose `channels.discord` block supplies the
Discord settings. It keeps the Discord credentials in one place when another
tool maintains them. Only that block is read: the referenced file's model,
tool, agent, and session settings are ignored, and the two Discord sources
cannot both be present.
`presence` sets what Discord shows next to the bot's name. The status defaults
to `online` and the custom status defaults to `Psionic`; an empty
`presence.activity` hides the custom status.
The settings file is read once at startup; restart after changing it. Workspace
prompt files are read on every turn.

## Discord behavior

The bot needs View Channels, Send Messages, Read Message History, and the
Message Content intent. Enable the intent in the Discord developer portal. The
invite must include the `applications.commands` scope for native commands.

- One bot. Direct messages, guild text channels, and existing threads. Edits
  are not processed. Group direct messages are off by default and handled as
  shared rooms when `channels.discord.dm.groupEnabled` is true; `dm.enabled`
  and `dmPolicy` apply only to 1:1 direct messages.
- While a turn runs, the bot shows Discord's typing indicator in that channel.
  The indicator is renewed every four seconds, stops when the reply is
  delivered, and gives up after three failed requests or fifteen minutes.
  Commands answer immediately and do not show it.
- Guild messages require a mention by default. Guild and channel entries can
  change that.
- When `channels.discord.guilds` is nonempty, a guild must match an entry
  even with `groupPolicy: "open"`. A partial open list no longer grants access
  outside that list. With an empty guild map, `open` permits any guild subject
  to the other checks. Removing the final entry in open mode can broaden access.
- Use numeric guild and channel IDs. An exact guild or channel entry takes
  precedence over `"*"`, even if the exact entry is disabled. An explicit
  wildcard still matches any ID without an exact entry. A permitted guild
  with no channel entries permits all its channels. A nonempty channel map
  denies channels that do not match. Threads match the parent channel, not
  the thread ID.
- Both guild and channel sender rules must pass. At each scope with sender
  restrictions, a matching numeric user ID **or** role ID is enough for that
  scope. An unrestricted scope does not limit senders.
- Both native and text commands must pass destination policy before the
  owner check.
- Bots, webhooks, self-authored messages, and edited messages are ignored.
- Replies use the configured text and line limits and are capped at 16 messages.
  Truncated replies include a notice; the notice can exceed a very small
  configured text limit. Chunking keeps ordinary grapheme clusters intact. A
  cluster may exceed the configured per-message target if it fits Discord's
  2,000-byte cap; pathological clusters and total-reply truncation split only
  at UTF-8 rune boundaries. Code fences are balanced only when the configured
  limits leave room; otherwise the original fence text is kept. Link and role
  pings are suppressed.
- History is read on demand in 100-message pages, up to the configured limit
  (capped at 250 messages). By default (`contextVisibility: "allowlist"`),
  turn history and referenced-message context include only authors allowed by
  the route's sender policy. `allowlist_quote` also keeps an explicitly quoted
  message; `all` keeps the existing raw history (turn history still omits the
  bot's own echo). If an author needs a role to qualify, Psionic checks
  current guild membership with Discord. If that lookup fails, Psionic omits
  the author's messages. If the history read fails, the turn continues without
  that history.
- `message(action="read")` reads only the current conversation, with either a
  bounded recent window or one checked message ID, and applies the same
  history filter (`allowlist_quote` reads with the allowlist rule; `all` keeps
  the existing unfiltered read).
- `message(action="send")` is available only when `visibleReplies` is
  `message_tool`; the final assistant text stays private in that mode.
- Commands: `/new`, `/reset`, `/stop`, `/status`, `/model`, `/compact`. They
  are registered as global Discord application commands at startup and also
  accepted as ordinary messages. They require an owner ID from
  `commands.ownerAllowFrom`; without an explicit owner they are unavailable.
  Set `commands.native` to `false` to skip registration. If Psionic cannot
  verify the destination, it ignores the event rather than applying a fallback
  rule. Policy-denied messages and interactions receive no reply. An admitted
  non-owner slash command receives only the fixed ephemeral reply `Not authorized.`

## Group direct messages

Group direct messages are disabled unless `channels.discord.dm.groupEnabled`
is `true`, and enabling them requires at least one `allowFrom` entry.
`channels.discord.dm.groupChannels` optionally limits them to listed channel
IDs; an empty list allows every enabled group direct message. `dmPolicy` and
`dm.enabled` do not control group direct messages.

Each group direct message is a shared room: it gets its own conversation,
queue, and transcript, separate from the private conversations of its
participants, and it never loads `USER.md` or `MEMORY.md`. Psionic refreshes
the group channel's recipients when it checks admission. The sender and every
recipient other than the connected bot must appear in the shared
`channels.discord.allowFrom` trusted-user list (or match the wildcard when
`dmPolicy` is `open`). If the recipient list is empty or unavailable, Psionic
ignores the event. Mention gating does not apply inside a group direct message.

## Commands

| Command | Effect |
| --- | --- |
| `/new` | Retire the current conversation and start a new session. |
| `/reset` | Same effect as `/new`; the reply differs. |
| `/stop` | Cancel the active turn, including Discord reads and the wait for a model slot. Queued turns stay in the queue. |
| `/status` | Show context usage, the effective model, and any work in progress. |
| `/model` | With no argument, list the models Psi can resolve for the route's provider. With `provider/model`, switch the route to that model. |
| `/compact` | Run Psi's compaction on the current conversation. |

`/model` validates the selection against Psi's catalogue and credentials. It
stores the choice per route in Psionic's own state, so it survives a session
reset and never rewrites Psi's `settings.json`. The list shows at most 20
provider and model IDs and no other values.

`/compact` runs the same compaction Psi uses automatically. It is serialized
with ordinary turns, and it answers with one of four fixed phrases: compacted,
nothing to compact, compaction stopped, or compaction failed. A failed
compaction leaves the transcript unchanged.

`/status` puts estimated context usage first (`~15.5k / 128k tokens (12.1%)`),
then shows the model and turn count. It shows activity and queue depth only
when there is work. A new chat shows the model's window instead of guessing
its usage. The native reply is ephemeral; the text command replies in the
conversation. Both can inspect the saved chat after a restart without starting
or resetting a session. If the next message would start a new chat because of
a scope change or reset policy, the report says so without using the old
history. If the transcript cannot be read, the report shows the window when
known and says the chat history is unavailable. It never shows message text,
Discord or session IDs, or paths.

## Prompt and memory

The prompt loads `AGENTS.md`, `SOUL.md`, `IDENTITY.md`, `TOOLS.md`, `USER.md`,
and `MEMORY.md` in a fixed order. `USER.md` and `MEMORY.md` are loaded only for
an owner direct message. Shared rooms get the shareable files. An optional
`SYSTEM.md` replaces the base preamble, and `APPEND_SYSTEM.md` adds a final
section; both are read on every turn, so edits apply to the next turn.

`memory_search` and `memory_get` index `MEMORY.md`, `USER.md`, and Markdown
files under `memory/`. Matching is case-insensitive and requires every query
term. It is not semantic search and does not read transcripts.

Workspace `skills/*/SKILL.md` files are advertised by name and description when
the route permits `skill`. The tool loads one skill's instructions on demand.
Skill instructions do not grant permissions.

Quoted history, message text, and attachment contents are untrusted data in
the prompt. Turn history and referenced-message context follow
`channels.discord.contextVisibility`; `allowlist_quote` keeps an explicitly
quoted message even when its author is not allowed. The prompt states the
untrusted-data rule and that omitted messages may exist outside the visible
context. The attachment delimiter keeps a file's content separate from the
conversation.

## Tools

The model gets only the tools for the current route: `memory_search` and
`memory_get` for owner direct messages, `message` when the tool profile or
allow lists permit it, and `skill` when workspace skills exist. `tools.profile`,
`allow`, `alsoAllow`, and `deny` filter this implemented set; an unavailable
tool is never added. The `coding` profile excludes `message`, and the
`messaging` profile excludes memory.

There is no write, edit, or general file-read tool. A workspace path is
not a sandbox. Run the bot under an account that cannot read credentials or
other private data it should not expose.

### The exec tool

The shell tool is off unless `tools.exec.enabled` is `true`, and it is
registered only on the owner direct-message route. A shared room never gets
it, whatever its allow lists say.

| Setting | Meaning | Default |
| --- | --- | --- |
| `enabled` | Register the tool. | `false` |
| `passEnv` | Environment variable names to pass to the command, in addition to `PATH`. | none |
| `timeoutMs` | Run limit in milliseconds, clamped to 1,000-300,000. | 60,000 |
| `maxOutputBytes` | Output cap, clamped to 1,024-65,536. | 16,384 |

The command runs through the system shell with the workspace as its working
directory. It runs with this process's own user permissions and **no
sandbox**. Psionic keeps all output up to `maxOutputBytes`. For longer output,
it reserves a quarter of the limit for the end and the rest for the start.
The truncation marker between them does not count toward the limit. A run that
reaches its timeout, or a turn that is stopped with `/stop`, kills the whole
process group; on Windows the shell and its children are killed with
`taskkill`, and a grandchild process can outlive that kill. A nonzero exit
status is reported as text, not as a failed tool call.

## Attachments

An admitted message may carry attachments. Psionic downloads them to memory
from Discord's own CDN only; it accepts no other host and no other scheme.
Nothing is written to the workspace or the state directory, and nothing is
re-uploaded or replayed.

| Kind | Limit | Handling |
| --- | --- | --- |
| Image | 4 MiB each | Becomes an image block when the effective Psi model accepts image input. |
| Text | 256 KiB each | Inlined inside an `<attachment name="...">` delimiter as untrusted data. |
| Other | none | Ignored. |

A turn carries at most three attachments and at most 8 MiB in total. The
attachment name is a display label only: it is never a path and never an
instruction. When nothing in a message is usable, for example an image sent
to a model without image input, the bot answers with a short notice instead
of running the turn.

## State and transcripts

Psionic keeps JSONL transcripts under `<state>/sessions/` and a small bbolt
database at `<state>/state.db`. The state directory defaults to
`~/.local/state/psionic`; the settings file and `--state-dir` override it.
Transcripts start fresh. They are never read from, written to, or discovered by
another Psi or Pi installation. `--state-dir` is rejected if it overlaps the
workspace or a known Psi/Pi session directory. A non-empty state directory must
carry Psionic's marker file; an unrelated directory is refused.

Each direct-message peer, guild channel, or thread has its own conversation,
queue, and active run, subject to `session.dmScope`. A duplicate Discord event
is admitted once inside a 24-hour deduplication window. An interrupted run is
not replayed automatically.

## Model credentials

Psi resolves model metadata and API keys. Put the model in Psi's `models.json`
when the bundled catalogue does not contain it, and provision credentials in
`auth.json` or the provider's environment variable. Psionic reads the same Psi
agent directory. Model and provider settings from the input file are ignored.
OAuth-only provider modes are not supported in this release; configure an API-key endpoint
instead.

The three Psi files do not have to sit in one directory. `--agent-dir` holds
`settings.json`, and `--shared-agent-dir` holds `models.json` and
`auth.json`. A service can therefore keep its own model selection in its own
settings file and still use the main installation's catalogue and credentials,
with no copied and no linked files. `--check` reports when the catalogue comes
from a shared directory.

## Security

The security boundary is who can talk to the bot, not the model's tool list.
Only people admitted by the route policy reach an agent run. At group DM
admission, every recipient other than the connected bot must match the
shared `channels.discord.allowFrom` list. Owner-only controls, private memory, and
the exec tool require an owner from `commands.ownerAllowFrom`; `allowFrom`
never grants ownership.

`channels.discord.contextVisibility` applies to new Discord reads, not to
saved transcripts. After a role or policy change, earlier messages and quotes
can still appear in model requests. To start a fresh session, an owner can
use `/reset` in each affected conversation. This does not erase old transcripts.

Do not publish a bot token in a workspace file or a settings example. Token
settings and JSON-backed sources
pass through immutable Go strings; decoders, the runtime, Discord's SDK, and the
HTTP stack can create copies that cannot be reliably wiped. Exec-provider
arguments and environment values also pass into a child process and OS-owned
copies. Psionic wipes owned file, exec, and store byte buffers where practical,
but does not claim complete process-memory erasure.

The exec tool runs commands with this process's own permissions and no
sandbox. It is opt-in and owner-direct-message only, but a model that can run
commands can read everything that account can read. The attachment reader
accepts only Discord's CDN hosts over https, and the fetched bytes stay in
memory.

## Canary and cutover

Use a separate Discord application and token, a synthetic workspace, a
separate state directory, and a disposable or inexpensive provider before
touching the intended bot. Exercise a direct message, a mention-gated room, an
existing thread, history reading, a prompt edit, reset, explicit delivery,
cancellation, and restart. Also exercise `/model`, `/compact`, an attachment
that the model can read, an attachment it cannot read, and, when the exec tool
is enabled, one bounded command and one command that reaches its timeout.
Never run two processes with the same bot token, and do not change the
incumbent service or its state during the canary.

Cut over by stopping the service that uses the intended token, confirming it
has disconnected, and then starting Psionic with a fresh state directory. Keep
the same application identity and workspace. The first conversation in each
route starts a new transcript; no pending work or old transcript is imported.

## Rollback

Stop Psionic, keep its state directory for diagnosis, and start the service it
replaced. Do not delete or rewrite either service's state. If the cutover
changed command registrations, restore only those known commands.

## Before this is more than pre-alpha

This list is the remaining hardening work. It is deliberately not a
checklist that can be quietly ticked off; each item needs its own change and
its own review.

- **The exec tool needs a sandbox story.** It runs with the bot's own user
  permissions. Either it gains a real isolation boundary, or it is removed
  from the release.
- **The attachment reader is newer than the surface it replaces.** Bounded,
  memory-only, and Discord-CDN-only, but it has never run against a
  production bot.
- **Native Windows and macOS runs.** Only cross-compilation has been
  verified. The repository's CI defines native jobs; they must pass on real
  runners.
- **The shared workspace is an input to review.** `USER.md`, `MEMORY.md`, and
  the quoted history are treated as untrusted data, but those files are
  authored by another process and have not been audited as an attack surface
  for this tool set.
- **The context volume is bounded by policy, not by design.** A large
  configured history limit multiplies the cost, the latency, and the blast
  radius of one turn. It needs an explicit ceiling and a per-turn budget.
- **A live cutover rehearsal on a second Discord application**, with a
  rollback that has actually been executed, before any real token is
  involved.
