# Security

psi runs on your machine with your permissions. Read this before pointing it at
files, repositories, or automation you do not control.

## Project trust

At startup, psi checks project trust before loading protected resources.
If it asks, **Trust** is selected. Pressing `Enter` saves that decision.

Trust gates:

- `.pi/settings.json`
- `.pi/mcp.json`, which can start project MCP servers
- `.pi/skills`, project `.agents/skills`, `.pi/SYSTEM.md` and `.pi/APPEND_SYSTEM.md`
- `.pi/themes` and project theme paths

For compatibility with Pi, `.pi/extensions` and `.pi/prompts` can also
trigger the trust prompt. Psi does not install project packages, run
project extensions, or load prompt templates.

`--approve` (`-a`, `--allow-project`) or `--no-approve` (`-na`, `--deny-project`)
overrides trust for this run only. Otherwise psi uses the saved decision for
the working folder or its nearest ancestor with a decision. If equivalent
spellings of that folder path disagree (for example, with and without a
trailing separator), the denial wins. This does not override a decision for
a nearer folder. If no decision applies, `defaultProjectTrust` controls
whether psi asks (`ask`, the default), trusts
(`always`), or denies (`never`). If a lookup fails and psi cannot tell whether
protected resources exist, it applies the same policy as when they exist.
With `ask`, the terminal prompts for trust and RPC keeps the project untrusted.

Unless you use `--deny-project`, psi must verify the project folder at
startup. This check also applies to `--approve`. If it fails, startup stops.
The startup prompt and `/trust` show the resolved folder. When you
confirm, psi checks the path and directory identity again. If the folder was
replaced or a link points elsewhere, psi rejects the choice, including a
session-only choice.

During a run, approval applies only to the original folder. When psi checks
trust for a reload, it compares the resolved path and directory identity
with the startup folder. If it cannot verify a match, it skips protected
project resources. User resources can still load. These checks do not lock
the folder, prevent changes after a check, or stop already running commands.
Saved decisions still use paths. Check the folder before restarting psi.

If no protected resources exist, psi can skip the prompt. Skipping does not
approve the project. `/reload` keeps the startup decision, so it ignores new
protected resources in an unapproved folder. To load them, use `/trust` to
save approval and restart psi.

A missing `<agentDir>/trust.json` means there are no saved decisions. A broken
`trust.json` symlink counts as an unreadable file. If psi cannot read or
parse the file, interactive and RPC startup stop before loading
project resources. Use `--deny-project` to start without them while you fix the
file. An explicit trust override still takes precedence. `/trust` reports the
error instead of offering to replace a decision it cannot read.

Psi requires UTF-8 for `trust.json` and for folder paths in saved decisions.
It rejects duplicate JSON keys and invalid Unicode escapes, including unpaired
surrogates. It refuses to save a path that JSON would change. In trust and
directory prompts, psi quotes paths with nonprinting characters so a newline in
a folder name does not start a new row.

**Trust** and **Do not trust** save the folder decision in `<agentDir>/trust.json`.
**Trust parent folder** saves trust for the parent and removes the current
folder's override. Other folders under that parent can inherit trust too.
Choose **this session only** to avoid saving. `Esc` or `Ctrl+C` denies trust
without saving. Use `/trust` to change the saved decision, then restart psi.

Only the startup prompt offers session-only choices. At either prompt, if
psi cannot show the full selected label, enlarge the terminal and confirm
again. If the folder inherits a denial, `/trust` highlights **Do not trust**.
Press `Enter` to save a denial for this folder, or `Esc` to keep inheriting
the decision without saving an override.

Suspending psi in `/trust` keeps the picker open on resume. Shutting down
with the picker open does not save a decision. Psi does not hold a lock while
you decide. If it detects a change to `trust.json` since the picker opened,
it refuses to save. Restart psi or reopen `/trust` to review the new decision.
Each save uses a separate temporary file. Psi checks the lock and its parent
directory before staging the file and again before publishing it.
When creating `trust.json`, psi refuses to overwrite a file
that appeared after it checked for saved decisions. For an existing store,
psi checks the file identity and contents again before replacement. If psi
detects an edit, replacement, deletion, or loss of its lock, the save fails.
The checks and replacement are separate operations. A change after the final
check can still be lost.

Context files such as `AGENTS.md`, `AGENTS.override.md`, and `CLAUDE.md` load
without the trust prompt, matching Pi. Treat a repository's instruction file as
untrusted input: it becomes part of the system prompt.

