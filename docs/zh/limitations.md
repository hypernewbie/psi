# 限制

[English](../limitations.md)

## 产品边界

psi 是内联终端智能体，不是 Pi 的视觉复刻。没有全屏模式、小部件、面板、会话树界面或 Pi TUI API。没有扩展运行时、codemode、工具搜索、公共 SDK 或 Pi JSON 事件模式。可选的交互式研究助手通过 `/agents on` 接纳一项任务，或通过 `/agents on parallel` 最多接纳八项。任务不能使用 shell、写入工具、网页、MCP、技能、图像读取或再次委派，也没有持久历史或自动恢复。公共 RPC 不提供研究助手控制；`--mode worker` 是内部传输，不是公共 API。不支持打印模式、HTML 导出、分享、故障上传、托管服务、遥测或自动更新。

MCP 客户端仅支持 stdio 和 Streamable HTTP 上的工具。拒绝旧版 SSE；不运行 MCP Apps、JavaScript、codemode、`tool_search`、提示词、资源、订阅、采样、用户询问、根或任务，也不转发提供商令牌。工具结果可带内嵌资源，但 psi 不抓取其 URI。用户 HTTP 服务器的 OAuth 范围见 [MCP 服务器](mcp.md)。

[提供商](providers.md)列出可用的提供商和协议；不受支持的配对及兼容性功能不可用。没有云凭据发现、路由、虚拟模型、自动刷新目录、后台提供商作业、缓存预热、分类模型或媒体生成。未包括 Google Vertex 和 OAuth、Kimi For Coding OAuth、OpenCode Zen、MiniMax 中国和 Z.AI 中国端点。尚未完成真实提供商验收。没有剪贴板、图像粘贴、外部编辑器、提示词模板或浏览器自动化。`read` 可以读取受支持的图像文件。`read_many` 将多个文件读取为一个限长文本块，对图像只返回摘要，不含图像数据。

工具使用当前系统用户权限。项目信任和工作区路径不提供沙箱。没有逐工具审批、权限策略语言或自动 Git 操作。shell 工具和交互式 `!command` 有意继承 psi 的环境和权限；回归测试的 shell 则使用隔离环境。

编辑器最多同时接纳一个运行中的 shell，运行和待结算结果合计最多八项。模型运行中完成的 shell 只在模型边界追加。终端预览是有界的纯文本行，不照搬 Pi 的边框。`!!command` 只限制提供商上下文，不是秘密存储；本地 JSONL 仍含命令和输出。RPC 流出的更新经过清理；本地捕获可能保留原始字节，不会自动展示。

Unix 上使用继承的 `SHELL`，再查找 `sh`，而不是像 Pi 优先 Bash。`PSI_SHELL` 是 psi 专用覆盖。Windows 上发现 Git Bash，为每次受管理的启动建立关闭即终止的 Job Object。关闭作业、取消、超时、输出结算或 psi 退出都会停止剩余作业成员。外层作业必须允许嵌套；启动被拒绝或触及作业限制时，命令失败，不回退到无管理启动。作业外的进程（包括由外部代理或 Linux 侧 WSL 启动的进程）不受此管理。旧版 WSL `System32`/`Sysnative` 启动器从 stdin 取命令而不用 `-c`。慢速文件系统（包括网络共享）可延迟查找或创建进程；取消和超时无法打断这些调用。

## Phi 集成

内置 Phi 桥接用本地 Unix 套接字发布生命周期、状态和功能请求。记录搜索向 Phi 返回有限的可见文本摘录，不传输输出流。`--mode rpc` 是独立的单会话无界面 JSONL 接口。Windows 没有命名管道拨号器，继续使用普通窗格。Phi 启动时注入端点和令牌；psi 在任何工具运行前清除它们。

## 工具执行

