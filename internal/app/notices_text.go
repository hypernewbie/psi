package app

import (
	"errors"
	"fmt"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/i18n"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/terminal"
)

// noticesCatalog holds the app-authored notice and command-error text shown
// in the terminal. Entries may contain fmt.Sprintf verbs; callers pass the
// dynamic values through localized or localizedError.
var noticesCatalog = i18n.Catalog{
	"fast.suffix":         {English: " fast", Chinese: " 快速"},
	"fast.on":             {English: "Fast mode on: %s, about twice the token price.", Chinese: "快速模式已开启：%s，词元价格约为标准档的两倍。"},
	"fast.on-unsupported": {English: "Fast mode on; it reaches GPT models only, not %s.", Chinese: "快速模式已开启。它仅适用于 OpenAI Responses 和 Codex 上的 GPT 模型；%s 不支持服务档。"},
	"fast.off":            {English: "Fast mode off.", Chinese: "快速模式已关闭。"},
	"fast.status-on":      {English: "Fast mode: on", Chinese: "快速模式：开启"},
	"fast.status-off":     {English: "Fast mode: off", Chinese: "快速模式：关闭"},
	"fast.applies":        {English: "Applies to %s, compaction summaries included", Chinese: "适用于 %s，包括压缩摘要请求"},
	"fast.unsupported":    {English: "No service tier for %s; GPT models on OpenAI Responses and Codex take one", Chinese: "%s 不支持服务档；只有 OpenAI Responses 和 Codex 上的 GPT 模型支持"},
	"fast.help": {
		English: "/fast toggles it; /fast on|off sets it; /fast status shows this\npsi warns about standard-tier fallback on direct OpenAI Responses, not Codex.",
		Chinese: "/fast 切换模式；/fast on|off 设置模式；/fast status 查看状态\n只有直连 OpenAI Responses 回退到标准档时，psi 才会提示；Codex 不会显示此警告。",
	},
	"fast.syntax": {English: "Usage: /fast [on|off|status]", Chinese: "用法：/fast [on|off|status]"},
	"session.status": {
		English: "session %s\n%sfile %s\ncwd %s\nprovider %s api %s\nrequested model %s\nlast returned model %s\nthinking %s\ncontext messages %d, estimated context tokens %d\nstored usage: input %g, output %g, cache read %g, cache write %g, total %g (%d attempts)\nprice unknown (no cost calculation)\ncontinuation: %s",
		Chinese: "会话 %s\n%s文件 %s\n工作目录 %s\n提供方 %s API %s\n请求的模型 %s\n最近返回的模型 %s\n推理 %s\n上下文消息 %d 条，估算 %d 个令牌\n已存用量：输入 %g，输出 %g，缓存读取 %g，缓存写入 %g，共 %g（%d 次尝试）\n价格未知（未计算费用）\n继续状态：%s",
	},
	"session.no-returned-model":           {English: "unknown (no stored response)", Chinese: "未知（无已存响应）"},
	"session.status-name":                 {English: "name %s\n", Chinese: "名称 %s\n"},
	"session.continuation-blocked":        {English: "blocked: %s", Chinese: "已阻止：%s"},
	"session.continuation-ok":             {English: "ok", Chinese: "可继续"},
	"session.theme-builtin":               {English: "built-in", Chinese: "内置"},
	"session.theme":                       {English: "theme %s (%s, %s, %s; %s)", Chinese: "主题 %s（%s，%s，%s；%s）"},
	"session.theme-fallback":              {English: "theme fallback: %s", Chinese: "主题回退：%s"},
	"session.new":                         {English: "✓ New session started", Chinese: "✓ 已开始新会话"},
	"models.provider":                     {English: "provider", Chinese: "提供方"},
	"models.model":                        {English: "model", Chinese: "模型"},
	"models.context":                      {English: "context", Chinese: "上下文"},
	"models.max-output":                   {English: "max-out", Chinese: "输出上限"},
	"models.thinking":                     {English: "thinking", Chinese: "思考"},
	"models.images":                       {English: "images", Chinese: "图像"},
	"models.yes":                          {English: "yes", Chinese: "支持"},
	"models.no":                           {English: "no", Chinese: "不支持"},
	"models.no-match":                     {English: "No models matching %q", Chinese: "没有与 %q 匹配的模型"},
	"models.empty":                        {English: "No models available in the local catalog.", Chinese: "本地目录中没有可用模型。"},
	"startup.no-terminal":                 {English: "noninteractive input: psi needs a terminal (no print/RPC mode)", Chinese: "输入不是交互式终端：psi 需要终端（当前不在 RPC 模式，且 psi 不支持打印模式）"},
	"session.name":                        {English: "Session name: %s", Chinese: "会话名称：%s"},
	"session.name-set":                    {English: "Session name set: %s", Chinese: "会话名称已设置：%s"},
	"session.clone-empty":                 {English: "Nothing to clone yet", Chinese: "没有可克隆的内容"},
	"session.already-current":             {English: "already on session %s", Chinese: "已在会话 %s 中"},
	"session.resumed":                     {English: "resumed %s", Chinese: "已恢复会话 %s"},
	"session.none":                        {English: "no sessions found", Chinese: "找不到会话"},
	"session.cloned":                      {English: "Cloned to new session", Chinese: "已克隆到新会话"},
	"model.current":                       {English: "current %s/%s thinking %s (use /model with a provider/model name)", Chinese: "当前模型 %s/%s，推理 %s（使用 /model 加提供方/模型名称）"},
	"model.selected":                      {English: "Model: %s", Chinese: "模型：%s"},
	"thinking.current":                    {English: "thinking %s (supported: %s)", Chinese: "推理 %s（支持：%s）"},
	"thinking.selected":                   {English: "Thinking level: %s", Chinese: "推理级别：%s"},
	"auth.codex-login-required":           {English: provider.ErrCodexLoginRequired.Error(), Chinese: "没有 Codex OAuth 登录；请运行 /login openai-codex（不会回退到 API 密钥）"},
	"notice.shell-session-changed":        {English: "the session changed before the shell result could be saved", Chinese: "保存 shell 结果前会话已切换"},
	"notice.shell-unsaved":                {English: "UNSAVED shell output. Storage is blocked; do not continue this session. %s", Chinese: "shell 输出未保存。存储已阻塞；请勿继续此会话。%s"},
	"notice.shell-remaining-unsaved":      {English: "The remaining shell results are UNSAVED and will not be retried.", Chinese: "其余 shell 结果未保存，不会重试。"},
	"notice.shell-session-change-blocked": {English: "Finish or cancel the shell command before changing the session.", Chinese: "请在 shell 命令结束或取消后切换会话。"},
	"notice.shell-already-running":        {English: "Finish or cancel the running shell command before starting another.", Chinese: "请在当前 shell 命令结束或取消后运行另一条命令。"},
	"notice.shell-pending":                {English: "Wait for the pending shell results to settle before running another shell command.", Chinese: "请等待尚未处理的 shell 结果处理完毕，再运行另一条 shell 命令。"},
	"notice.shell-blocked":                {English: "Finish or cancel the current operation before running a shell command.", Chinese: "请在当前操作结束或取消后运行 shell 命令。"},
	"notice.compaction-already-running":   {English: "Compaction is already running.", Chinese: "压缩正在进行。"},
	"notice.theme-watch-unavailable": {
		English: "Theme file watching is unavailable; use /reload to apply theme changes.",
		Chinese: "主题文件监视不可用；使用 /reload 应用主题更改。",
	},
	"notice.signin-saved-activation-skipped": {
		English: "%s sign-in saved, but model activation was skipped after cancel. Use /model to select a model.",
		Chinese: "已保存 %s 登录，但取消后跳过了模型激活。使用 /model 选择模型。",
	},
	"notice.signin-saved-session-changed": {
		English: "%s sign-in saved, but the session changed. Use /model to select a model.",
		Chinese: "已保存 %s 登录，但会话已更改。使用 /model 选择模型。",
	},
	"notice.signin-cancelled": {
		English: "%s sign-in cancelled.",
		Chinese: "%s 登录已取消。",
	},
	"notice.close-browser-tab": {
		English: "Close the browser tab.",
		Chinese: "请关闭浏览器标签页。",
	},
	"notice.auto-compaction-failed": {
		English: "Auto-compaction failed: %s",
		Chinese: "自动压缩失败：%s",
	},
	"notice.finish-signin-first": {
		English: "Finish or cancel the %s sign-in before submitting.",
		Chinese: "提交前请完成或取消 %s 登录。",
	},
	"notice.storage-blocked": {
		English: "Storage is blocked: %s",
		Chinese: "存储被阻塞：%s",
	},
	"notice.storage-blocked-new": {
		English: "Storage is blocked: %s (open a checked copy or /new)",
		Chinese: "存储被阻塞：%s（请打开已检查的副本或使用 /new）",
	},
	"notice.cancelling-for-compaction": {
		English: "Cancelling the run for compaction.",
		Chinese: "正在取消当前运行以进行压缩。",
	},
	"notice.resource-reload-failed": {
		English: "Resource reload failed. %s",
		Chinese: "资源重新加载失败。%s",
	},
	"notice.list-paused": {
		English: "List loop paused: %s. Send an ordinary reply from the idle editor to resume, or use /loop-stop.",
		Chinese: "列表循环已暂停：%s。编辑器空闲时发送普通回复即可继续，也可以使用 /loop-stop。",
	},
	"notice.list-invalid": {
		English: "Ignored invalid saved list loop state.",
		Chinese: "已忽略无效的列表循环存档状态。",
	},
	"notice.list-shell": {
		English: "Finish or cancel the shell command before resuming the list.",
		Chinese: "请先完成或取消 shell 命令，再继续执行列表。",
	},
	"notice.loop-stop-failed": {
		English: "Could not stop loop: %s",
		Chinese: "无法停止循环：%s",
	},
	"notice.no-active-loop": {
		English: "No active loop",
		Chinese: "没有活动循环",
	},
	"notice.loop-stopped": {
		English: "Loop stopped after %d iteration(s)",
		Chinese: "循环在 %d 次迭代后停止",
	},
	"notice.theme-reload-failed": {
		English: "Theme reload failed; the last valid theme remains active. %s",
		Chinese: "主题重新加载失败；仍使用上一个有效主题。%s",
	},
	"notice.signin-browser": {
		English: "Complete %s sign-in in your browser: %s",
		Chinese: "请在浏览器中完成 %s 登录：%s",
	},
	"notice.signin-browser-manual": {
		English: "The browser did not open automatically. Open the sign-in link above on this machine.",
		Chinese: "浏览器未自动打开。请在本机打开上面的登录链接。",
	},
	"notice.attachment-undelivered": {
		English: "An attachment prompt was not delivered. Phi keeps a saved copy you can restore.",
		Chinese: "附件提示未能送达。Phi 保留了可恢复的副本。",
	},
	"notice.attachment-not-sent": {
		English: "An undelivered attachment prompt was not sent. Phi keeps a saved copy you can restore.",
		Chinese: "未送达的附件提示未发送。Phi 保留了可恢复的副本。",
	},
	"notice.attachments-discarded": {
		English: "%d undelivered attachment prompt(s) were discarded when the session changed",
		Chinese: "会话更改时丢弃了 %d 个未送达的附件提示",
	},
	"notice.unsaved-output": {
		English: "UNSAVED output. Storage is blocked; do not continue this session. Open a checked copy or use /new.",
		Chinese: "输出未保存。存储被阻塞；不要继续此会话。请打开已检查的副本或使用 /new。",
	},
	"notice.unsaved-output-detail": {
		English: "UNSAVED output. Storage is blocked; do not continue this session. Open a checked copy or use /new. %s",
		Chinese: "输出未保存。存储被阻塞；不要继续此会话。请打开已检查的副本或使用 /new。%s",
	},
	"notice.run-interrupted": {
		English: "The run was interrupted. Any streamed partial response was saved with an interrupted outcome; review it before continuing.",
		Chinese: "运行已中断。任何已流式输出的部分回复都以中断结果保存；继续前请检查。",
	},
	"notice.visible-saved-cancelled": {
		English: "Visible output was saved, but the operation was cancelled.",
		Chinese: "可见输出已保存，但操作已取消。",
	},
	"notice.request-cancelled": {
		English: "Request cancelled.",
		Chinese: "请求已取消。",
	},
	"notice.output-limit":           {English: agent.ErrOutputLimit.Error(), Chinese: "模型已达到输出上限；回复已保存，未执行工具调用。"},
	"notice.stream-incomplete":      {English: "provider stream interrupted: " + provider.ErrIncompleteAnthropicStream.Error(), Chinese: "提供方响应不完整：缺少 message_start、停止原因或 message_stop"},
	"notice.compaction-use-bump":    {English: " Use /bump to continue the unfinished task.", Chinese: "请使用 /bump 继续未完成的任务。"},
	"activity.retry":                {English: "Retrying (%d/%d) in %ds... (escape to cancel)", Chinese: "重试（%d/%d）将在 %d 秒后开始…（Esc 取消）"},
	"activity.compact-auto":         {English: "Auto-compacting... (escape to cancel)", Chinese: "正在自动压缩…（Esc 取消）"},
	"activity.compact-overflow":     {English: "Context overflow detected, Auto-compacting... (escape to cancel)", Chinese: "上下文已超出限制，正在自动压缩…（Esc 取消）"},
	"activity.compact-manual":       {English: "Compacting context... (escape to cancel)", Chinese: "正在压缩上下文…（Esc 取消）"},
	"notice.compacted-once":         {English: "Session compacted 1 time", Chinese: "会话已压缩 1 次"},
	"notice.compacted-times":        {English: "Session compacted %d times", Chinese: "会话已压缩 %d 次"},
	"notice.exit-confirm":           {English: terminal.ExitHintText, Chinese: "再次输入 quit 或 exit 退出。"},
	"notice.thinking-visible":       {English: "Thinking blocks: visible", Chinese: "推理块：可见"},
	"notice.thinking-hidden":        {English: "Thinking blocks: hidden", Chinese: "推理块：已隐藏"},
	"notice.output-expanded":        {English: "Shell, skill and web output: expanded", Chinese: "Shell、技能和网页输出：已展开"},
	"notice.output-collapsed":       {English: "Shell, skill and web output: collapsed", Chinese: "Shell、技能和网页输出：已折叠"},
	"notice.queue-partial":          {English: "Restored %d queued messages; %d remain. Make room and run /dequeue again.", Chinese: "已恢复 %d 条排队消息，还剩 %d 条。请腾出空间后再次运行 /dequeue。"},
	"notice.attachment-interrupted": {English: "An interrupted attachment prompt was not retried. Phi keeps a saved copy you can restore.", Chinese: "未重试被中断的附件提示词。可从 Phi 恢复已保存的副本。"},
	"notice.bump-reload":            {English: "Bump could not restart after reload: %s", Chinese: "重新加载后无法重启 /bump：%s"},
	"notice.compact-reload":         {English: "Compaction could not restart after reload: %s", Chinese: "重新加载后无法重新开始压缩：%s"},
	"notice.checkpoint-kept":        {English: "Kept the saved compaction checkpoint.", Chinese: "已保留保存的压缩检查点。"},
	"notice.reload-pending":         {English: "Reload is not available while another operation is pending.", Chinese: "其他操作尚未完成，无法重新加载。"},
	"notice.reload-too-large":       {English: "Reload cannot interrupt input that is too large to recover in the editor.", Chinese: "输入过长，无法在编辑器中恢复，不能中断以重新加载。"},
	"notice.reload-cancelling":      {English: "Cancelling the run for reload.", Chinese: "正在取消当前任务以重新加载。"},
	"error.wait-reload":             {English: "wait for the pending reload before compacting", Chinese: "请等待重新加载完成后再压缩"},
	"notice.queue-compaction":       {English: "Queued message for after compaction", Chinese: "消息已排队，将在压缩后处理"},
	"notice.queue-empty":            {English: "No queued messages to restore", Chinese: "没有可恢复的排队消息"},
	"notice.queue-restored-one":     {English: "Restored 1 queued message to editor", Chinese: "已将 1 条排队消息恢复到编辑器"},
	"notice.queue-restored":         {English: "Restored %d queued messages to editor", Chinese: "已将 %d 条排队消息恢复到编辑器"},
	"notice.exit-undelivered":       {English: "%d undelivered attachment prompt(s) were not sent; Phi keeps a saved copy.", Chinese: "%d 条带附件的提示词未发送；Phi 保留已保存的副本。"},
	"notice.retry-failed": {
		English: "Retry failed after %d attempts: %s",
		Chinese: "重试 %d 次后失败：%s",
	},
	"notice.visible-saved-incomplete": {
		English: "The visible response was saved, but the operation did not complete. %s",
		Chinese: "可见回复已保存，但操作未完成。%s",
	},
	"notice.compaction-cancelled": {
		English: "Compaction cancelled.",
		Chinese: "压缩已取消。",
	},
	"notice.compaction-not-started": {
		English: "Compaction could not start. %s",
		Chinese: "压缩无法启动。%s",
	},
	"notice.saved-session-only": {
		English: "Saved for this session only: %s",
		Chinese: "仅本会话有效：%s",
	},
	"notice.language-default-stored": {
		English: "Stored the default language; --language keeps the current prompt language.",
		Chinese: "已保存默认语言；--language 保持当前提示词语言。",
	},
	"notice.theme-default-stored": {
		English: "Stored the default theme; --use-theme keeps the current display.",
		Chinese: "已保存默认主题；--use-theme 保持当前显示。",
	},
	"notice.thinking-default-saved": {
		English: "Saved default thinking level: %s",
		Chinese: "已保存默认思考级别：%s",
	},
	"notice.invalid-model": {
		English: "invalid model %s",
		Chinese: "无效模型 %s",
	},
	"notice.finish-run-first": {
		English: "Finish or cancel the run before using this picker.",
		Chinese: "使用此选择器前请完成或取消当前运行。",
	},
	"notice.unsupported-login-provider": {
		English: "unsupported login provider: %s",
		Chinese: "不支持的登录提供方：%s",
	},
	"notice.use-loop-stop": {
		English: "use /loop-stop",
		Chinese: "使用 /loop-stop",
	},
	"notice.reloaded-resources": {
		English: "Reloaded themes, display settings, prompt inputs, skills, and queue modes",
		Chinese: "已重新加载主题、显示设置、提示词输入、技能和队列模式",
	},
	"notice.reloaded-model-catalog": {
		English: "; refreshed model catalog",
		Chinese: "；已刷新模型目录",
	},
	"notice.no-credentialed-models": {
		English: "No credentialed models. Run /login or set a provider API key.",
		Chinese: "没有可用凭据的模型。运行 /login 或设置提供方 API 密钥。",
	},
	"notice.models-json-error": {
		English: "models.json error: %s",
		Chinese: "models.json 错误：%s",
	},
	"notice.nothing-to-compact-recent": {
		English: "Nothing to compact yet. Recent conversation is already within the retained budget.",
		Chinese: "暂无可压缩内容。最近的对话已在保留预算内。",
	},
	"notice.nothing-to-compact-empty": {
		English: "Nothing to compact yet. The session has no conversation history.",
		Chinese: "暂无可压缩内容。此会话没有对话历史。",
	},
	"notice.nothing-to-compact-done": {
		English: "Nothing to compact yet. This session is already compacted.",
		Chinese: "暂无可压缩内容。此会话已压缩。",
	},
	"notice.auth-offline-suffix": {
		English: "%s (offline commands still work; /login [provider], /logout, /model to select, /session for status)",
		Chinese: "%s（离线命令仍可用；/login [provider]、/logout、/model 选择模型、/session 查看状态）",
	},
	"notice.usage-name": {
		English: "Usage: /name <name>",
		Chinese: "用法：/name <name>",
	},
	"notice.session-name-normalized": {
		English: "Session name was normalized from %q to %q",
		Chinese: "会话名称已从 %q 规范化为 %q",
	},
	"notice.error-prefix": {
		English: "error: ",
		Chinese: "错误：",
	},
	"error.unknown-command": {
		English: "unknown command",
		Chinese: "未知命令",
	},
	"error.use-reload": {
		English: "use /reload",
		Chinese: "使用 /reload",
	},
	"error.use-clone": {
		English: "use /clone",
		Chinese: "使用 /clone",
	},
	"error.use-model": {
		English: "use /model [provider/]model",
		Chinese: "使用 /model [provider/]model",
	},
	"error.use-settings": {
		English: "use /settings",
		Chinese: "使用 /settings",
	},
	"error.unknown-thinking-level": {
		English: "Unknown thinking level %q. Available levels: %s.",
		Chinese: "未知思考级别 %q。可用级别：%s。",
	},
}