## No sandbox

Trust controls which resources load. It does not limit what a tool can do. The
`bash`, `powershell`, `write`, and `edit` tools run with the permissions of the psi process:

- `bash` and `powershell` can read, modify, or delete anything your user can.
- `write` and `edit` can change any path the process can reach.
- Network access depends on the process environment, not on psi.

There is no per-tool approval, no permission-policy language, and no automatic
Git checkpoint. Use a container, a dedicated user, or a throwaway checkout for
untrusted or unattended work.

## Interactive researcher

Researchers are off by default. `/agents on` permits one assignment and
`/agents on parallel` permits up to eight. By default each worker may use text
`read` only if the parent has that tool, and can send progress reports.
`/agents on files` and `/agents on parallel files` enable explicit
per-assignment `read`, `edit`, or `write` grants from the parent's available
tools; the parent needs `read` and at least one of `edit` or `write`.
Omitted `tools` grants `read`, while `[]` grants no file tools. The grant is not
a filesystem sandbox: `read`, `edit`, and `write` accept absolute paths and
use the same OS account, edits can disclose file content without a separate
read, interrupted writes can leave partial files, and stop does not roll back
completed changes. Do not delegate work that would expose sensitive local
data. Assign disjoint paths or serialize changes across workers, and check
files before retrying. The parent sends approved instruction files and the
assignment, not its conversation. The parent holds credentials and makes
model requests, including requests that contain worker tool results. A separate
worker process does not receive credentials or open a profile. The researcher
cannot use shell, image reads, web, MCP, skills, or nested delegation.
Once a token refresh starts, the host gives the bounded exchange and save a
chance to finish before releasing the run. This does not protect against host
crashes or changes to the profile by another process. An account cannot be
changed while any assignment using it has a reserved slot. Reports and answers
are untrusted data.

## MCP servers

MCP servers are separate programs or network endpoints. psi does not sandbox
them. A stdio server receives only its resolved configured `env` values; it
does not inherit psi's environment. The Windows stdio launcher adds psi's
`SYSTEMROOT` when the configured environment omits it. A trusted project can
still start a server that reads any files available to the psi process. The
interactive panel masks typed fields and does not add them to chat or session
history.
CLI arguments are not masked and may appear in shell history or process
listings. Saved commands, arguments, and URLs remain in the selected JSON
config file. Use file permissions appropriate for those values. When editing
an existing file, management refuses the replacement if it cannot verify
that ownership, permissions, and supported access controls match.

When saving MCP configuration, project disable preferences, or OAuth grants,
psi stops if it detects that the destination's parent directory was replaced.
If the write fails, psi removes the staged file only if both the file and its
parent directory still match their recorded identities. Either can change
between the last check and the rename or removal.

`psi mcp` and `psi mcp list` may read an untrusted project's regular
`.pi/mcp.json` to show server names and transports. They do not apply its
overrides, resolve its values, or start its servers. Interactive `/mcp` status
only reports whether an untrusted project's file exists. CLI health checks
can start permitted servers and run their configured interpolation commands.
They skip servers disabled for the current project.

Saving a project MCP file does not grant trust. It can activate the server only
when the existing project trust policy permits it.

The separate `!command` interpolation shell keeps its normal parent environment.
Only its resolved output is used as the configured value. This policy
intentionally differs from Pi's inherited stdio environment behavior.

Project MCP command interpolation (`!command` in `env` or `headers`) stays
disabled unless the user settings file sets `mcp.allowProjectCommands` to
`true`. A project file cannot enable this opt-in. Trust alone does not permit
it.

MCP output is untrusted. It can contain secrets, misleading text, or
instructions. psi keeps it out of the system prompt and treats result text as
data. psi does not write an MCP log; only a bounded in-memory stderr tail is
kept. Header and environment values are not shown by `/mcp` or `psi mcp list`.

Diagnostic views do not show OAuth URLs, tokens, or scopes. Only an explicit
`psi mcp login` or `/mcp login` starts consent. The callback listener binds
to loopback. Psi masks the redirect paste field and discards it when sign-in
ends.
Discovery, registration, exchange, refresh, and revocation use a separate
HTTP client. It sends neither the MCP headers nor the MCP bearer
authorization header. OAuth does not use environment proxies. Public endpoints require HTTPS and public addresses. Psi checks the
resolved addresses before dialing. OAuth backend responses are bounded and
redirects are refused. Psi does not retry a registration or token exchange
if the response is lost, even when both operations use the same URL.
Sign-in errors from configuration interpolation report the error class,
not header or environment variable names.

