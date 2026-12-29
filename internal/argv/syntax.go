package argv

import (
	"fmt"
	"strings"

	"github.com/hypernewbie/psi/internal/i18n"
)

const (
	loneDash            i18n.Key = "lone-dash"
	malformedOption     i18n.Key = "malformed-option"
	singleDashOption    i18n.Key = "single-dash-option"
	unknownOption       i18n.Key = "unknown-option"
	optionalNeedsInline i18n.Key = "optional-needs-inline"
	missingValue        i18n.Key = "missing-value"
	unexpectedArguments i18n.Key = "unexpected-arguments"
)

var syntaxCatalog = i18n.Catalog{
	loneDash:            {English: `lone "-" is not a valid option`, Chinese: `单独的 "-" 不是有效选项`},
	malformedOption:     {English: "malformed option", Chinese: "选项格式无效"},
	singleDashOption:    {English: "single-dash options are not accepted", Chinese: "不接受单连字符选项"},
	unknownOption:       {English: "unknown option %s", Chinese: "未知选项 %q"},
	optionalNeedsInline: {English: "flag %s needs an explicit =value or --%s", Chinese: "选项 %s 需要显式的 =value，或改用 --%s"},
	missingValue:        {English: "flag %s needs a value", Chinese: "选项 %s 需要一个值"},
	unexpectedArguments: {English: "flag parsing left %d unexpected arguments", Chinese: "解析选项后剩余 %d 个意外参数"},
}

// SyntaxError describes a command-line syntax problem caught by Parse, not a
// value rejected by flag.FlagSet. It does not contain option operands.
type SyntaxError struct {
	kind   i18n.Key
	option string
	count  int
}

func (e *SyntaxError) Error() string { return e.Display(false) }

// Display selects Chinese or English without altering the parser result.
func (e *SyntaxError) Display(chinese bool) string {
	text := syntaxCatalog.Text(chinese, e.kind)
	switch e.kind {
	case unknownOption, missingValue:
		return fmt.Sprintf(text, e.option)
	case optionalNeedsInline:
		return fmt.Sprintf(text, e.option, strings.TrimPrefix(e.option, "-"))
	case unexpectedArguments:
		return fmt.Sprintf(text, e.count)
	default:
		return text
	}
}
