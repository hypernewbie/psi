package terminal

import (
	"fmt"

	"github.com/hypernewbie/psi/internal/i18n"
)

var chromeCatalog = i18n.Catalog{
	"notice.success":           {English: "Success: ", Chinese: "成功："},
	"notice.warning":           {English: "Warning: ", Chinese: "警告："},
	"notice.error":             {English: "Error: ", Chinese: "错误："},
	"skill.label":              {English: "[skill]", Chinese: "[技能]"},
	"skill.expand":             {English: " (ctrl+o to expand)", Chinese: "（按 Ctrl+O 展开）"},
	"thinking.label":           {English: "Thinking...", Chinese: "推理中……"},
	"thinking.row":             {English: "Thinking…", Chinese: "推理中……"},
	"footer.auto":              {English: " (auto)", Chinese: "（自动）"},
	"editor.paste-too-large":   {English: "Paste exceeds 256 KiB. Draft unchanged.", Chinese: "粘贴内容超过 256 KiB。草稿未更改。"},
	"editor.paste-newline":     {English: "Paste must be on one line. Draft unchanged.", Chinese: "只能粘贴单行内容。草稿未更改。"},
	"editor.input-too-large":   {English: "Input exceeds 256 KiB. Draft unchanged.", Chinese: "输入超过 256 KiB。草稿未更改。"},
	"tool.name":                {English: "tool", Chinese: "工具"},
	"tool.running":             {English: "running", Chinese: "运行中"},
	"tool.failed":              {English: "failed", Chinese: "失败"},
	"tool.failed-exit":         {English: "failed (exit %d)", Chinese: "失败（退出码 %d）"},
	"tool.cancelled":           {English: "cancelled", Chinese: "已取消"},
	"tool.not-started":         {English: "not started", Chinese: "未启动"},
	"tool.unknown-outcome":     {English: "outcome unknown", Chinese: "结果未知"},
	"tool.no-summary":          {English: "summary unavailable", Chinese: "摘要不可用"},
	"web.more-entries":         {English: "  ... and %d more", Chinese: "  …… 另有 %d 项"},
	"web.mode":                 {English: "  mode: %s", Chinese: "  模式：%s"},
	"web.failed":               {English: "Error: request failed", Chinese: "错误：请求失败"},
	"web.cancelled":            {English: "Cancelled", Chinese: "已取消"},
	"web.not-started":          {English: "Not started", Chinese: "未启动"},
	"web.unknown-outcome":      {English: "Outcome unknown", Chinese: "结果未知"},
	"web.progress-search":      {English: "searching", Chinese: "正在搜索"},
	"web.progress-fetch-page":  {English: "fetching page", Chinese: "正在抓取网页"},
	"web.progress-fetch-pages": {English: "fetching pages", Chinese: "正在抓取多个网页"},
	"web.progress-fetch-urls":  {English: "fetching URLs", Chinese: "正在抓取 URL"},
	"web.total-time":           {English: "%s · %s total", Chinese: "%s · 总耗时 %s"},
	"web.more-lines":           {English: "... (%d more lines, %d total, ctrl+o to expand)", Chinese: "……（还有 %d 行，共 %d 行，按 Ctrl+O 展开）"},
	"web.call-fetch":           {English: "fetch", Chinese: "抓取"},
	"web.call-search":          {English: "search", Chinese: "搜索"},
	"web.call-content":         {English: "get_content", Chinese: "读取内容"},
	"web.call-batch-fetch":     {English: "fetch %d URLs", Chinese: "抓取 %d 个 URL"},
	"web.call-batch-search":    {English: "search %d queries", Chinese: "搜索 %d 项查询"},
	"web.call-find":            {English: "%s · find 1", Chinese: "%s · 查找 1 项"},
	"web.search-overview":      {English: "Search results", Chinese: "搜索结果"},
	"web.invalid":              {English: "%s (invalid parameters)", Chinese: "%s（参数无效）"},
	"web.no-url":               {English: "%s (no URL)", Chinese: "%s（未提供 URL）"},
	"web.no-query":             {English: "%s (no query)", Chinese: "%s（未提供查询）"},
	"web.batch-stored":         {English: "%d/%d URLs (content stored)", Chinese: "%d/%d 个 URL（内容已保存）"},
	"web.batch-fetched":        {English: "%d/%d URLs (content fetched)", Chinese: "%d/%d 个 URL（内容已获取）"},
	"web.queries":              {English: "%d/%d queries", Chinese: "%d/%d 项查询"},
	"web.sources":              {English: "%d sources", Chinese: "%d 个来源"},
	"web.search":               {English: "search", Chinese: "搜索"},
	"web.search-ready":         {English: "%s (content ready)", Chinese: "%s（内容已就绪）"},
	"web.content":              {English: "Content", Chinese: "内容"},
	"web.untitled":             {English: "Untitled", Chinese: "无标题"},
	"web.chars":                {English: "%s (%d chars)", Chinese: "%s（%d 字符）"},
	"web.chars-range":          {English: "%s (%d chars, showing %d-%d)", Chinese: "%s（%d 字符，显示 %d-%d）"},
	"web.range":                {English: "%s (showing %d-%d)", Chinese: "%s（显示 %d-%d）"},
	"web.truncated":            {English: "%s [truncated]", Chinese: "%s［已截断］"},
	"shell.earlier":            {English: "… %d earlier lines (Ctrl+O to expand)", Chinese: "…… 前面还有 %d 行（按 Ctrl+O 展开）"},
	"shell.running":            {English: "Running...", Chinese: "正在运行……"},
	"shell.cancelled":          {English: "(cancelled)", Chinese: "（已取消）"},
	"shell.interrupted":        {English: "(interrupted)", Chinese: "（已中断）"},
	"shell.failed":             {English: "(failed)", Chinese: "（失败）"},
	"shell.exit":               {English: "(exit %d)", Chinese: "（退出码 %d）"},
	"shell.no-output":          {English: "(no output)", Chinese: "（无输出）"},
	"shell.truncated":          {English: "[Output truncated]", Chinese: "［输出已截断］"},
	"shell.full-output":        {English: "[Output truncated. Full output: %s]", Chinese: "［输出已截断。完整输出：%s］"},
}

func chromeText(language string, key i18n.Key, args ...any) string {
	text := chromeCatalog.Text(language == "zh", key)
	if len(args) == 0 {
		return text
	}
	return fmt.Sprintf(text, args...)
}
