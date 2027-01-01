# 快速入门（与二进制行为一致）

[English](../quickstart.md)

使用 Go 1.27 或更高版本安装。不需要 Node、npm 或 Pi 软件包。最新发行版包含 `cmd/psi` 后，运行：

```sh
go install github.com/hypernewbie/psi/cmd/psi@latest
psi --help
```

若要安装命令仍位于模块根目录的旧版，请指定其版本，例如 `go install github.com/hypernewbie/psi@v0.6.3`。

安装目录必须在 `PATH` 中。运行 `go env GOBIN` 查找该目录。如果没有输出，使用 `go env GOPATH` 输出的第一个目录下的 `bin`。

也可以从仓库检出目录构建：

```sh
go build -o psi ./cmd/psi
./psi --help
./psi --version
./psi
```

在 Windows 上，按以下方式构建和运行：

```sh
go build -o psi.exe ./cmd/psi
.\psi.exe --help
```

如果安装了二进制文件，请将下方示例中的 `./psi` 替换为 `psi`。

## 添加凭据

要使用 ChatGPT 订阅，请启动 psi，输入 `/login`，然后选择 **OpenAI**。在浏览器中完成登录。不需要 API 密钥或 Pi。

要使用 OpenAI Codex 订阅，请输入 `/login openai-codex`，然后选择浏览器登录（**Browser login**）或设备代码登录（**Device code login**）。浏览器登录打开本地回调端口 1455；如果被占用，尝试 1457，再尝试由操作系统分配的端口。如果回调无法返回，请将重定向 URL 或代码粘贴到掩码登录输入框。

无需 Pi 即可设置 API 密钥：

1. 启动 `./psi`。
2. 输入 `/login` 并选择提供商，或直接输入 `/login deepseek`。
3. 在掩码输入框中输入密钥。
4. 按 `Enter` 保存，或按 `Escape` 取消。

psi 将与 Pi 兼容的 API 密钥条目保存到 `<agentDir>/auth.json`。登录不会向提供商验证密钥。如果会话处于离线状态且提供商有默认模型，psi 选择该模型并保存默认设置。

登录支持 16 个内置 API 密钥提供商，不包括 Anthropic。对于 Anthropic，请设置 `ANTHROPIC_API_KEY`，或在 `auth.json` 或 `models.json` 中配置 API 密钥。OpenAI Codex 使用自己的 OAuth 登录，不使用 API 密钥。登录支持的提供商和凭据优先级见[提供商](../providers.md)。

API 密钥提供商也接受各自的环境变量。示例：

```sh
export ANTHROPIC_API_KEY="..."
./psi
```

使用 `/logout` 删除已保存的内置提供商 API 密钥或 OAuth 凭据。OAuth 退出登录会尝试发送一次 OpenAI 撤销请求。如果失败，本地删除仍会继续，状态提示远程撤销未经确认。这不会删除环境变量或 `models.json` 中的凭据。如果 Pi 使用同一份 `auth.json`，它在下次成功读取时会看到删除结果。

使用 `/model` 选择提供商和模型。选择面板不显示凭据无效的模型，也不显示需要密钥但缺少密钥的模型。在 `models.json` 中声明的提供商使用 `auth.json` 或自身 `apiKey` 中的密钥，除非使用支持免密钥的协议。使用 `openai-completions`、`openai-responses` 和 `anthropic-messages` 的自定义提供商可以省略密钥。仅当显式覆盖 `baseUrl` 为非默认地址时，内置的 `openai` 和 `anthropic` 才能省略密钥。`--provider` 和 `--model` 接受 `/model` 中显示的确切 ID。

模型列表来自内置的公开快照和 Pi 的本地缓存。Psi 不从网络抓取模型目录。OpenCode Go 按模型选择 API 和端点。

启动时可以选择主题，例如 `./psi --use-theme dark` 或 `./psi --theme /path/to/theme.json`。在 `~/.pi/agent/settings.json` 中设置 `theme` 和可选的 `themes` 路径。使用 `/reload` 应用受支持的显示和主题更改。只有授权项目资源后才加载项目主题。设置和资源规则见[配置](../config.md)。

继续会话（每种方式都在下一条提示词之前显示当前视图的历史）：

```sh
./psi --continue
./psi --resume
./psi --session ~/.pi/agent/sessions/<dir>/<file>.jsonl
./psi --no-session
```

内联命令：`/login /logout /model /thinking /name /session /usage /context /hotkeys /clone /new /compact /minicompact /dequeue /resume /reload /quit /ac /autocompact /fast /loop /loop-stop /skill:name`。

`/context` 打开本地只读快照，说明上下文窗口的用量。按 `Up` 和 `Down` 选择，按 `Enter` 或方向键 `Right` 打开，按 `Left` 或 `Backspace` 返回，PageUp 和 PageDown 滚动，Esc 关闭面板。`/context all` 仍作为普通提示词处理。

`/name [name]` 设置或显示会话名称。`/clone` 将当前分支复制到新的会话文件。

`/resume` 打开可搜索的工作区会话选择面板。方向键或 PageUp 和 PageDown 移动，Enter 选择，Escape 取消。

`/help`、`/version` 和 `/history` 不是命令。使用 `./psi --help` 和 `./psi --version` 查看命令行信息。与 Pi 一样，未知的斜杠命令会作为普通提示词发送。

在编辑器中仅提交 `quit` 或 `exit` 会要求确认。再次提交其中任一命令即可退出。提交其他内容会取消确认。`/quit` 立即退出。

