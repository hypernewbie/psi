# 网页访问

[English](../web.md)

psi 内置网页工具。这些工具读取 `pi-web-access` 插件的配置文件 `web-search.json`，与 Pi 共用设置。psi 不运行 TypeScript 扩展、MCP 服务器或浏览器渲染器。配置了自托管 Crawl4AI 服务时，该服务可以独立提取页面正文。

## 工具

`fetch_content` 抓取一个 URL，或批量抓取最多 20 个。`web_search` 使用一条查询，或批量使用最多三条。`get_search_content` 根据 `responseId` 分页读取保留的文本。

### 抓取

- `url` 或 `urls`（必须且只能提供一个）：一个绝对 HTTP(S) URL，或包含 1 至 20 个 URL 的列表。
- `mode`：`readable`（默认）将 HTML 转为 Markdown。`raw` 返回解码文本，不转换 HTML。

可读模式先尝试直接 HTTP。发生可恢复错误时，psi 可以向配置的 Crawl4AI 服务请求 Markdown。只要直接请求成功且正文非空，就采用它，即使正文很短。psi 不判断正文是否太少或是否仅含 JavaScript 页面框架。目标无效、地址被阻止、调用方取消、路由禁用或使用 `raw` 模式时，不会尝试提取。如果提取也失败，工具返回最初的直接请求错误。不在应用层重试。调用方取消或超时优先于两次尝试的结果。

网页工具是内部调用。同一批次中，它们与 `loop_next`、`loop_done`、`loop_approve`、`read_session` 和 `syncboard` 调用依次执行；内置文件和 shell 工具仍可与它们重叠执行。

每批最多使用三个并行工作单元。结果按输入顺序分段，每个失败的 URL 均有单独错误。发出任何请求前先验证所有 URL。只要有一项语法无效，就拒绝整个批次，不抓取其他项。如果部分成功，批次不报整体错误，并标记 `incomplete: true`。如果全部失败，则报错且不保存内容。内容按原顺序保存，一个 `responseId` 对应整个批次。如果结果上限导致省略完整的 URL 分段，则报告省略数量，而不是只显示 `[truncated]`。

### 搜索

`web_search` 返回按排名排列的结果元数据和一个 `responseId`：

- `query` 或 `queries`（必须且只能提供一个）：1 至 3 条查询，每条最多 4 KiB。
- `numResults`：每条查询返回 1 至 20 项，默认 5 项。
- `provider`：`auto`、`searxng` 或 `exa`。`auto` 优先使用已配置的 SearXNG，否则使用 Exa。如果 SearXNG 已配置但设置无效，`auto` 报 SearXNG 错误，不会静默改用 Exa。显式选择的提供商不可用时直接报错，不使用备用提供商。Exa 有密钥时使用 `POST /search`，无密钥时使用 `mcp.exa.ai` 的 JSON-RPC 端点。带密钥的请求失败时，不改用无密钥方式重试。带密钥的搜索会跳过有效结果数组内格式不正确的条目。无密钥的流在匹配事件完成前中断时，返回错误。无密钥请求返回的文字无法解析为结果时，视为无效响应，不视为空结果。
- `domainFilter`：最多 20 个 ASCII 主机名。前缀 `-` 表示排除。先应用过滤，再限制每条查询的结果数。
- `recencyFilter`：`day`、`month` 或 `year`。
- `includeContent`：抓取并保留各结果页面。要求已选择且启用 `fetch_content`；否则在发出任何搜索或页面请求前失败。使用配置的 `fetch.defaultMode`，也支持仅 `raw` 的配置。

查询最多并行执行三条，分段保持输入顺序。重复 URL 只保留首次出现的位置。除非 `includeContent` 为 true，搜索结果只有元数据。可以使用 `fetch_content`，或用 `get_search_content` 读取已保存的页面。空结果列表有效。实例未返回任何结果时，会显示长度受限的搜索引擎异常原因。

启用 `includeContent` 时，搜索和页面抓取共用 90 秒截止时间。页面按结果顺序保存。单个页面失败只在对应结果中记录错误，不使搜索失败。查询或页面抓取任一项失败，都会将快照标记为 `incomplete: true`；读取元数据也显示此标记。取消时不再开始新任务，保留已完成的结果，并将快照标记为不完整。

