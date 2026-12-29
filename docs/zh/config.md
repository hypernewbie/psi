# 命令行和配置

[English](../config.md)

命令行（以下为确切拼写，无隐藏选项）：

```text
psi
psi --continue
psi --resume
psi --session PATH
psi --provider PROVIDER --model MODEL
psi --thinking LEVEL
psi --session-dir PATH
psi --tools read,bash
psi --no-tools
psi --language en|zh
psi --use-theme NAME
psi --theme PATH
psi --no-themes
psi --no-session
psi --docs [topic]
psi --help
psi --version
```

`--allow-project` 和 `--deny-project` 仅在本次运行中覆盖项目信任设置。否则，psi 先查找已保存的目录决定，再使用 `defaultProjectTrust`（`ask`、`always` 或 `never`）。提示默认选中**信任**。按 `Enter` 保存决定，按 `Esc` 拒绝且不保存。`/reload` 保留启动时的信任决定；若因目录没有受保护资源而跳过提示，重新加载不会加载新出现的受保护资源。见[安全](security.md)。与 Pi 一样，`AGENTS.md` 等上下文文件单独加载。用户说明来自代理目录和上级目录。

`psi --docs` 列出二进制中内嵌的主题，`psi --docs <topic>` 输出指定主题。内嵌文本使用显式 `--language` 或已保存的用户语言，缺失或无效时回退到英文；不加载项目设置。系统提示词的 `<docs>` 部分列出相同的主题，因此你询问 psi 本身时，智能体可以查阅本页。

| 类别 | 设置键 | 说明 |
|---|---|---|
| 提供商和模型 | `defaultProvider`, `defaultModel` | `anthropic`, `openai-codex`, `minimax`, `opencode-go`, `deepseek`, `zai`, `google`, `xiaomi`, `xiaomi-token-plan-cn`, `xiaomi-token-plan-ams`, `xiaomi-token-plan-sgp`, `moonshotai`, `kimi-coding`, `qwen-token-plan`, `openrouter`, `xai`, `groq`, `mistral` |
| 推理 | `defaultThinkingLevel`, `modelThinkingLevels` | off/minimal/low/medium/high/xhigh/max；`modelThinkingLevels` 的键是 `provider/modelId` |
| 会话 | `sessionDir` | 命令行 > 环境变量（`PI_CODING_AGENT_SESSION_DIR`）> 设置 > 默认值 |
| 工具 | `defaultTools` | 名称见 `psi --help` 中的 `--tools`；普通名称替换，`+` 和 `-` 修改现有选择（`powershell` 为 Windows 专用可选工具，如 `["-bash", "+powershell"]`） |
| 技能 | `skills`, `enableSkillCommands` | 技能路径；`enableSkillCommands` 会被解析但不起作用，因此 `/skill:` 仍然注册 |
| 压缩 | `compaction.enabled,reserveTokens,keepRecentTokens,evictToolResults,keepRecentToolResults,modelOverrides` | 有上限的总结、可恢复的工具结果引用及按模型覆盖的预留量；`/ac` 仅控制当前会话 |
| 队列 | `steeringMode`, `followUpMode` | `one-at-a-time`（默认）或 `all`，与 Pi 一样 |
| 语言 | `language` | `en`（默认）或 `zh`（简体中文）；Psi 专用，适用于内置提示词、`/settings` 界面、应用提供的通知和命令用法错误 |
| 主题 | `theme`, `themes`, `terminal.trueColor` | Pi 主题选择、本地资源和终端颜色模式 |
| 显示 | `editorPaddingX`, `outputPad`, `softWrap`, `autocompleteMaxVisible`, `markdown.codeBlockIndent`, `contextUsageDisplay` | 有上限的内联间距、已提交输出的换行、代码块缩进和页脚上下文用量说明 |
| 推理显示 | `hideThinkingBlock` | `true` 将推理块折叠为 `Thinking...`；`Ctrl+T` 切换并保存 |
| Shell | `shellPath`, `shellCommandPrefix` | 优先使用 `shellPath`，然后是 `PSI_SHELL`；Unix 上依次尝试继承的 `SHELL` 和 `sh`，Windows 上查找 Git Bash。无效的显式值会报错。`shellCommandPrefix` 加在命令之前。项目设置需要授权 |
| 网络 | `httpIdleTimeoutMs`, `retry.enabled`, `retry.maxRetries`, `retry.baseDelayMs`, `retry.maxAgentDelayMs` | 默认空闲超时为 300000 ms，0 表示禁用；最多重试 10 次；默认回复和总结重试从 2 秒开始指数退避，上限 60 秒 |
| 说明 | 用户和项目文件 | 见下文 |
| 模型 | 提供商的 `baseUrl`, `models[]`, `modelOverrides`, `thinkingLevelMap` | 内置模型目录和 Pi 缓存，不通过网络刷新 |
| 身份验证 | `auth.json` 条目、环境变量引用 | 不执行 `!command` |
| 启动 | `quietStartup` | 隐藏 Ψ 横幅、说明和提示行；仅内联模式 |
| 终端 | 始终内联 | 忽略全屏模式和富显示偏好 |