`/ac status` 显示自适应压缩状态。如果总结失败导致暂停，状态会先显示暂停。`/ac threshold`、`/ac end-turn` 和 `/ac end-turn-delay` 修改会话内的策略。默认情况下，`/ac` 的目标是上下文容量的 50% 或 230K token，取较低者，并计入增长预测。运行完成十分钟后，以 max(200K, 40%) 为条件检查。`/autocompact` 是别名。`/ac compact` 取消正在运行的任务，等待该任务完全结束，然后压缩。如果任务未完成，只恢复一次。空闲但未完成的会话也可以恢复。已完成的分支末尾不会重新启动；总结失败或取消时不会恢复。

### 列表循环

在空闲的编辑器中输入：

```text
/loop [正确性, "超时, 重试", 测试] 检查当前改动中的{}问题。
```

在 `/loop` 和右方括号后各留一个空格。用英文逗号分隔各项，不能留空或以逗号结尾。包含逗号或方括号的项要用英文双引号括起。引号内的反斜杠转义下一个字符，引号外的反斜杠按原样保留。psi 按顺序保留重复项，去掉未加引号的项和提示词两端的空白，保留引号内的空格和提示词中的换行。

提示词必须包含 `{}`。psi 将每个 `{}` 替换为当前项。替换后的每项任务不能超过 256 KiB。模型能看到此前的会话记录，但不会提前收到后续任务。只有单独成功调用 `loop_next` 才会进入下一项，psi 不再额外执行一轮检查。

模型成功回复但未调用工具时，仍停留在当前项。前九次，psi 会发送提醒，除非有排队的后续消息代替提醒。第十次后列表停止，当前项仍未完成。工具调用、重试和压缩总结不计入次数。达到上限后不能恢复，需用 `/loop` 重新启动剩余任务。

模型单独调用 `loop_pause` 请求澄清时，psi 会显示原因。控制调用无效或与其他调用混用也会暂停列表。在编辑器空闲时提交非空普通回复可继续当前项，回复计数不清零。直接按 `Enter`、使用 `/bump` 或排队输入都不能恢复列表。

`/loop-stop` 可停止正在运行或已暂停的列表。当前回复或总结可以完成，但 psi 不会重试当前项或启动下一项。若还要中止当前轮次，请按 `Ctrl+X`。

### 其他循环模式

`/loop goal <description>` 重复执行，直到确认模型声称的完成结果。`/loop <N> <task>` 恰好运行 N 次。`/loop forever <task>` 一直重复，直到手动停止。目标循环在模型结束一轮对话时结束当次迭代。定次循环也允许模型使用 `loop_next` 结束当次迭代但不结束对话轮次。`loop_next` 后紧接着结束对话轮次不会重复计数。`/loop-stop` 结束当前循环。Ctrl+X 停止循环并取消其当前轮次。

### 其他控制

`/fast` 切换本会话的 OpenAI 快速模式。OpenAI Responses 和 Codex 的 GPT 模型会请求快速服务级别，包括压缩总结。快速级别响应更快，token 单价约为平常的两倍。在下一个请求生效。当前模型支持时，模型名称显示为 `gpt-6.3-astra fast` 等形式。Pi 没有快速模式命令。

初始提示词在交互界面中运行。运行 `./psi "Review this change"` 开始任务。运行结束后，Psi 返回编辑器。

常用的 Pi 别名有 `-h`、`-v`、`-c`、`-r`、`-t`、`-nt`、`-nbt`、`-a` 和 `-na`。选项可以位于初始提示词之前或之后。

`--list-models [search]` 从内置目录、`models.json` 和 Pi 的本地缓存列出模型，不使用网络。`--system-prompt` 和可重复的 `--append-system-prompt` 接受文本或文件路径。

Psi 不支持以下 Pi 选项：

- `--print/-p`、Pi 的 JSON 事件模式和全屏模式。
- `@file`、`--api-key`、`--models`、`--fork` 和 `--export`。
- 扩展和提示词模板。

MCP 服务器使用 `<agentDir>/mcp.json` 和受信任的 `.pi/mcp.json`。见 [MCP 服务器](../mcp.md)。`--no-mcp` 在本次运行中禁用客户端。

按键：`Enter` 提交，`Ctrl+J` 换行，`Up/Down` 在可见行之间移动（或选择补全项和面板条目），`Ctrl+P` 循环切换模型，斜杠补全显示五行，`Ctrl+L` 打开模型选择面板，`Shift+Tab` 循环切换思考级别，`Ctrl+S` 在 `/thinking` 中保存高亮级别，`Ctrl+T` 显示或隐藏推理。`Ctrl+C` 取消选择面板或运行（空闲时清空编辑器，编辑器为空时退出），`Ctrl+D` 删除或退出，粘贴按原样输入。`Escape` 关闭补全或取消选择面板。

使用 `Ctrl+C` 取消运行后可以继续输入。Psi 停止提供商、工具或压缩操作，等待清理完成，并如实保留记录。持久化完成后显示下一个提示符。

同一条回复的工具调用并发执行，结果按调用顺序确定。同一文件的写入和编辑依次执行，互不相关的调用可以重叠。[限制](../limitations.md)说明了执行模型和与 Pi 的区别。

恢复：跳过历史中间因中断而无法读取的记录，从断点之后继续。末尾截断或会话被锁定时，保留原始字节。需要恢复时，请使用副本、`/new` 或 `/resume`。见[恢复](../recovery.md)。

已固定的兼容性基准见[兼容性](../../COMPATIBILITY.md)，按键优先级见[按键和命令](keyboard.md)，界面测试证据和剩余检查见[界面验收报告](../ui-acceptance.md)（英文）。

初次使用？从 [psi 文档索引](../index.md)开始。本页是仓库中的中文指南。`./psi --docs` 列出二进制文件内嵌的英文主题；`./psi --docs quickstart` 输出英文版。
