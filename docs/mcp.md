# MCP servers

[简体中文](zh/mcp.md)

psi can use tools from Model Context Protocol (MCP) servers over stdio or
streamable HTTP. This is a tool-call client, not a full MCP host. It does not
run MCP Apps, JavaScript, codemode, prompts, resources, sampling, elicitation,
roots, or tasks. OAuth is available for user-configured Streamable HTTP servers.

## Configure servers

psi reads two files:

- `<agentDir>/mcp.json` for user servers. `agentDir` is normally
  `~/.pi/agent`.
- `<sessionCwd>/.pi/mcp.json` for project servers. psi uses this file for execution
  only when the project is trusted. The standalone `psi mcp list` command can
  read it for display without trust.
  If startup skipped the trust prompt because there were no protected
  resources, `/reload` does not activate new project
  MCP entries. Approve the project and restart psi to use them.
  A reload or manual reconnect checks that the approved project folder still
  resolves to the same directory. A replacement does not inherit this run's
  approval.

Project edits can save entries while a project is untrusted, but they do not
activate those entries or grant trust. The existing project trust policy
controls whether project servers can run.

Both files use the same `mcpServers` shape:

```json
{
  "mcpServers": {
    "chrome-devtools": {
      "command": "npx",
      "args": ["-y", "chrome-devtools-mcp@1.13.0"],
      "env": {"CI": "1"},
      "timeout": 120,
      "exposure": "hidden",
      "toolExposure": {
        "navigate_page": "direct",
        "take_snapshot": "direct",
        "take_screenshot": "direct"
      }
    }
  }
}
```

Root rules:

- The root must be a JSON object.
- An absent `mcpServers` means no servers. A present `mcpServers` must be a
  non-null object.
- Duplicate root keys or duplicate server names reject the whole file.
- A duplicate key inside one entry rejects only that entry.
- Missing files mean no servers. psi reads at most 1 MiB per file and accepts
  a UTF-8 BOM.

Entry rules:

- `command` selects stdio. `args`, `cwd`, and `env` apply to stdio.
- `url` selects streamable HTTP. `headers` apply to HTTP.
- `type` is optional. Use `stdio`, `http`, or `streamable-http` and match the
  selected connection fields. `sse` is not supported.
- `enabled` defaults to `true`. A disabled entry stays visible in `/mcp` but
  psi never interpolates or starts it. Config `enabled:false` is a hard off for
  every project and takes precedence over a project disable preference.
- `timeout` is a positive number of seconds per request. The default is 60.
  Numeric progress from the server resets the idle timeout. A hard limit of
  ten times `timeout` always applies.
- `exposure` defaults to `codemode` and accepts `direct`, `codemode`,
  `deferred`, or `hidden`. In this MVP, `codemode` tools are declared directly.
  `deferred` and `hidden` are never declared or executable.
- `toolExposure` maps raw tool names to exposure values. An exact name wins.
  Otherwise the first matching wildcard in JSON order wins. Only `*` is
  special.
- Server names must match `^[A-Za-z0-9_-]+$`. Names that differ only in `-` and
  `_` share a tool namespace; the later conflicting name is rejected.
- `oauth` enables OAuth for a user HTTP server. An empty object selects
  dynamic registration.
  A project entry cannot set `oauth`. Do not combine `oauth` with an
  `Authorization` header. `auth` and legacy SSE are unsupported.
  `autoEnableCodemode` is accepted for compatibility but ignored.

Project override rules:

- A full project entry replaces the user entry with the same name. It does not
  merge credentials.
- A partial project entry without `command`, `url`, or `type` may set only
  `enabled`, `exposure`, and `toolExposure`. Other fields reject that override.
  A partial override cannot enable a user entry with `enabled:false`.

## OAuth for user HTTP servers

Use the standalone CLI to add a server, sign in, or remove a grant:

```sh
psi mcp add --scope user --transport http --oauth demo https://example.test/mcp
psi mcp login demo
psi mcp list
psi mcp logout demo
```

`--oauth` writes `"oauth": {}` to `<agentDir>/mcp.json` and selects dynamic
client registration. For a preregistered client, set `clientId` in `oauth`.
A public MCP URL must use HTTPS. A loopback MCP server can use HTTP with
loopback OAuth endpoints.

OAuth fields:

- `clientId` selects a preregistered client. `clientSecret` requires `clientId`
  and accepts `${NAME}` or a whole-value `!command`. The secret must be
  nonempty, at most 8192 bytes, and free of NUL, CR, and LF before and
  after interpolation. Omit `clientSecret` for a public client. Psi sends
  its client ID in the token request form without a password.
- `issuer` pins the authorization-server issuer. A preregistered client
  defaults the pin to the resource origin. For an issuer with a different
  origin or a path, set its exact URL without a query or fragment. Psi
  checks the pin before it requests metadata from the issuer.
- Omit `scopes` to use discovery and request `offline_access` when advertised.
  Dynamic registration requests refresh support only if the server advertises
  the `refresh_token` grant type. An explicit scope list suppresses automatic
  additions. Set `scopes: []` to request no scope.
- `redirectHost` is `127.0.0.1` (default) or `localhost`. `redirectPort`
  defaults to `0`, which selects an available port. A fixed port that is
  busy fails before the browser opens. The listener binds only to loopback.