网页工具读取 `web-search.json`，而不是 `settings.json`。设置键、启用方式和限制见[网页访问](../web.md)。

`retry.enabled` 和 `retry.maxRetries` 设置三层重试的预算。提供商层重试开始接收回复流之前发生的限流和传输失败；智能体重试因临时错误失败的回复；压缩重试临时失败的总结。默认预算为 3。回复和总结的退避使用 `retry.baseDelayMs`（默认 2000）和 `retry.maxAgentDelayMs`（默认 60000）。不重试配额、计费或账户限制错误。见[恢复](../recovery.md)。

模型专用压缩预留量使用精确的 `provider/model` 键。示例：

```json
{
  "compaction": {
    "reserveTokens": 16384,
    "evictToolResults": true,
    "keepRecentToolResults": 4,
    "modelOverrides": {
      "anthropic/claude-example": { "reserveTokens": 32768 }
    }
  }
}
```

`evictToolResults` 默认为 `true`；设为 `false` 可禁止在检查点后新增工具结果引用，已有引用和溢出缩短不受影响。`keepRecentToolResults` 默认保护最新的 `4` 个工具结果，必须为非负整数。两项设置与 `keepRecentTokens` 遵循相同的用户和受信任项目优先级；修改文件后需重启 psi，`/reload` 不应用这两项修改。

`/ac` 的策略设置和 `/fast` 快速模式只保存在内存中。打开另一个会话时重置。

`theme` 默认为 `system`，也可选择内置 `dark` 或 `light`，或使用已发现的确切主题名称。`themes` 是额外的本地文件或目录路径数组。`--use-theme` 覆盖选择；重复指定 `--theme PATH` 可添加资源；`--no-themes` 禁用配置或发现的资源。主题文件仅供读取数据，不抓取 schema URL，也不执行主题或软件包代码。只有授权项目资源后才加载项目主题正文。`terminal.trueColor` 接受布尔值 `true` 或 `false`，或字符串 `auto`。`NO_COLOR` 始终禁用生成的 SGR。`/reload` 原子地应用有效的主题和显示设置；无效时保留上一次有效快照。`/session` 报告主题、外观、颜色模式、来源和诊断。

`contextUsageDisplay` 是页脚上下文说明的 psi 专用设置。可取 `"percent"`（默认）或 `"tokens"`。百分比模式显示 `40.0%/200k`；token 模式显示 `80k/200k` 等紧凑估算。两种模式都省略 `~`，不在 `/` 两侧添加空格，并在 `/` 后显示模型上下文窗口。进度条填充量仍按百分比决定，颜色分段不变。先应用用户设置，受信任的项目 `.pi/settings.json` 可以覆盖它。没有授权时忽略项目设置。空字符串、大小写不同、带额外空格、null 或非字符串值均无效，启动时会停止并报告设置键和文件。

`/reload` 重新读取两个文件并应用有效更改。设置解析、枚举值或主题解析出错时，保留上一次有效的显示。`/reload` 不保证将不相关资源作为一个事务应用。`/settings` 将选择写入用户 `settings.json`。写入失败时，本会话仍使用新选择，但不保存为默认值。