与 Pi 默认行为一样，同一条助手响应的工具调用并行执行。`read` 可以与 `write`、`edit`、`bash` 或 `powershell` 重叠。如果后一调用依赖前一结果，模型必须分轮执行。`write` 和 `edit` 共用按文件划分的队列，按登记顺序执行。同一文件的修改串行，不同文件可重叠。缺失路径按解析后的绝对路径索引，与 Pi 一致。`read`、`bash` 和 `powershell` 不进入该队列。结果按助手调用顺序结算，结算完成前不开始下一模型请求。

两点有意不同于 Pi：

1. 内部调用（`loop_next`、`loop_pause`、`loop_done`、`loop_approve`、`read_session`、`syncboard` 及网页工具）彼此按调用顺序串行。列表控制在整个批次的结果均已结算后生效。同批其他不相关的内置调用仍并行；一个网页调用内部仍可并行抓取最多三个页面。
2. 终端成功行只在对应结果持久保存后提交。Pi 在工作线程完成时发出工具完成事件，此时结果可能还未进入上下文。

取消后不接纳新调用，等待所有已开始的工作线程，为没有开始的调用记录 `not_started`，不会将已开始的调用记成未开始。存储失败停止批次但不回滚已完成的修改；未保存的结果不进入后续请求。

历史测试记录：Linux 主机上，一批 200 个读取调用（每文件 4 KiB）在 31 ms 内结算，累计分配约 10.9 MiB。Linux、macOS、Windows 的 amd64 和 arm64 六种交叉构建通过。这三种系统均运行过原生测试；上述批次性能数据仅适用于记录中的 Linux 环境。

## 身份验证

Anthropic、MiniMax、OpenCode Go、DeepSeek、Z.AI、Xiaomi MiMo、Moonshot AI、Kimi For Coding、Qwen Token Plan、OpenRouter、xAI、Groq、Mistral 和 Google 使用各自的 API 密钥，来自 `auth.json`、`models.json` 或准确的提供商环境变量。Codex 使用 `/login openai-codex` 创建的单独 ChatGPT OAuth 凭据。刷新使用 Pi 兼容目录锁，保留无关字段和权限位，通过原子替换持久化。

`models.json` 声明的提供商从 `auth.json` 或它自己的 `apiKey` 读取密钥，没有专用环境变量。不受支持的已保存凭据会阻止选择。使用 `openai-completions`、`openai-responses` 或 `anthropic-messages` 的自定义提供商可省略密钥；仅当 `models.json` 将模型或提供商的 `baseUrl` 显式设为非默认端点时，内置 `openai` 和 `anthropic` 才可省略。省略时不生成 `Authorization` 或 `x-api-key`；显式 `headers` 仍生效，`authHeader: true` 仍要求密钥。空白、无效或不支持的凭据会阻止选择，不同于 Pi 文档为本地端点使用占位密钥的写法。Google Generative AI、Mistral Conversations 和 Codex 仍需凭据。

`/login` 支持 OpenAI ChatGPT 登录、OpenAI Codex 的浏览器和设备代码登录、以及 16 个内置 API 密钥提供商。不支持 Anthropic API 密钥登录。API 密钥直接保存，不请求提供商。`/logout` 移除选定的已保存密钥或 OAuth 凭据。OAuth 尝试一次有界撤销；请求失败本身不阻止本地删除。密钥只在本地移除，不会向提供商撤销。不移除环境变量或 `models.json` 凭据。见[提供商](providers.md)。

不支持 Anthropic OAuth，不执行 `!command` 凭据。Codex 登录是内置功能，但设备代码是否可用取决于账户。OpenAI 可能拒绝系统分配端口的重定向；可行时使用 1455、1457 或设备代码。psi 不用计费的 OpenAI API 密钥替代 Codex OAuth。已有部分流式输出的请求不会隐式重放。

`psi usage --provider zai` 只能查询指定的提供商，不查找其他账户。提供商可能省略可选字段，也可能拒绝本地凭据。

## 文档主题

