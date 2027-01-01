// Package docs embeds psi's documentation so the binary can print it without a
// checkout and the system prompt can list its topics.
package docs

import (
	"embed"
	"strings"
)

//go:embed *.md zh/*.md
var files embed.FS

// Topic is one document served by `psi --docs`.
type Topic struct {
	Name           string
	Summary        string
	ChineseSummary string
}

// Topics is the ordered list of served documents. Markdown files in this
// directory that are not listed here (QA reports, acceptance suites) stay out
// of `--docs`.
var Topics = []Topic{
	{Name: "index", Summary: "Map of the psi documentation", ChineseSummary: "psi 文档索引"},
	{Name: "quickstart", Summary: "First run: provider setup and a first prompt", ChineseSummary: "首次运行：配置提供商并发送第一条提示词"},
	{Name: "usage", Summary: "Use psi in the terminal: prompts, steering, commands", ChineseSummary: "终端使用指南：提示词、引导和命令"},
	{Name: "cli", Summary: "Every command-line flag and what psi rejects", ChineseSummary: "命令行选项和不受支持的用法"},
	{Name: "config", Summary: "settings.json, models.json, and precedence", ChineseSummary: "settings.json、models.json 和配置优先级"},
	{Name: "web", Summary: "Native web fetch, configuration, and network guard", ChineseSummary: "内置网页抓取、配置和网络防护"},
	{Name: "mcp", Summary: "MCP servers, tools, exposure, limits, and security", ChineseSummary: "MCP 服务器、工具、公开范围、限制和安全"},
	{Name: "providers", Summary: "Supported providers, credentials, and models", ChineseSummary: "受支持的提供商、凭据和模型"},
	{Name: "sessions", Summary: "Session files, resume, clone, and storage", ChineseSummary: "会话文件、继续会话、克隆和存储"},
	{Name: "compaction", Summary: "Automatic and manual context compaction", ChineseSummary: "自动和手动上下文压缩"},
	{Name: "skills", Summary: "On-demand instruction files and /skill commands", ChineseSummary: "按需加载的说明文件和 /skill 命令"},
	{Name: "security", Summary: "Project trust, permissions, and what leaves the process", ChineseSummary: "项目信任、权限和发送到进程外的数据"},
	{Name: "env", Summary: "Provider keys and directory or shell overrides", ChineseSummary: "提供商密钥、目录和 shell 覆盖设置"},
	{Name: "how-psi-works", Summary: "Agent loop, context assembly, and sessions", ChineseSummary: "智能体循环、上下文组装和会话"},
	{Name: "keyboard", Summary: "Keys, prefixes, and slash commands", ChineseSummary: "按键、前缀和斜杠命令"},
	{Name: "limitations", Summary: "Unsupported Pi features and known gaps", ChineseSummary: "不受支持的 Pi 功能和已知限制"},
	{Name: "recovery", Summary: "Recovery after an interruption or crash", ChineseSummary: "中断或崩溃后的恢复方法"},
	{Name: "bridge", Summary: "Phi bridge protocol and capabilities", ChineseSummary: "Phi 桥接协议和功能"},
}

// Get returns one topic body. Only names listed in Topics resolve.
func Get(name string) (string, bool) {
	return GetForLanguage(name, "en")
}

// GetForLanguage returns a registered topic in Chinese for zh, or in English otherwise.
// A missing body in the selected language is not replaced with a different one.
func GetForLanguage(name, language string) (string, bool) {
	for _, topic := range Topics {
		if topic.Name != name {
			continue
		}
		path := topic.Name + ".md"
		if language == "zh" {
			path = "zh/" + path
		}
		body, err := files.ReadFile(path)
		if err != nil {
			return "", false
		}
		return string(body), true
	}
	return "", false
}

// List returns one "<name> - <summary>" line per topic, newline terminated.
func List() string {
	return ListForLanguage("en")
}

// ListForLanguage lists the same ordered topic IDs with summaries in the selected language.
func ListForLanguage(language string) string {
	var sb strings.Builder
	for _, topic := range Topics {
		summary := topic.Summary
		if language == "zh" {
			summary = topic.ChineseSummary
		}
		sb.WriteString(topic.Name + " - " + summary + "\n")
	}
	return sb.String()
}
