# 按键和命令

[English](../keyboard.md)

固定按键表。不使用 Kitty 键盘协议或检测 `Shift+Enter`；跨平台换行键为 `Ctrl+J`。

- `Enter` 提交。括号粘贴中的换行按原样插入，不提交。空闲时，空白 `Enter` 重试未完成的轮次（失败、中断或崩溃后恢复）；其他情况下静默忽略空提交。
- 主编辑器中单独输入 `quit` 或 `exit` 会提示确认。匹配忽略两端空白和大小写，但必须是完整单词。`quit now`、`exit!` 和一般句子仍是提示词。第一次只显示一行提示，不发给提供商，不打断运行，也不排队。再次提交任一个关键词即可确认，行为与 `/quit` 相同：空闲时退出；忙碌时先释放终端，再取消运行并等待结算。提交其他内容（包括空 `Enter`）会清除提示并按常规处理。没有超时。如果屏幕宽度不足以显示完整提示，则不进入确认状态；请调整终端大小，或用 `/quit`。选择器、秘密输入、桥接和 RPC 不使用此规则。
- `/b` 和 `/bump` 不添加用户消息，直接用当前上下文请求另一条回复。既能用于未完成轮次，也能跟在已完成或因输出限制结束的回答后。采用当前模型、思考级别、工具、系统提示词及压缩策略。`/b anything` 和 `/bump anything` 是普通提示词。
- `Ctrl+J` 换行。`Left/Right` 按字素簇移动（`uniseg`）。`Up/Down` 优先操作活动的补全或选择器，否则按草稿的可视行移动。
- `Ctrl+P` 循环选择下一个可用模型；当前模型不再可用时选择首个可用模型。
- `Home/End` 和 `Ctrl+A`/`Ctrl+E` 跳到逻辑行首尾；`Ctrl+Home`/`Ctrl+End` 跳到文档首尾。
- `Backspace/Delete` 删除一个字素簇；`Ctrl+W` 删除前一个词；`Ctrl+U`/`Ctrl+K` 删除到行首或行尾。
- `/command`、`/skill:name` 及现有 `/ac`、`/autocompact` 参数的补全显示于编辑器末端，默认最多五行；`autocompleteMaxVisible` 可设为 3 至 20。用 Pi 的 `→` 标出选中项。完整标记匹配仍是候选；高亮项仍符合条件时保持选中。`Up/Down` 选择，`Tab` 应用，`Enter` 应用并提交，`Esc` 关闭。
- 搜索选择器像 Pi 的 `showSelector` 一样替换编辑器区域。选择器有自己的边框、`> ` 查询行和限长列表。查询以不区分大小写的子串匹配。`Up/Down` 选择，`PageUp/PageDown` 按可见列表行数（最多十行）翻页，`Enter` 应用，`Esc` 或 `Ctrl+C` 取消并恢复原草稿。补全及选择器搜索不扫描文件、不请求提供商，查询不作为对话消息。
- `Ctrl+L` 打开模型选择器；`Shift+Tab` 循环切换选定模型支持的思考级别。
- 在 `/thinking` 中，`Ctrl+S` 将高亮级别保存为全局 `defaultThinkingLevel`，`Enter` 只改变当前会话。`/settings` 内按模型设置级别的选择器不使用 `Ctrl+S`。
- `Ctrl+T` 显示或隐藏推理块。运行期间也可切换并重绘记录。结果保存到代理 `settings.json` 的 `hideThinkingBlock`。
- `Ctrl+O` 展开或折叠 shell 输出、技能块和 `web_search`、`fetch_content`、`get_search_content` 卡片。运行期间也可切换。只改变记录显示，不提交、不请求提供商，不改变草稿或光标。状态不保存，重启后折叠。
- `Ctrl+C` 取消选择器或当前运行。空闲时先清除草稿，只有草稿已空时才退出。`Ctrl+D` 在草稿非空时删除光标处字素，空时退出。
- `!command` 在会话工作目录运行本地 shell；`!!command` 还使保存的命令和输出不进入模型上下文。用 `Enter` 提交，支持多行。只有前缀时仍是普通文本。实时显示输出；折叠和回放保留最后 20 个逻辑行，`Ctrl+O` 展开保留的末尾。`Esc` 或 `Ctrl+C` 取消运行中的 shell。
- `/context` 在宽度足够时显示表格；窄终端将各类别的词元数和占比堆叠在名称下。零词元类别仅在有有用记录时显示（如短提示词、工具架构成本不全、只有图像的工具结果）。极小的非零占比显示为 `<0.1%`。已知窗口且启用自动压缩时，显示预留量、阈值和剩余空间。`Up/Down` 选择，`Enter` 或 `Right` 打开类别、组或条目，`Left` 或 `Backspace` 返回上一级并恢复选中项，`PageUp/PageDown` 滚动，`Esc`、`Ctrl+C` 或 `Ctrl+D` 只关闭面板。根节点返回和叶节点打开不产生操作；空工具组不可选。路径提示和操作提示按宽度缩短；标签先清理再加样式；`NO_COLOR` 关闭颜色。活动路径无法读取时显示本地通知。
- 一个运行中的 shell 可与一次普通模型运行重叠。shell 尚未结算时拒绝第二个 shell、桥接输入、显式压缩、模型或设置变更、`Ctrl+P`、`Ctrl+L`、`Shift+Tab`、`/b` 和 `/bump`。`/quit`、`/session`、`/hotkeys`、`/context`、普通提示词、原生技能及 `Ctrl+T` 等显示切换仍可用。
- Unix 上 `Ctrl+Z` 先结算取消操作、恢复终端模式，再挂起。`SIGCONT` 恢复草稿，不回放记录。
- 括号粘贴作为一次有界的原样编辑（256 KiB），CRLF 转为 LF，不触发提交、取消或执行。超限时拒绝整个编辑。草稿的 UTF-8 上限为 256 KiB，不会拆分字素簇。
- Codex 登录面板中，`Esc` 取消，`Ctrl+D` 取消并退出。浏览器模式下 `Enter` 提交可选的已遮蔽重定向 URL 或代码。设备代码模式下 `Enter` 打开验证页。
- 秘密输入遮蔽密钥，密钥不进入提示词召回。`Enter` 保存，`Esc` 或 `Ctrl+C` 取消。粘贴不得含换行，最多 256 KiB。`Ctrl+J` 不提交。

