# 提供商

[English](../providers.md)

psi 支持 19 个内置提供商。各提供商有固定的协议列表和自己的凭据。不自动发现提供商、不自动路由，也没有虚拟模型层。`models.json` 可以添加提供商，见[自定义提供商](#自定义提供商)。

| 提供商 ID | 名称 | 协议 | 凭据 |
|---|---|---|---|
| `anthropic` | Anthropic | `anthropic-messages` | `ANTHROPIC_API_KEY` |
| `openai` | OpenAI | `openai-responses` | psi 中的 ChatGPT 登录或 `OPENAI_API_KEY` |
| `openai-codex` | OpenAI Codex | `openai-codex-responses` | psi 中的 Codex 登录或 Pi OAuth 会话 |
| `minimax` | MiniMax | `anthropic-messages` | `MINIMAX_API_KEY` |
| `opencode-go` | OpenCode Go | 按模型选择（见下文） | `OPENCODE_API_KEY` |
| `deepseek` | DeepSeek | `openai-completions` | `DEEPSEEK_API_KEY` |
| `zai` | Z.AI | `openai-completions` | `ZAI_API_KEY` |
| `xiaomi` | Xiaomi MiMo | `openai-completions` | `XIAOMI_API_KEY` |
| `xiaomi-token-plan-cn` | Xiaomi Token Plan CN | `openai-completions` | `XIAOMI_TOKEN_PLAN_CN_API_KEY` |
| `xiaomi-token-plan-ams` | Xiaomi Token Plan AMS | `openai-completions` | `XIAOMI_TOKEN_PLAN_AMS_API_KEY` |
| `xiaomi-token-plan-sgp` | Xiaomi Token Plan SGP | `openai-completions` | `XIAOMI_TOKEN_PLAN_SGP_API_KEY` |
| `moonshotai` | Moonshot AI | `openai-completions` | `MOONSHOT_API_KEY` |
| `kimi-coding` | Kimi For Coding | `openai-completions` | `KIMI_API_KEY` |
| `qwen-token-plan` | Qwen Token Plan | `openai-completions` | `QWEN_TOKEN_PLAN_API_KEY` |
| `openrouter` | OpenRouter | `openai-completions` | `OPENROUTER_API_KEY` |
| `xai` | xAI | `openai-responses` | `XAI_API_KEY` |
| `groq` | Groq | `openai-completions` | `GROQ_API_KEY` |
| `mistral` | Mistral | `mistral-conversations` | `MISTRAL_API_KEY` |
| `google` | Google | `google-generative-ai` | `GEMINI_API_KEY` |

OpenCode Go 按模型选择 Anthropic Messages、OpenAI Chat Completions、OpenAI Responses 或 Google Generative AI。启动时拒绝不支持的提供商和协议组合，不会换用其他端点重试。Z.AI 返回代码 1308 的计划限额错误时，显示提供商消息，包括重置时间，不重试。

## 凭据

psi 按以下顺序解析凭据：

1. `<agentDir>/auth.json` 中已保存的条目。
2. `models.json` 中为该提供商声明的凭据。
3. 提供商的环境变量。

JSON 格式错误、无效 UTF-8 或文件超过 4 MiB 时，停止选择凭据和列出 `/logout` 条目。psi 在这些错误后不会改用其他凭据来源。

### 可选密钥

使用 `openai-completions`、`openai-responses` 或 `anthropic-messages` 的自定义提供商可以省略 API 密钥。请求不生成 `Authorization` 或 `x-api-key` 请求头。已配置的请求头仍有效；`authHeader: true` 仍要求密钥。

```json
{
  "providers": {
    "local-openai": {
      "baseUrl": "http://localhost:11434/v1",
      "api": "openai-completions",
      "models": [{ "id": "qwen2.5-coder:7b" }]
    }
  }
}
```

只有在 `models.json` 中将提供商或模型的 `baseUrl` 显式设置为非默认端点时，内置 `openai` 和 `anthropic` 才能省略密钥。模型目录或缓存指定的端点，以及规范化后与官方端点相同的 URL，仍需要密钥。凭据优先级不变：`auth.json`、配置的 `models.json` 密钥，再到确切的环境变量。已有密钥仍会发送。

即使内置端点覆盖符合条件，显式空 `apiKey`、空白环境变量、不受支持的已保存条目或格式错误的凭据文件也会停止选择并报错，不会回退到免密钥请求。Google Generative AI、Mistral Conversations 和 Codex 仍要求各自的凭据。OpenAI ChatGPT OAuth 仍只能使用官方端点。

Pi 的本地端点配置文档使用占位密钥。在符合条件的端点允许免密钥请求，是 psi 有意保留的差异。

Pi 和 psi 写入兼容的 `auth.json` 条目。API 密钥提供商使用以下格式：

```json
{ "anthropic": { "type": "api_key", "key": "sk-ant-..." } }
```

API 密钥登录和 `/logout` 保留已有的 `auth.json` 符号链接。两者在逻辑路径上获取共享锁，持锁解析常规文件目标，并在目标所在目录重命名。`/logout` 在解析目标的锁路径与逻辑路径不同时，还获取 Pi 的目标租约，从而与使用解析路径的 Pi 写入方协调。两次获取共享五秒预算。链接内容、目标权限、未知字段和无关条目不变。损坏、循环或非普通文件的目标会被拒绝。最终检查前发现链接重新指向时拒绝写入；最后一次重命名仍可能受文件系统竞争影响。

`openai-codex` 使用单独的 ChatGPT OAuth 授权。在 psi 运行 `/login openai-codex`，选择浏览器登录（**Browser login**）或设备代码登录（**Device code login**）。浏览器登录尝试 `127.0.0.1:1455`、`1457`，然后由操作系统分配一个端口。掩码登录字段也接受重定向 URL、`code#state`、查询字符串或单独的代码。设备代码登录是否可用取决于账户。psi 刷新过期的 Codex 令牌，保留无关字段，不用会计费的 OpenAI API 密钥替代 Codex OAuth。登录、刷新和退出登录均保留 `auth.json` 符号链接。逻辑路径仍是锁目标，原子替换作用于解析后的常规文件。退出登录在撤销请求和本地写入期间持有逻辑租约；如果 Pi 的解析目标租约不同，也一并持有。

默认情况下，Codex 凭据检查和刷新最多等待每个共享锁 30 秒，与 Pi 一致。API 密钥登录和 `/logout` 最多等待租约五秒。两者都响应取消。Codex 令牌响应不完整或无效时，不更改凭据文件。如果收到有效的轮换令牌且通过租约和目标检查，psi 先写入新令牌再返回取消，使 Pi 能使用新的刷新令牌。旧租约停止发送心跳后，psi 会回收它。Windows 创建锁时出现拒绝访问错误也使用相同的限时等待。

通过 `/login` 选择 OpenAI 或直接输入 `/login openai` 可登录 `openai`。也可使用已保存的 API 密钥。已保存的 `openai` 条目优先；OAuth 失败或条目无效时不回退。只有条目缺失时才依次尝试 `models.json` 和 `OPENAI_API_KEY`。提交请求时，刷新缺失或快过期的 OAuth 令牌。请求最多等待共享凭据锁五秒。交换开始后使用独立的 15 秒截止时间；psi 等待交换并保存有效的新令牌后才返回取消。

ChatGPT 登录不需要已有凭据。它在浏览器打开授权页并在 `127.0.0.1:1455` 接收回调；psi 和浏览器必须在同一台机器运行。如果浏览器没有打开，请使用通知里的链接。不要把回调 URL 粘贴到对话。`Esc` 或 `Ctrl+C` 取消，`Ctrl+D` 取消并退出。浏览器等待时间为五分钟。代码交换失败不重试，请重新登录。保存开始前取消会保留原凭据。已开始的保存继续完成，但取消后不会激活模型。OpenAI 登录和刷新拒绝符号链接形式的 `auth.json`。用户 `settings.json` 中的 `deviceId` 是稳定的安装 UUID，不是令牌。

ChatGPT 登录凭据仅适用于官方 OpenAI 端点 `https://api.openai.com/v1`。API 密钥仍可使用已配置的端点。内置 OpenAI 请求使用任一凭据类型时均不跟随重定向。

当前内置 `openai-codex` 模型使用 `openai-codex-responses` API 时，psi 定期从固定端点 `https://chatgpt.com/backend-api/wham/usage` 读取账户已使用的主配额，在页脚空余处显示剩余百分比。配额条从满格开始，随配额消耗递减。配额条与上下文条同步缩放，各占 4 至 10 格；空间不足时只显示标签。剩余量为零时显示空条。接近限额时提高轮询频率，失败后指数退避，遵守 `Retry-After`。服务器要求等待超过 24 小时时，本会话不再轮询。查询可能失败，只使用本地有效的 Codex OAuth 条目，不登录、不刷新或写入凭据、不创建凭据租约，也不回退到 API 密钥。自定义模型、非官方端点、配置了 `Authorization` 请求头或 `authHeader` 时，不显示此指示。直连 `openai` 凭据不提供此读数，可到 `https://chatgpt.com/settings/usage` 管理 ChatGPT 计划用量。

当前模型为内置 `zai` 时，psi 从 `https://api.z.ai/api/monitor/usage/quota/limit` 读取五小时模型计划配额，按与 Codex 相同的规则显示进度条及标签 `GLM 5 小时剩余 <remaining>%`（英文为 `GLM 5h <remaining>% Left`）。对于 `opencode-go`，从 `https://opencode.ai/zen/go/v1/usage` 读取并显示 `Go R<remaining>% W<remaining>% M<remaining>%`，分别对应滚动（五小时）、每周和每月窗口。所有百分比是服务器报告的剩余配额，向下取整；正数低于 1% 时显示 `<1%`。本地估算用量或假定美元额度不替代服务端数据。

当前内置 `deepseek` 模型使用官方端点时，psi 读取 `https://api.deepseek.com/user/balance`。读取成功后五分钟再次轮询。读数在请求开始后六分钟过期。轮询重新解析凭据，并在成功请求前后与活动提供商客户端使用的密钥核对。

这些指示与当前提供商客户端使用同一账户，遵守 psi 的常规凭据优先级。不查找 OpenCode 的身份验证文件，不刷新或写入凭据。只适用于内置模型和已识别的官方推理端点，并且不得有覆盖身份验证或 API 密钥的请求头。配额 GET 使用固定 HTTPS 端点，不走代理、不跟随重定向，限制响应大小和超时，不在界面显示响应正文。只轮询当前提供商。各提供商有独立的退避和 `Retry-After` 停止状态。缺少密钥、响应失败或不受支持、样本过期或切换提供商时隐藏指示。页脚变窄时，依次隐藏进度条、提供商名称、输出速度及配额标签。查询不阻塞推理。指示仅在交互模式显示，不保证能取得读数。

`models.json` 中的凭据值接受 `$VAR`、`${VAR}`、`$$` 和 `$!` 转义。拒绝 `!command`，不执行其中的命令。

交互 API 密钥登录支持[命令行指南](cli.md#交互式登录)所列的 16 个内置 API 密钥提供商。提示会遮蔽密钥，并向 `auth.json` 写入与 Pi 兼容的 `api_key` 条目；不接受把密钥作为命令参数。登录不向提供商验证密钥。离线会话中，如果提供商有默认模型，psi 选择该模型并保存默认设置；否则保留当前模型。psi 不提供 Anthropic API 密钥登录，可使用对应环境变量或 `models.json`。OpenAI Codex 使用 `/login openai-codex`。

使用 `/logout` 选择并删除已保存的内置凭据。面板列出内置提供商的 API 密钥、直连 OpenAI ChatGPT OAuth 和 OpenAI Codex OAuth。对于 OAuth，psi 向 `https://auth.openai.com/oauth/revoke` 发出一次有时间限制的请求，并单独报告远程结果。请求被拒绝、重定向、超时或无法发送时，仍继续本地删除。2xx 只表示请求已被接受，不能证明之前签发的访问令牌停止工作。移除不影响环境变量或 `models.json` 中的凭据。仅在本地删除 API 密钥，不会在提供商端撤销。删除当前提供商凭据后，从剩余来源重新加载提供商。没有可用凭据时，如果有符合条件的免密钥覆盖，仍可在线；否则 psi 离线，直到配置凭据。如果 Pi 使用同一份 `auth.json`，下次成功读取会看到删除结果。

## 查询提供商用量

`/usage [provider]` 和 `psi usage --provider <id> [--json] [--allow-custom-endpoint]` 均支持以下五个提供商。每次手动查询最多发送一次 GET 请求。

| ID | 查询端点 | 本地凭据 |
|---|---|---|
| `zai` | `https://api.z.ai/api/monitor/usage/quota/limit` | 按已保存凭据、配置、环境变量的顺序选择 API 密钥 |
| `deepseek` | `https://api.deepseek.com/user/balance` | 按同一顺序选择 API 密钥 |
| `openai-codex` | `https://chatgpt.com/backend-api/wham/usage` | 未过期的本地 Codex OAuth 凭据，不改用 API 密钥 |
| `minimax` | `https://api.minimax.io/v1/token_plan/remains` | 国际版 M Plan API 密钥 |
| `kimi-coding` | `https://api.kimi.com/coding/v1/usages` | Kimi For Coding API 密钥 |

自定义推理端点需要为每次查询单独确认。凭据直接发送给官方提供商，不发给网关。无效 URL、身份验证请求头覆盖或不兼容的 API 会阻止查询，确认也不能绕过。报告格式和错误码见[从命令行查询用量](usage.md#从命令行查询用量)。

## 选择模型

模型元数据来自内置公开目录和 Pi 的本地缓存。psi 从不通过网络刷新该数据。

```sh
psi --list-models                 # 列出全部可用模型
psi --list-models sonnet          # 模糊过滤
psi --provider anthropic --model claude-sonnet-4-6
psi --model anthropic/claude-sonnet-4-6:high
```

在会话内，`/model` 打开可搜索的模型选择面板，列出已有凭据的提供商；`/thinking` 设置推理级别。两者只影响当前会话。`Ctrl+L` 和 `Shift+Tab` 分别为对应功能的快捷键。

`--model` 和 `defaultModel` 接受 `:<thinking>` 后缀。级别限制在模型所支持的范围内：`off`、`minimal`、`low`、`medium`、`high`、`xhigh` 或 `max`。

### 快速模式

对于使用 `openai-responses` 或 `openai-codex-responses` 的 GPT 模型，`/fast` 请求 OpenAI 快速模式（2026-07-30 改名前称为优先处理），包括压缩总结。psi 发送 `service_tier: "priority"`，OpenAI 将其记录为与 `fast` 等效。使用 GPT-5.6 和 GPT-6 模型时，回复更快，token 价格约为标准价格的两倍。OpenAI 的定价页列出受支持的模型。psi 仅检查模型系列，因此不支持该级别的 GPT 模型会返回提供商错误。该设置在会话内有效，即使已有运行也会在下一次请求生效。当当前模型使用该级别时，页脚、`/model` 和 `/session` 中的模型名显示为 `gpt-6.3-astra fast` 等形式；其他模型保留设置但不发送。在 `--mode rpc` 中，`set_fast_mode` 更改设置，`get_state` 以 `fastMode` 报告。Phi 桥接的 `psi.fast-mode.v1` 通过 `SetFastModeRequest` 和 `StateSnapshot` 提供同一设置。Pi 没有快速模式设置。Psi 不计算成本，也不支持 Ultrafast。

`fast` 后缀表示 Psi 请求的档位，不表示上一条回复的速度。直连 OpenAI Responses 对快速请求返回 `service_tier: "default"`，表示回退到标准档。Psi 会为该回复显示警告，并通过 RPC 发出 `fast_mode_downgraded` 或通过 Phi 桥接发出 `FastModeDowngraded`。[Codex 即使使用了快速档也可能返回 `default`](https://github.com/openai/codex/issues/14204#issuecomment-4033184620)，所以 Psi 不为 Codex 显示降档警告或发出降档事件。

## models.json

在 `<agentDir>/models.json` 中声明附加模型，或覆盖模型目录中的条目：

```json
{
  "providers": {
    "anthropic": {
      "baseUrl": "https://api.anthropic.com",
      "models": [
        {
          "id": "internal-sonnet",
          "api": "anthropic-messages",
          "contextWindow": 200000,
          "maxTokens": 64000,
          "reasoning": true,
          "input": ["text", "image"]
        }
      ]
    }
  }
}
```

psi 读取的每模型键：`id`、`api`、`baseUrl`、`contextWindow`、`maxTokens`、`reasoning`、`input`、`headers`、`thinkingLevelMap`、`compat`，以及提供商的 `modelOverrides`。采用与 Pi 相同的架构。通常忽略 psi 未实现的键，不拒绝；但 `openai-completions`、`openai-responses`、`google-generative-ai` 和 `mistral-conversations` 模型会拒绝未知的 `compat` 字段，不会忽略。`google-generative-ai` 模型接受 `compat.thinkingConfig`（`level` 或 `budget`）、`requiresToolCallId` 和 `supportsStrictMode`。最后一项会接受但不使用，因为 psi 的 Gemini 请求不要求严格函数调用。内置目录为每个 Gemini 模型设置这三项。`models.json` 条目缺少这些字段时按模型 ID 推断，但不能给 `gemini-helium` 这类无版本号的 ID 分类。MiniMax 和 OpenCode Go 的 `anthropic-messages` 模型也会拒绝其适配器无法回放的已知功能。因此此类模型会保持不可用，而不是在缺少该功能时运行。Anthropic 官方适配器也使用 `supportsCacheControlOnTools` 控制工具缓存标记。

## 提示词缓存标记

`anthropic-messages` 的普通对话最多发送三个显式标记：

- 有系统提示词时，标记系统提示词。原文作为数组中的单个文本块发送，不再作为字符串发送。
- 有工具且启用工具标记时，标记最后一个工具定义。
- 转换后的最后一条消息为用户消息时，仅检查它的最后一块。若为图像、外层工具结果或非空白文本，则加标记。不回溯查找其他块。末尾的托管推理强度消息不是缓存目标。

压缩总结仍使用系统文本块，但不发送显式标记。端点仍可能自动缓存输入。

工具标记默认启用。可在 `models.json` 将 `providers.<provider>.compat.supportsCacheControlOnTools` 设为 `false`，只禁用该提供商的工具标记。模型 `compat` 优先于提供商设置，`modelOverrides` 优先于两者。优先级更高的 `null` 恢复适配器默认值。后续标记仍可缓存包含工具的前缀。

每个标记为 `{"type":"ephemeral"}`。不发送 `ttl` 或缓存专用测试版请求头。端点可能拒绝系统数组或标记，也可能忽略标记。psi 不会删掉标记后重试，也不保证命中缓存或降低费用。

如果 `openai-completions` 模型的 `compat.cacheControlFormat` 为 `anthropic`，则在说明消息、最后一个工具以及最后一个对话文本部分加入 Anthropic 风格的提示词缓存标记。与 Pi 一样，也为 ID 以 `anthropic/` 开头的 `openrouter` 模型识别此模式。不发送缓存保留时长 `ttl`。

## 请求限制

请求的输出上限为模型输出上限和上下文窗口剩余空间两者中的较小值。对于输出上限等于上下文窗口的模型，例如 OpenCode Go 的 Kimi 模型，如果不限制，请求可能索要超过端点可返回的 token 数，导致 `400`。每个适配器都应用这个上限，提示词越长，可用输出上限越低。

## 提供商错误

请求失败时报告故障类型、HTTP 状态以及服务器给出的原因。端点拒绝请求时通常提供原因，psi 显示该原因，而不只显示 HTTP 状态文字。原因来自结构化错误响应，保留在一行内并限制长度。响应正文的其他部分不显示，因为网关可能复述请求数据。没有可用原因时显示 HTTP 状态文字。

## Anthropic 测试版功能

`anthropic-messages` 请求使用测试版功能时，必须在 `anthropic-beta` 请求头声明，否则端点会拒绝。psi 根据请求正文计算该头：

- `fine-grained-tool-streaming-2025-05-14`：请求包含工具，但模型不支持尽早流式传输工具输入时使用。
- `interleaved-thinking-2025-05-14`：模型使用基于预算的思考时使用，使回放的思考块保持有效。
- `server-side-fallback-2026-07-01`：模型有允许的备用模型时使用。
- `mid-conversation-output-config-2026-07-01` 和 `thinking-binding-controls-2026-08-01`：模型使用受管理的推理级别时使用。

显式配置的 `anthropic-beta` 请求头替换计算出的集合。空配置值移除此头，而不是发送空功能列表。psi 不声明需要修改原生工具或消息线程的功能，因为不发送这些功能。

`anthropic-messages` 请求在每个工具上声明尽早流式传输输入，除非模型不支持。如果不支持，则用细粒度工具流功能。基于预算的思考配置会指定显示方式，使端点返回总结后的思考内容。如果模型列出允许的备用模型，请求也列出它们，使端点能在首选模型不可用时回退。

提供商选择优先级与 Pi 一致：命令行选项、会话记录的模型、设置中的 `defaultProvider` 和 `defaultModel`。见[配置](config.md)。

## 自定义提供商

`models.json` 可以声明一个非内置的提供商 ID。该提供商使用自己声明的协议和端点，只在加载此配置时可用，不改变内置提供商列表。

```json
{
  "providers": {
    "local-openai": {
      "name": "Local OpenAI-compatible endpoint",
      "baseUrl": "http://localhost:11434/v1",
      "api": "openai-completions",
      "apiKey": "$LOCAL_API_KEY",
      "headers": { "X-Deployment": "$LOCAL_DEPLOYMENT" },
      "models": [
        { "id": "qwen2.5-coder:7b", "contextWindow": 32768, "maxTokens": 8192 }
      ]
    }
  }
}
```

psi 读取的提供商键：`name`、`baseUrl`、`api`、`apiKey`、`authHeader`、`headers`、`compat`、`models` 和 `modelOverrides`。

- 提供商给出 API、端点和兼容性默认值。模型条目覆盖这些值，最后应用 `modelOverrides`。
- `api` 和 `baseUrl` 必须在提供商或模型层设置。缺少时提供商不可用。
- 缺少 `contextWindow`、`maxTokens`、`name` 或 `input` 时使用 Pi 默认值，依次为 `128000`、`16384`、模型 ID 和文本输入。
- `models` 中的条目使用内置模型 ID 时替换对应目录条目。提供商只设置 `baseUrl` 时保留整个内置目录。
- 与 Pi 一样，忽略针对不存在的模型设置的 `modelOverrides`。
- 允许的协议：`anthropic-messages`、`openai-completions`、`openai-responses`、`google-generative-ai` 和 `mistral-conversations`。不能使用 Codex 协议，因为它需要 ChatGPT OAuth 会话。
- 配置的提供商没有自己的环境变量。密钥依次来自 `auth.json` 和其 `apiKey`。不支持的已保存凭据会停止选择，不回退。三种支持免密钥的协议在符合条件的端点可以省略密钥，见[可选密钥](#可选密钥)。

`authHeader: true` 在协议自己的密钥请求头之外，再以 `Authorization: Bearer` 请求头发送解析后的密钥。必须有能解析的密钥。

```sh
psi --provider local-openai --model 'qwen2.5-coder:7b'
psi --model local-openai/qwen2.5-coder:7b
```

`/model`、`Ctrl+P`、`--list-models`、RPC 模型列表和桥接模型列表使用同一组提供商，因此配置的提供商会在这些列表中出现。`/reload` 重读 `models.json`。文件格式错误时报告错误并保留最近一次有效的配置。

仍未实现的字段和功能：`cost`、`inputLimits`、`promptCache`、`samplingParams`、`samplingParamsByThinkingLevel`、图像和分类器模型，以及 OAuth 提供商。

## 不支持的提供商

未接入云凭据发现、Vertex AI、Amazon Bedrock、Azure、Cloudflare 和分类器模型。除了 Codex 和 OpenAI，不提供其他提供商的 OAuth。使用 `/login openai` 在 psi 中登录 OpenAI。
