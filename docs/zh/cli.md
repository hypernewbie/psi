# 命令行

[English](../cli.md)

psi 默认在终端以交互模式运行。`--mode rpc` 选择无界面模式。psi 没有通用的子命令界面。`psi usage` 只读查询用量，`psi mcp add/remove` 管理 MCP 服务器。运行 `psi --help` 查看当前二进制文件支持的确切选项。

```sh
psi [options] [messages...]
```

位置参数是提示词。终端启动后按顺序发送。选项可出现在消息之前或之后。在以 `-` 开头的提示词前使用 `--`；`--` 之后的参数都是提示词，不按选项解析（仍不支持 `@file` 提示词）。

需要值的选项读取下一个参数，除非该参数缺失、为 `--` 或是另一个已注册的选项，包括别名和 `--no-mcp=false` 这样的内联赋值。要传入这样的值，请使用 `--flag=value`。例如，`--name=--version` 会将显示名称设为 `--version`，而不是报告缺少值。不是已注册选项的独立值仍可以以连字符开头，例如 `--name -demo`。单独使用 `--docs` 和 `--list-models` 时，仅当下一个值不以 `-` 或 `@` 开头时才将其作为参数。`--docs=cli`、`--docs=true` 和 `-docs=cli` 等内联形式按原样传递值；不接受单独的 `-docs` 和 `-list-models`。

ChatGPT 和 OpenAI Codex 只能交互登录：从 `/login` 选择 OpenAI 或 OpenAI Codex，或直接输入 `/login openai` 或 `/login openai-codex`。位置参数中的消息和 RPC `prompt` 命令不会触发登录，仍按原有提示词数据规则处理。