`softWrap` 是布尔值，默认 `true`。终端对已提交输出自动换行，因此复制已完成的段落不会在视觉换行处增添换行符。Markdown 软换行变为空格；保留硬换行和块边界。流式输出的活动末尾、表格、工具行、编辑器和页脚仍使用硬换行。超过 64 KiB 活动源文本上限的块也使用硬换行。将 `softWrap` 设为 `false` 可恢复已提交输出的硬换行。拒绝其他类型，包括 `null`。推理块不是需要重排的正文。与 Pi 一样，两种模式都保留推理块原文的换行，让多行推理保持可读，不与下一行连在一起。

`language` 为内置提示词和受支持界面文本选择语言。`en` 为默认值，与早期版本一致。`zh` 翻译提示词开头、工具简介和指南、固定规则、文档部分、项目上下文标题和技能包装文本，也翻译文件、shell、网页、`read_session`、`syncboard` 和交互循环的工具和参数描述，以及系统提示词中的 MCP 指导。工具名、接受的输入及外部 MCP 工具定义不变。文件工具的参数校验和执行结果、文件和 shell 的结果通知、网页工具的参数错误和结果通知、会话历史标题及 MCP 转换通知也使用请求语言。文件写入结果区分写入前取消和文件已更改后取消。文件内容、shell 输出、网页内容、已保存的历史及 MCP 服务器内容均保持原样。它还翻译 `/settings` 的标签、描述、文本型值标签和按键提示、应用提供的终端通知、命令用法错误、`error:` 前缀、登录、退出登录、OAuth 登录文本、命令行帮助和内嵌文档。帮助、模型列表和文档优先使用显式 `--language`，否则使用已保存的用户设置，不加载项目设置。参数错误也采用这个顺序，但只使用报错前已生效的有效语言选项。用户设置缺失、不是常规文件、不可读或无效时，这些启动输出回退到英文。主题名称、配置字面量、工具名、XML 标签、路径、命令名和主题 ID 保持不变。

中文模式还加入一条规则：用简体中文回复，但代码、命令、路径和标识符保持原样。已授权项目的 `.pi/settings.json` 覆盖用户值；`--language` 覆盖两者，经 `/reload` 仍生效。取得项目信任之前，启动确认只使用显式命令行选项或用户偏好。`/trust` 使用当前会话语言。自定义 `SYSTEM.md`、项目 `.pi/SYSTEM.md` 或 `--system-prompt` 仍会替换提示词开头，并隐藏工具、规则和文档部分，因此不会加入中文回复规则。当前项目上下文和技能包装仍可以切换语言。它还翻译启动时的信任和确认对话框、会话和模型选择器、回放标题、启动提示、命令补全说明、`/hotkeys` 及部分终端标签，包括自动压缩标记、推理指示、通知类别、编辑器和退出提示、工具执行结果以及网页卡片的进度和结果标签。不会重写已存的文本。用户文件、技能元数据和正文、工具及提供方输出，以及下层传递的错误详情保持原样。压缩指令使用当前请求语言，必需的标题和标签保持不变。Pi 忽略并保留此 Psi 专用设置键。

`/settings` 直接编辑这些值：自动压缩（仅会话）、编辑器间距、输出间距、软换行、自动补全最大行数、代码块缩进、静默启动、主题、颜色模式、上下文用量（百分比或 token）、每个模型的默认思考级别和语言。运行期间也可以打开选择面板。界面立即更新。即使一次运行包含多个模型请求，提示词、工具描述和工具结果提示也保持本次运行开始时的语言。新语言从下次运行起生效。其他请求设置从下一次请求起生效。

每模型思考级别项先打开模型选择面板，再打开级别选择面板。选择级别会写入 `modelThinkingLevels[provider/modelId]`；已有设置时显示清除覆盖选项 `(clear override)`。当前模型的更改立即生效，其他模型在下次切换时使用新设置。保存的更改合并进用户 `settings.json`。未知键、`$schema` 和同级键保留，顶层键顺序不变。拒绝写入格式错误的 JSON。不会写入项目 `.pi/settings.json`；它仍可覆盖用户值。

