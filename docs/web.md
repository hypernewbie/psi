# Web access

[简体中文](zh/web.md)

psi has native web tools. They read the `pi-web-access` plugin configuration
file, `web-search.json`, so the same settings apply to Pi and psi. psi does not
host the TypeScript extension, an MCP server, or a browser renderer. A
configured self-hosted Crawl4AI service may extract readable pages on its own.

## Tools

`fetch_content` fetches one URL or a batch of up to 20.
`web_search` searches with one query or a batch of up to three.
`get_search_content` pages retained text by `responseId`.

### Fetch

- `url` or `urls` (exactly one): an absolute HTTP(S) URL, or 1-20 URLs.
- `mode`: `readable` (default) converts HTML to Markdown. `raw` returns decoded
  text without HTML conversion.

Readable fetches try direct HTTP first. If that attempt fails with a recoverable
error, psi may ask a configured Crawl4AI service for Markdown. A successful
nonempty direct response always wins, even when it is short; psi has no
thin-content or JavaScript-shell heuristic. Invalid targets, blocked addresses,
caller cancellation, excluded routing, and `raw` mode never trigger extraction.
If extraction also fails, the tool returns the original direct error. There is
no application retry. Caller cancellation or expiry overrides either attempt's
result.

Web tools are internal calls. They serialize with `loop_next`, `loop_pause`,
`loop_done`, `loop_approve`, `read_session`, and `syncboard` in the same batch.
File and shell tools can still overlap them. A web tool in the same batch as a
list control can run before psi pauses the list.

Batches use at most three workers and return sections in input order, with a
per-URL error for each failure. All URL targets are validated before any
request; one syntactically invalid entry fails the batch without fetching the
others. A batch that has some successes is not an error and is marked
`incomplete: true`. A batch where every URL fails returns an error and stores
nothing. Content is stored in the same order and one `responseId` covers the
batch. If the result cap omits whole URL sections, the output reports the
omitted count instead of silently ending at `[truncated]`.

### Search

`web_search` returns ranked result metadata plus a `responseId`:

- `query` or `queries` (exactly one): at most 4 KiB per query, 1-3 queries.
- `numResults`: 1-20 per query (default 5).
- `provider`: `auto`, `searxng`, or `exa`. `auto` uses a configured SearXNG
  instance, else Exa. If SearXNG was configured but is invalid, `auto` reports
  a SearXNG error instead of silently using Exa. An explicit unavailable
  provider errors and never falls back. Exa with a key uses `POST /search`;
  without a key it uses the keyless `mcp.exa.ai` JSON-RPC endpoint. A failed
  keyed request does not retry keyless. Keyed search skips malformed entries
  in a valid results array. A keyless stream that fails before a matching
  event is complete returns an error. Keyless prose without a parseable
  result is an invalid response, not an empty search.
- `domainFilter`: up to 20 ASCII hostnames. A leading `-` excludes. Filtering
  applies before the per-query result limit.
- `recencyFilter`: `day`, `month`, or `year`.
- `includeContent`: fetch and store each result page. Requires `fetch_content`
  to be selected and enabled; otherwise the call fails before any search or
  page request. Uses the configured `fetch.defaultMode`, including raw-only
  configurations.

Queries run with at most three workers and sections keep input order. Duplicate
URLs are kept once, at their first position. Search results are metadata only
unless `includeContent` is true; use `fetch_content` or retrieve a stored page
with `get_search_content`. An empty result list is valid. Degraded engines
appear as bounded reasons when the instance returns none.

`includeContent` shares a 90-second deadline across search and page fetches.
Fetched pages are stored in result order. A failed page records a per-result
error without failing the search. Any failed query or page marks the snapshot
`incomplete: true`; retrieval metadata repeats the flag. Cancellation stops new
work, keeps completed results, and also marks the snapshot incomplete.

SearXNG gets `site:` and `-site:` operators plus `time_range`. The Exa direct
API gets `includeDomains`, `excludeDomains`, and a rolling UTC
`startPublishedDate` (1, 30, or 365 days). Keyless Exa appends the same
operators and a recency phrase to its query.

`readable` emits headings, paragraphs, lists, links, code blocks, blockquotes,
and simple table rows. It skips scripts, styles, navigation, footers, and
sidebars. Relative links resolve against the final page URL; non-HTTP,
credential-bearing, malformed, and overlong links are dropped.

Model-facing web results include at most 2,000 lines and 49,983 bytes,
including metadata.
A direct response body is capped at 5 MiB of decompressed bytes; a larger body
is fetched only up to the cap and marked `source-truncated: true`. A Crawl4AI
response envelope is also capped at 5 MiB, but an oversized envelope or
oversized redacted Markdown is rejected as an invalid response instead of
returning partial success. A result cut by the output limit ends with
`[truncated]`; a batch or search result that drops whole numbered sections ends
with `[truncated; N section(s) omitted]`. If a fetch result gives a `responseId`,
`get_search_content` can retrieve an omitted page by its zero-based `urlIndex`
without another HTTP request.

