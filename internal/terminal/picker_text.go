package terminal

import "github.com/hypernewbie/psi/internal/i18n"

var pickerCatalog = i18n.Catalog{
	"settings.hint":       {English: "Enter/Space change · Esc close", Chinese: "Enter/空格 更改 · Esc 关闭"},
	"settings.short-hint": {English: "Enter change · Esc", Chinese: "Enter 更改 · Esc"},
	"choice.too-small":    {English: "Enlarge terminal to select · Esc cancels", Chinese: "请放大终端以选择 · Esc 取消"},
	"choice.hint":         {English: "↑↓ navigate · Enter select · Esc cancel", Chinese: "↑↓ 移动 · Enter 选择 · Esc 取消"},
}

func pickerText(language string, key i18n.Key) string {
	return pickerCatalog.Text(language == "zh", key)
}
