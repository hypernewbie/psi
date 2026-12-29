package webaccess

import (
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/i18n"
)

var definitionText = i18n.Catalog{
	"fetch": {
		English: "Fetch one URL or up to 20 URLs. `readable` returns Markdown and `raw` returns decoded text. " +
			"Output includes at most 2000 lines and 49,983 bytes. If get_search_content is available, use the responseId to page retained content.",
		Chinese: "抓取一个或最多 20 个 URL。`readable` 返回 Markdown，`raw` 返回解码后的文本。输出最多 2000 行且不超过 49,983 字节。如可使用 get_search_content，请用 responseId 分页读取保留的内容。",
	},
	"fetch.url":  {English: "Absolute HTTP(S) URL", Chinese: "绝对 HTTP(S) URL"},
	"fetch.urls": {English: "One to 20 absolute HTTP(S) URLs", Chinese: "1 至 20 个绝对 HTTP(S) URL"},
	"fetch.mode": {English: "readable (Markdown) or raw (decoded text)", Chinese: "readable（Markdown）或 raw（解码后的文本）"},
	"search": {
		English: "Search the web with one query or up to three queries. Returns ranked result metadata and a responseId. " +
			"Optional domain and recency filters; includeContent stores fetched pages for get_search_content.",
		Chinese: "使用一个或最多三个查询搜索网页。返回排序后的结果元数据和 responseId。可按域名和时间筛选；includeContent 保留抓取的页面，供 get_search_content 读取。",
	},
	"search.query":   {English: "Search query, at most 4 KiB", Chinese: "搜索查询，最多 4 KiB"},
	"search.queries": {English: "One to three queries", Chinese: "1 至 3 个查询"},
	"search.count":   {English: "Results per query (default 5)", Chinese: "每个查询的结果数（默认 5）"},
	"search.include": {English: "Fetch and store each result page using the configured fetch mode; requires selected and enabled fetch_content", Chinese: "用配置的模式抓取并保留每个结果页面；要求已选择并启用 fetch_content"},
	"search.recency": {English: "Restrict to recent results", Chinese: "限制为近期结果"},
	"search.domains": {English: "Hostnames to include; a leading - excludes", Chinese: "要包含的主机名；以 - 开头表示排除"},
	"search.engine":  {English: "Search provider", Chinese: "搜索提供商"},
	"content": {
		English: "Page content held in memory under a responseId. Use offset and limit for continuation, " +
			"or findText to jump to a match. Unknown or evicted IDs cannot be recovered.",
		Chinese: "按 responseId 读取保留在内存中的网页内容。用 offset 和 limit 继续读取，或用 findText 跳到匹配处。无法恢复未知或已淘汰的 ID。",
	},
	"content.id":     {English: "ID returned by fetch_content or web_search", Chinese: "fetch_content 或 web_search 返回的 ID"},
	"content.url":    {English: "Stored URL to select instead of the default page", Chinese: "选择已保留的 URL，而非默认页面"},
	"content.index":  {English: "Zero-based stored page or result index", Chinese: "从 0 开始的已保留页面或结果索引"},
	"content.offset": {English: "Zero-based Unicode scalar offset", Chinese: "从 0 开始的 Unicode 标量值偏移量"},
	"content.limit":  {English: "Maximum Unicode scalars to return", Chinese: "最多返回的 Unicode 标量值个数"},
	"content.find":   {English: "Jump to an exact, case-insensitive, or whitespace-normalized match", Chinese: "跳到精确匹配、不区分大小写的匹配或规范化空白后的匹配"},
}

func definitionDescription(language string, key i18n.Key) string {
	return definitionText.Text(language == config.LanguageChinese, key)
}