// localized returns the notice or error text in the language that governs the
// prompt. Arguments follow fmt.Sprintf rules when present. Keys are looked up
// in the notice catalog first, then the login catalog.
func (r *runtime) localized(key i18n.Key, args ...any) string {
	return noticeText(r.chineseUI(), key, args...)
}

// noticeText resolves app-authored text in both catalogs for callers without a
// runtime, such as selectors and the Codex login panel. Arguments follow
// fmt.Sprintf rules when present.
func noticeText(chinese bool, key i18n.Key, args ...any) string {
	text := noticesCatalog.Text(chinese, key)
	if text == string(key) {
		text = loginCatalog.Text(chinese, key)
	}
	if len(args) == 0 {
		return text
	}
	return fmt.Sprintf(text, args...)
}

func (r *runtime) noticeRows(kind terminal.NoticeKind, text string, width int) []string {
	return terminal.FormatDocumentBlock(terminal.DocumentBlock{Kind: terminal.DocumentNotice, NoticeKind: kind, Text: text}, width,
		terminal.PresentationSnapshot{Language: effectivePromptLanguage(r.options, r.settings), NoColor: noColorEnvironment(), Theme: r.theme})
}

// responseFailureText translates known causes at the terminal boundary.
// A joined storage or cancellation failure retains its original details.
func (r *runtime) responseFailureText(err error) string {
	if err == agent.ErrOutputLimit {
		return r.localized("notice.output-limit")
	}
	cause := err
	if stream, ok := err.(*provider.StreamInterrupt); ok {
		cause = stream.Err
	}
	if _, joined := cause.(interface{ Unwrap() []error }); !joined && errors.Is(cause, provider.ErrIncompleteAnthropicStream) {
		return r.localized("notice.stream-incomplete")
	}
	return err.Error()
}

func authFailureText(language string, err error) string {
	if missing, ok := err.(*provider.MissingAPIKeyError); ok {
		return missing.Display(language)
	}
	if err == provider.ErrCodexLoginRequired {
		return noticesCatalog.Text(language == config.LanguageChinese, "auth.codex-login-required")
	}
	return err.Error()
}

func (r *runtime) authFailureText() string {
	return authFailureText(effectivePromptLanguage(r.options, r.settings), r.authErr)
}

func (r *runtime) localizedError(key i18n.Key, args ...any) error {
	return errors.New(r.localized(key, args...))
}