有 `--use-theme` 时，主题更改只更新已保存的默认值。`--no-themes` 只列出内置主题。`quietStartup` 将 `"header"` 读为开启，只有更改该设置项时才写入布尔值。`Ctrl+T` 切换推理块的可见性，并将 `hideThinkingBlock` 保存在用户设置文件中。`/thinking` 中的 `Ctrl+S` 将高亮级别保存为全局默认，`Enter` 仅更改当前会话。每模型和全局默认值都只写入用户 `settings.json`。项目 `.pi/settings.json` 可以在下次启动时覆盖它们。

语言设置项只保存 `language`。使用 `--language` 时，它仍保存默认值并显示通知，但当前提示词语言保持为命令行值。重新构建提示词失败时，保留旧语言和提示词，不写入。保存失败时，新语言仍在本会话中生效，并显示仅在本会话中保存的通知（`Saved for this session only`）。`/reload` 或重启后，项目设置重新优先。当前模型的思考默认值写入失败时，本会话仍保留更改，但不保存默认值；其他模型写入失败时不改变任何值。

凭据引用支持 `$VAR`、`${VAR}`、`$$` 和 `$!` 转义。Psi 拒绝 `!command` 值，不执行其中的命令。凭据按以下顺序选择：已保存的提供商 API 密钥、`models.json` 凭据、所选提供商的环境变量。

| 提供商 | 环境变量 |
|---|---|
| Anthropic | `ANTHROPIC_API_KEY` |
| MiniMax | `MINIMAX_API_KEY` |
| OpenCode Go | `OPENCODE_API_KEY` |
| DeepSeek | `DEEPSEEK_API_KEY` |
| Z.AI | `ZAI_API_KEY` |
| Google Generative AI | `GEMINI_API_KEY` |
| Xiaomi MiMo | `XIAOMI_API_KEY` |
| Moonshot AI | `MOONSHOT_API_KEY` |
| Kimi For Coding | `KIMI_API_KEY` |
| Qwen Token Plan | `QWEN_TOKEN_PLAN_API_KEY` |
| OpenRouter | `OPENROUTER_API_KEY` |
| xAI | `XAI_API_KEY` |
| Groq | `GROQ_API_KEY` |
| Mistral | `MISTRAL_API_KEY` |

`models.json` 声明的提供商没有对应的环境变量。密钥来自 `auth.json` 或该提供商的 `apiKey` 条目。