Only `psi mcp login <name>` and `/mcp login <name>` start consent. Sign-in
requires a terminal and refuses disabled entries. Standalone login reads
only user MCP entries and refuses unreadable project disable preferences.
The slash commands refuse reserved target names and do not run during a
pending configuration edit. Use the standalone commands for reserved names.
If the browser cannot return to psi, paste the full redirect URL into the
masked prompt. The field is not saved or recalled. If sign-in ends during
a paste, psi discards the rest of that paste.
If the authorization server returns a valid denial, sign-in ends without a
new grant. Psi accepts only one result for each sign-in attempt.

Esc or Ctrl+C requests cancellation. An unconfirmed result does not mean
the grant was saved or rolled back. Cancellation cannot interrupt a
filesystem operation already in progress.

### MCP OAuth timeouts

Set `timeouts.mcpOAuth` in user `<agentDir>/settings.json`, for example
`{"timeouts":{"mcpOAuth":{"consent":120}}}`. These settings apply to all
OAuth servers in the app and standalone CLI. Project settings cannot
override them. Do not put them in `mcp.json`.

| Field | Default (seconds) | Limit |
| --- | ---: | --- |
| `consent` | 300 | Explicit sign-in before cancellation |
| `refresh` | 20 | Token refresh, including lease and save |
| `request` | 15 | Each OAuth backend HTTP request, including the body |
| `dial` | 5 | Resolution and dial attempts, or a browser endpoint address check |
| `storeLock` | 5 | Each grant or store lease acquisition |
| `cleanup` | 5 | Each wait for a sign-in worker or standalone manager teardown |
| `callbackShutdown` | 1 | Grace period before the callback server is forced closed |

Omitted fields keep their defaults. Values must be positive finite seconds.
Fractions are allowed if the duration fits and is at least one nanosecond.
Unknown fields and invalid values fail user settings loading. A shorter
caller deadline still applies. Ordinary MCP setup and tool timeouts remain
separate. Use `/reload` to apply changes without starting consent. Standalone
login can wait once for worker settlement and once for manager teardown.

### Saved grants

The grant file is `<agentDir>/mcp-auth.json`, separate from provider
`auth.json`. It is plaintext with private access controls. Grants are
bound to the server name, resource URL, client identity, and OAuth settings.
Psi stores a hash of a configured client secret, not the secret itself.
Sign in again if the secret changes, the grant is missing or rejected, or
the access token expires without a refresh token. When a request needs an
access token within about 10 seconds of expiry or already expired, Psi
refreshes it if a refresh token is available. Psi saves the new grant before
using it and does not refresh while idle or during session cleanup. A grant
from an earlier version may lack a refresh token. A transient refresh
failure does not require sign-in again. If a new token expires before Psi
saves it during sign-in, sign-in fails and the previous grant stays on disk.

Startup, health checks, and model calls do not start consent. A tool call
or catalog refresh that receives a plain HTTP 403 reports a permission
denial, not a request to sign in again. Psi does not replay rejected tool
calls.

`psi mcp logout <name>` and `/mcp logout <name>` remove the matching local
grant, even when the server is disabled. If the saved grant includes a
validated revocation endpoint and Psi can supply the required client
credentials, Psi makes one bounded revocation request. A client with a
secret uses HTTP Basic if the server advertises it or does not list any
methods. Otherwise Psi sends credentials in the form only if the server
supports that method. Psi checks the HTTP status without waiting for a
response body. Logout does not run secret commands. A remote failure does
not undo local removal. An accepted request does not prove that the remote
session ended. Use provider account controls when revocation is unavailable.
Logout cannot undo requests already in flight. Log out before changing or
removing an OAuth entry, or restore the matching user entry to remove its
grant later.

## Interpolate secrets

`env` and `headers` values support two forms:

- `${NAME}` expands from the psi process environment. An unset variable makes
  resolution fail.
- A whole value that starts with `!` runs a shell command. The resolver uses
  `PSI_SHELL` when set, otherwise Pi's platform shell resolution (Git Bash in
  `ProgramFiles` before `bash.exe` on `PATH` on Windows; `/bin/bash`, `bash` on
  `PATH`, then `sh` on Unix). Commands pass via `-c`, except when the resolved
  Windows shell is the legacy WSL `System32`/`Sysnative` `bash.exe` launcher,
  which receives the command on stdin via `-s`.
  Each command has a 10-second deadline, a 64 KiB stdout limit, and a bounded
  64 KiB retained stderr tail. Trailing CR and LF characters are removed.
  If cancellation occurs before the command starts, the resolver does not run it.
  After the shell exits or the call is cancelled, a one-second drain window
  starts and is not reset. Cancellation during that window stops the managed
  process group or job immediately. If the output pipes stay open after the
  window, resolution fails with the fixed diagnostic
  `interpolation command output pipes stayed open`. On Unix, cancellation
  stops the shell's process group. On Windows, each interpolation launch owns
  a kill-on-close Job Object created with the process; normal completion,
  cancellation, drain expiry, and psi exiting stop the remaining job members.
  An enclosing job must accept nested jobs; if launch preparation or job setup
  fails, resolution fails with the fixed diagnostic
  `cannot start interpolation command` rather than starting unmanaged.
  Processes outside the job, including Linux-side WSL processes, are not
  covered. On Windows, the 10-second deadline does not interrupt executable
  lookup or process creation; cancellation is checked before and after
  creation, and a late start is closed without use.

