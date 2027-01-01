# 兼容性约定（第 0 阶段验收）

[English](COMPATIBILITY.md)

固定上游参考：`https://github.com/earendil-works/pi.git`，版本 `c3cc91632d0a1950fb122605b190233f2aa0006e`，`packages/coding-agent/` 版本 `1.4.0`，`CURRENT_SESSION_VERSION` 为 `3`。兼容性指记录结构及其生成的上下文，不代表命令行、配置或显示等同；字段形状和行为以上述源码版本为准。

## 会话 v3

| 记录 | 读 | 写 | 说明 |
|---|---|---|---|
| v3 `session` 头 | 必须 | 必须 | `type,id,timestamp,cwd,parentSession?`；拒写 v1/v2，拒绝未来版本 |
| `message`（system/user/assistant/toolResult） | 必须 | 必须 | 保留提供商回放元数据、未知内容元数据和签名 |
| `thinking_level_change` | 必须 | 必须 | 仅当前会话 |
| `model_change` | 必须 | 必须 | 会话级 `{provider, modelId}` |
| `usage` | 保留并读取合计 | 只在必要时 | 不编造测量值 |
| `compaction` | 必须 | 必须 | `summary, firstKeptEntryId, tokensBefore, details?, usage?, systemMessage?`；保留上下文边界 |
| `branch_summary` | 必须 | 不写 | 以 `branchSummary` 进入上下文 |
| `custom` | 保留 | 仅 `psi.input` 来源 | 只作为状态，不进入上下文 |
| `custom_message` | 必须 | 不写 | 以 `custom` 进入上下文，不执行扩展 |
| `context_edit` | 必须 | 有限支持 | `replacement: {content} \| null`；最后一次生效；规范化 assistant/toolResult 字符串 |
| `label` | 保留 | 不写，除非支持显式命令 | 元数据，不是指令 |
| `session_info` | 保留并读取 | 名称仅显式设置 | 元数据 |
| 旧 `bashExecution` | 读取受支持形式 | 不写旧格式 | 遵守 `excludeFromContext` |
| 旧扩展工具及结果 | 保留并读取 | 不可执行 | 只读完成的历史 |
| 旧图像 | 保留并读取 | 限受支持子集 | 无终端图像渲染 |
| 分支图 | 必须 | 只追加当前分支 | 无分支导航界面 |
| v1/v2 | 仅诊断 | 不自动迁移 | 在副本上用 Pi 迁移 |
| 未来版本或不安全的未知上下文 | 诊断 | 拒绝 | 不丢失数据后强行继续 |
| 延迟或后台运行时 | 保留 | 拒绝继续 | 无提供商后台作业系统 |

JSONL 每行一条完整记录，以 `\n` 终止。追加不重写原文件前缀。尾部截断时停止，不拼接或丢弃；不以空会话替代不支持的版本。持久会话以 `<session_id>.jsonl` 命名，新 ID 用 UUIDv7。持久激活在两个写入锁下规范化旧文件名；冲突或系统不支持时不替换目标。只读和 `--no-session` 不改名；通过符号链接打开时保留当前名称。Windows 拒绝设备保留名 `CON`、`PRN`、`AUX`、`NUL`、`COM1` 至 `COM9` 及 `LPT1` 至 `LPT9`，其他平台可接受。重命名只改变目录条目，不改变记录字节或 ID。使用现有目录同步机制；Windows 无目录 fsync，只同步文件内容。

psi 通过咨询锁和世代检查防止两个 psi 进程同时写入。Pi 不遵守这个锁；不要让两者同时写入，也不要在唯一的真实会话副本上做测试。

## 配置和凭据

`defaultProvider` 和 `defaultModel` 从内置目录及 `models.json` 选择，要求模型声明的 API 已注册，不能猜测或替换不支持的协议。`defaultThinkingLevel` 和按 `provider/modelId` 索引的 `modelThinkingLevels` 接受 `off,minimal,low,medium,high,xhigh,max`。后者在启动或切换模型时采用，`/settings` 可写入或清除，项目按键合并；不支持的级别限到可用级别。`sessionDir` 与 `PI_CODING_AGENT_SESSION_DIR`、`--session-dir` 按[配置指南](docs/zh/config.md)的优先级解析。

