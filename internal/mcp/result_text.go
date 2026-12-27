package mcp

import (
	"fmt"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/i18n"
)

var resultCatalog = i18n.Catalog{
	"call.unavailable":   {English: "MCP tool %s/%s is unavailable (%s)", Chinese: "MCP 工具 %s/%s 不可用（%s）"},
	"call.cancelled":     {English: "MCP tool %s/%s was cancelled", Chinese: "MCP 工具 %s/%s 已取消"},
	"call.timeout":       {English: "MCP tool %s/%s timed out (%s)", Chinese: "MCP 工具 %s/%s 超时（%s）"},
	"call.admission":     {English: "admission", Chinese: "等待发送"},
	"call.progress":      {English: "waiting for progress", Chinese: "等待进度"},
	"call.deadline":      {English: "hard deadline", Chinese: "达到最长等待时间"},
	"call.failed":        {English: "MCP tool %s/%s failed (%s)", Chinese: "MCP 工具 %s/%s 调用失败（%s）"},
	"call.failed-detail": {English: "MCP tool %s/%s failed: %s", Chinese: "MCP 工具 %s/%s 调用失败：%s"},
	"call.uncertain":     {English: "; the outcome may be unknown", Chinese: "；结果可能未知"},
	"empty":              {English: "MCP tool returned an empty result", Chinese: "MCP 工具返回了空结果"},
	"interactive":        {English: "MCP tool %s/%s requires interactive input, which psi does not support", Chinese: "MCP 工具 %s/%s 需要交互输入，psi 不支持该功能"},
	"image":              {English: "MCP image omitted: unsupported MIME type %q or image larger than 3 MiB", Chinese: "已省略 MCP 图像：不支持 MIME 类型 %q，或图像超过 3 MiB"},
	"resource.error":     {English: "MCP embedded resource could not be converted: %s", Chinese: "无法转换 MCP 嵌入资源：%s"},
	"resource.missing":   {English: "missing resource", Chinese: "缺少资源"},
	"resource.empty":     {English: "empty resource", Chinese: "资源为空"},
	"resource.image":     {English: "MCP embedded image omitted: unsupported MIME type or image larger than 3 MiB", Chinese: "已省略 MCP 嵌入图像：MIME 类型不受支持，或图像超过 3 MiB"},
	"resource.utf8":      {English: "MCP text resource was not valid UTF-8 and was omitted", Chinese: "已省略 MCP 文本资源：内容不是有效的 UTF-8"},
	"resource.saved":     {English: "MCP binary resource saved to %s", Chinese: "MCP 二进制资源已保存到 %s"},
	"resource.name":      {English: "resource", Chinese: "资源"},
	"resource.link":      {English: "MCP resource link: %s (%s)", Chinese: "MCP 资源链接：%s (%s)"},
	"audio":              {English: "MCP audio content is not supported", Chinese: "不支持 MCP 音频内容"},
	"unsupported":        {English: "MCP returned unsupported content", Chinese: "MCP 返回了不受支持的内容"},
	"structured":         {English: "MCP structured result could not be encoded", Chinese: "无法编码 MCP 结构化结果"},
	"tool.error":         {English: "MCP tool %s/%s returned an error", Chinese: "MCP 工具 %s/%s 返回了错误"},
	"tool.no-output":     {English: "(no output)", Chinese: "（无输出）"},
	"truncated":          {English: "\n\n[... output truncated ...]\n\n", Chinese: "\n\n[……输出已截断……]\n\n"},
	"unsaved":            {English: "MCP output was truncated and the full output could not be saved.", Chinese: "MCP 输出已截断，无法保存完整输出。"},
	"full.read":          {English: "Full output saved to %s. Read it with offset/limit to view the complete text.", Chinese: "完整输出已保存到 %s。使用 read 的 offset 和 limit 查看完整文本。"},
	"full.no-read":       {English: "Full output saved to %s, but the read tool is not enabled in this session.", Chinese: "完整输出已保存到 %s，但本会话未启用 read 工具。"},
}

func resultText(language string, key i18n.Key, args ...any) string {
	text := resultCatalog.Text(language == config.LanguageChinese, key)
	if len(args) != 0 {
		return fmt.Sprintf(text, args...)
	}
	return text
}