The loader rejects invalid HTTP header names and values. The resolver also
rejects header values that are invalid after interpolation.

`command`, `args`, `url`, and other fields are not interpolated. Initial setup
resolves these values once and caches them. Safe discovery retries, automatic
reconnects, and a warm project re-enable reuse the cached resolution.
`/reload`, `/mcp reconnect all`, and Reload configuration in the server list
reread both scopes and can rerun `!command` values for eligible servers.
`/mcp reconnect <name>` and Retry connection discard the target's connection
and cached resolution, so they can rerun that target's `!command` even when it
was healthy. Cold setup after a reload or for a newly active fallback
definition resolves values again.

A project-sourced `!command` is refused unless the user settings file sets:

```json
{"mcp": {"allowProjectCommands": true}}
```

This key is user-only. A project settings file cannot enable it. The default is
`false`. Trust alone does not permit project command interpolation.

## Stdio child environment

A stdio server receives the resolved values configured in its own `env` setting.
psi does not merge its process environment. Configure any values the server needs;
ambient `PATH`, `HOME`, proxy settings, and credentials are not passed through.

On Windows, the stdio launcher uses Go-compatible environment rules and adds
psi's `SYSTEMROOT` when the configured environment omits it. This variable
identifies the Windows installation directory. It is a Windows-specific
exception, not a general environment merge; an explicitly configured empty
value is preserved. The `!command` interpolation shell remains separate and
keeps its existing parent environment.

## Tool names and schemas

Tool names are `mcp__<server>__<tool>`. Characters outside `[A-Za-z0-9_]`
become `_`. A name longer than 64 characters, or a sanitized-name collision,
gets `_` plus eight SHA-256 hex characters. Collisions are resolved over the
whole discovered list, so a list reorder does not rename a tool. If tools from
different servers still have the same model name, psi withholds all ambiguous
routes and reports `tool-name-collision` in `/mcp`. Other tools remain usable.
Captured and queued calls cannot use an ambiguous route. Rename a server or
hide a conflicting tool, then reload to restore an unambiguous route.

psi copies the server input schema. It adds `type: "object"` only when the root
type is absent or null, and `properties: {}` only when that key is absent. It
does not repair other schema keywords. Descriptions use the tool description,
then the tool title, then the annotation title, then a generated fallback.

## Results and limits

Result conversion maps MCP text, images, embedded resources, resource links,
errors, and structured output to psi tool results. Supported images are PNG,
JPEG, GIF, and WebP, up to 3 MiB of decoded data. Unsupported or oversized
images become text notices. An error with no text includes a fallback message.
Audio and unknown content become text placeholders. Resource links are text
only; psi does not fetch their URIs. Embedded text, JSON, and XML blobs are
returned as text if they are valid UTF-8. Media-type parameters such as
`charset` do not change how psi classifies these blobs. Embedded binary
resources are written to mode-0600 `psi-mcp-resource-*` files, which are not
removed automatically. The mode applies on Linux and macOS; on Windows the
operating system applies its own file permissions.

A combined text result over 20 KiB keeps its start and end. psi writes the full
text to a `psi-mcp-*` file with the same permissions as binary resource files.
When `read` is available, psi tells the model to use it with offset and limit.
The file stays on disk for later reads and session history. If the write fails,
the result says so and does not show a false path.

Limits:

- Incoming stdio frame: 16 MiB.
- HTTP response body or individual SSE event: 16 MiB. Error responses use the
  body limit regardless of media type. A body at the limit is valid; one byte
  over fails explicitly.
- Complete tool catalog: 16 MiB and at most 128 pages.
- Setup concurrency: four servers.
- Active MCP calls: eight per session, four per server.
- `!command`: 10 seconds, 64 KiB stdout, 64 KiB retained stderr.
- Model-facing text: 20 KiB plus a bounded notice.

HTTP supports only absolute `http` and `https` URLs with a host. If specified,
the port must be between 1 and 65535. User information and fragments are
rejected. Redirects fail, and TLS certificate verification cannot be disabled.
HTTP dialing and TLS negotiation each have a five-second limit. After psi sends
a request, it waits up to ten seconds for response headers, even if `timeout`
is longer.
HTTP uses the process proxy settings. Use `https` when sending credentials or
sensitive tool data outside a trusted local connection.
Invalid or duplicate header names and values containing CR, LF, or NUL are
rejected. These headers are reserved: `Host`, `Content-Length`,
`Transfer-Encoding`, `Content-Type`, `Accept`, `Mcp-Session-Id`,
`MCP-Protocol-Version`, `Last-Event-ID`, `Idempotency-Key`, and `X-Idempotency-Key`.

## Manager and routing

The manager connects configured servers and publishes immutable tool snapshots.
A setup failure is isolated to its server; ready tools from other servers stay
available. A call validates its captured route against the current publication
before dispatch and after admission. A route made stale by reload, disablement,
or retirement is rejected rather than sent to an obsolete connection.