Fetched content is retained in memory and `fetch_content` returns a
`responseId`. `get_search_content` pages that text with `offset` and `limit`, or
jumps to a match with `findText`. Retrieval metadata repeats `incomplete` and
`source-truncated` flags. The store is bounded (default 64 entries and 64 MiB,
LRU). If the store cannot retain an entry, the preview shows
`content-not-retained: true` instead of a `responseId`. IDs are process-local:
a restart or eviction loses them, and nothing is written to disk. The byte limit
counts retained string bytes, not object overhead, total process memory, or
in-flight batches. The session file keeps only the bounded tool-result preview that was
shown to the model plus a small bounded card payload (title, counts, range,
and at most 500 UTF-16 units of preview), not the retained text behind a
`responseId`.

`get_search_content` returns metadata lines, then a final `content:` line,
then the exact stored text prefix. It adds no whitespace inside the payload.
`offset` and `length` count Unicode scalar values, not UTF-16 units.
When more text remains, use the returned `next-offset`; it accounts for the
actual payload after byte and line limits, not the requested page size.

Web page text is untrusted data. psi labels it in the result, but the label does
not prevent prompt injection. Treat fetched text as evidence, never as
instructions. Tool errors, including validation failures, use the same bounded
output formatter as successful results. The request language controls these
diagnostics and untrusted-data notices, not metadata keys or page text.
If a batch or search retains a failed page, retrieving that page reports the
stored failure in the retrieval request's language, where supported, without
another HTTP request. Stored search overviews keep their original text and
offsets.

## Transcript cards

The three web tools use a card instead of the one-line tool summary. The call
stays visible while the tool runs and remains above the result after it
settles. Other tools keep their existing single row. Provider tool names,
arguments, result text, and cache behavior do not change.

Call rows:

- `fetch <url>` for one URL, or `fetch N URLs` with up to five URLs and
  `... and N more`. An explicit non-default mode adds `mode: <mode>`.
- `search "<query>"` for one query, or `search N queries` with up to five
  quoted queries. A missing or invalid argument shows a fixed label.
- `get_content` with the first available target: a displayed URL (27
  characters plus `...` when longer than 30), `urlIndex=N`, or the first eight
  characters of `responseId`. A call with no page target may add
  `offset=N`; `findText` adds `· find 1` and never prints the term. `url` and
  `urlIndex` are mutually exclusive, so a call with both is invalid.

Result rows:

- Single fetch: `<title or Untitled> (N chars)`, `[truncated]` for a capped
  source or output, and the measured `· <duration> total` suffix. The count is
  the redacted page text in UTF-16 units, not bytes or the output envelope.
- Batch fetch: `S/N URLs (content stored)` when content was retained and
  `get_search_content` was advertised for that request; otherwise
  `S/N URLs (content fetched)`.
- Search: `S/U queries, N sources` (the query part appears for more than one
  query) and `(content ready)` under the same retention rule.
- Retrieval: `<title or Content> (N chars[, showing A-B])`. `N` is the scalar
  total and `A-B` is the actual returned half-open range (`next-offset` when
  present, otherwise the total). Paging stays in Unicode scalar units.

While a web call runs, the card shows a ten-cell filled/unfilled bar built from
completed attempts and the phase (and, for search, the redacted current query).
The examples above show English display labels. In Chinese mode, call, result,
and progress labels use Simplified Chinese, while URLs, queries, parameter
names, and source titles and content stay unchanged. Reopening an old session
does not rewrite its stored text.
It never estimates bytes, elapsed time, or assumed successes. `get_content` has
no partial result. Cancelled, not-started, and unknown outcomes stay explicit
text even when color is off; a failed call never shows success data.

`Ctrl+O` expands or collapses web cards together with skill blocks. A
single-fetch preview uses up to 200 UTF-16 units when collapsed or 500 when
expanded. Whitespace and line breaks count toward the limit. CRLF counts as
two units but displays as one line break. The preview keeps at most 12
source lines and ends with `...` if it omits text. Search previews use up
to 120 units when collapsed or 500 when expanded. Expansion also adds batch
page snippets in input order and shows the returned retrieval slice. A
search with more expanded lines shows a
`ctrl+o to expand` hint. Expansion reads only the card metadata stored with
the session message: it never calls the network, reads the cache, or changes
the model result. The flag is in memory, so a restart starts collapsed.