## 命令

补全和可搜索选择器位于编辑器中，不使用全屏。

- `/settings`：修改支持的即时设置，包括运行期间。显示立即更新，请求设置从下一请求开始生效。保存值合并到用户 `settings.json`。
- `/trust`：为以后会话保存项目信任决定，重启后生效。
- `/login [provider]`：选提供商。OpenAI 打开 ChatGPT 登录；OpenAI Codex 提供浏览器或设备代码登录；其他受支持提供商打开遮蔽密钥的输入。psi 不支持 Anthropic API 密钥登录。
- `/logout`：移除选定的内置提供商所保存的 API 密钥或 OAuth 凭据。OAuth 尝试一次撤销请求，即使失败仍移除本地记录；不修改环境变量或 `models.json`。
- `/model [provider/model]`：打开模型选择器或直接设置模型。
- `/thinking [level]`：打开受支持级别的选择器或直接设置级别；`Ctrl+S` 将高亮级别保存为全局默认值。
- `/name [name]`：显示或设置会话名称。
- `/session`：显示会话信息和统计值。
- `/usage [provider]`：显示直连 Z.AI 或 DeepSeek 账户用量，详情下方列出账户。`Up/Down` 高亮，`Enter` 加载该账户，`Page Up/Page Down` 滚动详情，`Esc` 关闭。
- `/context`：只读本地快照，显示窗口占用。`Up/Down` 选择，`Enter` 或 `Right` 打开，`Left` 或 `Backspace` 返回，`PageUp/PageDown` 滚动，`Esc`、`Ctrl+C` 或 `Ctrl+D` 关闭。不接受参数；`/context all` 仍是普通提示词。关闭再打开可刷新。
- `/hotkeys`：显示快捷键。
- `/clone`：复制截至当前位置的会话。
- `/new`：开始新会话，保留滚动记录，重置召回。
- `/compact [focus]`：取消当前运行一次，等待持久结算，再生成可取消的压缩总结。空闲时使用同一操作。
- `/minicompact [focus]`：用同一操作压缩一半上下文，逐字保留最新的一半。
- `/dequeue`：每次将一条或多条完整的排队消息恢复到编辑器。
- `/b` 或 `/bump`：不加提示词直接请求回复。仅在空闲且没有选择器、运行或压缩时可用。显式命令跳过未完成轮次的限制，但仍检查存储、身份验证和继续条件。空 `Enter` 只重试未完成轮次。shell 执行期间被拒绝的显式命令回到草稿。其他拒绝不显示通知；已经开始的运行仍照常报告失败、取消、部分输出和未保存输出。
- `/resume`：搜索工作区会话；选择当前会话不产生操作。
- `/reload`：先中断当前任务，再重新加载主题、显示设置、提示词来源、技能、队列模式和本地目录，不切换当前模型；后台重读 MCP 配置。
- `/mcp [status|add|remove|enable|disable|reconnect]`：打开服务器列表和项目开关面板；`/mcp status` 打印文字状态；其他形式执行指定管理操作。
- `/mcp login <name>` 和 `/mcp logout <name>`：管理用户 HTTP 服务器的 OAuth 授权。
- `/quit`：先释放终端，再结算和退出。
- `/ac`、`/autocompact`、`/loop` 和 `/loop-stop`：内置的自适应压缩和循环功能。
- `/fast [on|off|status]`：切换会话的 OpenAI 快速模式（psi 专用命令）。OpenAI Responses 和 Codex 请求使用快速层级，词元价格约为两倍。从下一请求起生效，运行中也可切换；当前 GPT 模型应用该模式时，其名称按 `gpt-6.3-astra fast` 的形式显示。
- `/skill:name [args]`：调用技能，保留可复现的输入（`psi.input`）。记录区显示 `[skill] name (ctrl+o to expand)`，参数单列为用户行。`Ctrl+O` 展开或折叠正文。未知、不可读或超限技能直接拒绝，不作为文本发送。

