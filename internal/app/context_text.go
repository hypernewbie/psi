package app

import (
	"fmt"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/i18n"
)

var contextCatalog = i18n.Catalog{
	"unknown":                      {English: "(unknown)", Chinese: "（未知）"},
	"unavailable":                  {English: "Context unavailable: cannot read the active session path.", Chinese: "上下文不可用：无法读取当前会话路径。"},
	"flag.separator":               {English: ", ", Chinese: "、"},
	"title":                        {English: "Context", Chinese: "上下文"},
	"title.window":                 {English: " · %d window", Chinese: " · 窗口 %d"},
	"title.unknown-window":         {English: " · window unknown", Chinese: " · 窗口未知"},
	"column.category":              {English: "Category", Chinese: "类别"},
	"column.tokens":                {English: "Tokens", Chinese: "令牌数"},
	"column.share":                 {English: "Share", Chinese: "占比"},
	"row.cost":                     {English: "%s  %d tokens", Chinese: "%s  %d 个令牌"},
	"tokens":                       {English: "%d tokens", Chinese: "%d 个令牌"},
	"tokens.label":                 {English: "Tokens: %d", Chinese: "令牌数：%d"},
	"hint.root":                    {English: "↑↓ select · Enter open · PgUp/PgDn page · Esc close", Chinese: "↑↓ 选择 · Enter 打开 · PgUp/PgDn 翻页 · Esc 关闭"},
	"hint.root.short":              {English: "↑↓ select · Enter · Esc close", Chinese: "↑↓ 选择 · Enter · Esc 关闭"},
	"hint.child":                   {English: "↑↓ select · Enter open · ← back · PgUp/PgDn page · Esc close", Chinese: "↑↓ 选择 · Enter 打开 · ← 返回 · PgUp/PgDn 翻页 · Esc 关闭"},
	"hint.child.short":             {English: "↑↓ select · Enter · ← back · Esc close", Chinese: "↑↓ 选择 · Enter · ← 返回 · Esc 关闭"},
	"hint.back-close":              {English: "← back · Esc close", Chinese: "← 返回 · Esc 关闭"},
	"hint.close":                   {English: "Esc close", Chinese: "Esc 关闭"},
	"threshold-exceeded":           {English: "Native auto-compaction threshold exceeded", Chinese: "已超过内置自动压缩阈值"},
	"composition":                  {English: "Composition total %d (estimated) · delta %s vs headline", Chinese: "构成合计 %d（估算）· 与总用量相差 %s"},
	"tool.builtin":                 {English: "built-in / other", Chinese: "内置 / 其他"},
	"tool.overhead":                {English: "encoding overhead", Chinese: "编码开销"},
	"tool.basis":                   {English: "Tool basis: %s", Chinese: "工具估算依据：%s"},
	"estimate-incomplete":          {English: " · estimate incomplete", Chinese: " · 估算不完整"},
	"tool.cost-omitted":            {English: "Tool cost omitted: estimate incomplete.", Chinese: "未计入工具消耗：估算不完整。"},
	"compaction.none":              {English: "Compaction: none", Chinese: "压缩：无"},
	"compaction.present":           {English: "Compaction: %s before · summary %d tokens", Chinese: "压缩前 %s 个令牌 · 摘要 %d 个令牌"},
	"edits":                        {English: "Edits", Chinese: "编辑"},
	"edits.none":                   {English: "Edits: none", Chinese: "编辑：无"},
	"edits.counts":                 {English: "Edits: %d omitted · %d replaced · %d records on %d targets", Chinese: "编辑：省略 %d 项 · 替换 %d 项 · %d 条记录涉及 %d 个目标"},
	"edits.sizes":                  {English: "  omitted %d tokens · replaced %d → %d tokens", Chinese: "  省略 %d 个令牌 · 替换 %d → %d 个令牌"},
	"edits.ignored":                {English: " · %d ignored", Chinese: " · 忽略 %d 项"},
	"repairs":                      {English: "Repairs: %d synthetic results", Chinese: "修复：%d 条补全结果"},
	"hidden":                       {English: "Hidden / not sent", Chinese: "隐藏 / 未发送"},
	"hidden.count":                 {English: "%s  %d entries", Chinese: "%s  %d 条记录"},
	"hidden.first-row":             {English: "  inactive %d · compacted %d · omitted by edit %d", Chinese: "  不在活动路径 %d · 已压缩 %d · 编辑时省略 %d"},
	"hidden.second-row":            {English: "  excluded !! %d · dropped assistant %d · state/other %d", Chinese: "  排除的 !! %d · 丢弃的助手条目 %d · 状态/其他 %d"},
	"accounting":                   {English: "Accounting", Chinese: "用量核算"},
	"accounting.link":              {English: "Accounting details", Chinese: "用量核算详情"},
	"accounting.anchor":            {English: "Anchor entry: %s", Chinese: "基准条目：%s"},
	"accounting.anchor-unrecorded": {English: "Anchor entry: not recorded", Chinese: "基准条目：未记录"},
	"accounting.no-anchor":         {English: "Anchor entry: none (no usable provider usage)", Chinese: "无基准条目（没有可用的提供方用量数据）"},
	"accounting.reported":          {English: "Reported usage: %d tokens", Chinese: "报告用量：%d 个令牌"},
	"accounting.tail":              {English: "Estimated tail: %d tokens", Chinese: "后续用量估算：%d 个令牌"},
	"accounting.summary":           {English: "Headline: %d tokens · composition: %d tokens · delta: %s", Chinese: "总用量：%d 个令牌 · 构成合计：%d 个令牌 · 差值：%s"},
	"headline.no-window":           {English: "Headline %d tokens · window unknown", Chinese: "总用量 %d 个令牌 · 窗口未知"},
	"headline.window":              {English: "Headline %d / %d tokens (%s) · free %d (%s)", Chinese: "总用量 %d / %d 个令牌（%s）· 剩余 %d（%s）"},
	"headline.exceeded":            {English: " · window exceeded", Chinese: " · 已超过窗口"},
	"auto.off":                     {English: "Native auto-compaction: off", Chinese: "内置自动压缩：关闭"},
	"auto.no-window":               {English: "Native auto-compaction: on · reserve %d · window unknown", Chinese: "内置自动压缩：开启 · 预留 %d · 窗口未知"},
	"auto.on":                      {English: "Native auto-compaction: on · reserve %d · threshold %d · room %d", Chinese: "内置自动压缩：开启 · 预留 %d · 阈值 %d · 距阈值 %d"},
	"basis.reported":               {English: "Basis: reported %d + estimated %d since", Chinese: "依据：报告用量 %d + 后续估算 %d"},
	"basis.estimated":              {English: "Basis: estimated (no usable provider usage)", Chinese: "依据：估算（没有可用的提供方用量数据）"},
	"checkpoint.suffix":            {English: " · checkpoint", Chinese: " · 检查点"},
	"writer.entry":                 {English: "Writer entry: %s", Chinese: "写入条目：%s"},
	"writer.baseline":              {English: "Source: current configuration baseline", Chinese: "来源：当前配置基线"},
	"writer.unrecorded":            {English: "Writer entry: not recorded", Chinese: "写入条目：未记录"},
	"writer.checkpoint":            {English: "Writer: compaction checkpoint", Chinese: "写入来源：压缩检查点"},
	"sections.empty":               {English: "No system prompt sections.", Chinese: "没有系统提示词分节。"},
	"server.counts":                {English: "%s  %d tokens · tools: %d", Chinese: "%s  %d 个令牌 · 工具数：%d"},
	"server.label":                 {English: "Server: %s", Chinese: "服务器：%s"},
	"server.unrecorded":            {English: "Server not recorded", Chinese: "未记录服务器"},
	"tool.label":                   {English: "Tool: %s", Chinese: "工具：%s"},
	"tool.builtin-group":           {English: "Group: built-in / other", Chinese: "分组：内置 / 其他"},
	"tool.declaration":             {English: "Declaration entry: %s", Chinese: "声明条目：%s"},
	"tool.declaration-unrecorded":  {English: "Declaration entry: not recorded", Chinese: "声明条目：未记录"},
	"results.counts":               {English: "%s  %d tokens · %d results", Chinese: "%s  %d 个令牌 · %d 条结果"},
	"results.errors":               {English: " · %d errors", Chinese: " · %d 个错误"},
	"results.repairs":              {English: " · %d repairs", Chinese: " · %d 条修复"},
	"results.empty":                {English: "No tool results.", Chinese: "没有工具结果。"},
	"entries.empty":                {English: "No entries.", Chinese: "没有条目。"},
	"entries.live-empty":           {English: "No live entries.", Chinese: "没有活动条目。"},
	"entries.category-empty":       {English: "No live entries in this category.", Chinese: "此类别没有活动条目。"},
	"entry.row":                    {English: "%s  %s  %d tokens", Chinese: "%s  %s  %d 个令牌"},
	"entry.repair-row":             {English: "repair (no entry ID)  %s  %d tokens", Chinese: "修复（无条目 ID）  %s  %d 个令牌"},
	"entry.repair-detail":          {English: "Repair: synthetic result (no entry ID)", Chinese: "修复：补全结果（无条目 ID）"},
	"entry.id":                     {English: "Entry ID: %s", Chinese: "条目 ID：%s"},
	"entry.type":                   {English: "Type: %s", Chinese: "类型：%s"},
	"entry.category":               {English: "Category: %s · %d tokens", Chinese: "类别：%s · %d 个令牌"},
	"entry.flags":                  {English: "Flags: %s", Chinese: "标记：%s"},
	"entry.anchor":                 {English: "Usage anchor entry: %s", Chinese: "用量基准条目：%s"},
	"entry.checkpoint":             {English: "Checkpoint entry: %s", Chinese: "检查点条目：%s"},
	"flag.none":                    {English: "none", Chinese: "无"},
	"flag.edited":                  {English: "edited", Chinese: "已编辑"},
	"flag.checkpoint":              {English: "checkpoint", Chinese: "检查点"},
	"flag.error":                   {English: "error", Chinese: "错误"},
	"flag.repair":                  {English: "repair", Chinese: "修复"},
	"flag.anchor":                  {English: "anchor", Chinese: "基准"},
	"edit.entry":                   {English: "Edit %s → target %s · %s · %d → %d tokens", Chinese: "编辑 %s → 目标 %s · %s · %d → %d 个令牌"},
	"edit.row":                     {English: "%s → target %s · %s · %d → %d tokens", Chinese: "%s → 目标 %s · %s · %d → %d 个令牌"},
	"edit.no-target":               {English: "Target unavailable · %s → %s · %s", Chinese: "目标不可用 · %s → %s · %s"},
	"edit.empty":                   {English: "No edit records.", Chinese: "没有编辑记录。"},
	"edit.superseded":              {English: "superseded", Chinese: "已被后续编辑取代"},
	"edit.omitted":                 {English: "omitted", Chinese: "已省略"},
	"edit.replaced":                {English: "replaced", Chinese: "已替换"},
	"edit.ignored":                 {English: "ignored", Chinese: "已忽略"},
	"edit.latest":                  {English: "latest", Chinese: "最新"},
	i18n.Key(agent.ContextCategorySystemPrompt):      {English: string(agent.ContextCategorySystemPrompt), Chinese: "系统提示词"},
	i18n.Key(agent.ContextCategoryToolDefinitions):   {English: string(agent.ContextCategoryToolDefinitions), Chinese: "工具定义"},
	i18n.Key(agent.ContextCategoryUserMessages):      {English: string(agent.ContextCategoryUserMessages), Chinese: "用户消息"},
	i18n.Key(agent.ContextCategoryAssistantText):     {English: string(agent.ContextCategoryAssistantText), Chinese: "助手文本"},
	i18n.Key(agent.ContextCategoryAssistantThinking): {English: string(agent.ContextCategoryAssistantThinking), Chinese: "助手思考"},
	i18n.Key(agent.ContextCategoryToolArguments):     {English: string(agent.ContextCategoryToolArguments), Chinese: "工具调用参数"},
	i18n.Key(agent.ContextCategoryToolResults):       {English: string(agent.ContextCategoryToolResults), Chinese: "工具结果"},
	i18n.Key(agent.ContextCategoryImages):            {English: string(agent.ContextCategoryImages), Chinese: "图像"},
	i18n.Key(agent.ContextCategoryCompactionSummary): {English: string(agent.ContextCategoryCompactionSummary), Chinese: "压缩摘要"},
	i18n.Key(agent.ContextCategoryOtherConverted):    {English: string(agent.ContextCategoryOtherConverted), Chinese: "其他转换条目"},
	i18n.Key(agent.ContextToolSourceRecorded):        {English: string(agent.ContextToolSourceRecorded), Chinese: "已记录的声明"},
	i18n.Key(agent.ContextToolSourceBaseline):        {English: string(agent.ContextToolSourceBaseline), Chinese: "当前配置基线"},
	i18n.Key(agent.ContextHiddenInactive):            {English: string(agent.ContextHiddenInactive), Chinese: "不在活动路径"},
	i18n.Key(agent.ContextHiddenCompacted):           {English: string(agent.ContextHiddenCompacted), Chinese: "已压缩"},
	i18n.Key(agent.ContextHiddenOmittedByEdit):       {English: string(agent.ContextHiddenOmittedByEdit), Chinese: "编辑时省略"},
	i18n.Key(agent.ContextHiddenExcludedShell):       {English: string(agent.ContextHiddenExcludedShell), Chinese: "排除的 !!"},
	i18n.Key(agent.ContextHiddenDroppedAssistant):    {English: string(agent.ContextHiddenDroppedAssistant), Chinese: "丢弃的助手条目"},
	i18n.Key(agent.ContextHiddenState):               {English: string(agent.ContextHiddenState), Chinese: "状态/其他"},
}

func contextText(chinese bool, key i18n.Key, args ...any) string {
	text := contextCatalog.Text(chinese, key)
	if len(args) == 0 {
		return text
	}
	return fmt.Sprintf(text, args...)
}

func (v *contextView) text(key i18n.Key, args ...any) string {
	return contextText(v.chinese, key, args...)
}

// typedLabel localizes accounting labels without changing the category or
// provenance values in the breakdown. Unknown values remain displayable.
func (v *contextView) typedLabel(key i18n.Key) string {
	if _, ok := contextCatalog[key]; !ok {
		return string(key)
	}
	return v.text(key)
}
