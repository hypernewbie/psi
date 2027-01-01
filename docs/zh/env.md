# 环境变量

[English](../env.md)

本页说明提供商凭据、目录、shell 选择和显示设置。Phi 桥接专用变量见[桥接](../bridge.md)。

## 提供商凭据

每个提供商各有一个环境变量。已保存的 `auth.json` 条目或 `models.json` 凭据优先；环境变量是备用来源。

使用 `openai-completions`、`openai-responses` 或 `anthropic-messages` 的自定义提供商可以省略密钥。内置的 `openai` 和 `anthropic` 只有通过 `models.json` 显式将提供商或模型 `baseUrl` 设为非默认端点时才能省略密钥。这样覆盖时，如果环境变量为空白，也会报错，不代表可以省略密钥。见[提供商的可选密钥说明](providers.md#可选密钥)。

| 变量 | 提供商 |
|---|---|
| `ANTHROPIC_API_KEY` | `anthropic` |
| `MINIMAX_API_KEY` | `minimax` |
| `OPENCODE_API_KEY` | `opencode-go` |
| `OPENAI_API_KEY` | `openai` |
| `DEEPSEEK_API_KEY` | `deepseek` |
| `ZAI_API_KEY` | `zai` |
| `XIAOMI_API_KEY` | `xiaomi` |
| `XIAOMI_TOKEN_PLAN_CN_API_KEY` | `xiaomi-token-plan-cn` |
| `XIAOMI_TOKEN_PLAN_AMS_API_KEY` | `xiaomi-token-plan-ams` |
| `XIAOMI_TOKEN_PLAN_SGP_API_KEY` | `xiaomi-token-plan-sgp` |
| `MOONSHOT_API_KEY` | `moonshotai` |
| `KIMI_API_KEY` | `kimi-coding` |
| `QWEN_TOKEN_PLAN_API_KEY` | `qwen-token-plan` |
| `OPENROUTER_API_KEY` | `openrouter` |
| `XAI_API_KEY` | `xai` |
| `GROQ_API_KEY` | `groq` |
| `MISTRAL_API_KEY` | `mistral` |
| `GEMINI_API_KEY` | `google` |

`openai-codex` 没有环境变量。使用 `auth.json` 中单独的 Codex OAuth 条目；可通过 `/login openai-codex` 创建。见[提供商](providers.md)。

`openai` 也接受 `/login openai` 的 ChatGPT OAuth 登录。只要已有 `openai` 条目，即使 OAuth 登录无效或过期，也不回退到 `OPENAI_API_KEY`。只有缺少条目时，才依次使用 `models.json` 和该环境变量。

`models.json` 声明的提供商没有自己的环境变量。密钥依次来自 `auth.json` 和 `models.json` 中的 `apiKey`。使用上述三种协议之一时可以省略密钥。

## 目录

| 变量 | 作用 |
|---|---|
| `PI_CODING_AGENT_DIR` | 代理目录，包含设置、`models.json`、`auth.json`、技能和会话 |
| `PSI_CODING_AGENT_DIR` | 同上，优先级更高 |
| `PI_CODING_AGENT_SESSION_DIR` | 默认会话目录，`--session-dir` 优先 |

默认代理目录是 `$HOME/.pi/agent`。默认会话目录是 `<agentDir>/sessions/--<workspace path>--`，按工作目录分组。未设置覆盖时，根据 `HOME`（Windows 上为 `USERPROFILE`）解析这些路径。

## 网页访问

| 变量 | 作用 |
|---|---|
| `SEARXNG_BASE_URL` | 覆盖 `searxngBaseUrl`；空值使 SearXNG 处于未配置状态 |
| `EXA_BASE_URL` | 覆盖 `exaBaseUrl`；空值无效 |
| `EXA_API_KEY` | 覆盖配置中的字面 Exa 密钥 |
| `CRAWL4AI_BASE_URL` | 覆盖非空的 `crawl4aiBaseUrl`；空值或只有空白时使用文件值 |
| `CRAWL4AI_API_TOKEN` | 覆盖配置中的字面 Crawl4AI 令牌；空值或只有空白时使用文件值 |
| `PI_WEB_ACCESS_ALLOW_HTTP_BASE_URLS` | `true`、`false`、`1` 或 `0`；是否允许普通 HTTP 提供商 URL |

这些变量仅影响 `web-search.json` 的配置，文件不存在时也生效。见[网页访问](../web.md)。

先解析配置中的 Crawl4AI 令牌 `$NAME` 或 `${NAME}`，再考虑 `CRAWL4AI_API_TOKEN`。引用缺失或为空时禁用提取，不能用环境变量补救。如果 `CRAWL4AI_API_TOKEN` 为空或只有空白，则使用文件中的字面令牌。两个来源都没有令牌时，psi 调用服务不发送 `Authorization` 请求头。

## Shell

| 变量 | 作用 |
|---|---|
| `PSI_SHELL` | 未设置 `shellPath` 时，为 `bash` 工具和交互式 `!command` 显式选择 shell |
| `SHELL` | Unix 登录 shell 提示；Windows 忽略 |

交互式 `!command` 和模型的 `bash` 工具共用解析器。优先使用 `shellPath`，其次是 `PSI_SHELL`。在 macOS 和 Linux 上，两者均未设置时使用继承的 `SHELL`，不可用时查找 `PATH` 中的 `sh`。这与 Pi 优先 Bash 的回退策略有意不同。在 Windows 上忽略 `SHELL`，依次检查 `%ProgramFiles%\Git\bin\bash.exe`、`%ProgramFiles(x86)%\Git\bin\bash.exe` 和 `PATH` 中的 `bash.exe`。如果解析到 `System32` 或 `Sysnative` 下的旧 WSL `bash.exe` 启动器，用 `-s` 通过 stdin 传递命令。

值只指定一个可执行文件，不是命令加参数。显式 `shellPath` 或 `PSI_SHELL` 无效时失败，不会选择其他 shell 掩盖错误。只有名称的值使用系统原生的 `PATH` 查找；有路径分隔符的值（如 `./helper`）以保存的会话工作目录为基准，不在文本层面清理可能受符号链接影响的路径段。Windows 的驱动器相对和根相对选择器保留原生启动行为。包括 `exec.ErrDot` 在内的查找错误按查找失败处理。

`shellCommandPrefix` 和一个换行会加在每个命令前，必须使用选定 shell 的语法。工具名 `bash` 不保证使用 Bash 语法。这两个设置键的项目值都需要授权。

可选的 `powershell` 工具仅适用于 Windows，默认关闭。用 `--tools` 或 `defaultTools` 启用，例如 `["-bash", "+powershell"]`。按 Pi 的顺序解析 PowerShell：`PATH` 中的 `pwsh.exe`、`%ProgramFiles%\PowerShell\7\pwsh.exe`、`PATH` 中的 `powershell.exe`，然后是 `%SystemRoot%\System32\WindowsPowerShell\v1.0\powershell.exe`。启动参数为 `-NoProfile -NonInteractive -ExecutionPolicy Bypass -Command`，输出为 UTF-8。除非环境已设置 `POWERSHELL_TELEMETRY_OPTOUT`，否则每次执行都设为 `1`，以禁用 PowerShell 7 的启动遥测。`shellPath` 和 `shellCommandPrefix` 不适用于 `powershell`。

Windows 上，每次启动 shell（Bash、PowerShell 或交互式 `!command`）都会创建独立的关闭即终止 Job Object。取消、超时、输出处理结束或 psi 退出时，停止剩余的作业成员。外层作业必须允许嵌套作业。启动被拒绝时失败，不回退为无管理的启动。作业外的进程不在管理范围内。见[限制](../limitations.md)。

`bash`、`powershell` 和交互式 `!command` 继承完整环境，包括提供商密钥。输出环境的命令会把秘密写入会话或终端。

## MCP 服务器环境

stdio MCP 服务器只接收自身 `env` 设置解析后的值，不继承 psi 的环境。在 Windows 上，如果配置没有 `SYSTEMROOT`，stdio 启动器会加入该变量；显式空值保持不变。这是 Windows 专用例外。与 Pi 的 stdio 子进程不同，psi 的 MCP 服务器不继承父进程的环境。

单独执行 `!command` 插值的 shell 保留正常的父进程环境。插值使用 `PSI_SHELL`；未设置时，按上文的平台默认顺序选择，不读取 `shellPath`。配置只使用其解析后的输出。见 [MCP 服务器](../mcp.md)。

## 显示

| 变量 | 作用 |
|---|---|
| `NO_COLOR` | 设置后禁用生成的颜色 |
| `COLORFGBG` | 检测浅色或深色终端的提示 |
| `TERM` | 检测终端功能 |

`NO_COLOR` 覆盖 `terminal.trueColor`，但不改变主题选择，只禁用 SGR 颜色。

## 不支持的功能

Pi 读取 `PI_OFFLINE`、`PI_PACKAGE_DIR`、`PI_SELF_UPDATE_COMMAND`、`PI_EXTENSION_*` 等变量，psi 不读取。`--offline` 只用于兼容本次运行，不改变行为，因为 psi 从不抓取模型目录。没有开启打印模式、扩展或全屏模式的环境变量；`--mode rpc` 是命令行选项，不是变量。