使用 `openai-completions`、`openai-responses` 或 `anthropic-messages` 的自定义提供商可以省略密钥。只有当显式提供商或模型 `baseUrl` 选择非默认端点时，内置 `openai` 和 `anthropic` 才可省略密钥。省略时不生成 `Authorization` 或 `x-api-key` 请求头；显式 `headers` 仍生效，`authHeader: true` 仍需要密钥。如果凭据为空、格式错误或不受支持，则停止选择，不会改为发送免密钥请求。见[提供商的可选密钥说明](providers.md#可选密钥)。

遇到不受支持的已保存身份验证类型时，停止选择密钥，不会静默改变计费路径。Codex 使用自身的 OAuth 条目，不会改用 API 密钥。

没有已保存的提供商或模型时，默认为 Anthropic `claude-sonnet-4-6`。公开快照包含所有已注册提供商的模型元数据，并记录其来源。它使用 `cmd/catalog-bake` 的模型目录规则处理 models.dev 和 OpenRouter 的公开列表，包括 API、端点、输入、思考级别及支持的兼容性数据。源文件哈希见 `internal/config/data/catalog-source.json`。快照只包含功能信息，不包含凭据、私有端点或用户默认值。

Psi 也从 Pi 的 `models-store.json` 缓存读取更新的模型数据。Pi 更新该缓存；Psi 不通过网络抓取模型目录。Psi 在启动时读取，只有缓存比内置快照更新时才使用。Pi 更新缓存后，重启 Psi 才能加载新数据。`models.json` 中的显式模型和覆盖优先于缓存。

`/model` 查找本地目录和已配置模型，不发出网络请求。它只列出会话可用的模型：提供商没有可用凭据，或无法构建模型请求时，不列出该模型。使用符合条件协议的自定义提供商，或指定非默认端点的内置 `openai` 或 `anthropic`，可以免密钥运行；其他提供商需要密钥。桥接的 `pi.models.v1` 列表和 RPC `get_available_models` 采用相同规则。`--list-models` 报告所有通过激活检查的目录条目，包括没有登录的提供商的模型。与 `/model` 不同，它不按能否构建请求过滤，也不保证列表中的模型可以发出请求。

提供商的模型列表会变化。请用 `/model` 从本地目录选择模型，不要假设示例中的模型 ID 仍在列表中或可用。OpenCode Go 模型选择各自注册的 API 和目录端点。

### Catalog bake (developer)

A separate, manually run developer command produces a candidate embedded
catalog. It requires network access and explicit catalog review; no build,
install, or startup step runs it, and the agent has no tool for it.

From the checkout root, use the repo-local developer command:

```sh
go tool dev bake <new-output-directory>
```

The direct Go command remains available:

```sh
go run ./cmd/catalog-bake <new-output-directory>
```

Each bake applies reviewed token-limit overrides and warns when an override
target is missing. A missing target or a warning write failure does not block
an otherwise valid candidate. On refresh, review missing keys. Compare reviewed
context with usable source `limit.input`, not total `limit.context`, and compare
reviewed output with `limit.output`. Record missing or unusable `limit.input`
separately from a numeric disagreement.

The command fetches two unauthenticated public inputs, in this order:
`https://models.dev/experimental/v2.0/api.json` and
`https://openrouter.ai/api/v1/models`. It sends no project content or
credentials and ignores ambient proxy settings. The total budget is 120 seconds,
with at most 30 seconds per attempt. Each input allows at most three attempts,
32 MiB after decompression, and one complete JSON document. It
retries only transient failures and HTTP 408, 429, 500, 502, 503, and 504.
Redirects, TLS certificate failures, other HTTP statuses, malformed or oversized
bodies, and invalid shapes fail immediately. Invalid data is never replaced with
a stale copy.

`<new-output-directory>` is one path. Its parent must already exist, and the
target must not exist, including as a symlink or empty directory. The command
validates the complete catalog first, then writes `catalog.json` and
`catalog-source.json` into a sibling staging directory and publishes that
directory with one rename. A failure removes only its own staging directory and
leaves the requested path untouched. Errors name the failing source and HTTP
status or error category; response bodies are not printed. Help works without
network access.

`catalog-source.json` records the generator, the catalog rule revision, the
separate session-protocol reference, UTC generation and fetch times, both input
URLs and SHA-256 digests, each provider's source kind, and the catalog digest.
The two files are byte-identical when the input bytes and provenance values are
identical. A live run uses new timestamps.

For Chat Completions rows that use the DeepSeek thinking format, the baker
reads the upstream effort levels where the adapter permits effort control. It
handles the separate on/off toggle independently. A missing value can use a
reviewed fallback; a supplied toggle or usable effort list takes precedence.
OpenRouter keeps its own fallback because it uses a different request format.
For OpenCode Go Kimi K3 rows, the model's system-update flag and the selected
Chat Completions route's tool-update list take precedence over family defaults.
An empty tool-update list means the route cannot add tools.

The command does not modify `internal/config/data/`. Replacing the embedded
catalog is a separate reviewed change that checks the generated output,
resolved defaults, and the tracked data diff.

The embedded catalog is a live bake (see `generatedAt` in
`catalog-source.json`) with the reviewed limit overrides from
`cmd/catalog-bake/overrides.go` applied by the generator. `catalogRuleRevision`
names the commit whose rules produced it. The generator also applies family
rules to every row; the Gemini rule records `compat.thinkingConfig`,
`requiresToolCallId`, and `supportsStrictMode` on each `google-generative-ai`
model from its thinking levels and model ID (see [providers](../providers.md)). Models
that upstream marks deprecated
leave the snapshot on the providers that skip deprecated rows, including
OpenCode Go `hy3` in the December 2026 refresh.

Those reviewed limits include one family rule: every `openai` and
`openai-codex` GPT row carries a 1,000,000-token window. A rule raises the
authored or source limit and never lowers a row that already reports more, so
`gpt-4.1` keeps 1,047,576. A reviewed limit is psi's budget for compaction,
output room, and the summary budget; it is not a verified provider limit.

已有的 `modelOverrides` 不需要在 `models[]` 中重复定义模型即可生效。

Codex 使用 `auth.json` 中的 `openai-codex` OAuth 凭据，包括刷新令牌。Psi 只更新该条目，保留其他提供商和未知字段。启动时在本地读取凭据，提交时刷新。不使用 `OPENAI_API_KEY` 作为备用方式。运行 `/login openai-codex` 登录。

按 Pi 的常用格式配置显式模型定义。下面是 Anthropic 示例；请使用所选提供商注册的 API：

```json
{
  "providers": {
    "anthropic": {
      "baseUrl": "https://api.anthropic.com/v1",
      "models": [
        {
          "id": "your-model-id",
          "api": "anthropic-messages",
          "contextWindow": 200000,
          "maxTokens": 16384,
          "reasoning": true,
          "input": ["text", "image"]
        }
      ]
    }
  }
}
```

`models.json` 也可以声明非内置提供商 ID。该提供商使用声明的协议和端点，只在加载此配置的环境中可用。`api` 和 `baseUrl` 为必需项。`authHeader` 以 Bearer 请求头发送解析后的密钥。允许的协议有 `anthropic-messages`、`openai-completions`、`openai-responses`、`google-generative-ai` 和 `mistral-conversations`。见[自定义提供商](providers.md#自定义提供商)。

Anthropic 的思考预算必须低于模型的输出上限。自适应 Anthropic 模型使用推理级别，而非 token 预算。由提供商管理推理级别的模型保留历史级别标记，并在下一个回复前发送当前标记。Codex 推理使用级别名称，而不是 Anthropic 的 token 预算。模型的 `thinkingLevelMap` 可以覆盖级别名称。`/thinking` 列出接受的级别，并显示生效的级别或 token 预算。如果不能关闭推理，则显示提供商默认值，而不是已禁用推理。

`/session` 分别显示已保存的用量计数、估算的上下文，以及请求和实际返回的模型。Psi 不计算费用，因此价格未知。技能路径相对于其配置文件所在的目录。用户和项目技能列表合并。空的 `defaultTools` 列表禁用工具。项目的 `+` 或 `-` 工具条目修改继承自用户的选择。

## MCP 设置

`mcp.allowProjectCommands` 是 `<agentDir>/settings.json` 中仅用户可设置的布尔值。默认 `false`。设为 true 后，受信任的项目 `mcp.json` 可以对 `env` 和 `headers` 中的完整值执行 `!command` 插值。项目设置文件无法设置或覆盖它。MCP 服务器定义在 `mcp.json` 而不是 `settings.json` 中，见 [MCP 服务器](../mcp.md)。stdio 服务器进程只接收其自身 `env` 配置解析后的值，不继承 psi 的通用环境。如果 Windows 的 `env` 没有 `SYSTEMROOT`，stdio 启动器会添加它。`!command` 使用独立的环境，见 [MCP 服务器](../mcp.md)。

在 `mcp.json` 的用户 HTTP 服务器条目上设置 `oauth`。项目条目不能设置它。不要将 OAuth 令牌放入 `mcp.json`、`auth.json` 或 `settings.json`。Psi 将 MCP 授权保存在私有的明文文件 `<agentDir>/mcp-auth.json` 中。可用 OAuth 字段见 [MCP 服务器](../mcp.md)。

在用户 `<agentDir>/settings.json` 中设置 `timeouts.mcpOAuth` 可调整 [MCP OAuth 超时](../mcp.md#mcp-oauth-timeouts)。项目设置无法覆盖此策略。