SearXNG 接收 `site:` 和 `-site:` 运算符及 `time_range`。Exa 直接 API 接收 `includeDomains`、`excludeDomains` 和按 UTC 滚动计算的 `startPublishedDate`（1、30 或 365 天）。无密钥 Exa 会将相同的运算符和表示时间范围的文字附加到查询中。

`readable` 输出标题、段落、列表、链接、代码块、引用和简单表格行，跳过脚本、样式、导航、页脚和侧栏。按页面最终 URL 解析相对链接。跳过非 HTTP、含凭据、格式无效或过长的链接。

发送给模型的结果（含元数据）最多 2,000 行且不超过 49,983 字节。直接响应的正文最多读取解压后的 5 MiB；正文更大时只读取到上限，并标记 `source-truncated: true`。Crawl4AI 响应封装也有 5 MiB 上限；封装过大，或脱敏后的 Markdown 过大时，视为无效响应，不返回部分结果。输出达到上限时以 `[truncated]` 结尾。批量抓取或搜索省略完整的编号分段时，以 `[truncated; N section(s) omitted]` 结尾。抓取结果提供 `responseId` 时，可用 `get_search_content` 和从零开始的 `urlIndex` 读取被省略的页面，无需再次发出 HTTP 请求。

抓取的内容保留在内存中，`fetch_content` 返回 `responseId`。`get_search_content` 使用 `offset` 和 `limit` 分页，也可以使用 `findText` 跳到匹配项。读取元数据会重复显示 `incomplete` 和 `source-truncated`。内存存储有限，默认 64 个条目和 64 MiB，按最近最少使用淘汰。无法保留条目时，预览显示 `content-not-retained: true`，不返回 `responseId`。ID 仅在当前进程内有效，重启或条目被淘汰后丢失，不写入磁盘。字节上限只计算保留的字符串，不包含对象开销、进程总内存或进行中的批次。会话文件只保存模型看到的受限工具结果预览，以及小型限长卡片数据（标题、计数、范围和最多 500 个 UTF-16 单元的预览），不包含 `responseId` 对应的完整保留文本。

`get_search_content` 先返回元数据，最后一行元数据为 `content:`，后面按原样返回已保存文本的前缀。工具不会在正文中添加空白。`offset` 和 `length` 按 Unicode 标量值计数，不是 UTF-16 单元。有剩余文本时，使用返回的 `next-offset` 继续；该值以行数和字节上限之后实际返回的正文为准，不按请求的分页长度计算。

网页文字是不可信的数据。psi 会在结果中标记，但标记不能阻止提示词注入。将抓取内容用作证据，绝不要当成指令。工具错误（含验证失败）与成功结果使用同一限长格式。诊断和不可信数据提示使用本次请求语言；元数据键和页面正文不变。批量抓取或搜索保留失败结果时，读取该页会在支持的情况下按读取请求的语言报告失败，不重新发送 HTTP 请求。已保存的搜索概览及其偏移量不变。

## 记录卡片

三个网页工具使用卡片代替单行摘要。工具运行期间保留调用信息，结束后调用信息仍显示在结果上方。其他工具保持单行显示。卡片显示方式不改变提供商收到的工具名、参数、结果文本或缓存行为。

调用行：

- 单个 URL 显示 `抓取 <url>`。批量请求显示 `抓取 N 个 URL`，最多列出五个 URL，剩余项以 `…… 另有 N 项` 表示。明确指定非默认模式时，附加 `模式：<mode>`。
- 一条查询显示 `搜索 "<query>"`，多条时显示 `搜索 N 项查询`，最多列出五条带引号的查询。参数缺失或无效时显示固定标签。
- `读取内容` 按优先级显示首个可用目标：URL（超过 30 个字符时只显示 27 个字符和 `...`）、`urlIndex=N` 或 `responseId` 的前八个字符。未指定页面目标时可附加 `offset=N`。`findText` 附加 `· 查找 1 项`，不显示查找项。`url` 和 `urlIndex` 互斥，同时使用时调用无效。

