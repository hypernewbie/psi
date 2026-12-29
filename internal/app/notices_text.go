package app

import (
	"errors"
	"fmt"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/i18n"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/terminal"
)

// noticesCatalog holds the app-authored notice and command-error text shown
// in the terminal. Entries may contain fmt.Sprintf verbs; callers pass the
// dynamic values through localized or localizedError.
var noticesCatalog = i18n.Catalog{
	"auth.codex-login-required": {English: provider.ErrCodexLoginRequired.Error(), Chinese: "没有 Codex OAuth 登录；请运行 /login openai-codex（不会回退到 API 密钥）"},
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
	"notice.finish-signin-first": {
		English: "Finish or cancel the %s sign-in before submitting.",
		Chinese: "提交前请完成或取消 %s 登录。",
	},
	"notice.resource-reload-failed": {
		English: "Resource reload failed. %s",
		Chinese: "资源重新加载失败。%s",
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
	"notice.request-cancelled": {
		English: "Request cancelled.",
		Chinese: "请求已取消。",
	},
	"notice.bump-reload":       {English: "Bump could not restart after reload: %s", Chinese: "重新加载后无法重启 /bump：%s"},
	"notice.compact-reload":    {English: "Compaction could not restart after reload: %s", Chinese: "重新加载后无法重新开始压缩：%s"},
	"notice.checkpoint-kept":   {English: "Kept the saved compaction checkpoint.", Chinese: "已保留保存的压缩检查点。"},
	"notice.reload-pending":    {English: "Reload is not available while another operation is pending.", Chinese: "其他操作尚未完成，无法重新加载。"},
	"notice.reload-too-large":  {English: "Reload cannot interrupt input that is too large to recover in the editor.", Chinese: "输入过长，无法在编辑器中恢复，不能中断以重新加载。"},
	"notice.reload-cancelling": {English: "Cancelling the run for reload.", Chinese: "正在取消当前任务以重新加载。"},
	"error.wait-reload":        {English: "wait for the pending reload before compacting", Chinese: "请等待重新加载完成后再压缩"},
	"notice.saved-session-only": {
		English: "Saved for this session only: %s",
		Chinese: "仅本会话有效：%s",
	},
	"notice.language-default-stored": {
		English: "Stored the default language; --language keeps the current prompt language.",
		Chinese: "已保存默认语言；--language 保持当前提示词语言。",
	},
	"notice.unsupported-login-provider": {
		English: "unsupported login provider: %s",
		Chinese: "不支持的登录提供方：%s",
	},
	"notice.use-settings": {
		English: "use /settings",
		Chinese: "使用 /settings",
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
	"notice.auth-offline-suffix": {
		English: "%s (offline commands still work; /login [provider], /logout, /model to select, /session for status)",
		Chinese: "%s（离线命令仍可用；/login [provider]、/logout、/model 选择模型、/session 查看状态）",
	},
	"error.use-reload": {
		English: "use /reload",
		Chinese: "使用 /reload",
	},
	"error.use-model": {
		English: "use /model [provider/]model",
		Chinese: "使用 /model [provider/]model",
	},
	"error.use-settings": {
		English: "use /settings",
		Chinese: "使用 /settings",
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
