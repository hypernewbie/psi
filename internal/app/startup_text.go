package app

import (
	"errors"
	"fmt"
	"strconv"
	"unicode/utf8"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/i18n"
)

var startupCatalog = i18n.Catalog{
	"docs.unknown-topic":           {English: "unknown docs topic %q\n%s", Chinese: "未知文档主题 %q\n%s"},
	"startup.no-terminal":          {English: "noninteractive input: psi needs a terminal (no print/RPC mode)", Chinese: "输入不是交互式终端：psi 需要终端（当前不在 RPC 模式，且 psi 不支持打印模式）"},
	"trust.title":                  {English: "Trust project folder?", Chinese: "是否信任项目文件夹？"},
	"trust.context":                {English: "Psi can start project MCP servers and load project settings and resources.", Chinese: "信任后，psi 可启动项目 MCP 服务器，加载项目设置和资源。"},
	"trust.allow":                  {English: "Trust", Chinese: "信任"},
	"trust.parent":                 {English: "Trust parent folder (%s)", Chinese: "信任父文件夹（%s）"},
	"trust.allow-once":             {English: "Trust (this session only)", Chinese: "信任（仅本会话）"},
	"trust.deny":                   {English: "Do not trust", Chinese: "不信任"},
	"trust.deny-once":              {English: "Do not trust (this session only)", Chinese: "不信任（仅本会话）"},
	"trust.panel":                  {English: "Project trust", Chinese: "项目信任"},
	"trust.save-hint":              {English: "↑↓ navigate · Enter save · Esc cancel", Chinese: "↑↓ 移动 · Enter 保存 · Esc 取消"},
	"trust.path-encoding":          {English: "Cannot save trust. The folder path is not valid UTF-8.", Chinese: "无法保存信任决定。文件夹路径不是有效的 UTF-8 文本。"},
	"trust.folder-error":           {English: "Cannot verify the project folder. Check the path and permissions.", Chinese: "无法验证项目文件夹。请检查路径和权限。"},
	"trust.folder-changed":         {English: "Project folder changed. Check the folder and try again.", Chinese: "项目文件夹已更改。请检查文件夹后重试。"},
	"trust.changed":                {English: "Cannot save trust. Check trust.json for changes and try again.", Chinese: "无法保存信任决定。请检查 trust.json 的更改后重试。"},
	"trust.read-error":             {English: "Cannot read trust.json. Check the file permissions and JSON format.", Chinese: "无法读取 trust.json。请检查文件权限和 JSON 格式。"},
	"trust.none":                   {English: "none", Chinese: "无"},
	"trust.trusted":                {English: "trusted", Chinese: "已信任"},
	"trust.untrusted":              {English: "untrusted", Chinese: "未信任"},
	"trust.saved-local":            {English: "%s (%s)", Chinese: "%s（%s）"},
	"trust.inherited":              {English: "%s (inherited from %s)", Chinese: "%s（继承自 %s）"},
	"trust.panel-context":          {English: "%s\nSaved decision: %s\nCurrent session: %s", Chinese: "%s\n保存的决定：%s\n当前会话：%s"},
	"trust.saved":                  {English: "Saved trust decision: %s. Restart psi for this to take effect.", Chinese: "已保存信任决定：%s。请重启 psi 使其生效。"},
	"trust.warning":                {English: "This project is not trusted. Project MCP servers and protected resources are disabled. Use /trust to save a trust decision, then restart %s.", Chinese: "此项目不受信任。已禁用项目 MCP 服务器和受保护的项目资源。使用 /trust 保存信任决定，然后重启 %s。"},
	"theme.warning":                {English: "theme warning: %s", Chinese: "主题警告：%s"},
	"theme.fallback":               {English: "theme fallback: %s", Chinese: "主题回退：%s"},
	"skill.note":                   {English: "note: skill %s: %s", Chinese: "提示：技能 %s：%s"},
	"skill.repeated-note":          {English: "note: %s (x%d)", Chinese: "提示：%s（共 %d 次）"},
	"web.note":                     {English: "note: %s", Chinese: "提示：%s"},
	"web.more":                     {English: "note: web access: %d more configuration problem(s)", Chinese: "提示：网页访问还有 %d 个配置问题"},
	"rpc.resume":                   {English: "psi --resume needs a terminal; use --session, --session-id, or --continue in RPC mode", Chinese: "psi --resume 需要终端；在 RPC 模式下请使用 --session、--session-id 或 --continue"},
	"rpc.messages":                 {English: "positional messages are not supported in RPC mode; send a prompt command", Chinese: "RPC 模式不支持位置参数中的消息；请发送 prompt 命令"},
	"rpc.missing-cwd":              {English: "Stored session working directory does not exist: %s\nSession file: %s\nCurrent working directory: %s", Chinese: "已存会话的工作目录不存在：%s\n会话文件：%s\n当前工作目录：%s"},
	"session.set-name":             {English: "set session name: %w", Chinese: "无法设置会话名称：%w"},
	"cwd.session-changed":          {English: "Session changed during directory confirmation. Open the session again.", Chinese: "确认工作目录时会话已更改。请重新打开会话。"},
	"cwd.check":                    {English: "Cannot check session working directory: %w", Chinese: "无法检查会话工作目录：%w"},
	"cwd.missing":                  {English: "Session cwd not found", Chinese: "找不到会话工作目录"},
	"cwd.context":                  {English: "cwd from session file does not exist\n%s\n\nCurrent directory:\n%s", Chinese: "会话文件中的工作目录不存在\n%s\n\n当前工作目录：\n%s"},
	"session.selection-changed":    {English: "The selected session changed. Reopen the picker and select it again.", Chinese: "所选会话已更改。请重新打开会话列表并再次选择。"},
	"session.id-changed":           {English: "session file %s no longer matches ID %q", Chinese: "会话文件 %s 不再匹配 ID %q"},
	"session.not-found":            {English: "session %q was not found in %s", Chinese: "找不到会话 %q（目录：%s）"},
	"session.ambiguous":            {English: "session ID %q is ambiguous; use a longer prefix", Chinese: "会话 ID %q 不唯一，请使用更长的前缀"},
	"session.none-in":              {English: "no sessions found in %s", Chinese: "在 %s 中找不到会话"},
	"selector.sessions":            {English: "Sessions", Chinese: "会话"},
	"selector.no-sessions":         {English: "  No sessions found", Chinese: "  找不到会话"},
	"selector.models":              {English: "Models", Chinese: "模型"},
	"selector.no-models":           {English: "  No matching models", Chinese: "  没有匹配的模型"},
	"selector.no-credentials":      {English: "  No credentialed models. Run /login or set a provider API key.", Chinese: "  没有已配置凭据的模型。请运行 /login 或设置提供方的 API 密钥。"},
	"selector.thinking":            {English: "Thinking levels", Chinese: "推理级别"},
	"selector.no-commands":         {English: "  No matching commands", Chinese: "  没有匹配的命令"},
	"selector.matches":             {English: "%s · %d matches", Chinese: "%s · %d 项匹配"},
	"selector.search":              {English: "Type to search · Esc/Ctrl+C cancel", Chinese: "输入以搜索 · Esc/Ctrl+C 取消"},
	"selector.hint":                {English: "↑/↓ select · PageUp/PageDown move · Enter apply · Esc cancel", Chinese: "↑/↓ 选择 · PageUp/PageDown 翻页 · Enter 应用 · Esc 取消"},
	"selector.hint-medium":         {English: "↑↓ select · PgUp/PgDn · Enter · Esc", Chinese: "↑↓ 选择 · PgUp/PgDn · Enter · Esc"},
	"selector.hint-short":          {English: "↑↓ select · Enter apply · Esc", Chinese: "↑↓ 选择 · Enter 应用 · Esc"},
	"selector.thinking-hint":       {English: "↑/↓ select · PageUp/PageDown move · Enter apply · Ctrl+S save default · Esc cancel", Chinese: "↑/↓ 选择 · PageUp/PageDown 翻页 · Enter 应用 · Ctrl+S 保存默认值 · Esc 取消"},
	"selector.thinking-hint-short": {English: "↑↓ select · PgUp/PgDn · Enter · Ctrl+S save default · Esc", Chinese: "↑↓ 选择 · PgUp/PgDn · Enter · Ctrl+S 保存默认值 · Esc"},
	"selector.model-unavailable":   {English: " unavailable", Chinese: " 不可用"},
	"selector.session-unavailable": {English: "unavailable: ", Chinese: "不可用："},
	"selector.age-now":             {English: "now", Chinese: "刚刚"},
	"selector.age-minute":          {English: "%dm", Chinese: "%d 分钟"},
	"selector.age-hour":            {English: "%dh", Chinese: "%d 小时"},
	"selector.age-day":             {English: "%dd", Chinese: "%d 天"},
	"selector.age-week":            {English: "%dw", Chinese: "%d 周"},
	"selector.age-month":           {English: "%dmo", Chinese: "%d 个月"},
	"selector.age-year":            {English: "%dy", Chinese: "%d 年"},
	"replay.session":               {English: "session %s", Chinese: "会话 %s"},
	"replay.offline":               {English: "Offline: %s (history readable, continuation blocked)", Chinese: "离线：%s（可阅读历史，但无法继续会话）"},
	"replay.unavailable":           {English: "History unavailable: %s", Chinese: "无法读取历史：%s"},
	"replay.compaction-label":      {English: "[compaction] ", Chinese: "[压缩] "},
	"replay.branch-label":          {English: "[branch] ", Chinese: "[分支] "},
	"replay.session-label":         {English: "[session] ", Chinese: "[会话] "},
	"replay.branch":                {English: "Branch: %s", Chinese: "分支：%s"},
	"replay.compacted":             {English: "Compacted from %s tokens (Ctrl+O to expand)", Chinese: "已压缩原有的 %s 个词元（Ctrl+O 展开）"},
	"replay.context-edited":        {English: "Context edited (model context updated, transcript preserved).", Chinese: "已编辑上下文（模型上下文已更新，会话记录保持不变）。"},
	"replay.history-boundary":      {English: "Historical messages (display only, not model input)", Chinese: "历史消息（仅供查看，不作为模型输入）"},
	"banner.hint":                  {English: "esc interrupt · ctrl+c/ctrl+d clear/exit · / commands", Chinese: "esc 中断 · ctrl+c/ctrl+d 清空或退出 · / 命令"},
	"banner.hint-short":            {English: "esc interrupt · / commands", Chinese: "esc 中断 · / 命令"},
	"activity.working":             {English: "Working", Chinese: "正在处理"},
	"activity.shell":               {English: "Running shell", Chinese: "正在运行 shell"},
	"completion.help":              {English: "show AC help and session status", Chinese: "显示 AC 帮助和会话状态"},
	"completion.status":            {English: "show context and compaction settings", Chinese: "显示上下文和压缩设置"},
	"completion.compact":           {English: "compact; resume unfinished work", Chinese: "压缩并继续未完成的工作"},
	"completion.threshold":         {English: "set the adaptive target", Chinese: "设置自适应目标"},
	"completion.end-turn":          {English: "set the completed-run threshold", Chinese: "设置运行结束时的阈值"},
	"completion.end-turn-delay":    {English: "set the delay in minutes", Chinese: "设置延迟（分钟）"},
	"completion.compactor":         {English: "select or clear the summary model", Chinese: "选择或清除总结模型"},
	"completion.enable":            {English: "enable proactive compaction", Chinese: "启用主动压缩"},
	"completion.disable":           {English: "disable proactive compaction", Chinese: "禁用主动压缩"},
	"cwd.continue":                 {English: "Continue in current directory", Chinese: "使用当前工作目录继续"},
	"choice.confirm":               {English: "↑↓ select · Enter confirm · Esc cancel", Chinese: "↑↓ 选择 · Enter 确认 · Esc 取消"},
	"no":                           {English: "No", Chinese: "否"},
}

func startupError(language string, key i18n.Key, args ...any) error {
	text := startupCatalog.Text(language == config.LanguageChinese, key)
	if len(args) == 0 {
		return errors.New(text)
	}
	return fmt.Errorf(text, args...)
}

func startupText(language string, key i18n.Key, args ...any) string {
	text := startupCatalog.Text(language == config.LanguageChinese, key)
	if len(args) != 0 {
		return fmt.Sprintf(text, args...)
	}
	return text
}

// Consent prompts and startup errors use newlines to separate rows.
// Quote nonprinting characters so a path cannot supply its own rows.
func consentPath(path string) string {
	for _, r := range path {
		// Quote the replacement character too so it is distinct from
		// malformed bytes, which Quote shows as hexadecimal escapes.
		if r == utf8.RuneError || !strconv.IsPrint(r) {
			return strconv.Quote(path)
		}
	}
	return path
}

func trustDecisionLabel(language string, trusted bool) string {
	if trusted {
		return startupText(language, "trust.trusted")
	}
	return startupText(language, "trust.untrusted")
}
