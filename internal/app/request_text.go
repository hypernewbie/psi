package app

import (
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/i18n"
)

var requestCatalog = i18n.Catalog{
	"list.invalid-summary": {English: "loop_next summary must be a string when supplied.", Chinese: "如果提供 loop_next 的 summary，必须使用字符串。"},
	"list.next":            {English: "Received loop_next for the current item.", Chinese: "已收到当前项的 loop_next。"},
	"list.empty-reason":    {English: "loop_pause needs a nonblank reason.", Chinese: "loop_pause 需要非空白的 reason。"},
	"list.pause":           {English: "Received loop_pause for the current item.", Chinese: "已收到当前项的 loop_pause。"},
	"read-session": {
		English: "Read a small, specific raw excerpt from earlier messages on the active branch of the current session, including compacted history. " +
			"Use list or search to find IDs. Use read for a narrow range. Use page with entryId for one tool result, user message, visible assistant reply or compaction summary. " +
			"Output is bounded. Each page starts with a JSON header and a blank line. Pass nextOffset as offset until nextOffset is null.",
		Chinese: "从当前会话活动分支读取一小段原始内容，包括已压缩的历史。用 list 或 search 查找 ID，用 read 读取小范围。要读取单条工具结果、用户消息、可见回复或压缩摘要，用 page 并传入 entryId。输出有上限。每页以 JSON 页头和空行开头。将 nextOffset 作为 offset，直到 nextOffset 为 null。",
	},
	"read-session.query":  {English: "Literal text to search for; required for search", Chinese: "要搜索的字面文本；search 必填"},
	"read-session.start":  {English: "First entry ID to read; required for read", Chinese: "要读取的首个条目 ID；read 必填"},
	"read-session.end":    {English: "Last entry ID to read; required for read", Chinese: "要读取的末个条目 ID；read 必填"},
	"read-session.entry":  {English: "Exact entry ID for page (required)", Chinese: "精确条目 ID；page 必填"},
	"read-session.offset": {English: "Zero-based Unicode scalar offset for page (default 0)", Chinese: "page 的 Unicode 标量值偏移量，从零开始（默认 0）"},
	"read-session.limit": {
		English: "Maximum estimated output tokens for read or page (default 4000); list and search use separate limits",
		Chinese: "read 或 page 的估计输出词元上限（默认 4000）；list 和 search 各有独立上限",
	},
	"read-session.unknown-action": {English: "Unknown action. Use list, search, read, or page.", Chinese: "未知 action。请使用 list、search、read 或 page。"},
	"syncboard": {
		English: "Read and update messages on the shared Syncboard configured by this Phi process. " +
			"Values can contain JSON card data. Supports list, get, upsert, and delete. " +
			"Read or update messages on Phi Syncboard. " +
			"Use list before acting when the current board state is not known. " +
			"Do not retry an upsert or delete when its outcome is unknown. Read the key after reconnection first.",
		Chinese: "读写此 Phi 进程配置的共享 Syncboard 消息。值可包含 JSON 卡片数据。支持 list、get、upsert 和 delete。不了解当前看板状态时，先用 list。upsert 或 delete 的结果未知时不要重试；重新连接后先读取对应键。",
	},
	"syncboard.key":              {English: "Message key for get, upsert, and delete", Chinese: "get、upsert 和 delete 操作使用的消息键"},
	"syncboard.value":            {English: "JSON value for upsert", Chinese: "upsert 操作使用的 JSON 值"},
	"syncboard.list-args":        {English: "List accepts no key or value.", Chinese: "list 不接受 key 或 value。"},
	"syncboard.operation":        {English: "Invalid Syncboard operation.", Chinese: "Syncboard 操作无效。"},
	"syncboard.missing-key":      {English: "Operation requires a key.", Chinese: "此操作需要 key。"},
	"syncboard.unexpected-value": {English: "Get and delete accept no value.", Chinese: "get 和 delete 不接受 value。"},
	"syncboard.missing-value":    {English: "Upsert requires a JSON value.", Chinese: "upsert 需要 JSON 值。"},
	"syncboard.invalid-key":      {English: "Invalid Syncboard key.", Chinese: "Syncboard 键无效。"},
	"syncboard.invalid-value":    {English: "Value must be valid JSON.", Chinese: "值必须是有效的 JSON。"},
	"syncboard.value-limit":      {English: "Syncboard value exceeds the 64 KiB limit.", Chinese: "Syncboard 值超过 64 KiB 上限。"},
	"syncboard.no-bridge":        {English: "Syncboard is unavailable because the Phi bridge is not connected.", Chinese: "Phi 桥接未连接，Syncboard 不可用。"},
	"syncboard.failed":           {English: "Syncboard request failed.", Chinese: "Syncboard 请求失败。"},
	"syncboard.not-sent":         {English: "Syncboard request not sent (%s).", Chinese: "Syncboard 请求未发送（%s）。"},
	"syncboard.unknown":          {English: "Syncboard result unavailable (%s).", Chinese: "Syncboard 结果不可用（%s）。"},
	"syncboard.unavailable":      {English: "Syncboard result unavailable.", Chinese: "Syncboard 结果不可用。"},
	"syncboard.http-error":       {English: "Syncboard returned HTTP %d (%s).", Chinese: "Syncboard 返回 HTTP %d（%s）。"},
	"syncboard.invalid-response": {English: "Syncboard response was invalid.", Chinese: "Syncboard 响应无效。"},
	"syncboard.uncertainty":      {English: syncboardUncertaintyMsg, Chinese: "结果未知。不要自动重试。重新连接后先读取对应键，再决定如何处理。"},
	"web-search.fetch-excluded": {
		English: "web_search failed: validation: includeContent requires fetch_content to be enabled",
		Chinese: "web_search 验证失败：includeContent 要求启用 fetch_content",
	},
}

func requestText(language string, key i18n.Key) string {
	return requestCatalog.Text(language == config.LanguageChinese, key)
}