`defaultTools` 的工具名见 `psi --help`；允许替换和 `+`/`-`，拒绝未知名字。`skills` 可配置说明文件；`enableSkillCommands` 可解析但不生效。发现技能不安装或执行内容。上下文文件遵循 `AGENTS.override.md`、`AGENTS.md` 和备用名称及 `SYSTEM.md`、`APPEND_SYSTEM.md` 的发现规则。包或扩展声明不会触发安装或执行；无害的未知界面设置不逐项提示。

压缩识别 `compaction.enabled,reserveTokens,keepRecentTokens,modelOverrides[provider/model].reserveTokens`，也支持 `compaction.evictToolResults` 和 `compaction.keepRecentToolResults` 控制可恢复的工具结果引用。shell 工具和交互式 `!`、`!!` 共用 `shellPath`、`shellCommandPrefix`；项目指定值要求同意。网络使用有界重试和空闲超时。内联显示识别 `quietStartup`、`theme`、`themes`、`terminal.trueColor`、`--use-theme`、重复 `--theme`、`--no-themes`、`editorPaddingX`、`outputPad`、`softWrap`、`autocompleteMaxVisible` 及 `markdown.codeBlockIndent`。不使用全屏设置。

`/settings` 合并到用户 `settings.json`，保留未知键、`$schema`、嵌套同级字段与顶层键顺序。无效 JSON 不写；不写项目配置，项目值仍可覆盖用户值。自动压缩开关仅对会话生效。`quietStartup: "header"` 按开启加载，只有编辑该行时写为布尔值。`Ctrl+T` 保存 `hideThinkingBlock`。语言只存 `language`，`en` 是默认，`zh` 本地化内置提示词、技能包装、设置界面、应用提供的通知和登录退出文本，以及帮助和内嵌文档。本地化的工具和参数描述见[配置](docs/zh/config.md)。显式 `--language` 保持活动语言，菜单只改保存的默认值。自定义系统提示词不会翻译，也不增加中文回复规则。受支持的终端标签、回放和离线横幅以及压缩指令也使用所选语言。界面立即更新，提示词和工具语言从下次运行起更改。命令、主题 ID、XML 标签、路径、工具名、配置值、用户文件、技能描述和正文、已保存的历史及下层错误详情保持原样。Pi 忽略并保留这个设置键。

内置提供商从 `auth.json`、`models.json`、对应的环境变量按序取 API 密钥；自定义提供商没有环境变量。拒绝不支持的已保存凭据、`!command` 凭据、无效 JSON、无效 UTF-8 及超过 4 MiB 的凭据文档。自定义 `openai-completions`、`openai-responses` 和 `anthropic-messages` 可省略密钥。内置 `openai` 和 `anthropic` 只有在显式 `baseUrl` 覆盖为非默认端点时才可省略。省略不会生成 `Authorization` 或 `x-api-key`，显式 `headers` 仍可用，`authHeader: true` 仍要求密钥。空白、格式错误或不支持的凭据会阻止选择，不视作无密钥。

`/login [provider]` 在共享凭据租约内保存 Pi 兼容的已转义密钥，无提供商请求；包含 16 个内置密钥提供商，不含 Anthropic 或自定义提供商。离线登录首次成功且有默认模型时可选中并保存。OpenAI ChatGPT 和 Codex 使用不同 OAuth 授权；Codex 浏览器或设备代码登录从不回退到 `OPENAI_API_KEY`。`/logout` 列出已保存的内置密钥、OpenAI OAuth 和 Codex OAuth，移除选定条目并保留无关数据。OAuth 撤销只尝试一次，十秒上限，请求失败不阻止删除本地条目。环境变量及 `models.json` 不变。解析目标与逻辑租约不同时也获取 Pi 的解析目标租约。

## MCP 与扩展边界

