# Psi

[English](README.md) · [许可证：MITNC-1.0](LICENSE)

Psi 是用 Go 编写的编程智能体。编辑器内联运行于终端中。智能体可以读取和编辑文件、执行 shell 命令、搜索网页，以及使用模型上下文协议（MCP）工具。会话以与 Pi 兼容的 v3 JSONL 文件存储。

[Phi](https://github.com/hypernewbie/phi) 是带浏览器界面的终端复用器，可通过 [Psi 内置的 Phi 桥接](docs/zh/bridge.md)控制会话。

## 安装

从[发布页](https://github.com/hypernewbie/psi/releases)下载对应系统和架构的归档。日常使用选名称不含 `_debug` 的 `.tar.gz` 或 `.zip`。调试需要 DWARF 信息时选 `_debug` 归档。

安装包含 `cmd/psi` 的发行版需要 Go 1.27 或更高版本：

```sh
go install github.com/hypernewbie/psi/cmd/psi@latest
```

若安装命令仍在模块根目录的旧版，请指定旧版版本，例如 `go install github.com/hypernewbie/psi@v0.6.3`。

用 `go env GOBIN` 查看二进制所在目录。如果输出为空，使用 `go env GOPATH` 列出的第一个目录下的 `bin`。将该目录加入 `PATH` 后，运行 `psi --help`。

也可以用 Go 1.27 或更高版本从检出目录构建。在仓库根目录运行：

```sh
go build -o psi ./cmd/psi
./psi --help
```

Windows 上改用：

```powershell
go build -o psi.exe ./cmd/psi
.\psi.exe --help
```

## 运行

已安装到 `PATH` 时，将以下示例中的 `./psi` 换成 `psi`。Windows 当前目录中的文件用 `.\psi.exe`。

```sh
./psi --help
./psi
./psi --continue
./psi --resume
```

`--continue` 打开当前工作区最近的会话。`--resume` 打开会话选择器。默认为英文；用 `psi --language zh --help` 查看中文帮助，或用 `psi --language zh --docs` 列出中文文档主题。

### 配置提供商

1. 在工作区启动 Psi。
2. 在编辑器输入 `/login`。
3. 选择提供商。
4. 按提供商选择登录方式：OpenAI 使用 ChatGPT 登录，OpenAI Codex 选择浏览器或设备代码，支持 API 密钥登录的提供商在遮蔽字段输入密钥。
5. 输入 `/model`，选择已配置凭据的提供商和模型。

Psi 支持 16 个内置提供商的交互式 API 密钥登录，将 Pi 兼容条目写入 `auth.json`，不向提供商发出密钥验证请求。OpenAI Codex 使用独立 OAuth 授权，可用 `/login openai-codex` 直接打开。Psi 不会以 OpenAI API 密钥替代 Codex OAuth。

凭据依次从 `auth.json`、`models.json` 和提供商的环境变量读取。不支持交互式 Anthropic API 密钥登录。使用环境变量的示例：

```sh
export ANTHROPIC_API_KEY="..."
./psi --provider anthropic --model claude-sonnet-4-6
```

`/logout` 移除选定的已保存 API 密钥或 OAuth 凭据。OpenAI 或 Codex OAuth 会尝试一次撤销；即使不成功也会删除本地凭据。命令不会清除环境变量或 `models.json` 中的凭据。

Psi 从内置目录和 Pi 本地缓存读取模型元数据，不通过网络刷新目录。依赖未支持的 API 或兼容特性的模型不可用。OpenCode Go 按模型元数据选择 API 和端点。见[提供商指南](docs/zh/providers.md)。

### 工具和会话

- 内置文件和 shell 工具有 `read`、`read_many`、`write`、`edit` 和 `bash`。可选的 `powershell` 只在 Windows 上可用，默认关闭。
- [网页工具](docs/zh/web.md)有 `web_search`、`fetch_content` 和 `get_search_content`。
- [MCP 工具](docs/zh/mcp.md)来自 `<agentDir>/mcp.json` 和受信任项目的 `.pi/mcp.json` 中配置的服务器，支持 stdio 和 Streamable HTTP。
- 编辑器中 `!command` 运行本地命令并显示实时输出。`!!command` 运行命令，但保存的命令和输出不进入模型上下文。`Ctrl+O` 展开保留的输出。
- 在 [RPC 模式](docs/zh/cli.md)中用 `bash` 运行 shell，`abort_bash` 取消活动的直接 shell 命令而不取消模型运行。

另见[快速入门](docs/zh/quickstart.md)、[会话指南](docs/zh/sessions.md)、[文档索引](docs/zh/index.md)和[兼容性约定](COMPATIBILITY.zh.md)。构建、测试和贡献流程见英文[开发命令](README.md#developer-commands)。

## 许可证

Psi 以[ MIT + NO CLAUDE License（MITNC-1.0）](LICENSE)公开源代码。它是从 MIT 派生的自定义许可证，不是 OSI 认可的开源许可证。仓库中的第三方代码保留其目录中的许可证和声明。另见项目的 [Anthropic AI 训练拒绝声明](ANTHROPIC-AI-TRAINING-REFUSAL.md)。