`<agentDir>/mcp-auth.json` stores grants in plaintext. On Unix, access is
owner-only. On Windows, the grant file has a protected user-only DACL. Psi
refuses a symlinked parent or file, permissive access, and invalid store
contents, including duplicate record or field names. Login, refresh, and
logout hold a per-server lease. Changes to the store also take a whole-store
lease. Logout removes the local grant before any revocation request.
Revocation failure does not restore local access. An accepted request does
not prove that the remote session ended or unsend an in-flight request.

See [MCP servers](mcp.md) for limits, process cleanup, and the exact subset.

## Shell and environment

The `bash` and `powershell` tools and the interactive `!command` path inherit
the psi process environment, including provider API keys. A command that prints
its environment exposes them to the terminal and, for included tool text, to
the provider. `!!command` keeps its command and output out of model requests,
but they remain in the local JSONL session file. When output is truncated,
psi may also keep the raw output in a local capture file. Treat both files as
sensitive, not as secret stores.

The interactive shell has no per-command approval. It runs with process
permissions and can change files before cancellation or a storage error; psi
cannot roll those changes back and does not retry the command. RPC `bash` uses
the same environment, permissions, capture bound, and no-retry rule. A configured
`shellPath`, `shellCommandPrefix`, or `PSI_SHELL` selects executable code; a
project-provided value requires project consent.

The `read` tool can read supported image files. It cannot read beyond the
process permissions.

## Credentials

Credentials live in `<agentDir>/auth.json` and `models.json`. psi never prints
them in `/session`, and refuses `!command` credential values without running
them. Codex and OpenAI OAuth tokens refresh in place with a Pi-compatible
directory lock. OpenAI refresh can update the shared `auth.json` through that
lock and atomic replacement. ChatGPT sign-in stores a stable installation UUID
as `deviceId` in the user `settings.json`; it identifies the installation to
OpenAI and is not a token. The authorization link is printed in the terminal.
Callback codes, manual pasted redirects and codes, device user codes, and
tokens never enter session files or chat; only the harmless `/login openai` or
`/login openai-codex` command can remain in editor recall. The Codex manual
field is masked, and pasted bytes are wiped after the submit call.

Interactive API-key login masks the key and excludes it from conversation history
and prompt recall. It does not check the key with the provider. Keys remain
unencrypted in `auth.json`. New auth files use mode `0600`, and new parent
directories use mode `0700` on Unix. API-key login and `/logout` preserve an existing
`auth.json` symlink. They resolve the link under the shared Pi lock, atomically
replace its regular-file target, and preserve the link text, target mode,
unrelated entries, and unknown fields. Broken, cyclic, and nonregular targets
fail closed. psi rechecks the logical target and file identity before staging
and immediately before replacement. It refuses a change observed by those
checks; a retarget after the final check remains a filesystem race and is not
made atomic. Codex login, refresh, and `/logout` use the same logical-lock and
resolved-target rule. `/logout` also takes Pi's resolved-target lease when it
differs from the logical lease, and both acquisitions share a five-second
budget. For OAuth logout, psi checks that the document entries and permission
bits still match the original read before staging and again before replacement.
`/logout` removes the selected stored API key or OAuth credential, not
environment variables or `models.json` credentials. An API-key logout removes
the stored copy only; it does not revoke the key at the provider. ChatGPT
sign-in and refresh refuse to write through an `auth.json` symlink.

OAuth logout sends one best-effort JSON request to the fixed
`https://auth.openai.com/oauth/revoke` endpoint. It sends a nonblank refresh
token when the provider has a usable client ID, otherwise a nonblank access
token. It does not follow redirects, retry, or read the response body. The
request has a ten-second limit, separate from the five-second lock budget. A
rejected request still permits local deletion and is reported as unconfirmed.
The transport closes and wipes the application's mutable request buffer.
Decoded strings and copies made within the standard library are not wiped by
psi. A 2xx response does not prove that the issuer will reject a refresh token
or that already-issued access tokens have expired.

