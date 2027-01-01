package session

import (
	"fmt"

	"github.com/hypernewbie/psi/internal/i18n"
)

var historyCatalog = i18n.Catalog{
	"index.empty":               {English: "Session history index is empty.", Chinese: "会话历史索引为空。"},
	"index.title":               {English: "Session history index (newest first)\n", Chinese: "会话历史索引（最新条目在前）\n"},
	"index.row":                 {English: "id: %s | %s | ~%d tokens | %s", Chinese: "id: %s | %s | 约 %d 个词元 | %s"},
	"query.empty":               {English: "Search requires a non-empty query.", Chinese: "搜索要求 query 非空。"},
	"query.invalid":             {English: "Search query is not valid UTF-8.", Chinese: "搜索查询不是有效的 UTF-8。"},
	"query.no-match":            {English: "No raw session entries match %s.", Chinese: "没有原始会话条目匹配 %s。"},
	"query.matches":             {English: "Session history matches for %s (newest first)\n", Chinese: "匹配 %s 的会话历史条目（最新条目在前）\n"},
	"read.missing":              {English: "Read requires both startEntryId and endEntryId from list or search.", Chinese: "读取要求提供通过 list 或 search 获得的 startEntryId 和 endEntryId。"},
	"read.unknown-id":           {English: "One or both entry IDs are not on the active raw session branch.", Chinese: "至少一个条目 ID 不在当前会话分支的原始记录中。"},
	"read.order":                {English: "startEntryId must come before or equal endEntryId on the active branch.", Chinese: "在当前分支上，startEntryId 必须在 endEntryId 之前或与其相同。"},
	"read.group-limit":          {English: "This tool-call group cannot fit within the requested bound. Increase maxTokens.", Chinese: "此工具调用组超出请求的大小限制。请增大 maxTokens。"},
	"read.range-limit":          {English: "The requested range could not fit the bounded output. Use list or search to select a narrower range.", Chinese: "请求的范围超出输出限制。请用 list 或 search 选择更小的范围。"},
	"read.metadata-limit":       {English: "Entry metadata cannot fit within the requested bound. Increase maxTokens.", Chinese: "条目元数据超出请求的大小限制。请增大 maxTokens。"},
	"read.no":                   {English: "no", Chinese: "否"},
	"read.yes":                  {English: "yes (continue from %s)", Chinese: "是（从 %s 继续）"},
	"read.header":               {English: "Session history excerpt\n- Source: active branch raw entries\n- Returned: %s .. %s\n- Estimated size: ~%d tokens\n- More available: %s", Chinese: "会话历史摘录\n- 来源：当前分支的原始条目\n- 已返回：%s .. %s\n- 估算大小：约 %d 个词元\n- 是否还有条目：%s"},
	"page.id":                   {English: "Provide a valid entryId.", Chinese: "请提供有效的 entryId。"},
	"page.offset":               {English: "Invalid page offset.", Chinese: "页偏移量无效。"},
	"page.unavailable":          {English: "Entry unavailable for paging on this branch.", Chinese: "无法在当前分支分页读取该条目。"},
	"page.utf8":                 {English: "Invalid UTF-8 in session text.", Chinese: "会话文本包含无效的 UTF-8。"},
	"page.budget":               {English: "Page header or next character exceeds the budget.", Chinese: "页头或下一个字符超出输出限制。"},
	"branch.unavailable":        {English: "the active session branch is unavailable", Chinese: "当前会话分支不可用"},
	"branch.unavailable-notice": {English: "Cannot read session history: the active session branch is unavailable.", Chinese: "无法读取会话历史：当前会话分支不可用。"},
	"failure":                   {English: "Cannot read session history: %s", Chinese: "无法读取会话历史：%s"},
}

func historyText(language string, key i18n.Key, args ...any) string {
	text := historyCatalog.Text(language == "zh", key)
	if len(args) != 0 {
		return fmt.Sprintf(text, args...)
	}
	return text
}