支持 stdio 和 Streamable HTTP、Pi 工具名和架构、`direct`、`deferred`、`hidden`、`toolExposure` 及配置中的环境变量或整值 `!command` 插值。不执行 codemode。用户和已信任项目的配置可合并。项目编辑不授予信任；独立状态检查列出未信任项目服务器但不启动。`enabled:false` 对所有项目均禁用。按项目禁用保存在用户 `<agentDir>/mcp-disabled.json`，键为规范化工作目录，Windows 比较不区分大小写；交互和独立检查均遵守该配置。移除条目后尝试清理禁用偏好。选择器暂停交互和桥接输入，不暂停后台启动。诊断只显示固定的 psi 说明，隐藏 URL、请求头、环境值、命令及服务器文字。`--no-mcp` 对本次运行关闭客户端。

不支持旧 SSE、提示词、资源和订阅、采样、用户询问、根、任务、MCP Apps、codemode 或 `tool_search`。仅用户 Streamable HTTP 支持动态或预注册的 OAuth 客户端，支持已保存授权刷新，有已保存撤销端点时在本地退出后尝试远程撤销。项目 `!command` 需要用户显式启用 `mcp.allowProjectCommands`。启动不等待服务器。文件损坏保留上次有效配置；无效条目会撤出。结果有大小限制，中断调用不重放。stdio 进程只接收配置 `env` 解析值；Windows 缺 `SYSTEMROOT` 时补入。插值用单独 shell，保留正常父环境，仅输出进入配置。管理用法及安全细节见 [MCP 服务器](docs/zh/mcp.md)。

`/loop` 和 `/loop-stop` 原生提供目标、计数和持续运行；`/ac` 和 `/autocompact` 提供自适应阈值、预测增长压缩、运行结束压缩及会话总结模型。切换会话会重置 `/ac`，不写 `settings.json`。`/fast` 原生设置 OpenAI Responses 和 Codex 会话请求的 `service_tier: priority`，仅在直连 OpenAI Responses 回退到标准档时发出降档警告，不存设置；RPC 用 `set_fast_mode`，Phi 用 `psi.fast-mode.v1`。不加载 TypeScript 扩展。

## 提供商协议