Tool names must also be unique across servers. If two servers produce the same
model-facing name, the manager withholds that ambiguous name and marks both
servers with `tool-name-collision`. Their nonconflicting tools remain available.
When a conflicting route is hidden or removed, the name can be published again
on the existing connection. Previously returned snapshots remain unchanged.

Tool-list change notifications trigger coalesced, rate-limited catalog refreshes.
A failed refresh keeps the previous catalog available and records a warning; a
later successful refresh publishes the updated catalog and clears the warning.
Changes to connection identity replace a session. Exposure and call timeout
changes can take effect without replacing the connection. If policy blocks
publication of a new connection, a reload that restores permission retries setup.

HTTP discovery can retry a temporary HTTP failure, including on its initial
SSE listener request, up to twice within the original setup budget. A retryable
HTTP response can request a delay with `Retry-After`. If the requested delay
is invalid, exceeds five seconds, or does not fit the remaining budget, discovery
stops. psi does not replay a tool call. If a body-limit error closes a live HTTP
session, psi withdraws its tools and waits for an explicit reload,
`/mcp reconnect <name>`, or Retry connection.

The call timeout is an idle limit. A finite progress update for that call
starts a new idle interval only if its value advances. Progress does not
extend the hard deadline, which is ten times the call timeout.

## Startup and status

MCP work never blocks the terminal loop. psi starts servers in background
workers. The first model request can proceed without MCP tools; new tools
appear at a later request boundary. `/mcp` opens the interactive server list;
`/mcp status` always prints text. Both show server scope, name, transport, state,
reason, discovered and exposed counts, deferred/hidden counts where relevant,
and a safe error class or allowlisted detail. They report when a server rejects
the standalone listener and cannot push tool-list updates, bounded config
warnings, and global notes. They never show URLs, headers, environment values,
arguments, or raw stderr. Tools become available to the model on the next
request; the idle list pauses REPL and bridge input while open, not background
setup.

`--no-tools` disables the tools listed under `--tools`. It does not disable MCP.

## List and check servers

Standalone `psi mcp` commands use the language saved in user settings for
usage, confirmations, and status labels. Project settings do not select the
language for these commands. The interactive `/mcp` uses the current session
language. Server names, command syntax, and status codes are unchanged.

`psi mcp` and `psi mcp list` print every saved server and check its health:

```text
mcp: checking server health...
mcp:
  user     chrome-devtools  stdio  ready                  3 discovered, 3 exposed
  project  demo             http   failed (timeout)       0 discovered, 0 exposed
```

The command reads the user file and the project file. It connects only to
servers permitted by the config, the current directory's disable preferences,
and the same trust, command-interpolation, and transport policy as the
interactive app. If `<agentDir>/trust.json` exists but is unreadable or invalid,
the command exits nonzero before checking any server.
Each server has at most 30 seconds to initialize, or its
own shorter `timeout` when that is smaller. A disabled entry is listed and
never started. A failed server reports a safe error class and does not fail
the command; a configuration read error in a loaded scope exits nonzero. An
unreadable untrusted project file is reported as a warning. An interrupted
check exits nonzero as incomplete after it cancels setup and waits for manager
cleanup. The 30-second limit applies to each server's setup after it gets a
worker slot; time waiting for a slot is not included.

An untrusted project entry is listed as `untrusted (not checked)`. psi reads
its name, scope, and transport for display, but it does not resolve values or
start the server. Trust the project in the interactive app to check those
entries. A partial override does not create a listing of its own.
The listing never prints commands, arguments, URLs, headers, or environment values.

As in the interactive app, resolving a checked server's `env` and `headers`
can run a whole-value `!command`. A project-sourced `!command` still needs the
user-only `mcp.allowProjectCommands` opt-in.

`/mcp` and `/mcp status` use the interactive manager's current snapshot. They
do not start a health check or reread saved definitions. Before the first
configuration read finishes, they report that configuration is loading.

Use the CLI to save a server without connecting to it:

```sh
psi mcp add --scope user --transport stdio demo -- /path/to/server --flag value
psi mcp add --scope project --transport http demo https://example.test/mcp
psi mcp remove --scope user demo
```

Choose `user` or `project` for `add` and `remove`. The project scope writes under
the current working directory's `.pi` directory. The server name, stdio
command, and HTTP URL cannot be empty. Psi rejects empty values for these
fields before it creates a config directory. Arguments after the stdio
command remain separate literal arguments, including empty strings. Psi does
not invoke a shell to parse them.
The HTTP form saves a Streamable HTTP URL. A successful `add` or `remove` only
changes the saved file; it does not connect. Add rejects exact or tool-namespace
name collisions in the selected scope, such as `local-api` and `local_api`.
For a name that begins with a hyphen, use `--name=-demo` instead of the
positional name. Remove deletes only the entry in the selected scope. A
same-name server in the other scope may remain effective. Management refuses
to read or edit a symlinked config file. It refuses to replace an existing
file if it cannot verify that the replacement preserves its access controls.
Edits also refuse a symlinked config directory or a directory replacement
observed during the edit.