`psi --docs` 提供 `index`、`quickstart`、`usage`、`cli`、`config`、`web`、`mcp`、`providers`、`sessions`、`compaction`、`skills`、`security`、`env`、`how-psi-works`、`keyboard`、`limitations`、`recovery` 和 `bridge`。没有对应功能的 Pi 主题不提供。`docs/` 中其他 Markdown 文件是内部记录，不由 `--docs` 提供。

## 当前实现限制

会话采用 Pi JSONL v3，应用不另设单条记录或全文件大小上限。实时存储索引偏移量和少量元数据，不载入整个文件。按需解码选定上下文，逐条读取历史。崩溃遗留中间断裂记录时，可显示其余历史并从已恢复的缺口之后继续。记录中的本地性能测试里，512 MiB 的已压缩会话在 3 秒和 160 MiB RSS 上限内。活动上下文本身较大时，仍需为解码内容分配内存。

显式清零减少应用自有缓冲区内残留的秘密副本，不表示完整擦除进程内存。Go 运行时、标准库、提供商凭据字符串、HTTP 状态、终端掩码渲染等仍可能保留数据。内存未锁定，不能防有权检查进程的本地恶意程序。

写入 `auth.json` 时，在逻辑路径锁下替换解析出的常规文件，保留符号链接。`/logout` 若遇不同的解析目标租约，还会持有该租约，直到完成读取、撤销请求和写入。两次获取共用五秒预算；撤销请求另有十秒上限。准备和替换前各检查链接及目标身份；发现变化时拒绝。最后检查后重定向仍是文件系统竞争，不保证事务性。可任意时刻替换路径的恶意进程不在此边界内。

召回最多存 200 条提示词，文本上限 4 MiB。持久继续时解析符号链接，使用一个规范化写入锁路径。硬链接会话可只读查看；持久继续须使用单独副本。Pi JSONL v3 保留提供商、API、模型身份及受支持的不透明签名。会话可记录分支、上下文编辑、压缩、带签名推理、图像和仅作状态的 `psi.input` 来源。

编辑器用 `uniseg` 切分和度量字素簇，并单独修正键帽序列宽度。按词移动将相邻 CJK 表意文字成组，不使用 Pi 的 ICU 字典切词。表情和符号不作为字母。会话解码严格匹配字段名，包括嵌套的用量字段。提示词和括号粘贴上限为 256 KiB UTF-8。

终端同尺寸的普通更新使用差分写入，每次写入最多 64 KiB。流式输出按帧合并，到语义边界时刷新。保留整个已显示对话的显示源；宽度或高度改变时，用 Pi 的 `CSI 2J`、回到原位、`CSI 3J` 序列重建主屏。仅收到同尺寸通知不会改动屏幕或原生滚动记录，也不取消因主题或推理显示切换而等待的重建。重建可清除早期 shell 滚动记录，改变选区或滚动位置。当前 Markdown 解析仍有界，显示记录与模型上下文分别保留。

已提交的助手正文、标题、列表、引用、原始块及代码按完整逻辑行输出，由终端换行。复制完结的段落不含 psi 插入的换行；仍在流式输出的末尾则硬换行。带背景的行使用背景色擦除，不以空格填充；不支持 BCE 的终端只给可见文字加背景。双格字素放不进最后一列时可留一格未染色。表格和超限源码回退在任意宽度都硬换行。BCE 不控制终端如何复制空格；拖选或矩形选择仍可能包含末尾空格，取决于终端和选择模式。记录边距及 Markdown 缩进仍是实际空格。

Markdown 对 CommonMark、GFM 表格、任务列表、严格删除线、裸 URL 自动链接和反斜杠转义遵循 Pi 基于 marked 的输出。不支持 Pi 的 LaTeX、Mermaid、终端图像或 OSC 8 链接，也不复现 `~~a ~~ and ~~b~~` 中留下孤立 `~~` 的分词行为。psi 保留自己的左边距；代码、引用和表格比 Pi 默认 `outputPad` 右移一格。Pi 保留列表惰性续行的源缩进，psi 不保留。psi 表格不超过终端宽度；Pi 在恰好填满行且有空列时可能溢出一格。