- Anthropic Messages 和 MiniMax（`/anthropic`）使用相同的流格式，密钥分别为 `ANTHROPIC_API_KEY` 和 `MINIMAX_API_KEY`。MiniMax 的思考控制与 OpenCode 的 `allowEmptySignature` 由模型元数据决定。
- OpenCode Go 使用 `OPENCODE_API_KEY`。API 由模型选择：Anthropic Messages、OpenAI Chat Completions、Google Generative AI 或通用 OpenAI Responses。路径依模型为 `/inference/go/anthropic`、`/inference/go/google/v1beta` 或 `/inference/go/openai/v1`。除非有不区分大小写的同名显式头，否则添加 `x-opencode-session`。通用 Responses 用 Bearer、`store:false` 和 `/responses`，不是 Codex 的 `/backend-api/codex/responses`。
- DeepSeek 用 `DEEPSEEK_API_KEY`，Z.AI 用 `ZAI_API_KEY`，均为 Completions；后者用编程端点。思考和工具流由模型元数据决定。Google 用 `GEMINI_API_KEY`、`x-goog-api-key` 和 `:streamGenerateContent?alt=sse`，不支持 Vertex 或 OAuth。Kimi For Coding 用 `KIMI_API_KEY` 和 `https://api.kimi.com/coding/v1`，保留 Pi 努力级别映射和始终推理行为，不支持 OAuth。
- 自定义协议仅可用 `anthropic-messages`、`openai-completions`、`openai-responses`、`google-generative-ai` 和 `mistral-conversations`，无 Codex。`authHeader` 以 Bearer 发送已解析密钥。自定义提供商不改变内置注册表。
- Completions、Responses、Google、Mistral 拒绝未知的兼容字段；MiniMax 和 OpenCode Go 拒绝不能回放的 Anthropic 功能。`compat.cacheControlFormat: anthropic` 的 `openai-completions` 模型和 `anthropic/` 开头的 OpenRouter 模型在指令、最后工具和最后对话文本段加缓存标记，不发 `ttl`。目录来源见 `internal/config/data/catalog-source.json`；Pi 缓存只是离线覆盖。
- 各适配器取模型输出上限和窗口剩余空间的较小值。Anthropic beta 由 `anthropic-beta` 声明，支持的值和覆盖规则见[提供商](docs/zh/providers.md#anthropic-测试版功能)。不声明需要原生工具更改或消息线程的功能。模型支持时请求工具参数即时流式传输；预算型思考指定显示方式。有允许的备用模型时把名称发给端点。
- 请求错误显示错误类型、HTTP 状态和结构化响应中的有界单行理由，不显示响应体其余部分。适配器保留支持的提供商与模型身份、用量、推理签名、文本 ID 或阶段及关联工具 ID。限额内的重试遵守 `retry-after`，不重放已开始的流，不分派不完整调用。报告的用量、估算上下文、请求与返回的模型分别记账，不计算价格。

## 内联终端

使用原生滚动记录、水平编辑器边框和两行页脚。首行含目录、可读取的最近上级 Git 工作树分支和会话名；非工作树不显示分支。第二行含累计输入与输出词元、缓存读写、最近一条助手消息的命中率、上下文估计、模型及思考级别。按终端宽度为上下文条及配额条分配相同的 4 至 10 格；不足四格时只显示标签。上下文用量低于 40% 为成功，40% 至低于 70% 为警告，从 70% 起为错误。标签为 `percent/window`，`contextUsageDisplay` 为 `tokens` 时用 `tokens/window`，两者无 `~` 或斜杠旁空格。条形、用量和 ` (auto)` 适配终端左半部；放不下则用完整文本估计，可超左半部。计数优先，到安全宽度才截断。根据最近工作树 `.git/HEAD` 在重建时刷新分支。尺寸实际变化时用 `CSI 2J`、回到原位、`CSI 3J` 重建主屏，可能清掉 shell 滚动记录及改变选择。单独的同尺寸通知不重建，也不取消已待重建。无备用屏幕、鼠标、覆盖层、图像协议或记录视窗。

终端中的 `/reload` 会等待中断的任务结束，重新加载本地资源，并将中断的提示词作为新一轮重试一次。保留已保存的历史，不撤销工具的影响。手动总结仅在尚未保存检查点时重启。若 `/reload` 在保存检查点后、继续运行前中断任务，则不重试该轮。桥接重新加载仍要求窗格空闲。草稿放不下的排队消息可在切换会话或退出前用 `/dequeue` 逐批取回。

主题读取 Pi 固定 JSON 架构及 56 个语义标记，支持深浅主题、变量、仅缺失时回退、RGB/索引色/默认色/OKLCH/OKHSL、色域映射及 256 色或真彩。主题数据不执行，不抓取架构 URL，项目主题内容需同意后读取。默认 `system` 主题以有界查询探测，支持仅背景色或无应答回退；迟到应答不进入编辑器。`/reload` 只应用有效快照；主题无效保留上个有效版本。`/session` 报告来源及色彩诊断；`NO_COLOR` 禁用生成的 SGR。

提交、流式回复、回放共享 CommonMark 与 GFM 渲染和 Pi 风格边距。表格依 marked 的识别规则，不接受与分隔行列数不一致的表头；窄宽度回退显示源文字。保留显示源以便重排，当前 Markdown 解析上限 64 KiB，超限用已清理的源文本。默认 `softWrap` 打开，提交后的逻辑行由终端换行；流式末尾、编辑器、选择器、页脚和工具行以及表格和超长回退仍硬换行。背景擦除代替填充空格；无颜色或没有可用主题时不填。`softWrap=false` 恢复硬换行，保留背景擦除。不支持高亮、OSC 8、LaTeX 或 Mermaid。普通工具行不包含参数、结果及差异，运行中的状态行被结算状态取代，不重复。

[按键和命令](docs/zh/keyboard.md)说明快捷键、技能调用和补全。选择器替换编辑器区，有边框、查询和有界列表。模型、思考、会话选择器用不区分大小写的子串搜索，最多显示十项；翻页按可见行数。`→` 和 `✓` 标记选中及当前项，会话使用 `›`。只有活动模型行显示 API、上下文和凭据详情。会话行优先显示名称或提示词预览。查询不进入对话或召回。尺寸改变时为新宽度和行数重新生成选择器行。

项目拥有需信任的 `.pi` 资源或 `.agents/skills` 时才询问；用户 `~/.agents/skills` 无需授权。选择器默认选中 `Trust`；可保存当前目录、上级目录的决定，也可仅对本次信任或拒绝。保存于 `<agentDir>/trust.json`，最近的上级决定生效。`defaultProjectTrust` 支持 `ask`、`always`、`never`；显式 `--allow-project`/`--approve` 和 `--deny-project`/`--no-approve` 可覆盖。离线、中断、未保存和存储阻塞各有不同通知；未保存的可见回复不算成功结算。不可信输出经 ANSI/OSC 清理。没有 Kitty 键盘协议，无需特殊终端配置。

### 运行中命令

| 操作 | 终端 | Phi | RPC |
|---|---|---|---|
| 模型与思考切换 | `/model`、`/thinking`，从下一请求生效 | 同，使用对应接口 | 只在空闲时 |
| 查询 | `/session`、`/hotkeys`、`/name` 立即执行 | 不变 | 不变 |
| 未知 `/text` | `Enter` 引导，`Alt+Enter` 后续排队 | 不变 | 不变 |
| `/compact [focus]` | 取消一次，持久结算后总结；未交付的输入恢复到草稿 | `pi.compact.v2` 一样，v1 只在空闲；浏览器按钮不变 | `compact` 同样处理，结算后响应 |
| `/quit` | 先释放终端，再结算退出 | 无退出请求 | 无退出命令；用 `abort` 或 stdin EOF |
| 其他 `/settings` | 界面立即更新。提示词和工具语言从下次运行起生效，其他请求设置从下一次请求起生效 | 无通用设置接口 | 无通用设置接口 |

## 可选性能分析构建

`profile` 构建标签为交互和 RPC 运行启用自动执行跟踪。它只为空闲编辑器添加 `/heap`；运行中该命令返回草稿。默认构建将 `/heap` 视为普通输入。两种构建都不增加 RPC 命令、模型工具或会话条目类型。文件处理和比较方法见[性能分析版本](docs/zh/cli.md#性能分析版本)。

## 平台和不支持的功能

shell 选择依次为 `shellPath`、`PSI_SHELL`，再按平台解析：Unix 用 `SHELL` 或 `sh`，Windows 发现 Git Bash 或在 `PATH` 搜索 `bash.exe`。纯名称用 `PATH`，含分隔符的相对路径使用保存的会话工作目录，不先清理可能含符号链接的段。旧 WSL `System32`/`Sysnative` 启动器从 stdin 读命令。Unix 使用进程组清理；Windows 作业边界和未覆盖的进程见[限制](docs/zh/limitations.md)。

编辑器 `!command` 和 `!!command` 在会话目录运行，保存一个 `bashExecution`，不请求提供商。`!!` 只排除模型上下文，不排除本地 JSONL。折叠和回放保留最后 20 个逻辑行；`Ctrl+O` 展开保留的 50 KiB/2000 行；召回恢复 `! ` 或 `!! `。一个编辑器 shell 可和模型运行重叠，结果在模型边界追加。RPC 用 `bash`、`abort_bash`，最多八项未完成 shell，提供按 ID 关联的已清理更新，并延后追加。退出或取消会取消并等待；接纳被拒时恢复草稿。Linux、WSL2、macOS、Windows 的历史验证范围见英文[平台记录](COMPATIBILITY.md#platform)，不是当前版本的原生验收保证。

不支持 TypeScript 扩展、JS 运行时、MCP Apps、codemode、工具搜索、公共 SDK、RPC 服务器、Pi JSON 事件模式、打印、全屏、小部件、Pi TUI API、会话树导航、HTML 导出、分享、故障上传、托管服务、更新检查、自动更新、目录刷新、遥测、浏览器自动化、云凭据发现、未注册提供商、缓存预热、后台作业、虚拟模型、路由、分类模型、媒体生成、剪贴板、图像粘贴、外部编辑器、提示词模板、沙箱、逐工具审批、权限策略语言、自动 Git 操作或 Pi 视觉复刻。已排除功能过去产生的结果仍只是历史，不加载、不重跑。测试证据和开发夹具要求仅见[英文版](COMPATIBILITY.md#fixture-and-source-rules)。