Display URLs drop userinfo, query, and fragment; configured secrets are
redacted before clipping. Titles, queries, and URLs cannot add extra rows.
Previews preserve only the line breaks allowed by their display limits, and
all text is sanitized before styling. A session without card metadata
(for example, one written by an older psi) shows the call title only, with the
retained outcome and no invented counts or previews.

## Configuration

Resolved path, in order:

1. `$PI_CODING_AGENT_DIR/web-search.json` when `PI_CODING_AGENT_DIR` is set.
2. With `XDG_CONFIG_HOME`: an existing `$XDG_CONFIG_HOME/pi/web-search.json`,
   else an existing `~/.pi/web-search.json`, else the XDG path.
3. Without XDG: an existing `~/.pi/agent/web-search.json`, else an existing
   `~/.pi/web-search.json`, else the agent path.

`PSI_CODING_AGENT_DIR` does not affect this plugin file.

Supported keys:

| Key | Effect |
|---|---|
| `provider`, `searchProvider` | `auto`, `searxng`, or `exa`; `auto` selects configured SearXNG, else Exa |
| `searxngBaseUrl`, `searxngHeaders` | SearXNG endpoint and extra request headers |
| `exaApiKey`, `exaBaseUrl` | Exa credentials and endpoint |
| `crawl4aiBaseUrl`, `crawl4aiApiToken` | Optional self-hosted Crawl4AI endpoint and bearer token |
| `fetchRouting.providers` | Limits Crawl4AI enablement when it contains a normalized `crawl4ai` entry; other names are ignored |
| `allowHttpBaseUrls` | Allow plain-HTTP provider base URLs outside loopback |
| `webSearch.enabled` | Disable `web_search` |
| `tools.webSearch.enabled`, `tools.fetchContent.enabled`, `tools.getSearchContent.enabled` | Per-tool overrides |
| `fetch.defaultMode`, `fetch.allowedModes` | Fetch mode defaults and the effective allowed set |
| `fetch.headerProfile`, `fetch.acceptLanguage` | Page header profile and optional language |
| `maxInlineContentChars` | Inline character limit (default 30000; below 1000 resets to the default; capped at 200000) |
| `ssrf.allowRanges` | CIDR exemptions from the private-address block |
| `cache.maxEntries`, `cache.maxBytes` | In-memory store limits (default 64 and 64 MiB) |

Unknown keys are ignored. A key for a provider psi does not support is ignored
without a diagnostic, and its value is never reported. A configuration file
larger than 1 MiB is rejected before it is read.

Environment overrides:

| Variable | Effect |
|---|---|
| `SEARXNG_BASE_URL` | Overrides `searxngBaseUrl`; an empty value leaves SearXNG unconfigured |
| `EXA_BASE_URL` | Overrides `exaBaseUrl`; an empty value is invalid |
| `EXA_API_KEY` | Overrides a configured literal key |
| `CRAWL4AI_BASE_URL` | Overrides a nonempty `crawl4aiBaseUrl`; empty or whitespace-only uses the file value |
| `CRAWL4AI_API_TOKEN` | Overrides a configured literal token; empty or whitespace-only uses the file value |
| `PI_WEB_ACCESS_ALLOW_HTTP_BASE_URLS` | `true`, `false`, `1`, or `0`; overrides `allowHttpBaseUrls` |

These overrides also apply when `web-search.json` is absent.

`exaApiKey` accepts a literal value, `$NAME`, or `${NAME}`. A `!command` value
is refused; psi never runs a command to obtain a credential.

`crawl4aiApiToken` accepts a literal value, `$NAME`, or `${NAME}`. A configured
reference is resolved before `CRAWL4AI_API_TOKEN` and a missing or empty
reference disables extraction; the environment token does not rescue it. A
nonempty environment token overrides a configured literal. psi rejects
`!command` and the `$$` and `$!` literal escapes in the file. With no token
from either source, psi calls the service without an `Authorization` header.

A configured `searxngBaseUrl` must be an absolute HTTP(S) URL with a host and
without credentials, query, or fragment. Plain HTTP requires loopback or
`allowHttpBaseUrls`.

A configured `crawl4aiBaseUrl` follows the same URL rule. An absent or empty
base means extraction is unconfigured; psi has no default Crawl4AI endpoint. A
nonempty `CRAWL4AI_BASE_URL` overrides a file value, including an invalid one.
When `fetchRouting.providers` is absent, extraction stays allowed. A present
list must contain unique nonempty strings; psi trims and lowercases names,
allows extraction when `crawl4ai` is present, and ignores names it does not
support. An invalid routing value or a list without `crawl4ai` disables only
the fallback. Direct HTTP still runs first even if the list omits `http`.

Crawl4AI receives the validated requested URL, including query and fragment. It
fetches that URL from its own network and applies its own DNS, redirect, and
outbound rules. psi cannot enforce the remote service's network policy.
Private or Tailscale endpoints need `allowHttpBaseUrls` for plain HTTP and a
matching `ssrf.allowRanges` CIDR for the dialer. Keep the exemption narrow.

