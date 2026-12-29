package terminal

import (
	"fmt"

	"github.com/hypernewbie/psi/internal/i18n"
)

var chromeCatalog = i18n.Catalog{
	"notice.success": {English: "Success: ", Chinese: "成功："},
	"notice.warning": {English: "Warning: ", Chinese: "警告："},
	"notice.error":   {English: "Error: ", Chinese: "错误："},
}

func chromeText(language string, key i18n.Key, args ...any) string {
	text := chromeCatalog.Text(language == "zh", key)
	if len(args) == 0 {
		return text
	}
	return fmt.Sprintf(text, args...)
}
