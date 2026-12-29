package terminal

import "github.com/hypernewbie/psi/internal/i18n"

var chromeCatalog = i18n.Catalog{
	"notice.success":         {English: "Success: ", Chinese: "成功："},
	"notice.warning":         {English: "Warning: ", Chinese: "警告："},
	"notice.error":           {English: "Error: ", Chinese: "错误："},
	"thinking.label":         {English: "Thinking...", Chinese: "推理中……"},
	"thinking.row":           {English: "Thinking…", Chinese: "推理中……"},
	"footer.auto":            {English: " (auto)", Chinese: "（自动）"},
	"editor.paste-too-large": {English: "Paste exceeds 256 KiB. Draft unchanged.", Chinese: "粘贴内容超过 256 KiB。草稿未更改。"},
	"editor.paste-newline":   {English: "Paste must be on one line. Draft unchanged.", Chinese: "只能粘贴单行内容。草稿未更改。"},
	"editor.input-too-large": {English: "Input exceeds 256 KiB. Draft unchanged.", Chinese: "输入超过 256 KiB。草稿未更改。"},
}

func chromeText(language string, key i18n.Key) string {
	return chromeCatalog.Text(language == "zh", key)
}