交互页脚有空余位置时，在输入和输出计数后、缓存计数及上下文用量前显示[输出速度](usage.md#查看输出速度)。`~87 tok/s` 是实时估算；`92 tok/s` 这样的最终速度使用提供商报告的输出词元数。不需要额外设置或请求。

对于符合条件的内置 `openai-codex`、`zai`、`opencode-go` 和 `deepseek` 模型，交互页脚有空间时会定期尝试显示剩余配额。Codex 的主配额和 Z.AI 的五小时配额使用与上下文等宽的进度条，放不下时仅显示标签。Go 以文本显示 `R`（滚动）、`W`（每周）和 `M`（每月）百分比；DeepSeek 以文本显示余额。查询使用活动凭据，失败后延长重试间隔，不影响推理。端点、适用条件和限制见[提供商](providers.md)。

## 启动

```sh
psi
psi "review the diff in this folder"
psi --language zh
psi --continue
psi --mode rpc
```

psi 有两种模式。默认在终端内联交互，要求 stdin 是终端。重定向 stdin 会报错 `noninteractive input: psi needs a terminal (no print/RPC mode)`。`--mode rpc` 无界面运行，从 stdin 读取 JSONL 命令并向 stdout 写入 JSONL 事件。命令有 `prompt`、`bash`、`abort_bash`、`abort`、`get_state`、`get_available_models`、`set_model`、`get_available_thinking_levels`、`set_thinking_level`、`set_fast_mode`、`compact`、`get_session_stats` 和 `extension_ui_response`。

`get_available_models` 与 `/model` 遵循相同规则，仅列出具有可用凭据的提供商。符合条件的免密钥端点也算可用。`get_available_thinking_levels` 列出当前模型声明的级别。`set_thinking_level` 接受模型可应用的任何级别；如果模型未声明该级别，则调整到受支持的级别。

`bash` 接受 `command` 和可选的 `excludeFromContext`。它流式发送 `bash_execution_update` 帧，然后返回 `output`、可选的 `exitCode`、`cancelled`、`truncated`，以及发生截断时已保留的 `fullOutputPath`。非零退出或取消是执行结果，不是协议故障。RPC 最多允许八个未完成的直接 shell 命令，且可与模型运行重叠。模型运行期间完成的结果在模型边界追加。延迟追加失败时报告 `extension_error`。`abort_bash` 取消所有活动的直接 shell 命令，不影响模型。`abort` 仍只取消模型运行。

RPC 客户端必须持续读取 stdout。对于受支持的流，psi 最多等待 10 秒写入一帧 JSONL。写入失败或超时后，停止接收命令并取消活动任务，仍会尝试保存部分结果。将 stdout 重定向到常规文件时，同步写入，不设此超时。请以换行结束最后一条命令，或正常关闭 stdin。输入出错时，psi 不执行未结束的命令。

`compact` 只允许一次手动操作。可选的 `customInstructions` 最多为 4096 个 UTF-8 字节。模型运行期间，该命令取消运行一次，等待持久化结束，再进行总结，不重新执行被中断的提示词。操作完成时发出命令的最终响应；读取操作和 `abort` 仍可响应。发出第一次最终响应前，不接受第二次 `compact`。

回复遇到临时错误时，与终端界面一样重试。每次等待前，客户端收到 `auto_retry_start`，最后收到一条带 `success`、`attempt` 和失败时 `finalError` 的 `auto_retry_end`。`abort` 取消等待，并以 `Retry cancelled` 结束重试。

成功的 `compaction_end` 或 `compact` 响应仅表示 psi 已保存检查点。之后替换保留的工具结果仍可能失败；若写入失败，或在记录中断时写入失败，psi 会在 `agent_settled` 之前发送 `extension_error`，即使 `aborted` 为 true。仅取消不会产生 `extension_error`。

`set_fast_mode` 通过必需的布尔值 `on` 打开或关闭本会话的 OpenAI 快速模式，与 `/fast` 共用设置（见[提供商](providers.md)）。运行中也接受此命令，对下一个请求生效。响应和 `get_state` 以 `{enabled, applies}` 报告 `fastMode`。`enabled` 是设定值；当前模型不使用服务级别时，`applies` 为 false，设置会保留但不会发送。只有直连 OpenAI Responses 对快速请求返回 `default` 时，客户端才收到带 `message` 的 `fast_mode_downgraded`。Codex 的响应不能可靠地说明实际使用的服务档。

`prompt` 接受开头或正文中的 `/skill:<name>` 引用。原始提示词保持不变，可用技能的指令追加在其后。技能未知、不可读取或过大时，psi 跳过该技能，不阻止提示词提交。成功的 `started` 或 `queued` 响应会在 `data.warnings` 中返回警告；没有警告时省略该字段。RPC 不发送推理增量；交互终端和已保存的会话仍可显示推理文本。

RPC 没有终端界面、主题或选择面板。RPC 事件包括可见的助手文本和工具调用，不发送推理或思考增量。推理仍可在交互终端和持久化会话记录中查看。

不支持打印模式（`--print/-p`）、Pi 的 JSON 事件模式、HTML 导出和 `@file` 参数。

`--session-id <id>` 重用当前工作区中该 ID 的会话；不存在时创建。`--session <path|id>` 打开已有文件或按 ID 前缀查找会话。

## 查询提供商用量

```sh
psi usage --provider zai
psi usage --provider openai-codex --json
psi usage --help
```

`psi usage --provider <id> [--json] [--allow-custom-endpoint] [--help]` 在终端和会话初始化前执行。支持 `zai`、`deepseek`、`openai-codex`、`minimax` 和 `kimi-coding`。ID 不区分大小写。命令不接受模型参数，也不查找其他账户。`psi -- usage` 仍将 `usage` 作为提示词发送。在 `usage` 前指定选项时，psi 按普通提示词模式处理。`psi usage --help` 不读取配置或凭据，也不连接提供商。

查询使用 `<agentDir>/models.json` 中的提供商配置。API 密钥依次取自 `auth.json`、`models.json` 和提供商环境变量。已存凭据格式错误时不会改用其他来源。Codex 需要未过期的本地 OAuth 凭据，不会改用 API 密钥。

配置了自定义推理端点时，命令默认拒绝查询。只有确定凭据可以直接发送给指定的官方提供商时，才使用 `--allow-custom-endpoint`。凭据不会发送给网关。此许可只对本次查询有效，不能覆盖不兼容的 API 或自定义身份验证请求头。

有效报告的退出码为 0，查询、报告或输出失败为 1，参数无效为 2。标准输出写入失败时，psi 不重试，并尽可能向标准错误写入 `psi usage: output failed`。请丢弃不完整的输出。报告格式和错误码见[终端用法](usage.md#从命令行查询用量)。

## 模型

```sh
psi --provider anthropic --model claude-sonnet-4-6:high
psi --list-models sonnet
```

- `--provider <name>` 选择提供商。未指定 `--model` 时，使用该提供商配置的默认模型。也可选择 `models.json` 中声明的提供商。
- `--model <id|provider/id>` 选择模型 ID 或含提供商的 ID。可选后缀 `:<thinking>` 覆盖首次选择的已保存思考默认值。
- `--thinking <level>` 接受 `off`、`minimal`、`low`、`medium`、`high`、`xhigh` 和 `max`。它覆盖首次选择的已保存思考默认值。以后切换模型时，重新按模型和全局设置确定默认值。
- `--list-models [search]` 输出内置、缓存和已配置的模型，支持可选的模糊搜索，然后退出。它不使用网络，也不按凭据过滤。

提供商凭据来自 `auth.json`、`models.json` 或该提供商的环境变量。使用 `openai-completions`、`openai-responses` 或 `anthropic-messages` 的自定义提供商可以省略密钥。只有显式覆盖 `baseUrl` 为非默认地址时，内置的 `openai` 和 `anthropic` 才能省略密钥。省略密钥时不发送自动生成的身份验证请求头。见[提供商的可选密钥说明](providers.md#可选密钥)。

## 交互式登录

登录和退出登录需要交互终端和可写的活动会话。运行、打开选择面板、压缩或重新加载期间不可用。RPC 和非交互客户端必须使用环境变量或预先写入的凭据。

在交互会话中使用 `/login [provider]`。省略提供商参数时，psi 打开可搜索的选择面板。选择 OpenAI（或输入 `/login openai`）以使用 ChatGPT 订阅登录。选择 OpenAI Codex（或输入 `/login openai-codex`），用方向键和 `Enter` 选择浏览器登录（默认）或设备代码登录（无界面）。登录面板会替换编辑器，直到尝试结束或取消。

Codex 浏览器登录依次尝试 `127.0.0.1:1455`、`127.0.0.1:1457` 和一个由操作系统分配的端口。只有前一个端口被占用时才尝试下一个。如果没有自动打开浏览器，请打开面板中的链接。如果面板无法显示完整链接，请扩大终端。

如果浏览器无法回到 psi，请将重定向 URL、`code#state`、查询字符串或单独的代码粘贴到掩码输入框。粘贴内容必须为单行且不超过 8 KiB。如果包含 state 值，必须与当前登录尝试一致。粘贴内容不会进入对话或召回历史。由操作系统分配的端口只作为备用，OpenAI 可能拒绝对应重定向。如果被拒绝，请关闭网页、取消尝试并选择设备代码登录。设备代码面板显示用户代码和 `https://auth.openai.com/codex/device`。按 `Enter` 打开页面，或在其他设备访问。psi 不会将代码复制到剪贴板。可用性取决于账户。按 `Esc` 取消登录，或按 `Ctrl+D` 取消并退出 psi。

对于其他受支持的提供商，输入框会遮蔽 API 密钥。不要将密钥放入命令参数。API 密钥登录支持 `deepseek`、`google`、`groq`、`kimi-coding`、`minimax`、`mistral`、`moonshotai`、`opencode-go`、`openrouter`、`qwen-token-plan`、`xai`、`xiaomi`、`xiaomi-token-plan-ams`、`xiaomi-token-plan-cn`、`xiaomi-token-plan-sgp` 和 `zai`。不支持 Anthropic API 密钥登录；请使用环境变量或 `models.json`。OpenAI Codex 没有 API 密钥备用方式。

API 密钥登录将密钥保存在 `<agentDir>/auth.json`。代理目录依次由 `PSI_CODING_AGENT_DIR`、`PI_CODING_AGENT_DIR` 和 `~/.pi/agent` 确定。已保存的密钥优先于 `models.json` 密钥和提供商环境变量。现有的 `auth.json` 符号链接会保留：psi 锁定逻辑路径，并原子替换解析后的常规文件目标。链接损坏或目标不是常规文件时操作失败。如果解析目标与逻辑路径的租约不同，`/logout` 也获取 Pi 的目标租约。两次租约获取共享五秒预算。目标路径竞争和内存清理的限制见[安全](security.md)。

psi 不在登录期间验证密钥，首次提供商请求仍可能失败。如果会话离线且该提供商有默认模型，登录会选择该模型，并保存默认提供商和模型。否则，保存密钥而不改变当前模型。如果密钥保存后，模型选择或默认设置持久化失败，psi 报告失败并保留密钥。

使用 `/logout` 从 `auth.json` 中选择并移除已保存的内置凭据。选择面板列出已保存的 API 密钥、直连 OpenAI ChatGPT OAuth 和 OpenAI Codex OAuth。对于 OAuth，退出登录会尝试向 `https://auth.openai.com/oauth/revoke` 发送一次 POST，最长等待十秒，不跟随重定向。请求被拒绝、超时或失败时，不阻止本地删除。通知分别报告两个结果：即使 OpenAI 接受请求，并发文件更改仍可阻止本地删除。接受请求不能证明已签发的访问令牌或其他客户端的副本停止工作。条目共享时，Pi 在下一次成功读取时看到删除结果。

`/logout` 不会删除环境变量或 `models.json` 中的凭据。退出 API 密钥登录无法撤销提供商端的密钥。如果凭据属于当前提供商，psi 从其余凭据来源重新加载提供商。如果没有可用凭据，符合条件的免密钥覆盖仍可在线，否则 psi 转为离线，直到配置凭据。`/logout` 不接受参数。

## 会话

```sh
psi --continue
psi --resume
psi --session ~/.pi/agent/sessions/--work-proj--/0193f2b1-7c4a-7d1e-9f0a-3b6c8d2e5a01.jsonl
```

- `-c` 或 `--continue` 继续当前目录的最近会话。找不到匹配会话时，交互和 RPC 启动都会停止，并用生效语言报告会话目录；不会创建新会话。
- `-r` 或 `--resume` 打开当前目录的会话选择面板。若看不到选中行的任何文字，请先扩大终端再按 `Enter`。若会话 ID 或保存的工作目录在面板打开后改变，psi 拒绝打开该会话；请重新打开面板并再次选择。
- `--session <path|id>` 打开会话文件，或按 ID 前缀查找。若因 I/O 或权限错误无法检查保存的工作目录，启动会停止。见[会话](../sessions.md)。
- `--session-id <id>` 重用当前工作区中该 ID 的会话；不存在时创建。
- `--session-dir <dir>` 覆盖本次运行的会话目录。
- `--no-session` 将对话保存在内存中，不写文件；不会在[性能分析版本](#性能分析版本)中关闭执行跟踪。
- `-n` 或 `--name <name>` 设置会话显示名称。

不支持分叉和会话导出。使用 `/clone` 复制会话。见[会话](sessions.md)。

## 工具

shell 工具和网页工具每次最多返回 49,983 字节的文本，包括状态和提示。直接运行 shell 命令和 `read` 的上限不变。如何读取省略的内容，见[执行 shell 命令](usage.md#执行-shell-命令)和[网页访问](web.md)。

```sh
psi --tools read,bash
psi --exclude-tools bash
psi --no-tools
```

- `-t` 或 `--tools <list>` 用逗号分隔的允许列表替换默认选择。运行 `psi --help`，查看 `--tools` 下的名称。
- `-xt` 或 `--exclude-tools <list>` 从当前选择中移除列出的工具。
- `-nt` 或 `--no-tools` 禁用所有可选工具。
- `-nbt` 或 `--no-builtin-tools` 与 `--no-tools` 相同。

这些选项只影响 `--tools` 中列出的工具。`powershell` 是仅 Windows 可用的可选 shell 工具，默认关闭。用 `--tools` 或 `defaultTools` 选择，例如 `["-bash", "+powershell"]`。网页工具遵守 [网页访问](web.md)中说明的 `web-search.json` 开关。排除 `fetch_content` 会在发出任何网络请求之前阻止设置了 `includeContent: true` 的 `web_search`，但仅查询元数据仍可用。可读的 `fetch_content` 调用在直接抓取失败时可使用已配置的 Crawl4AI 备用服务（`crawl4aiBaseUrl`）；`raw` 模式仅使用直接 HTTP。

目标循环可使用 `loop_done`，定次循环还可使用 `loop_next`。检查完成声明时只可使用 `loop_approve`。执行[列表循环](quickstart.md#列表循环)中的任务时可使用 `loop_next` 和 `loop_pause`。列表暂停时、没有活动循环时和无限循环中，均不提供循环控制工具。

`read_session` 不受这些选项影响，始终可用。它从原始的活动分支读取有限摘录，包括压缩或上下文编辑隐藏的条目。可直接使用工具结果引用中的 `entryId`；否则用 `list` 或 `search` 查找 ID。用 `read` 读取范围，或用 `page` 和 `entryId` 读取单条记录。继续读取时，将 `nextOffset` 作为 `offset`，直到 `nextOffset` 为 `null`。上下文超限后，以重试页的页头为准。限制见 `psi --docs sessions`；检查点替换设置见 `psi --docs compaction`。已连接的 Phi 桥接接受 `syncboard` 能力时，`syncboard` 可用。循环指令及循环控制工具和 Syncboard 的通知使用本轮运行的语言。工具名称、操作码和数据不变。Syncboard 写入结果未知时，不要重试；重新连接后先读取对应键，再决定如何处理。

`settings.json` 的 `defaultTools` 接受同样的名称，还接受 `+name` 和 `-name`，用于在默认工具集合中添加或移除工具。

## 资源

```sh
psi --theme ./themes/custom.json --use-theme custom
psi --no-skills --no-context-files
```

- `--theme <path>` 加载额外的主题文件或目录，可重复。
- `--use-theme <name>` 选择初始主题。
- `--no-themes` 禁用配置或发现的主题。
- `-ns` 或 `--no-skills` 禁用技能发现。
- `-nc` 或 `--no-context-files` 完全禁用说明文件发现：`AGENTS.md`、`AGENTS.override.md`、`CLAUDE.md`、`SYSTEM.md` 和 `APPEND_SYSTEM.md`，包括代理目录中的副本。

项目技能、主题、设置和 `.pi/SYSTEM.md` 或 `.pi/APPEND_SYSTEM.md` 仅在授权项目资源后加载。`AGENTS.md` 等上下文文件不需要授权。psi 没有扩展运行时、技能文件选项或提示词模板，因此没有用来加载这些资源的 Pi 选项。

MCP 服务器使用 `<agentDir>/mcp.json` 和受信任的 `.pi/mcp.json`。`--no-mcp` 在本次运行中禁用客户端。使用 `psi mcp` 或 `psi mcp list` 列出已保存的服务器并检查状态。不启动当前项目禁用的服务器。使用 `psi mcp add/remove` 可在命令行编辑选定作用域而不连接。名称以连字符开头时，用 `--name=-demo` 代替位置参数中的名称。交互应用中，`/mcp` 打开服务器列表，`/mcp status` 始终输出文本，`/mcp add` 和 `/mcp remove` 管理条目，`/mcp enable|disable <name>` 和 `/mcp reconnect <name|all>` 无需打开面板。独立运行 `psi mcp` 时，输出使用用户保存的语言；`/mcp` 使用会话语言。

项目禁用设置按精确的规范化工作目录保存在 `<agentDir>/mcp-disabled.json` 中。`mcp.json` 的 `enabled:false` 在所有项目中都强制禁用。移除服务器时，也会尝试清除其项目偏好。编辑项目文件不会授予信任。见 [MCP 服务器](mcp.md)。

向用户作用域添加 HTTP 服务器时，使用 `--oauth` 启用动态客户端注册。要登录，在终端运行 `psi mcp login <name>` 或 `/mcp login <name>`。运行 `psi mcp logout <name>` 或 `/mcp logout <name>` 删除本地授权。退出登录不需要浏览器或就绪的连接。如果授权有经过验证的撤销端点，本地删除之后会尝试远程撤销。在用户 `settings.json` 的 `timeouts.mcpOAuth` 中设置共用的超时。

## 提示词和进程

- `--language en|zh` 为本次运行选择内置提示词和受支持界面文本的语言。`en` 是默认值，`zh` 为简体中文。此选项覆盖项目和用户设置，经 `/reload` 后仍然生效。继续会话时，使用该选项指定的语言，不使用保存时的提示词。它改变提示词文本、受支持的 Psi 工具和参数描述（见[配置](config.md)）、`/settings` 的标签、描述、文字值标签和按键提示、应用提供的终端通知、命令用法错误、`error:` 前缀、登录、退出登录和 OAuth 登录文本，以及命令行帮助和模型列表标签。压缩指令、`--docs`、回放及离线标题和部分终端标签也会改用所选语言。主题名称、配置值、用户文件、技能元数据和正文、协议字段及下层错误详情保持原样。部分下层诊断及工具状态详情仍使用英文。若解析选项时出错且有效的 `--language` 尚未生效，则使用已保存的用户语言，没有有效设置时使用英文。项目设置不决定这类错误的语言。此选项仅适用于 Psi，Pi 没有此选项。
- `--system-prompt <text|file>` 替换系统提示词的开头。如果路径存在，作为文件读取。自定义提示词会隐藏内置的工具、规则和文档部分，因此不会加入中文回复规则。项目上下文和技能包装文字仍可随语言改变。
- `--append-system-prompt <text|file>` 追加一个部分，可重复。
- `-a` 或 `--approve` 信任本次运行的本地项目资源。启动时必须验证项目文件夹；如果文件夹被替换，`/reload` 不会把本次运行的批准应用到替换后的文件夹。
- `-na` 或 `--no-approve` 拒绝项目资源。在启动提示中按 Escape 或 `Ctrl+C` 会拒绝且不保存；初始**信任**选择会保存该文件夹的信任。只有启动提示提供仅本次会话的选项。`/trust` 更改供以后会话使用的已保存决定。若选中标签无法完整显示，请扩大终端。关闭信任或启动会话选择器时，若收到关闭信号或无法重绘终端，psi 会停止，不保存选择也不打开所选会话。两个信任提示都显示解析后的文件夹；无法验证文件夹，或确认前发现它已更改时，psi 拒绝该选择。保存决定要求文件夹路径为有效 UTF-8。`trust.json` 不可读或无效时，启动会停止，除非指定信任覆盖；可用 `--deny-project` 在不加载项目资源的情况下启动。见[项目信任](../security.md#project-trust)。
- `--offline` 可用但不改变行为；psi 从不刷新模型目录。
- `-h` 或 `--help` 输出帮助，不加载项目设置或资源。优先使用显式 `--language`，其次使用已保存的用户设置。用户设置缺失、不是常规文件、不可读或无效时，回退到英文。如果无法将帮助文本写入 stdout，psi 以非零状态退出；请丢弃不完整输出。`--list-models` 按同样的顺序为列表标签选择语言，不更改模型标识符。`-v` 或 `--version` 输出三行：发布版本、Go 构建时嵌入的提交标记，以及构建工具链和平台。如果构建没有提交标记，例如在 `.git` 为文件而不是目录的 Git 工作树中构建，则输出 `commit unknown (no VCS stamp)`。

## 性能分析版本

使用 `go build -tags profile -o psi-profile ./cmd/psi` 构建可启用这些捕获；默认构建不注册 `/heap`，也不记录跟踪。带标签的构建在编辑器确认终端后，或在 RPC 验证参数后启动一份执行跟踪；两种模式都需要工作目录，后续启动错误可能留下捕获文件。帮助、版本、文档、模型列表、`psi usage` 和 MCP 管理命令不启动跟踪。

Psi 在 stderr 报告 `psi-profile-*` 目录。该目录创建在启动目录下，即使会话来自其他目录；切换会话不会重启跟踪或移动捕获文件。RPC stdout 保持 JSONL；RPC 没有堆命令。

比较两个堆分析文件：在私有目录启动带标签的可执行文件，并保留同一二进制用于分析。在空闲编辑器中输入 `/heap`，将报告路径记为 `BEFORE`；运行负载并等待编辑器空闲；在同一进程中再次输入 `/heap`，将新路径记为 `AFTER`；然后输入 `/quit`。使用该二进制路径和捕获顺序运行：

```sh
go tool pprof -top -inuse_space BIN BEFORE
go tool pprof -top -inuse_space BIN AFTER
go tool pprof -top -inuse_space -base=BEFORE BIN AFTER
go tool pprof -tree -inuse_space -base=BEFORE BIN AFTER
go tool pprof -top -alloc_space -base=BEFORE BIN AFTER
```

`-inuse_space` 显示按分配栈采样的存活字节数，差值为净变化，可以为负；`-alloc_space` 估算两次捕获之间分配的总字节数，包括之后已释放的对象。两者都不能证明是否存在泄漏。每次接受的 `/heap` 都会先强制一次垃圾回收，再写入 `heap-*.pprof`；回收和写盘可能暂停编辑器。默认构建中 `/heap` 是普通输入，运行中输入 `/heap` 会返回草稿；两种构建中带参数的 `/heap argument` 都是普通输入。

Psi 在退出时停止跟踪，或在写入 64 MiB 后请求停止；最终刷新可能使 `trace.out` 更大。跟踪不会重启。目录创建失败会禁用两种捕获；捕获错误不会结束会话或改变退出状态。只有成功完成的捕获才去掉 `.partial` 后缀；存储阻塞可能延迟退出。捕获文件可能包含源码路径、调用栈和时序，请使用私有启动目录，不要公开，并按[安全](../security.md)文档保护这些文件。

## 文档

```sh
psi --docs             # 列出所有主题
psi --docs cli         # 输出一个主题
psi --docs=cli         # 等效写法
```

`--docs` 读取二进制文件内嵌的文档，不需要终端或网络。它优先使用显式 `--language`，其次使用有效的用户语言设置，否则使用英文。不读取项目设置。主题 ID 不变；未知主题会报错，并以所选语言列出主题。
