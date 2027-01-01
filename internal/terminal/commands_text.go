package terminal

import "github.com/hypernewbie/psi/internal/i18n"

var commandCatalog = i18n.Catalog{
	"settings":    {English: "Open settings menu", Chinese: "打开设置菜单"},
	"model":       {English: "Select model (opens selector UI)", Chinese: "打开模型选择器"},
	"thinking":    {English: "Set thinking level", Chinese: "设置推理级别"},
	"name":        {English: "Set session display name", Chinese: "设置会话显示名称"},
	"session":     {English: "Show session info and stats", Chinese: "显示会话信息和统计数据"},
	"usage":       {English: "Show provider usage with account choices", Chinese: "选择账户并查看提供方用量"},
	"context":     {English: "Show what is using the context window", Chinese: "查看上下文窗口的用量构成"},
	"agents":      {English: "Manage session researchers and file grants", Chinese: "管理本会话的研究助手和文件授权"},
	"hotkeys":     {English: "Show all keyboard shortcuts", Chinese: "显示所有快捷键"},
	"clone":       {English: "Duplicate the current session at the current position", Chinese: "从当前位置复制当前会话"},
	"trust":       {English: "Save project trust decision for future sessions", Chinese: "保存项目信任决定，供后续会话使用"},
	"login":       {English: "Configure provider authentication", Chinese: "配置提供方身份验证"},
	"logout":      {English: "Remove a stored API key or OAuth credential", Chinese: "移除已保存的 API 密钥或 OAuth 凭据"},
	"new":         {English: "Start a new session", Chinese: "开始新会话"},
	"compact":     {English: "Manually compact the session context", Chinese: "手动压缩会话上下文"},
	"minicompact": {English: "Compact with a retained tail of about half the context", Chinese: "压缩上下文，尽量保留最近约一半的内容"},
	"b":           {English: "Request another response without a new prompt", Chinese: "不输入新提示，继续请求回复"},
	"bump":        {English: "Request another response without a new prompt", Chinese: "不输入新提示，继续请求回复"},
	"dequeue":     {English: "Restore whole queued messages to the editor", Chinese: "将排队的消息逐条完整恢复到编辑器"},
	"resume":      {English: "Resume another session", Chinese: "恢复另一个会话"},
	"reload":      {English: "Reload local resources, interrupting an active run first", Chinese: "重新加载本地资源，先中断正在执行的任务"},
	"mcp":         {English: "Show status or manage MCP servers", Chinese: "查看状态或管理 MCP 服务器"},
	"quit":        {English: "Quit " + AppName, Chinese: "退出 " + AppName},
	"ac":          {English: "adaptive automatic compaction controls", Chinese: "控制自适应自动压缩"},
	"autocompact": {English: "alias for /ac", Chinese: "/ac 的别名"},
	"loop":        {English: "run a list of tasks, work toward a goal, repeat N passes, or run until stopped", Chinese: "执行任务列表、朝目标推进、重复 N 轮或运行至用户停止"},
	"loop-stop":   {English: "stop the active loop", Chinese: "停止当前循环"},
	"fast":        {English: "toggle OpenAI Fast mode (faster replies, about twice the token price)", Chinese: "切换 OpenAI Fast 模式（回复更快，词元价格约为两倍）"},
	"heap":        {English: "Save a heap profile (pauses for garbage collection)", Chinese: "保存堆分析文件（保存时暂停以执行垃圾回收）"},
}

const hotkeysTextZH = `快捷键（固定，无需 Kitty）：
  Enter 提交（空输入时重试未完成的轮次） · /b、/bump 请求继续回复 · Ctrl+J 换行 · Left/Right 按字素移动 · Up/Down 按显示行移动
  单独输入 quit 或 exit 会要求确认；再次提交其中任意一项即可退出，提交其他内容则取消；/quit 立即退出
  Ctrl+P 切换模型 · Ctrl+L 选择模型 · Home/End 或 Ctrl+A/E 跳到行首/行尾 · Ctrl+Home/End 跳到文档首尾 · Backspace/Delete 删除字素
  Ctrl+W 删除词 · Ctrl+U/K 删除到行首/行尾 · Tab 补全 /command 和 /skill:name · Esc 取消选择、补全或正在运行的 shell
  Ctrl+X 停止循环并中止当前轮次 · Shift+Tab 切换推理级别 · Ctrl+T 隐藏或显示推理 · Ctrl+O 展开或收起 shell 输出、技能块和网页卡片（不保存） · Ctrl+C 取消运行（空闲时清除草稿，草稿为空则退出）
  在 /thinking 中：Ctrl+S 将所选级别保存为全局默认值 · Ctrl+D 删除或退出 · 粘贴原文，不提交
  !command 在本地运行并实时输出 · !!command 不将输出传给模型`
