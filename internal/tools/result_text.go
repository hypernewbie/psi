package tools

import (
	"context"
	"fmt"

	"github.com/hypernewbie/psi/internal/i18n"
)

var resultCatalog = i18n.Catalog{
	"dispatch.cancelled":             {English: "cancelled before dispatch: %s", Chinese: "调用尚未分派就已取消：%s"},
	"dispatch.unknown":               {English: "unknown tool %q: supported built-in tools are read, read_many, write, edit, bash, powershell", Chinese: "未知工具 %q：支持的内置工具为 read、read_many、write、edit、bash、powershell"},
	"context.cancelled":              {English: "context canceled", Chinese: "操作已取消"},
	"context.deadline":               {English: "context deadline exceeded", Chinese: "操作已超时"},
	"file.io":                        {English: "%s: %v", Chinese: "%s：%v"},
	"read.image":                     {English: "Read image file [%s]", Chinese: "已读取图像文件 [%s]"},
	"write.path-required":            {English: "write: path is required", Chinese: "write：必须提供 path"},
	"write.content-required":         {English: "write: content is required (string)", Chinese: "write：必须提供字符串 content"},
	"write.wait-cancelled":           {English: "write: cancelled while waiting, before mkdir: %s", Chinese: "write：等待期间已取消，尚未创建目录：%s"},
	"write.after-mkdir-cancelled":    {English: "write: cancelled after mkdir, before write (no file change by this call): %s", Chinese: "write：目录创建步骤完成后、写入前已取消（此调用未改动文件）：%s"},
	"edit.path-required":             {English: "edit: path is required", Chinese: "edit：必须提供 path"},
	"edit.wait-cancelled":            {English: "edit: cancelled while waiting, before read: %s", Chinese: "edit：等待期间已取消，尚未读取文件：%s"},
	"edit.after-read-cancelled":      {English: "edit: cancelled after read, before write (no file change by this call): %s", Chinese: "edit：读取后、写入前已取消（此调用未改动文件）：%s"},
	"edit.after-transform-cancelled": {English: "edit: cancelled after transform, before write (no file change by this call): %s", Chinese: "edit：生成修改内容后、写入前已取消（此调用未改动文件）：%s"},
	"edit.write-failed":              {English: "edit: failed to write: %v", Chinese: "edit：写入失败：%v"},
	"edit.empty-old":                 {English: "edit: edits[].oldText must be non-empty", Chinese: "edit：edits[].oldText 不能为空"},
	"edit.no-match":                  {English: "edit: oldText not found (edit %d)", Chinese: "edit：未找到 oldText（编辑索引 %d）"},
	"edit.multiple-matches":          {English: "edit: oldText matches multiple locations (edit %d); make it unique", Chinese: "edit：oldText 匹配多处（编辑索引 %d）；请使用唯一匹配的文本"},
	"edit.overlap":                   {English: "edit: overlapping edits; merge them into one edit", Chinese: "edit：编辑范围重叠；请合并成一处编辑"},
	"edit.array":                     {English: "edit: edits must contain an array of replacements", Chinese: "edit：edits 必须包含替换数组"},
	"edit.array-empty":               {English: "edit: edits must contain at least one replacement", Chinese: "edit：edits 必须包含至少一处替换"},
	"edit.object":                    {English: "edit: edit %d must be an object", Chinese: "edit：编辑索引 %d 的条目必须为对象"},
	"edit.text-pair":                 {English: "edit: edit %d requires oldText and newText strings", Chinese: "edit：编辑索引 %d 的条目需要字符串 oldText 和 newText"},
	"mutation.before-start":          {English: "%s: cancelled before start: %s", Chinese: "%s：开始前已取消：%s"},
	"mutation.before-write":          {English: "%s: cancelled before write (no file change by this call): %s", Chinese: "%s：写入前已取消（此调用未改动文件）：%s"},
	"mutation.after-write":           {English: "%s: cancelled after write completed (file was modified): %s", Chinese: "%s：写入完成后已取消（文件已修改）：%s"},
	"read.empty":                     {English: "(empty file)", Chinese: "（空文件）"},
	"read.truncated":                 {English: "\n\n[Output truncated. Use offset=%d to continue; use bash for a line larger than 50 KiB.]", Chinese: "\n\n[输出已截断。使用 offset=%d 继续读取；若单行超过 50 KiB，请使用 bash。]"},
	"read.required":                  {English: "read: path is required", Chinese: "read：必须提供 path"},
	"read.range":                     {English: "read: offset and limit must be positive safe integers", Chinese: "read：offset 和 limit 必须为安全范围内的正整数"},
	"read.regular":                   {English: "read: path must be a regular file", Chinese: "read：path 必须指向普通文件"},
	"read.no-images":                 {English: "read: the selected model does not support image input", Chinese: "read：所选模型不支持图像输入"},
	"read.no-bmp":                    {English: "read: BMP images are unsupported by the Anthropic provider; convert to PNG first", Chinese: "read：Anthropic 提供方不支持 BMP 图像，请先转换为 PNG"},
	"read.binary":                    {English: "read: file contains binary data", Chinese: "read：文件包含二进制数据"},
	"read.eof":                       {English: "read: offset %d is beyond end of file", Chinese: "read：offset %d 超出文件末尾"},
	"read.image-limit":               {English: "read: image exceeds the 3 MiB raw-image limit; resize it first", Chinese: "read：原始图像超过 3 MiB 上限，请先调整图像大小"},
	"write.success":                  {English: "Successfully wrote to %s", Chinese: "已写入 %s"},
	"edit.success":                   {English: "Successfully edited %s (%d edit(s))", Chinese: "已编辑 %s（%d 处）"},
	"shell.truncated":                {English: "\n\n[Output truncated. Full output: %s]", Chinese: "\n\n[输出已截断。完整输出：%s]"},
	"shell.cancelled":                {English: "Command cancelled\n", Chinese: "命令已取消\n"},
	"shell.failed":                   {English: "\nCommand failed (exit %d): %s", Chinese: "\n命令失败（退出码 %d）：%s"},
	"shell.gap":                      {English: "\n[... output omitted ...]\n", Chinese: "\n[…… 已省略部分输出 ……]\n"},
	"shell.error-budget":             {English: "Shell execution failed: error details exceed the output budget.", Chinese: "Shell 执行失败：错误详情超出输出上限。"},
	"shell.preview-budget":           {English: "Shell preview unavailable: recovery path or status cannot fit the output budget.", Chinese: "无法预览 Shell 输出：完整输出路径或状态超出输出上限。"},
	"shell.empty":                    {English: "(no output)", Chinese: "（无输出）"},
	"shell.timeout":                  {English: "Command timed out after %g seconds", Chinese: "命令在 %g 秒后超时"},
	"shell.pipe-timeout":             {English: ". The shell exited with code %d after %g seconds, but background processes it started kept writing output until the timeout.", Chinese: "。Shell 以退出码 %d 退出，用时 %g 秒，但它启动的后台进程一直输出，直至超时。"},
	"shell.command-required":         {English: "%s: command is required", Chinese: "%s：必须提供 command"},
	"shell.timeout-range":            {English: "%s: timeout must be a finite number of seconds in (0, 2147483.647]", Chinese: "%s：timeout 必须是 (0, 2147483.647] 范围内的有限秒数"},
}

func cancellationText(language string, err error) string {
	switch err {
	case context.Canceled:
		return resultText(language, "context.cancelled")
	case context.DeadlineExceeded:
		return resultText(language, "context.deadline")
	default:
		return err.Error()
	}
}

func resultText(language string, key i18n.Key, args ...any) string {
	text := resultCatalog.Text(language == "zh", key)
	if len(args) != 0 {
		return fmt.Sprintf(text, args...)
	}
	return text
}