Linux、WSL2 和 SSH 会话仍需完整的平台矩阵验证。历史查看隐藏推理、工具参数和结果、差异及图像载荷。工具结果依显式标记和取消元数据判定，不从输出猜测。中断调用在保存的记录中仍未结算；API 回放加入 Pi 的合成错误，不保存或重跑。

智能体核对权威最终文本，保留可见的中断文本。拒绝互相矛盾的最终结果，不执行其工具。取消时记录已知未开始的调用，不执行。存储失败会拦截后续写入，直到操作员打开另一个已检查的会话或创建新会话。

运行中 `Enter` 提交引导，`Alt+Enter` 排到运行结束。`steeringMode` 和 `followUpMode` 支持默认 `one-at-a-time`（每轮一条）和 `all`；请编辑 `settings.json`，`/settings` 不列这两项。`/ac`、`/autocompact`、`/fast`、`/compact`、`/minicompact`、`/dequeue`、`/reload`、`/loop-stop` 和 `/skill:<name>` 有运行中处理。`/model`、`/thinking` 和 `/settings` 也能在运行中使用，请求设置从下一请求生效。`/session`、`/hotkeys` 和 `/name` 立即执行，不取消运行。`/quit` 先释放终端，再结算退出。单独的 `quit` 和 `exit` 在主编辑器先要求确认，再走忙碌时的 `/quit` 路径；`quit now` 等仍是提示词。选择器、秘密输入、桥接和 RPC 不受影响。未知斜杠文本按普通提示词排队；无运行中处理的已识别命令和单个 `/` 返回草稿。提示词引用未知、不可读或超限的技能时，psi 发出警告并跳过该技能，仍发送原始提示词和可用技能的快照。

Phi 也能在运行中切换模型或思考级别。桥接重载仍要求空闲；`pi.compact.v2` 可以压缩活跃运行或有排队输入的会话，v1 只允许空闲时压缩。RPC 模型和思考切换仍要求空闲；RPC `compact` 可中断活跃运行。

上下文超限只允许在出现可见部分输出之前压缩并重试一次。自动重试省略每条失败响应的模型上下文。重载后显示 `[session] Context edited (model context updated, transcript preserved).`；Pi 显示原失败响应和错误，不加标记。取消重试时 Pi 显示 `Aborted after N retry attempt(s)`，psi 显示 `Retry failed after n attempts: Retry cancelled`。Phi 只显示忙碌，没有重试指示。

运行期间，`/reload` 等待取消和会话写入完成后才重新加载资源。中断的提示词最多作为新一轮重试一次。中断的 `/bump` 或已收到排队输入的轮次从历史继续，不新增用户记录。若 `/reload` 在保存检查点后、继续运行前中断任务，psi 不重试该轮，即使已禁用工具结果替换。此操作不会撤销工具的影响。再次取消会阻止重启。写入失败会阻止重新加载和重试。无法中断运行中的 shell 命令或尚未开始的压缩。

单份草稿上限为 256 KiB。未交付且放不下的完整消息按顺序保留在内存中，可多次使用 `/dequeue` 取回。psi 不自动发送这些消息，切换会话或退出时丢弃。

`anthropic-messages` 的普通对话可包含[提示词缓存标记](providers.md#提示词缓存标记)。压缩总结不带显式标记，但仍使用系统消息数组。端点可能拒绝数组或标记，也可能忽略标记。psi 不会移除标记后重试。缓存命中和输入费用取决于端点，不保证节省费用。

Anthropic 思考预算使用 psi 自己的级别表。`minimal` 和 `low` 与 Pi 相同，`medium` 和 `high` 为 Pi 的一半，另设 `xhigh` 及 `max`；Pi 将后两级限到 `high`。目录中使用预算的每个模型都为最高一级留出空间。