In the interactive app, use `/mcp` for the server list, `/mcp status` for text
status, or `/mcp add` and `/mcp remove` for the add/remove flows. Select the
scope and follow the prompts. Enter one stdio argument per prompt or enter the
HTTP URL. For a user HTTP entry, choose OAuth to use browser sign-in. Then
run `/mcp login <name>`. Remove requires confirmation. Enlarge the terminal if the picker
cannot show a selection. Untrusted project edits save without activation and do
not grant trust. In the current session, removal withdraws the selected scope's
live server before the background reload. A reload error does not restore that
server. Check `/mcp` or `/mcp status` for the error or for a same-name server
from the other scope. A panel edit keeps unchanged servers' routes and retry
budgets. If a full `/reload` is already pending, it still applies to the latest
config. Use `/reload` or `/mcp reconnect all` for manual file changes. See
[Server list and project disables](#server-list-and-project-disables) and
[Named forms and reloads](#named-forms-and-reloads).

`--no-mcp` skips MCP config reads, interpolation, process start, network
requests, and tool declarations. MCP management is unavailable in that run.

`/reload` re-reads MCP configuration in the background. A malformed file keeps
the previous accepted config, except for a server already withdrawn by an
interactive removal. An invalid entry is withdrawn, not silently run
with its old definition. A failed re-list keeps the last good catalog and
reports a refresh warning. Tool-list notifications received during discovery
remain queued. Refresh attempts are coalesced and rate-limited to one per
second, including failed attempts. A lost connection withdraws its tools and may use at
most two reconnect cycles. A successful `/reload` accepts the config and starts
a fresh reconnect allowance. An exposure-only reload updates declarations and
live routes without reconnecting. Changes to connection fields replace the
connection; `env` and `headers` are distinct even if their keys and values match.
Calls recheck exposure after admission, and
setup that finishes after the reload uses the latest accepted exposure policy.

A queued call that has not reached the server reports caller cancellation,
connection withdrawal, or admission timeout separately. It does not claim an
unknown server outcome. Cancellation releases the admission capacity for that call.

If a server exits before its tool reply is complete, the call produces an error
and warns that the outcome can be unknown. Once the SDK has settled its pending
replies, session shutdown does not discard them. Connection cleanup
does not turn a crash into caller cancellation. Stop still cancels unfinished
calls. A stalled call waits for its timeout or caller cancellation. After
dispatch, an idle timeout or hard deadline can leave the server outcome
unknown. Check the external state before repeating an operation.
The editor remains usable while that turn waits.

## Server list and project disables

In the interactive editor, a bare `/mcp` opens the server list when a console is
available and at least one server row exists. The list shows configured servers
in snapshot order with `name · state · short reason` rows and scope/tool-count
descriptions. Config-disabled entries appear too; they explain
`disabled in the <scope> mcp.json` and are never toggleable. A project-disabled
entry shows `disabled for this project`. `/mcp status` always prints the text
view, including reasons, safe detail, bounded warnings, and global notes. With
no console, no manager, zero server rows, or `--no-mcp`, bare `/mcp` prints that
text instead of opening a list.

While the list is open, it owns the editor and pauses REPL/bridge input;
background MCP setup continues. Up/Down move the selection, Page Up/Page Down
scroll, Enter opens the selected row, and Esc backs out one level or returns to
the editor. Paste input is ignored. Resize, suspend, interruption, and shutdown
use the normal picker handling. A pending shutdown cancels the picker before a
buffered Enter can confirm a choice. Too little space shows an enlarge notice.
If Enter arrives before the panel redraws after a resize, it only redraws the
panel. Check the selection before pressing Enter again, especially for Retry
connection or Reload configuration. Both can rerun `!command` values.

The list refreshes from immutable snapshots while idle, preserves selection by raw
server name, clamps when a row disappears, and keeps notices in the context
line. Warnings and global notes are bounded in the list; `/mcp status` prints
the complete text diagnostics. With zero rows after a removal, the list keeps
its Reload configuration and Back rows available.

Top-level rows also include Reload configuration and Back actions. Enter on a
server opens its action menu:

- Enable for this project or Disable for this project, when config `enabled` is
  not false. The applicable toggle is first; config `enabled:false` wins over
  the project preference and removes this action.
- Retry connection only for an eligible failed server. It retires that
  connection and cached resolution immediately, schedules one background setup,
  and can rerun the target's `!command`. It does not reread config files or
  touch sibling servers. The picker passes the displayed epoch and requires the
  server still be the same failed epoch; it refuses if the row recovered or was
  replaced. Retrying does not wait for network or child cleanup. On refusal the
  list refreshes and reports no action.
- Tools when the catalog is nonempty. It shows a bounded list in catalog order:
  at most 100 tools with exposure, plus the exact omitted count. Enter or Esc
  returns to actions without invoking a tool. Raw identifiers appear only when
  they are 1-128 byte ASCII letters, digits, dot, underscore, or hyphen;
  otherwise a fixed placeholder preserves position and exposure. Tool policy is
  not a promise that a colliding route is callable.
- Remove, described below.
- Back last.

The server detail context shows definition and enabled-key scopes, project
preference, discovered/exposed/deferred/hidden counts, safe error detail, and
separate refresh/listener notes. A failed row gets a fixed class explanation;
the detail adds only a small allowlist of fixed psi-authored config messages
capped at 200 bytes on a UTF-8 boundary. Never included are URLs, header names
or values, environment names or values, command lines, server text, stderr,
SDK exceptions, numeric HTTP codes, or authorization URLs. Config warnings include
validated server names with fixed labels and substitute fixed text for
unchecked input. Global notes report disable-preference read failure, project
presence, reload error with safe detail, next-request availability, `/mcp add`,
and explicit reload guidance.

### Two ways a server is disabled

Config `enabled:false` is a hard off for every project. A user entry can set it,
and a partial project overlay can set it on a user connection. The reason uses
the last explicit `enabled` scope; if no entry set it, the scope is `unknown`.
The panel never edits `enabled`. Change `mcp.json` and reload to change this
hard off.

Project disable is a user-local preference stored in
`<agentDir>/mcp-disabled.json` as one JSON object mapping canonical absolute
working directories to sorted arrays of case-sensitive server names. It is
keyed by the exact canonical current working directory: worktrees and child
directories are separate projects, and no ancestor entry is inherited. Path
matching is exact except Windows case-insensitive comparison. The file never
holds URLs, headers, environment values, or credentials. Missing files mean no
preferences. A bad, unreadable, or non-regular file is reported with a fixed
warning (`saved project disables were not applied: cannot read MCP disable
preferences`) and is never overwritten; a fixed write error leaves the live
route alone. Writes stage the new file and replace the target under a lock.
Writes fail if the file or its immediate parent directory is a symlink, or
if psi detects that the directory was replaced during the update. Writes
also reject invalid data, duplicate keys, and null values. Reads and encoded
data are limited to 1 MiB. Writes prune empty project entries. Clearing an
absent choice does not create or rewrite the file.

Enabling or disabling writes the preference to disk first even if the live
state already matches, then applies it to the same manager. On success the
notice reports preference state (`disabled for this project` or `enabled for
this project`), not connection readiness. If the manager is replaced or refuses
after the disk write, the notice says `preference saved, not applied`; psi does
not undo another writer's choice. A store error is fixed and leaves the live
route unchanged. The preference is not re-read on ordinary reloads, draws, or
provider requests. Another running psi session sees the file on its next
manager creation or restart; a reload does not import another session's file
change. Enabling schedules background setup only when current policy permits;
otherwise it publishes a permission reason with no route. Disabling withdraws
routes and diagnostics immediately.

In the interactive status views, psi checks only whether an untrusted project's
`.pi/mcp.json` exists and
reports that presence without reading contents, names, interpolation, or
launching a server. It distinguishes a skipped startup prompt from explicit
denial and says to approve the project and restart psi. A stat error is not
evidence of a server.

### Named forms and reloads

Named forms work where `/mcp` slash commands are dispatched; they do not need
the panel or a console:

- `/mcp status` always prints text, including safe detail, reasons, bounded
  warnings and global notes, even with zero rows. `/mcp` with a console opens
  the list; otherwise it prints the same text.
- `/mcp enable <name>` and `/mcp disable <name>` write the project preference
  and apply it. Names are case-sensitive; a leading hyphen is part of the name.
  Config-off, unknown, missing/extra arguments, pending-edit, absent-manager,
  and reserved-name refusals do not write or echo arbitrary input.
- `/mcp reconnect <name>` explicitly retries an eligible active named server,
  including a healthy one. It schedules one setup without rereading files,
  resets that target's reconnect allowance and cached resolution, and warns
  that a retry can rerun its `!command`. A refusal changes nothing. Reconnect
  never runs automatically from a display tick.
- `/mcp reconnect all` and the list's Reload configuration row call a full MCP
  reload, reread both eligible scopes, and can rerun `!command` for eligible
  servers; they report `scheduled`, not connected, and do not promise to
  replace every healthy connection. In reconnect position `all` always means
  full reload, even if a server is named `all`. Reserved names `status`, `add`,
  `remove`, `enable`, `disable`, and `reconnect` cannot be named targets but
  remain selectable rows in the panel. Pending edits refuse reconnect and
  reload actions.
- `/mcp add`, `/mcp remove`, and the panel's Add/Remove flows are user
  management, not model capabilities. `--no-mcp` returns before config or
  preference reads and starts no manager.

Use `/reload` or `/mcp reconnect all` for manual file changes. Full reloads
coalesce through the manager; `/mcp reconnect all` does not trigger the
application-wide resource reload. Enabling a warm server reuses cached
resolution; cold setup resolves its target. A successful reload starts a fresh
reconnect allowance for its accepted config.

### Remove a server

The panel's Remove action removes the server name from the displayed `Source`
scope, not the `enabled` scope. Its confirmation keeps `Remove <name>?` as the
title, puts Remove first, and selects Cancel. The context shows the scope, says
removal also attempts to clear this project's disable preference for the name,
and warns that a same-name server in another scope can become active. If the
full title, scope, and warning cannot fit, psi refuses confirmation and asks
for a larger terminal; Enter rechecks after a resize. It never removes a target
identified only by a clipped prefix. Before starting, psi rechecks the current
manager, name, and known scope; stale or unknown-scope targets are refused.
`/mcp remove` keeps its scope-first picker and shares the confirmation.

After a successful config removal, best-effort preference cleanup clears only
the captured working directory's name. Cleanup is a separate write, never a
transaction: a cleanup failure reports a fixed warning first but does not undo
the removal or claim it failed, and the accepted same-name fallback remains
disabled for this project. Successful cleanup discards the live preference and
can let a same-name fallback from the other scope start. A failed config edit
runs no cleanup and no reload. During removal, the async edit result is settled
by the list while it still owns input, so the completion or error notice appears
in the list and the next action remains usable without closing it; Esc and
shutdown still work, and further mutations/submenus are disabled while pending.
If the list exits before the result arrives, the buffered result stays for the
REPL and is not consumed by the panel. A stale-session or untrusted result saves
disk state but reports `Saved, not activated` and leaves the current manager
unchanged. Removal withdraws the matching source before reloading, so even a
malformed reload does not restore or enable that definition.

## Security

MCP servers are not sandboxed. A stdio server receives only resolved values in
its configured `env` setting; it does not inherit psi's environment. The Windows
stdio launcher also adds `SYSTEMROOT` when the configured environment omits it.
A trusted project can still start a server that reads any files available to
the psi process. MCP output can contain secrets and instructions; psi treats it
as untrusted data, not instructions.

The separate `!command` interpolation shell keeps its normal parent environment.
Only its resolved output is used as the configured value. This policy
intentionally differs from Pi's inherited stdio environment behavior.

psi does not write an MCP log. It keeps a bounded in-memory stderr tail.
MCP servers do not inherit provider credentials from psi's process environment.
A configured `${NAME}` reference or `!command` can still pass a secret
explicitly. Config redaction is not a data-loss-prevention guarantee.

The stdio launcher can download packages when the configured command does so,
for example `npx -y`. Use a pinned version when reproducibility matters.

## Stdio transport

The stdio transport exchanges newline-delimited JSON-RPC messages over the
child's stdin and stdout. Each incoming frame is limited to 16 MiB. Malformed,
incomplete, and oversized frames fail the connection. A trailing CR or LF is
removed from a frame, and a blank line is skipped. The transport drains
stderr continuously and retains only its last 64 KiB, so stderr output cannot
fill the pipe or grow retained diagnostics without bound.

## Process cleanup

When an HTTP connection is retired, psi cancels ordinary requests and withdraws
its tools without waiting for the server. For a stateful session, psi attempts
`DELETE` in the background with the SDK's five-second request deadline.

On Unix, psi starts a stdio server in its own process group and signals the
owned group. When the launcher exits, psi kills remaining group members,
including when the launcher exits during graceful shutdown. Children that
leave that group are not cleaned up.

On Windows, psi assigns each managed stdio server to its own Job Object at
process creation. The job stops its members when its last handle closes. psi
keeps the job handle and the launched process handle, and gives the child only
its three stdio pipes through a handle allow-list. Closing the job stops the
launcher and descendants that belong to that job; it does not stop unrelated
processes or processes that an external broker launches outside the job. The
job is not a sandbox. An enclosing job must accept nested jobs for the managed
launch to succeed.

A launcher exit alone does not discard fully written stdout frames. A trailing
incomplete frame is rejected. Close and cancellation release blocked transport
reads and writes without waiting for the pipe peer. Close offers stdin EOF if
no write is in progress, then uses platform-specific bounded shutdown.
Cancellation can skip the graceful wait and force-stop the process or owned
group.

On Unix, graceful close waits 500 ms, then sends SIGTERM. If the launcher has
not exited after another 1.5 seconds, psi sends SIGKILL. On Windows, graceful
close waits 500 ms after stdin EOF and then closes the owned job. Both Windows
signal stages request that same job close, and the second is idempotent. When
the launcher exits first, the waiter obtains its exit result and closes the job
before publishing exit, stopping remaining job members. If the connection or
psi exits with the last job handle still open, Windows applies the same
kill-on-close rule to the job. These bounded waits observe the launcher exit
result and do not wait for pipe readers; Close returning and manager cleanup
completion do not prove that every descendant process handle has signaled. On
either platform, a surviving descendant that inherited a pipe can delay the
release of that pipe, but it does not prevent psi from reaping the launcher or
closing the connection. Prefer a native executable such as `node.exe` with
explicit arguments.

On Windows, executable lookup, environment and command-line preparation, and
`CreateProcessW` run on the existing setup worker. Cancellation is checked
before and after creation. If a successful native start returns after
cancellation, psi closes the new job and process handle without publishing a
connection. The setup budget does not interrupt Windows executable lookup or
process creation. A slow network path can keep the setup worker occupied
past that budget, until the operating system returns.

If job creation, job configuration, or job-list attribute setup fails, only
that server fails with the safe class `job-setup`. If duplicating the stdio
handles, setting the handle-list attribute, or calling `CreateProcessW`
fails, that server fails with `stdio-launch`. This includes when an enclosing
job rejects the nested job or a job limit blocks creation.
`CreateProcessW` does not reliably distinguish those causes. These failures
are not transient setup retries. psi does not fall back to a leader-only
launch, does not scan for process IDs, does not use breakaway or suspended
creation, and does not use a shell. Other servers and chat remain usable.

Configuration interpolation `!command` uses the same managed launch helper. On
Windows, each interpolation command gets its own kill-on-close Job Object at
process creation; normal completion, cancellation, drain expiry, and psi
exiting stop the remaining job members, and a launch or job setup failure
returns the fixed `cannot start interpolation command` diagnostic. On Unix,
interpolation keeps its own process group and Go's one-second `WaitDelay` pipe
drain; cancellation sends SIGKILL to the group. The deadline, output bounds, and
drain timing are described under [Interpolate secrets](#interpolate-secrets).

## Known deviations from Pi

- `codemode` tools are declared directly instead of becoming a script tool.
- `deferred` tools and `tool_search` are not available.
- `mcp_servers` prompt sections, resource tools, and `mcp.log` are not
  available. Use `psi mcp` or `psi mcp list` to check saved servers. Use
  `psi mcp add/remove`, `/mcp add/remove`, or the interactive server list and
  named forms to manage them. These are user actions, not model tools.
- Startup never waits for servers. Pi waits up to 10 seconds for direct tools.
- Duplicate JSON keys are strict errors instead of last-value-wins.
- psi never replays an interrupted tool call. After an ambiguous side effect,
  inspect the external state.

## Failure regression checks

Unix tests use controlled launcher processes and loopback providers. They do
not run `npx`, download packages, or use real provider credentials.

The default suite covers a launcher that exits before initialization and one
that stalls initialization. Chat and `/mcp` remain usable. Quit stops the
stalled process before the fixture releases its gate. A deterministic SDK
regression also checks that cancellation returns while a handler ignores it,
and that another call on the same connection succeeds. Native Unix subprocess
regressions check that a same-group child cannot survive when its launcher
exits before cleanup or exits after stdin closes. A subprocess regression also
checks that final replies can be read after process exit, followed by EOF or
an error for an incomplete trailing frame.

Native Windows checks use a synthetic leader, child, grandchild, and separate
control helper. The default Windows suite covers `TestWinMCPCloseTree`,
`TestWinMCPLaunch`, `TestWinMCPLifetime`, `TestWinMCPReplyCancellation`,
`TestWinMCPReload`, and `TestWinMCPFailurePolicy` with the selector
`^(TestWinMCP|TestStdio|TestManagerStdioEndToEnd|TestManagerStderrFloodDoesNotContaminateStdout|TestCallCancellationDoesNotWaitForUncooperativeServer)`.
These checks require job membership, tree exit on close, cancellation, reload,
launcher exit, and last-handle close, launch parity, unrelated-handle
exclusion, and non-retry of job-setup and stdio-launch failures.
Configuration interpolation and managed shell launches use the same ownership
boundary: `TestWinManagedInterpolation` exercises separate stderr, output
limits, inherited output with a successful or failing leader, cancellation
during drain, and live-tree cancellation; `TestWinManagedShellLifecycle`
exercises normal completion and RPC abort over the actual application. The real
launch-rejection check is the acceptance-tagged `TestWinMCPJobRejection` in
`internal/app/mcp_job_acceptance_windows_test.go`. It runs on a Windows host
that accepts a test-owned nested job with `-tags acceptance` and selector
`^(TestWinMCP(JobRejection|SessionReplacement)|TestSessionReplacementOwnsFreshMCPManager|TestMCPListCLIReportsHealthWithoutValues)$`.

Fake-time SDK checks cover progress-renewed idle deadlines, the hard deadline,
and admission fairness between servers. Queued-call checks cover cancellation,
caller deadlines, idle deadlines, and connection withdrawal at both admission
stages. Exposure-reload checks require withdrawn tools to send no request,
re-enabled tools to work on the same connection, and pending setup to publish
the latest policy. Cross-server name-collision checks require ambiguous routes
to disappear, captured and queued calls to send no request, healthy tools to
remain usable, and resolved routes to recover without reconnecting. Reload
checks distinguish environment values from HTTP headers. Real HTTP/SSE checks
preserve notifications that arrive before discovery completes. Fake-time SDK
checks cover coalesced notifications after failed refreshes, retained catalogs,
and warning clearance. Result checks preserve embedded-resource omission
notices beside other text and read the complete saved output with `read`.
A gated SDK check retires a connection before callers consume
their completed replies. A separate check requires Stop to release an unfinished
call while its handler ignores cancellation. HTTP checks verify that routes are
withdrawn while a stateful session's `DELETE` is in flight. Invalid SSE streams
fail after a finite allowance. SSE ping replies verify that the size limit
applies per event, not per connection.

The tagged acceptance suite covers a mid-call crash, a handler that ignores
cancellation, and a server that exits immediately after its complete reply.
It checks cancellation, continued chat, durable error or success results,
no replay during a gated reconnect, and process cleanup. This check polls
`/mcp status` for initial catalog readiness. It runs in `stress.yml`, not routine CI.

Run both checks against a built executable:

```sh
mkdir -p .mcp-work
go build -o .mcp-work/psi ./cmd/psi
go test ./internal/app \
  -run '^TestActualAppMCPLauncherFailureDoesNotBlockChat$' -count=1 \
  -args -psi-test-binary="$PWD/.mcp-work/psi"
go test -tags acceptance ./internal/app \
  -run '^TestActualAppMCPCallFailureKeepsSessionUsable$' -count=1 \
  -args -psi-test-binary="$PWD/.mcp-work/psi"
```