结果行：

- 单页抓取：`<标题或无标题>（N 字符）`。源内容或输出达到上限时显示 `［已截断］`，并附上实测耗时 `· 总耗时 <duration>`。计数是脱敏后页面正文的 UTF-16 单元数，不是字节数，也不含输出封装。
- 批量抓取：内容已保留且此次请求声明了 `get_search_content` 时显示 `S/N 个 URL（内容已保存）`，否则显示 `S/N 个 URL（内容已获取）`。
- 搜索：`S/U 项查询, N 个来源`，只有多条查询时才显示查询计数。在相同的保留条件下，附加 `（内容已就绪）`。
- 读取：`<标题或内容>（N 字符，显示 A-B）`。`N` 是标量总数，`A-B` 为实际返回的半开区间，结束位置为 `next-offset`，没有该字段时为总数。分页始终按 Unicode 标量值处理。

网页工具运行时，卡片显示十格进度条，根据已完成的尝试和当前阶段填充。以上是中文模式的显示标签；URL、查询、参数名、源标题和正文保持原样。重新打开旧会话不会改写已存文本。搜索还显示脱敏后的当前查询。进度条不估算字节数、耗时或假定成功数。`get_search_content` 不提供部分进度结果。即使关闭颜色，已取消、未开始和结果未知仍会显示明确文字。失败的调用不显示成功数据。

`Ctrl+O` 同时展开或折叠网页卡片和技能块。单页抓取预览折叠时最多 200 个 UTF-16 单元，展开时最多 500。空白和换行计入上限。CRLF 计为两个单元，显示为一个换行。预览最多保留源内容中的 12 行，省略时以 `...` 结尾。搜索预览折叠时最多 120 个单元，展开时最多 500。展开时还按输入顺序显示批量抓取的页面片段，以及读取操作实际返回的范围。搜索有更多可展开的行时，显示按 `Ctrl+O` 展开的提示。展开只读取会话消息中已保存的卡片元数据，不访问网络、不读缓存，也不改变模型收到的结果。展开状态仅在内存中保留，重启后恢复折叠。

显示 URL 时移除用户信息、查询字符串和片段；先对配置中的秘密值脱敏，再截断。标题、查询和 URL 无法添加额外显示行。预览只保留显示限制允许的换行，所有文字在应用样式前都会清理。没有卡片元数据的会话（例如早期 psi 写入的会话）只显示调用标题和保留的结果状态，不补造计数或预览。

## 配置

配置路径按以下顺序解析：

1. 设置 `PI_CODING_AGENT_DIR` 时，使用 `$PI_CODING_AGENT_DIR/web-search.json`。
2. 设置 `XDG_CONFIG_HOME` 时，依次查找现有的 `$XDG_CONFIG_HOME/pi/web-search.json` 和 `~/.pi/web-search.json`；都不存在则使用 XDG 路径。
3. 未设置 XDG 时，依次查找现有的 `~/.pi/agent/web-search.json` 和 `~/.pi/web-search.json`；都不存在则使用代理目录中的路径。

`PSI_CODING_AGENT_DIR` 不影响此插件文件。

| 设置键 | 作用 |
|---|---|
| `provider`, `searchProvider` | `auto`、`searxng` 或 `exa`；`auto` 优先选已配置的 SearXNG，否则选 Exa |
| `searxngBaseUrl`, `searxngHeaders` | SearXNG 端点和附加请求头 |
| `exaApiKey`, `exaBaseUrl` | Exa 凭据和端点 |
| `crawl4aiBaseUrl`, `crawl4aiApiToken` | 可选的自托管 Crawl4AI 端点和 Bearer 令牌 |
| `fetchRouting.providers` | 包含规范化后的 `crawl4ai` 时允许使用 Crawl4AI；其他名称忽略 |
| `allowHttpBaseUrls` | 允许回环地址之外的普通 HTTP 提供商 URL |
| `webSearch.enabled` | 禁用 `web_search` |
| `tools.webSearch.enabled`, `tools.fetchContent.enabled`, `tools.getSearchContent.enabled` | 按工具覆盖启用状态 |
| `fetch.defaultMode`, `fetch.allowedModes` | 抓取默认模式和实际允许的模式集合 |
| `fetch.headerProfile`, `fetch.acceptLanguage` | 页面请求头配置和可选的语言值 |
| `maxInlineContentChars` | 内联字符数上限；默认 30000，低于 1000 时恢复默认值，最高 200000 |
| `ssrf.allowRanges` | 私有地址限制的 CIDR 例外 |
| `cache.maxEntries`, `cache.maxBytes` | 内存存储上限，默认 64 项和 64 MiB |

