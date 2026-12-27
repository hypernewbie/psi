package app

import (
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/i18n"
)

var requestCatalog = i18n.Catalog{
	"read-session": {
		English: "Read a small, specific raw excerpt from earlier messages on the active branch of the current session, including compacted history. " +
			"Search or list first, then read a narrow range. Output is bounded and intended for specific missing facts, not whole sessions.",
		Chinese: "从当前会话活动分支上较早的消息中读取一小段指定的原始内容，包括已经压缩的历史。请先搜索或列出条目，再读取较小的范围。输出有限，仅供找回特定缺失事实，不用于读取整段会话。",
	},
	"read-session.query": {English: "Literal text to search for; required for search", Chinese: "要搜索的字面文本；search 必填"},
	"read-session.start": {English: "First entry ID to read; required for read", Chinese: "要读取的首个条目 ID；read 必填"},
	"read-session.end":   {English: "Last entry ID to read; required for read", Chinese: "要读取的末个条目 ID；read 必填"},
	"read-session.limit": {
		English: "Maximum estimated output tokens for read (default 4000); list and search use separate limits",
		Chinese: "read 的估计输出词元上限（默认 4000）；list 和 search 各有独立上限",
	},
	"read-session.unavailable":        {English: "the active session branch is unavailable", Chinese: "当前会话分支不可用"},
	"read-session.unavailable-notice": {English: "Cannot read session history: the active session branch is unavailable.", Chinese: "无法读取会话历史：当前会话分支不可用。"},
	"read-session.unknown-action":     {English: "Unknown action %q. Use list, search, or read.", Chinese: "未知 action %q。请使用 list、search 或 read。"},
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
