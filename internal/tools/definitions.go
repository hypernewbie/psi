package tools

import (
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/i18n"
	"github.com/hypernewbie/psi/internal/provider"
)

var definitionText = i18n.Catalog{
	"read": {
		English: "Read a file. Text is limited to 2000 lines or 50 KiB. Use offset and limit to continue large reads.",
		Chinese: "读取文件。文本最多 2000 行或 50 KiB。用 offset 和 limit 继续读取较大的文件。",
	},
	"write": {
		English: "Create or replace a file with the complete supplied content. Creates parent directories.",
		Chinese: "以提供的完整内容创建或替换文件。按需创建父目录。",
	},
	"edit": {
		English: "Apply unique, non-overlapping exact-text replacements. All edits match the original file. Preserve line endings.",
		Chinese: "精确替换唯一且不重叠的文本。每项编辑都匹配原始文件。保留行尾格式。",
	},
	"bash": {
		English: "Run a command in the selected shell. Returns up to 49,983 bytes including notices and status, with up to 2000 lines of output. A full-output notice points to a temporary capture file. No default timeout. The tool name does not guarantee Bash syntax; use the selected shell's syntax and explicitly invoke an available sh or bash when needed.",
		Chinese: "在选定的 shell 中执行命令。输出最多 2000 行，含提示和状态共不超过 49,983 字节。完整输出提示指向临时文件。没有默认超时。工具名不保证使用 Bash 语法；请使用选定 shell 的语法，必要时显式调用可用的 sh 或 bash。",
	},
	"powershell": {
		English: "Run a PowerShell command in the workspace. Returns up to 49,983 bytes including notices and status, with up to 2000 lines of output. A full-output notice points to a temporary capture file. No default timeout.",
		Chinese: "在工作区运行 PowerShell 命令。输出最多 2000 行，含提示和状态共不超过 49,983 字节。完整输出提示指向临时文件。没有默认超时。",
	},
	"read.path":   {English: "File path, relative to the workspace or absolute", Chinese: "相对于工作区的路径或绝对路径"},
	"read.offset": {English: "First line to read (1-indexed)", Chinese: "起始行号（从 1 开始）"},
	"read.limit":  {English: "Maximum number of lines to read", Chinese: "最多读取的行数"},
	"path":        {English: "File path", Chinese: "文件路径"},
	"content":     {English: "Complete file content", Chinese: "完整文件内容"},
	"edit.old":    {English: "Unique exact text from the original file", Chinese: "原始文件中唯一且精确匹配的文本"},
	"edit.new":    {English: "Replacement text", Chinese: "替换文本"},
	"command":     {English: "Shell command", Chinese: "Shell 命令"},
	"ps.command":  {English: "PowerShell command", Chinese: "PowerShell 命令"},
	"timeout":     {English: "Optional timeout in seconds", Chinese: "可选超时，单位为秒"},
}

// Definitions declares the built-in tools in English.
func Definitions(names []string) []provider.ToolDef {
	return DefinitionsForLanguage(names, config.LanguageEnglish)
}

// DefinitionsForLanguage localizes descriptions without changing accepted inputs.
// The same declarations are persisted in system messages and sent to the model.
func DefinitionsForLanguage(names []string, language string) []provider.ToolDef {
	text := func(key i18n.Key) string { return definitionText.Text(language == config.LanguageChinese, key) }
	str := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description}
	}
	obj := func(properties map[string]any, required ...string) map[string]any {
		return map[string]any{"type": "object", "properties": properties, "required": required}
	}
	defs := map[string]provider.ToolDef{
		Read: {Name: Read, Description: text("read"), Schema: obj(map[string]any{
			"path":   str(text("read.path")),
			"offset": map[string]any{"type": "integer", "minimum": 1, "description": text("read.offset")},
			"limit":  map[string]any{"type": "integer", "minimum": 1, "description": text("read.limit")},
		}, "path")},
		Write: {Name: Write, Description: text("write"), Schema: obj(map[string]any{
			"path": str(text("path")), "content": str(text("content")),
		}, "path", "content")},
		Edit: {Name: Edit, Description: text("edit"), Schema: obj(map[string]any{
			"path": str(text("path")),
			"edits": map[string]any{"type": "array", "minItems": 1, "items": obj(map[string]any{
				"oldText": str(text("edit.old")), "newText": str(text("edit.new")),
			}, "oldText", "newText")},
		}, "path", "edits")},
		Bash: {Name: Bash, Description: text("bash"), Schema: obj(map[string]any{
			"command": str(text("command")), "timeout": map[string]any{"type": "number", "exclusiveMinimum": 0, "description": text("timeout")},
		}, "command")},
		PowerShell: {Name: PowerShell, Description: text("powershell"), Schema: obj(map[string]any{
			"command": str(text("ps.command")), "timeout": map[string]any{"type": "number", "exclusiveMinimum": 0, "description": text("timeout")},
		}, "command")},
	}
	var out []provider.ToolDef
	for _, name := range names {
		if d, ok := defs[name]; ok {
			out = append(out, d)
		}
	}
	return out
}