忽略未知的键。对于不支持的提供商，忽略对应的键，不报告诊断或设置值。配置文件超过 1 MiB 时，在读取前拒绝。

环境变量覆盖：

| 变量 | 作用 |
|---|---|
| `SEARXNG_BASE_URL` | 覆盖 `searxngBaseUrl`；空值使 SearXNG 处于未配置状态 |
| `EXA_BASE_URL` | 覆盖 `exaBaseUrl`；空值无效 |
| `EXA_API_KEY` | 覆盖配置中的字面密钥 |
| `CRAWL4AI_BASE_URL` | 覆盖非空的 `crawl4aiBaseUrl`；空值或只有空白时使用文件值 |
| `CRAWL4AI_API_TOKEN` | 覆盖配置中的字面令牌；空值或只有空白时使用文件值 |
| `PI_WEB_ACCESS_ALLOW_HTTP_BASE_URLS` | `true`、`false`、`1` 或 `0`；覆盖 `allowHttpBaseUrls` |

`web-search.json` 不存在时，这些覆盖仍生效。

`exaApiKey` 接受字面值、`$NAME` 或 `${NAME}`。拒绝 `!command`，psi 不执行命令以获取凭据。

`crawl4aiApiToken` 接受字面值、`$NAME` 或 `${NAME}`。先解析文件中的引用，再考虑 `CRAWL4AI_API_TOKEN`。引用缺失或为空时禁用提取；不能用环境令牌恢复。非空环境令牌覆盖配置中的字面令牌。psi 拒绝文件中的 `!command` 和 `$$`、`$!` 字面转义。两种来源都没有令牌时，调用服务不发 `Authorization` 请求头。

配置的 `searxngBaseUrl` 必须是含主机名的绝对 HTTP(S) URL，不含凭据、查询字符串或片段。普通 HTTP 要求使用回环地址或启用 `allowHttpBaseUrls`。

`crawl4aiBaseUrl` 遵循同一 URL 规则。缺失或为空时表示未配置提取服务；psi 没有默认 Crawl4AI 端点。非空的 `CRAWL4AI_BASE_URL` 可以覆盖文件值，包括无效值。没有 `fetchRouting.providers` 时，仍允许提取。显式列表必须包含唯一的非空字符串；psi 删除名称两端空白并转为小写，含 `crawl4ai` 时允许提取，忽略不支持的名称。路由值无效或列表中没有 `crawl4ai` 时，只禁用备用提取。即使列表没有 `http`，仍先尝试直接 HTTP。

Crawl4AI 接收已验证的请求 URL，包括查询字符串和片段。它从自己的网络抓取 URL，使用自己的 DNS、重定向和出站规则。psi 无法强制执行远程服务的网络策略。对私有或 Tailscale 端点使用普通 HTTP 时，需要 `allowHttpBaseUrls`，且需要与拨号地址匹配的 `ssrf.allowRanges` CIDR。只为必要地址添加例外。

页面抓取的请求头由 `fetch.headerProfile` 和 `fetch.acceptLanguage` 控制：

```json
{
  "fetch": {
    "headerProfile": "chrome",
    "acceptLanguage": "en-US,en;q=0.9"
  }
}
```

`headerProfile` 接受 `psi`、`chrome`、`edge`、`firefox` 或 `safari`，默认 `psi`。浏览器配置为直接、批量和内联页面请求发送固定的桌面 User-Agent 和面向页面的 Accept 请求头。这些设置不适用于 SearXNG 或 Exa API 请求。可选的 `acceptLanguage` 适用于所有配置，包括 `psi`。省略时不发送语言偏好；设置时请使用非空请求头值。psi 删除值两端的空格和制表符。

