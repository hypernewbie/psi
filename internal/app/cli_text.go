package app

import (
	"errors"
	"fmt"

	"github.com/hypernewbie/psi/internal/argv"
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/i18n"
)

var cliCatalog = i18n.Catalog{
	"language":          {English: `--language must be "en" or "zh"`, Chinese: `--language 必须为 "en" 或 "zh"`},
	"theme-path":        {English: "--theme path must not be empty", Chinese: "--theme 的路径不能为空"},
	"print":             {English: "Pi print mode is not supported; psi requires an interactive terminal", Chinese: "psi 不支持 Pi 的打印模式，需要交互式终端"},
	"at-file":           {English: "Pi @file arguments are not supported; pass file content in a message or use the read tool", Chinese: "psi 不支持 Pi 的 @file 参数；请在消息中提供文件内容，或使用 read 工具"},
	"trust-conflict":    {English: "--approve/--allow-project and --no-approve/--deny-project conflict", Chinese: "--approve/--allow-project 与 --no-approve/--deny-project 冲突"},
	"session-choice":    {English: "choose only one of --continue, --resume, --session, and --session-id", Chinese: "--continue、--resume、--session 和 --session-id 只能选一个"},
	"session-id":        {English: "--session-id: %s", Chinese: "--session-id 无效：%s"},
	"no-name":           {English: "--name requires a non-empty value", Chinese: "--name 需要一个非空值"},
	"cpu-profile":       {English: "--cpu-profile requires a valid file path", Chinese: "--cpu-profile 需要一个有效的文件路径"},
	"mode":              {English: "psi supports only --mode text and --mode rpc; print and JSON modes are not supported", Chinese: "psi 只支持 --mode text 和 --mode rpc，不支持打印或 JSON 模式"},
	"worker-flag":       {English: "--mode worker accepts only --mode, not --%s", Chinese: "--mode worker 只接受 --mode，不接受 --%s"},
	"worker-positional": {English: "--mode worker accepts no positional arguments or nonempty -- tail", Chinese: "--mode worker 不接受位置参数或非空的 -- 后续参数"},
	"tui-mode":          {English: "psi uses the regular inline terminal; --tui-mode fullscreen is not supported", Chinese: "psi 使用常规内联终端，不支持 --tui-mode fullscreen"},
	"model-conflict":    {English: "--model provider %q conflicts with --provider %q", Chinese: "--model 中的提供方 %q 与 --provider %q 冲突"},
	"no-model":          {English: "--model requires a model ID", Chinese: "--model 需要模型 ID"},
	"provider":          {English: "unsupported provider %q (available: %s)", Chinese: "不支持的提供方 %q（可用：%s）"},
	"flag-value":        {English: "Invalid option value. See --help.", Chinese: "选项的值无效。请查看 --help。"},
}

// cliOptionError retains the English error contract of Parse. A Go flag
// callback can add a diagnostic that restates its value; retain that error for
// compatibility but don't use it to construct Chinese display text.
type cliOptionError struct {
	key   i18n.Key
	args  []any
	cause error
}

func badOption(key i18n.Key, args ...any) *cliOptionError {
	return &cliOptionError{key: key, args: args}
}

func (e *cliOptionError) Error() string {
	if e.cause != nil {
		return e.cause.Error()
	}
	return e.text(false)
}

func (e *cliOptionError) text(chinese bool) string {
	text := cliCatalog.Text(chinese, e.key)
	if len(e.args) == 0 {
		return text
	}
	return fmt.Sprintf(text, e.args...)
}

func (e *cliOptionError) Unwrap() error { return e.cause }

type cliDisplayError struct {
	text  string
	cause error
}

func (e cliDisplayError) Error() string { return e.text }
func (e cliDisplayError) Unwrap() error { return e.cause }

func displayCLIError(language string, err error) error {
	if language != config.LanguageChinese {
		return err
	}
	var option *cliOptionError
	var syntax *argv.SyntaxError
	var text string
	switch {
	case errors.As(err, &option):
		text = option.text(true)
	case errors.As(err, &syntax):
		text = syntax.Display(true)
	default:
		// flag.FlagSet does not expose a structured error for an invalid bool
		// value. Avoid parsing or echoing the diagnostic and the supplied value.
		text = cliCatalog.Text(true, "flag-value")
	}
	return cliDisplayError{text: text, cause: err}
}