`/help`、`/version` 和 `/history` 不是斜杠命令。用 `./psi --help` 和 `./psi --version` 查看命令行信息。与 Pi 一样，未知的斜杠命令作为普通提示词发送。`/skill:` 是例外；未知技能一律拒绝。

运行期间编辑器保持可用。`Enter` 将引导排到下一轮边界，`Alt+Enter` 将后续消息排到运行结束后。技能调用排入展开块并保留来源；暗色的 `Steering: …` 和 `Follow-up: …` 行显示待处理文本，`↳ /dequeue to edit all queued messages` 提示取回方式。压缩期间，文本和技能按各自队列中的顺序等待压缩结束。总结只使用已保存的历史。`/dequeue` 可一起取回。各队列按各自模式逐条交付。`Esc` 或 `Ctrl+C` 取消并恢复未交付文本；技能恢复为 `/skill:name args`，不恢复正文。

**运行中重新加载：** `/reload` 取消当前任务，等待中断前的输出保存完毕，再重新加载资源。若提示词被中断，psi 将原输入作为新一轮重试一次。若已交付引导或后续消息，则从已保存的历史继续。不会重试已完成的回复。重试可能重复工具操作，不能撤销已有影响。Phi 桥接仍要求窗格空闲。详见[压缩期间重新加载](compaction.md#压缩期间重新加载)。

**取回排队消息：** 一份草稿最多容纳 256 KiB 的 UTF-8 文本。放不下的消息按顺序完整保留。请腾出空间后再次运行 `/dequeue`。psi 不会自动发送这些消息。切换会话或退出时，未取回的消息会丢失。

`/ac`、`/autocompact`、`/compact`、`/minicompact`、`/dequeue`、`/reload`、`/loop-stop` 和 `/skill:` 在运行时有专门处理。`/model`、`/thinking` 和 `/settings` 仍可使用；请求设置从下一请求生效。`/session`、`/hotkeys`、`/name`、`/usage` 和 `/context` 不取消运行。用量或上下文面板打开时，`Esc` 只关面板。`/quit` 先释放终端，再在后台结算后退出。未知斜杠文本遵循普通输入的排队规则；不能在运行时执行的已识别命令或单个 `/` 返回草稿。运行中的 `/b` 和 `/bump` 被丢弃，不排队、不作引导、不还给草稿；请等运行结算后再用。

暂时性错误会先触发倒计时重试；`Esc` 取消后该轮报告 `Retry cancelled`。见[恢复](recovery.md)。再次请求保留可见部分输出和已保存回答。持久化的失败记录保持隐藏，不进入正常继续请求。压缩仍可总结可见进度。崩溃可能掩盖工具已执行的事实；再次请求会在上下文中补入合成的缺失工具结果，不重复旧批次。提供商可能再次计费。