psi 在启动时读取一次文件；重启后应用更改。配置只更改 HTTP 请求头，不更改 TLS 指纹，也不运行 JavaScript。

## 启用规则

psi 的工具选择优先：`defaultTools`、`--tools`、`--exclude-tools` 和 `--no-tools` 决定是否声明某个网页工具。没有按工具覆盖时，`web_search` 由 `webSearch.enabled` 控制，`fetch_content` 和 `get_search_content` 默认启用。排除 `fetch_content` 同时阻止 `web_search` 内联抓取页面，但仍可搜索元数据。

失败按作用范围处理：

- 共享配置不可读取或无效时禁用所有网页工具。共享值包括 HTTP 权限、地址例外、缓存上限、内联上限和启用状态对象。
- 抓取设置无效时禁用 `fetch_content` 和内联页面抓取。仍可搜索元数据和读取已保存的正文。
- Crawl4AI 设置或 `fetchRouting` 无效时，仅禁用备用提取。仍可直接抓取和搜索。
- 搜索路由无效时，仅禁用 `web_search`。
- 提供商设置无效时，仅禁用该提供商。

启动通知有长度限制，不包含配置值。

## 网络防护

psi 直接抓取，使用独立的 HTTP 传输，忽略代理环境变量，并保留 TLS 证书和主机名验证。

验证每个 URL 和重定向目标。直接页面请求和搜索提供商请求最多跟随五次重定向。不允许从 HTTPS 降级到 HTTP。SearXNG 和 Exa 请求拒绝跨源重定向。Crawl4AI 使用独立的受保护传输，最多跟随五次同源重定向，必要时重新发送原始 JSON POST。此传输忽略代理并保留 TLS 证书和主机名验证。

在拨号过程中执行 DNS 解析。检查解析出的每个地址，然后连接已检查的字面地址，避免二次解析改变目的地。拒绝私有、回环、链路本地、CGNAT、多播、文档示例和元数据地址。SearXNG 和 Crawl4AI 仅对各自配置的源有回环例外。`ssrf.allowRanges` 仅豁免地址限制，不跳过 URL 或 TLS 验证。

这是纵深防护，不是沙箱。`bash` 工具可以自行发起网络请求。

## 限制和失败行为

- 拨号预算为 10 秒，包括 DNS 和所有连接尝试。
- TLS 握手 10 秒。页面和搜索请求的响应头等待时间为 30 秒，Crawl4AI 提取为 60 秒。
- 提供商请求 30 秒；无密钥 Exa MCP 请求 60 秒。
- 响应头 64 KiB，提供商响应正文 5 MiB。
- 每个 HTTP 连接池跨主机保留最多 32 个空闲连接，空闲连接 90 秒后过期。
- 一次直接抓取最多 30 秒，包括重定向和读取正文。可读模式的 Crawl4AI 尝试最多额外 60 秒，且受调用方截止时间限制，因此单个 URL 最多用 90 秒。重定向共用提取预算。一批最多同时抓取三个页面。拒绝未请求的 `206 Partial Content`，不当作完整页面返回。
- 不含内容的搜索对每条查询发起一个提供商请求。包含内容时总计 90 秒，最多同时抓取三个页面，总计最多 60 页。提取仅使用剩余的共享时间。
- 应用层不重试。直接尝试失败后，最多提取一次。

错误使用固定类别：验证、目标被阻止、DNS、TLS 或传输、超时、取消、HTTP 状态、响应无效和限流。响应不含原始传输错误、提供商响应正文、请求头或设置值。在输出截断前，从抓取文本、URL 和提供商元数据中脱敏已配置的 Exa 密钥、Crawl4AI 令牌和 SearXNG 请求头值。存储的文本已脱敏，读取时不再扫描脱敏标记。

## 不支持的功能

`answer` 和 `extract` 模式、PDF 解析、图像、视频、克隆 GitHub 仓库、完整的提供商顺序配置、Firecrawl 等托管抓取提供商、浏览器 Cookie、将响应缓存到磁盘，以及 `source_check` 工具。见[限制](../limitations.md)。