Interactive quota indicators make periodic best-effort requests to fixed
provider endpoints: ChatGPT for `openai-codex`, Z.AI for `zai`, and OpenCode
for `opencode-go`. Codex reads its selected OAuth entry locally, never
refreshes or writes credentials, and never uses direct-use OpenAI credentials
or an API-key fallback. Z.AI and OpenCode use the API key installed in the
active built-in inference client, without reading a separate OpenCode auth
file. These requests bypass proxies, refuse redirects, and send no conversation
content. Header strings and copies inside the HTTP stack cannot be wiped by
psi; no response body or credential is logged.

The `/usage` panel and `psi usage --provider <id> [--json] [--allow-custom-endpoint]`
send at most one GET per manual lookup. They use the fixed
[provider endpoints](providers.md#provider-usage). They do not use proxies,
follow redirects, retry, refresh OAuth, or write credentials. Each lookup
has a ten-second deadline and a 64 KiB decoded body limit. A local file
operation can finish after the deadline. Psi discards late results.

**Protect gateway credentials.** A gateway key can belong to another service.
For a custom inference URL, confirm only if the official provider can receive
the selected credential. The **Send once** choice and `--allow-custom-endpoint`
authorize one lookup. Neither option sends a request to the gateway.

Reports omit credentials, headers, raw bodies, account IDs and key labels.
The panel does not send reports to the model. Protect redirected CLI output
as account data.

Windows identity checks use an open handle to capture the file ID before a
replacement can affect a later comparison. The file must allow read access.
For a new file, its parent directory must allow read access instead.
If inspection fails, psi aborts the auth operation.

Interactive key entry and selected auth writes keep secret data in mutable
bytes where practical. Secret cursor navigation follows the normal editor's
Unicode line-break and cursor-ownership rules without rendering plaintext.
Only mask characters enter the secret display path. psi wipes retired
application-owned buffers with an explicit clear followed by
`runtime.KeepAlive`, including vacated ranges and fully retired allocations.
These wipes resist removal of the explicit clear in
the optimized path. They do not provide complete process-memory erasure. Go
runtime, standard-library JSON, HTTP, provider credential strings, terminal
mask rendering, and other required boundaries can retain copies outside psi's
control. Manual callback parsing necessarily makes string copies for `net/url`,
the query parser, and the form-encoded exchange request. The callback listener
is loopback-only. Codex authorization links and device codes appear only in
the login panel, not in chat or session data. The device code is not copied
to the clipboard. The system does not lock memory or protect against a
hostile local process inspecting the process.

Session files record prompts, tool calls, tool output, and file contents shown
to the model. Treat a session file as sensitive as the work it describes.
On Unix, new session directories and missing parents use mode `0700`. This
includes the agent directory when startup creates it. Existing directory
modes stay unchanged.

## Profiling files

A `profile` build writes traces and requested heap profiles under `psi-profile-*` in the launch directory. Captures can reveal source paths, stacks and timing. This includes incomplete `.partial` files. The editor can retain commands and paths in history or scrollback. Psi does not add capture diagnostics to model requests or session messages. Tools with file access can still read the files.

Use a private launch directory outside shared or version-controlled folders. Do not publish captures. Psi requests directory mode `0700` and file mode `0600`. These modes do not guarantee Windows ACLs. Check access permissions on Windows. Psi checks the directory identity before creating files. Before publishing a capture, Psi checks the directory again and verifies the file identity and size. It leaves the `.partial` file in place if the destination already exists or the filesystem does not support a no-overwrite rename. Keep other writers out of the directory. The checks cannot prevent later changes to the source path or detect every change to file contents.

## What leaves the process

Model requests contain the system prompt, the active branch, and the tool
definitions. OpenAI Codex and ChatGPT sign-in and OAuth refresh contact
OpenAI. The web tools contact the configured SearXNG
or Exa endpoint and fetch requested pages directly. A readable fetch may also
send the validated target URL to a configured self-hosted Crawl4AI service.
Query strings and fragments reach that service. It resolves and fetches the
target from its own network, so its DNS, redirect, and outbound rules can
differ from psi's. See [Web access](web.md#network-guard) for address checks.
Commands run by the `bash` tool can make their own network connections. The
native Phi bridge is a local Unix socket that publishes lifecycle and state.
Transcript-search requests can return excerpts of visible conversation text to
Phi. In RPC mode, prompts, responses, and tool results are also written to stdout.
Treat the controlling process as trusted.

There is no telemetry, no automatic upload, and no hosted service.