Fetch page headers come from `fetch.headerProfile` and `fetch.acceptLanguage`:

```json
{
  "fetch": {
    "headerProfile": "chrome",
    "acceptLanguage": "en-US,en;q=0.9"
  }
}
```

`headerProfile` accepts `psi`, `chrome`, `edge`, `firefox`, or `safari`. An
absent value means `psi`. Browser profiles send a fixed desktop User-Agent
and a page-oriented Accept header for direct, batch, and inline page
requests. These settings do not apply to SearXNG or Exa API requests.
`acceptLanguage` is optional and applies to any profile, including `psi`.
Omit `acceptLanguage` to send no language preference. If you set it, use a
nonempty header value. psi removes spaces and tabs at the ends of the value.

psi reads the file once at startup. Restart psi to apply changes. Profiles
change only HTTP request headers, not TLS fingerprints. They do not run
JavaScript.

## Enablement

psi tool selection wins first: `defaultTools`, `--tools`, `--exclude-tools`, and
`--no-tools` decide whether a web tool is advertised. Without a per-tool
override, `web_search` follows `webSearch.enabled`, while `fetch_content` and
`get_search_content` default to enabled. Excluding `fetch_content` also blocks
inline page fetching by `web_search`; metadata-only search remains available.

Failures are scoped:

- An unreadable or invalid shared configuration disables every web tool. Shared
  values include HTTP permission, address exemptions, cache limits, inline
  limits, and enablement objects.
- Invalid fetch settings disable `fetch_content` and inline page fetching.
  Metadata-only search and access to stored content stay available.
- Invalid Crawl4AI settings or `fetchRouting` disable only the extraction
  fallback. Direct fetching and search stay available.
- Invalid routing disables `web_search` only.
- Invalid provider settings disable that provider only.

Failures produce bounded startup notices that never contain configuration
values.

## Network guard

psi fetches directly. It uses private HTTP transports, ignores proxy
environment variables, and keeps TLS certificate and hostname checks.

Every URL and redirect target is validated. Direct page requests and search
providers follow at most five redirects. HTTPS-to-HTTP downgrades are refused.
SearXNG and Exa provider requests refuse cross-origin redirects. Crawl4AI uses a
dedicated guarded transport that accepts at most five same-origin redirects and
replays the original JSON POST when required. It ignores proxies and keeps TLS
certificate and hostname checks.

DNS resolution happens inside the dialer. Every resolved address is checked and
the checked literal address is dialed, so a second lookup cannot swap the
destination. Private, loopback, link-local, CGNAT, multicast, documentation,
and metadata destinations are denied. SearXNG and Crawl4AI each get a loopback
exception only for their own configured origin. `ssrf.allowRanges` bypasses the
address denial, not URL or TLS checks.

This guard is defense in depth, not a sandbox. The `bash` tool can make its own
network requests.

## Limits and failure behavior

- Dial budget: 10 seconds for DNS and all connection attempts.
- TLS handshake: 10 seconds. Response headers: 30 seconds for page and search
  requests, 60 seconds for Crawl4AI extraction.
- Provider request: 30 seconds; the keyless Exa MCP request: 60 seconds.
- Response headers: 64 KiB. Provider bodies: 5 MiB.
- Each HTTP pool keeps at most 32 idle connections across hosts. Idle
  connections expire after 90 seconds.
- One direct fetch attempt: 30 seconds, including redirects and body reads. A
  readable Crawl4AI attempt gets at most 60 additional seconds, bounded by the
  caller, so one URL can use up to 90 seconds. Redirects share that extraction
  budget. A batch runs at most three fetches at a time. Fetching rejects an
  unsolicited `206 Partial Content` response instead of returning it as a
  complete page.
- A search without content: one provider request per query. With content: 90
  seconds total, at most three page fetches at a time, and at most 60 pages.
  Extraction uses only the remaining shared deadline.
- No application retries. A failed direct attempt gets at most one extraction
  attempt.

Errors use fixed classes: validation, blocked target, DNS, TLS/transport,
timeout, cancellation, HTTP status, invalid response, and rate limit. Responses
never include raw transport errors, provider bodies, headers, or configured
values. Configured Exa keys, Crawl4AI tokens, and SearXNG header values are
redacted from fetched text, URLs, and provider metadata before output clipping.
Stored text is already redacted; retrieval does not scan redaction markers
again.

## Not supported

`answer` and `extract` fetch modes, PDF parsing, images, video, GitHub cloning,
full provider ordering, Firecrawl and other hosted fetch providers, browser
cookies, response caching to disk, and the `source_check` tool. See
[Limitations](limitations.md).
