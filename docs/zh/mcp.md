# MCP 服务器

[English](../mcp.md)

psi 可以通过 stdio 或可流式传输的 HTTP 调用模型上下文协议（MCP）服务器的工具。它是工具调用客户端，不是完整的 MCP 宿主。不运行 MCP Apps、JavaScript、codemode、提示词、资源、采样、征询、根目录和任务。用户配置的可流式传输 HTTP 服务器支持 OAuth。

## 配置服务器

psi 读取两个文件：

- `<agentDir>/mcp.json` 配置用户服务器。`agentDir` 通常是 `~/.pi/agent`。
- `<sessionCwd>/.pi/mcp.json` 配置项目服务器。只有信任项目后，psi 才使用此文件执行操作。独立的 `psi mcp list` 命令可以在未授予信任时读取此文件以供显示。如果启动时没有受保护资源而跳过了信任提示，`/reload` 不会激活新的项目 MCP 条目。信任该项目后重启 psi 才能使用它们。重新加载或手动重连会检查已批准项目文件夹是否仍解析到同一目录；被替换的文件夹不会继承本次运行的批准。

项目不受信任时也可以保存条目，但保存不激活条目，也不授予信任。现有的项目信任策略决定项目服务器能否运行。

两个文件使用相同的 `mcpServers` 结构：

```json
{
  "mcpServers": {
    "chrome-devtools": {
      "command": "npx",
      "args": ["-y", "chrome-devtools-mcp@1.13.0"],
      "env": {"CI": "1"},
      "timeout": 120,
      "exposure": "hidden",
      "toolExposure": {
        "navigate_page": "direct",
        "take_snapshot": "direct",
        "take_screenshot": "direct"
      }
    }
  }
}
```

根对象规则：

- 根必须是 JSON 对象。
- 缺少 `mcpServers` 表示没有服务器。如果存在，必须为非 null 的对象。
- 根中有重复键或服务器重名时拒绝整个文件。
- 单个服务器条目内有重复键时，只拒绝该条目。
- 文件不存在表示没有服务器。psi 最多读取每个文件的 1 MiB，接受 UTF-8 BOM。

条目规则：

- `command` 选择 stdio。`args`、`cwd` 和 `env` 适用于 stdio。
- `url` 选择可流式传输的 HTTP。`headers` 适用于 HTTP。
- `type` 可选。使用与连接字段匹配的 `stdio`、`http` 或 `streamable-http`。不支持 `sse`。
- `enabled` 默认 `true`。禁用条目仍在 `/mcp` 中显示，但 psi 不插值也不启动。配置中的 `enabled:false` 对所有项目强制关闭，优先于项目禁用设置。
- `exposure` 默认 `codemode`，接受 `direct`、`codemode`、`deferred` 和 `hidden`。当前实现直接声明 `codemode` 工具；`deferred` 和 `hidden` 工具不会声明或执行。
- `toolExposure` 将原始工具名映射到公开策略。首先使用精确名称，否则按 JSON 顺序使用首个匹配的通配项。唯一的特殊字符是 `*`。
- 服务器名必须匹配 `^[A-Za-z0-9_-]+$`。名称仅以 `-` 和 `_` 区分时共用工具命名空间，后面的冲突条目被拒绝。
- `oauth` 为用户 HTTP 服务器启用 OAuth。空对象选择动态注册。项目条目不能设置 `oauth`。不要同时使用 `oauth` 和 `Authorization` 请求头。不支持 `auth` 和旧式 SSE。为兼容性接受 `autoEnableCodemode`，但忽略其值。

项目覆盖规则：

- 完整的项目条目替换同名用户条目，不合并凭据。
- 不含 `command`、`url` 或 `type` 的部分覆盖只能设置 `enabled`、`exposure` 和 `toolExposure`。出现其他字段时拒绝该覆盖。部分覆盖不能启用配置了 `enabled:false` 的用户条目。

## 用户 HTTP 服务器的 OAuth

通过独立命令行添加服务器、登录或移除授权：

```sh
psi mcp add --scope user --transport http --oauth demo https://example.test/mcp
psi mcp login demo
psi mcp list
psi mcp logout demo
```

`--oauth` 将 `"oauth": {}` 写入 `<agentDir>/mcp.json`，并选择动态客户端注册。对于预注册客户端，在 `oauth` 中设置 `clientId`。公网 MCP URL 必须使用 HTTPS。回环 MCP 服务器可以使用 HTTP，OAuth 端点也必须位于回环地址。

OAuth 字段：

- `clientId` 选择预注册客户端。`clientSecret` 要求存在 `clientId`，接受 `${NAME}` 或完整值为 `!command`。插值前后秘密值都必须非空、最多 8192 字节，且不含 NUL、CR 或 LF。公开客户端应省略 `clientSecret`。Psi 在令牌请求表单中发送客户端 ID，不发送密码。
- `issuer` 固定授权服务器的签发者。预注册客户端默认固定为资源的源。如果签发者的源不同或含路径，请设置其精确 URL，不含查询字符串和片段。Psi 在请求签发者的元数据前检查固定值。
- 省略 `scopes` 时，使用发现机制，并在服务器声明支持 `offline_access` 时请求它。动态注册只在服务器声明 `refresh_token` 授权类型时请求刷新支持。显式范围列表会阻止自动追加。设 `scopes: []` 以不请求任何范围。
- `redirectHost` 可取 `127.0.0.1`（默认）或 `localhost`。`redirectPort` 默认为 `0`，即选择可用端口。指定端口已占用时，在打开浏览器前失败。监听器只绑定回环接口。

只有 `psi mcp login <name>` 和 `/mcp login <name>` 启动授权流程。登录需要终端，并拒绝已禁用的条目。独立登录只读取用户 MCP 条目，如果项目禁用偏好不可读则拒绝。斜杠命令拒绝保留名称，并且不在配置编辑等待完成时运行。保留名称请使用独立命令。如果浏览器无法返回 psi，请将完整重定向 URL 粘贴到掩码输入框。输入不会保存或召回。粘贴过程中登录结束时，psi 丢弃剩余粘贴内容。授权服务器返回有效拒绝时，本次登录结束，不生成新授权。每次登录尝试只接受一个结果。

Esc 或 Ctrl+C 请求取消。结果未经确认，并不表示授权已保存或已回滚。取消不能中断已在进行的文件系统操作。

### MCP OAuth 超时

在用户 `<agentDir>/settings.json` 中设置 `timeouts.mcpOAuth`，例如 `{"timeouts":{"mcpOAuth":{"consent":120}}}`。设置适用于应用和独立 CLI 的所有 OAuth 服务器。项目设置不能覆盖。不要放入 `mcp.json`。

| 字段 | 默认值（秒） | 限制范围 |
| --- | ---: | --- |
| `consent` | 300 | 从显式登录到请求取消的时间 |
| `refresh` | 20 | 令牌刷新，包括获取租约和保存 |
| `request` | 15 | 每次 OAuth 后端 HTTP 请求，包括正文 |
| `dial` | 5 | DNS 解析和连接尝试，或浏览器端点的地址验证 |
| `storeLock` | 5 | 每次获取授权或存储租约 |
| `cleanup` | 5 | 每次等待登录任务或独立管理器清理 |
| `callbackShutdown` | 1 | 强制关闭回调服务器前的宽限期 |

省略的字段保留默认值。值必须是有限正数，单位为秒。时长可以用小数表示，必须可表示且至少为一纳秒。未知字段或无效值会使用户设置加载失败。调用方较短的截止时间仍生效。常规 MCP 初始化和工具超时单独计算。用 `/reload` 应用更改，不会启动授权。独立登录可以分别等待一次登录任务结束和一次管理器清理。

### 已保存的授权

授权文件为 `<agentDir>/mcp-auth.json`，与提供商的 `auth.json` 分开。它是有私有访问权限的明文文件。授权与服务器名称、资源 URL、客户端身份和 OAuth 设置绑定。Psi 保存配置的客户端秘密值的哈希，不保存秘密值本身。秘密值变化、授权缺失或被拒绝、或访问令牌过期而没有刷新令牌时，请重新登录。当请求需要令牌，且剩余有效期约为十秒或令牌已过期时，如果有刷新令牌，Psi 会刷新。Psi 先保存新授权再使用，不在空闲时或会话清理时刷新。旧版本生成的授权可能没有刷新令牌。临时刷新失败不要求重新登录。如果登录时新令牌在保存前过期，登录失败，磁盘上保留原授权。

启动、状态检查和模型调用不会启动授权。工具调用或目录刷新收到普通 HTTP 403 时报告权限拒绝，不要求重新登录。Psi 不重放被拒绝的工具调用。

`psi mcp logout <name>` 和 `/mcp logout <name>` 删除匹配的本地授权，服务器已禁用时也可删除。如果已保存的授权含经过验证的撤销端点，且 Psi 可以提供所需的客户端凭据，Psi 发出一次有时间限制的撤销请求。客户端有秘密值时，如果服务器声明支持 HTTP Basic 或未列出任何方法，则使用 HTTP Basic。否则，仅在服务器支持表单方式时才在表单中发送凭据。Psi 检查 HTTP 状态，不等响应正文。退出登录不运行获取秘密值的命令。远程失败不会撤销本地删除。请求被接受不证明远程会话已结束。无法撤销时使用提供商的账户管理功能。退出登录不能撤销正在处理的请求。更改或删除 OAuth 条目前先退出登录；也可之后恢复匹配的用户条目再删除授权。

## 插值解析秘密值

`env` 和 `headers` 的值支持两种形式：

- `${NAME}` 从 psi 进程的环境中展开。变量未设置时解析失败。
- 以 `!` 开头的完整值会执行 shell 命令。解析器优先使用已设置的 `PSI_SHELL`，否则使用 Pi 的平台 shell 查找规则：Windows 上先查找 `ProgramFiles` 中的 Git Bash，再查找 `PATH` 中的 `bash.exe`；Unix 上依次查找 `/bin/bash`、`PATH` 中的 `bash` 和 `sh`。通常用 `-c` 传递命令；Windows 上如果解析到 `System32` 或 `Sysnative` 下的旧式 WSL `bash.exe` 启动器，则用 `-s` 从 stdin 传递。每个命令最多运行 10 秒，stdout 上限 64 KiB，stderr 仅保留最后 64 KiB。移除结尾的 CR 和 LF。启动前取消时不运行。shell 退出或调用被取消后，开始一秒的输出排空等待，不会重置。此时取消会立即停止受管理的进程组或作业。排空时间结束后，输出管道仍打开时，解析失败并显示固定诊断 `interpolation command output pipes stayed open`。Unix 上取消会停止 shell 的进程组。Windows 上每次插值启动都在创建进程时建立一个关闭即停止成员的 Job Object。正常完成、取消、排空超时或 psi 退出时终止剩余的作业成员。
  外层作业必须允许嵌套作业。准备启动或配置作业失败时，解析失败并显示固定诊断 `cannot start interpolation command`，而不是无监管启动。作业之外的进程，包括 WSL 的 Linux 端进程，不在管理范围内。Windows 上的 10 秒截止时间不能中断可执行文件查找和进程创建。psi 在创建前后检查取消；启动太晚的进程会关闭而不使用。

加载器拒绝无效的 HTTP 请求头名称和值。解析器也拒绝插值后无效的请求头值。

`command`、`args`、`url` 和其他字段不插值。首次初始化解析相关值并缓存。安全的发现重试、自动重连和重新启用已有缓存的项目服务器时，重用解析结果。`/reload`、`/mcp reconnect all` 和服务器列表的重新加载配置操作重读两个作用域，可能为符合条件的服务器再次执行 `!command`。`/mcp reconnect <name>` 和重试连接操作丢弃指定连接及其解析缓存，所以即使连接正常，也可能重新执行该目标的 `!command`。重新加载后无可复用缓存的初始化，或启用新的备用定义时，会重新解析。

除非用户设置文件包含以下值，否则拒绝项目提供的 `!command`：

```json
{"mcp": {"allowProjectCommands": true}}
```

此键仅限用户设置，项目设置文件不能启用。默认 `false`。仅信任项目不足以允许执行项目命令插值。

## stdio 子进程环境

stdio 服务器只收到自身 `env` 配置解析后的值。psi 不合并自己的进程环境。请配置服务器需要的值。当前的 `PATH`、`HOME`、代理设置和凭据不会传给服务器。

Windows 上的 stdio 启动器使用与 Go 兼容的环境规则。如果已配置的环境没有 `SYSTEMROOT`，则加入 psi 的该变量，它标识 Windows 安装目录。这是 Windows 专用的例外，不是通用环境合并。显式设置的空值保留不变。`!command` 插值的 shell 与之分开，继续使用现有父进程环境。

## 工具名称和架构

工具名为 `mcp__<server>__<tool>`。不在 `[A-Za-z0-9_]` 中的字符替换为 `_`。名称超过 64 个字符，或清理后的名称发生冲突时，附加 `_` 和八个 SHA-256 十六进制字符。冲突按整个发现列表解决，不因列表重排改变名称。如果不同服务器仍产生相同的模型工具名，psi 隐藏全部歧义路由，并在 `/mcp` 中报告 `tool-name-collision`。其他工具仍可使用。已捕获或排队的调用不能使用有歧义的路由。可重命名服务器或隐藏冲突工具，然后重新加载以恢复无歧义路由。

psi 复制服务器提供的输入架构。只有根类型缺失或为 null 时才添加 `type: "object"`；只有缺少 `properties` 键时才添加 `properties: {}`。不修复其他架构关键字。说明依次使用工具描述、工具标题、注解标题和生成的备用说明。

## 结果和限制

结果转换将 MCP 的文本、图像、内嵌资源、资源链接、错误和结构化输出映射为 psi 工具结果。支持 PNG、JPEG、GIF 和 WebP，解码后最多 3 MiB。不受支持或过大的图像显示文本通知。没有文字的错误附上备用消息。音频和未知内容使用文本占位符。资源链接仅作文本返回，psi 不抓取其 URI。有效的 UTF-8 内嵌文本、JSON 和 XML 数据以文本返回。`charset` 等媒体类型参数不改变分类。内嵌二进制资源写入权限为 0600 的 `psi-mcp-resource-*` 文件，不自动删除。该权限模式适用于 Linux 和 macOS；Windows 按操作系统规则设置文件权限。

合并后的文本超过 20 KiB 时，结果保留开头和结尾。psi 将全文写入与二进制资源文件权限相同的 `psi-mcp-*` 文件。`read` 可用时，psi 告诉模型使用它及 offset、limit 分页读取。该文件留在磁盘上供后续读取和会话历史使用。写入失败时，结果会说明，不显示虚假路径。

限制：

- 传入的 stdio 帧：16 MiB。
- HTTP 响应正文或单个 SSE 事件：16 MiB。错误响应无论媒体类型如何，都应用正文上限。正好达到上限有效，多一个字节则明确失败。
- 完整工具目录：16 MiB，最多 128 页。
- 并行初始化：四个服务器。
- 活动 MCP 调用：每会话八个，每服务器四个。
- `!command`：10 秒、64 KiB stdout、64 KiB 保留的 stderr。
- 发给模型的文本：20 KiB 加一条限长通知。

HTTP 仅支持含主机名的绝对 `http` 和 `https` URL。显式端口必须为 1 至 65535。拒绝用户信息和片段。重定向失败，不可禁用 TLS 证书验证。HTTP 拨号和 TLS 握手各有五秒上限。发出请求后，最多等十秒接收响应头，即使 `timeout` 更长。

HTTP 使用进程的代理设置。在受信任的本地连接之外发送凭据或敏感工具数据时，请用 `https`。拒绝无效或重复的请求头名，以及含 CR、LF 或 NUL 的值。以下请求头保留：`Host`、`Content-Length`、`Transfer-Encoding`、`Content-Type`、`Accept`、`Mcp-Session-Id`、`MCP-Protocol-Version`、`Last-Event-ID`、`Idempotency-Key` 和 `X-Idempotency-Key`。

## 管理器和路由

管理器连接已配置的服务器并发布不可变的工具快照。初始化失败仅影响该服务器，其他服务器上已就绪的工具保持可用。调用在发送前和获得执行许可后，按当前发布的快照验证其记录的路由。重新加载、禁用或退出服务导致路由失效时，拒绝调用，不发送到旧连接。

工具名在服务器之间也必须唯一。两个服务器产生相同的模型工具名时，管理器隐藏歧义名称，为两个服务器标记 `tool-name-collision`。非冲突工具仍可用。隐藏或删除冲突路由后，可以在现有连接上重新发布该名称。之前返回的快照保持不变。

工具列表变更通知合并后限速刷新目录。刷新失败时保留旧目录并记录警告；之后刷新成功时发布新目录并清除警告。连接身份变化会替换会话。公开策略和调用超时可在不更换连接的情况下生效。如果策略阻止发布新连接，重新加载恢复权限后重试初始化。

发现 HTTP 工具时发生临时 HTTP 故障，可以在原始初始化预算内最多重试两次，包括首次 SSE 监听请求。可重试的 HTTP 响应可以通过 `Retry-After` 请求延迟。延迟无效、超过五秒或超过剩余预算时，停止发现。psi 不重放工具调用。如果正文超限导致活动 HTTP 会话关闭，psi 撤下工具，等待显式重新加载、`/mcp reconnect <name>` 或重试连接操作。

调用超时是空闲限制。只有该调用的有限数字进度值向前推进时，才开始新的空闲时段。进度不会延长硬截止时间，硬截止为调用超时的十倍。

## 启动和状态

MCP 工作不会阻塞终端循环。psi 在后台启动服务器。第一个模型请求可以在没有 MCP 工具时执行；新工具在后续请求边界可用。`/mcp` 打开交互服务器列表；`/mcp status` 始终输出文本。两者显示服务器作用域、名称、传输方式、状态、原因、已发现和已公开数量、必要时的延迟和隐藏数量，以及安全错误类别或允许显示的详情。还报告服务器是否拒绝独立监听而无法推送工具列表变更、限长配置警告和全局说明。不显示 URL、请求头、环境变量值、参数或原始 stderr。下一次请求时模型才可使用新工具。空闲时打开列表会暂停 REPL 和桥接输入，不暂停后台初始化。

`--no-tools` 禁用 `--tools` 中列出的工具，不禁用 MCP。

## 列出并检查服务器

独立的 `psi mcp` 命令使用用户设置中保存的语言显示用法、确认信息和状态标签。项目设置不决定这些命令的语言。交互式 `/mcp` 使用当前会话的语言。服务器名称、命令语法和状态码保持不变。

`psi mcp` 和 `psi mcp list` 输出所有已保存的服务器并检查状态：

```text
mcp: checking server health...
mcp:
  user     chrome-devtools  stdio  ready                  3 discovered, 3 exposed
  project  demo             http   failed (timeout)       0 discovered, 0 exposed
```

命令读取用户文件和项目文件。只有配置、当前目录的禁用设置，以及与交互应用相同的信任、命令插值和传输策略都允许时，才连接服务器。如果 `<agentDir>/trust.json` 存在但不可读或无效，命令会在检查任何服务器前以非零状态退出。每个服务器的初始化预算最多 30 秒，如果自己的 `timeout` 更短，则按较短值。已禁用的条目只列出，不启动。服务器失败时报告安全错误类别，不使整个命令失败；已加载作用域发生配置读取错误时，以非零状态退出。未信任项目的文件不可读时报告警告。检查中断时，取消初始化并等待管理器清理，然后以非零状态退出并报告未完成。每个服务器从取得工作槽位后开始计算 30 秒初始化上限，不包含等待槽位的时间。

未信任的项目条目显示为 `untrusted (not checked)`。psi 读取其名称、作用域和传输方式供显示，但不解析值也不启动服务器。要检查这些条目，请先在交互应用信任项目。部分覆盖不会单独生成列表项。列表不输出命令、参数、URL、请求头或环境变量值。

与交互应用一样，解析被检查服务器的 `env` 和 `headers` 时可能执行完整值 `!command`。项目提供的 `!command` 仍需要用户显式启用 `mcp.allowProjectCommands`。

`/mcp` 和 `/mcp status` 使用交互管理器当前的快照，不启动状态检查，也不重新读取已保存的定义。首次读取配置完成前，显示正在加载配置。

使用命令行保存服务器而不连接：

```sh
psi mcp add --scope user --transport stdio demo -- /path/to/server --flag value
psi mcp add --scope project --transport http demo https://example.test/mcp
psi mcp remove --scope user demo
```

为 `add` 和 `remove` 选择 `user` 或 `project`。项目作用域写入当前工作目录的 `.pi` 目录。服务器名、stdio 命令和 HTTP URL 不能为空。Psi 在创建配置目录前先拒绝这些空值。stdio 命令之后的参数保持为各自独立的字面参数，包括空字符串，不调用 shell 解析。HTTP 形式保存可流式传输的 HTTP URL。`add` 或 `remove` 成功只更改保存的文件，不连接。`add` 拒绝同一作用域中的精确名称冲突或工具命名空间冲突，例如 `local-api` 和 `local_api`。

名称以连字符开头时，请用 `--name=-demo` 代替位置参数。移除只删除所选作用域中的条目，其他作用域中的同名服务器可能仍然有效。管理命令拒绝读取或编辑符号链接形式的配置文件。如果无法验证替换后保留现有访问控制，也拒绝替换。

在交互应用中，使用 `/mcp` 打开服务器列表、`/mcp status` 查看文本状态，或用 `/mcp add` 和 `/mcp remove` 进入添加和移除流程。选择作用域并按提示操作。每次提示输入一个 stdio 参数，或者输入 HTTP URL。用户 HTTP 条目可选择 OAuth 以使用浏览器登录，然后运行 `/mcp login <name>`。移除需要确认。终端无法显示选项时请扩大窗口。未信任项目的编辑只保存，不激活或授予信任。当前会话中，移除先撤下所选作用域中的活动服务器，再在后台重新加载。重新加载失败不会恢复该服务器。使用 `/mcp` 或 `/mcp status` 查看错误，或检查其他作用域中的同名服务器。面板编辑保留未变服务器的路由和重试预算。已等待执行的完整 `/reload` 仍采用最新配置。手动编辑文件后使用 `/reload` 或 `/mcp reconnect all`。见[服务器列表和项目禁用设置](#服务器列表和项目禁用设置)及[按名称操作和重新加载](#按名称操作和重新加载)。

`--no-mcp` 跳过读取 MCP 配置、插值、启动进程、发送网络请求和声明工具。本次运行不提供 MCP 管理功能。

`/reload` 在后台重读 MCP 配置。格式错误的文件会保留上一次接受的配置，但不会恢复交互移除时已经撤下的服务器。无效条目会被撤下，而不是静默沿用旧定义。重新列出工具失败时保留最近一次有效目录，并报告刷新警告。发现期间收到的工具列表通知继续排队。刷新合并后限速为每秒一次，包括失败的尝试。连接丢失时撤下工具，最多使用两个重连周期。`/reload` 成功时接受配置，并重置重连额度。仅修改公开策略时，更新声明和活动路由，不重新连接。修改连接字段时替换连接；即使键值相同，`env` 和 `headers` 仍视为不同。调用在获准后重新检查公开策略，重新加载后才结束的初始化使用最新接受的策略。

排队调用尚未到达服务器时，分别报告调用方取消、连接撤下或准入超时，不声称服务器结果未知。取消会释放该调用占用的准入容量。

如果服务器在工具响应完成前退出，调用报错，并警告结果可能未知。SDK 处理完待收响应后，关闭会话不会丢弃它们。连接清理不会将崩溃改判为调用方取消。停止操作仍会取消未完成的调用。停滞的调用等待超时或调用方取消。发出请求后，若等待进度超时或达到最长等待时间，服务器端的结果可能未知。重复操作前请先检查外部状态。在轮次等待期间，编辑器仍可使用。

## 服务器列表和项目禁用设置

在交互编辑器中直接输入 `/mcp`，有控制台且至少有一个服务器条目时打开服务器列表。列表按快照顺序显示服务器，每行包括 `name · state · short reason`，另有作用域和工具数量说明。配置禁用的条目也显示，原因为 `disabled in the <scope> mcp.json`，不能切换。项目禁用的条目显示 `disabled for this project`。`/mcp status` 始终输出文本视图，包括原因、安全详情、限长警告和全局说明。如果没有控制台、没有管理器、没有服务器条目或指定了 `--no-mcp`，直接输入 `/mcp` 也输出文本，不打开列表。

列表打开时接管编辑器，暂停 REPL 和桥接输入；后台 MCP 初始化继续。上键和下键移动选择，Page Up 和 Page Down 滚动，Enter 打开选中条目，Esc 返回上一级或编辑器。忽略粘贴。调整大小、挂起、中断和关闭采用普通选择面板的处理方式。等待关闭时，在缓冲的 Enter 确认选择前取消面板。空间太少时提示扩大终端。如果调整大小后、面板重绘前收到 Enter，它只会重绘面板；请先核对选择再按 Enter，尤其对“重试连接”或“重新加载配置”，两者都可能再次运行 `!command`。空闲时从不可变快照刷新列表，按原始服务器名保留选择。条目消失时将选择限制在有效范围；通知保留在上下文行。列表中的警告和全局说明有限长，`/mcp status` 输出完整文本诊断。移除后没有服务器条目时，仍保留重新加载配置和返回操作。

顶层还包括重新加载配置和返回。在服务器上按 Enter 打开其操作菜单：

- 配置中的 `enabled` 不为 false 时，显示在本项目中启用或禁用。适用的切换操作排在第一项；配置 `enabled:false` 优先于项目偏好，并移除此操作。
- 只有符合条件的失败服务器可重试连接。它立即退役连接和解析缓存，安排一次后台初始化，并可能重新执行目标的 `!command`。不重读配置文件，不影响其他服务器。面板传入已显示的状态代次，要求服务器仍在同一代次且仍处于失败状态；已恢复或被替换时拒绝。重试不等待网络或子进程清理。拒绝时刷新列表，并报告未执行操作。
- 工具目录非空时可查看工具。按目录顺序列出最多 100 个工具及其公开策略，并显示准确的省略数量。Enter 或 Esc 返回操作菜单，不调用工具。标识符只含 ASCII 字母、数字、点、下划线或连字符且长 1 至 128 字节时才原样显示；否则使用固定占位符，保留位置和公开策略。工具策略不保证冲突路由可调用。
- 移除，见下文。
- 返回，排在最后。

服务器详情显示定义作用域、`enabled` 键的作用域、项目偏好、发现、公开、延迟和隐藏的工具数量、安全错误详情，以及单独的刷新和监听说明。失败条目显示固定的错误类别说明；详情只添加允许显示的少量 psi 自带的固定配置消息，在 UTF-8 字符边界限制到 200 字节。不显示 URL、请求头名或值、环境变量名或值、命令行、服务器文本、stderr、SDK 异常、数字 HTTP 状态码或授权 URL。配置警告以固定标签显示经过验证的服务器名称；未验证的输入用固定文本代替。全局说明会报告读取禁用偏好失败、项目配置是否存在、包含安全详情的重新加载错误、下次请求时的可用性、`/mcp add` 和显式重新加载的方法。

### 禁用服务器的两种方式

配置 `enabled:false` 对所有项目强制禁用。用户条目可以设置该值，项目的部分覆盖也可对用户连接设置该值。原因说明最近一次显式设置 `enabled` 的作用域；没有设置时为 `unknown`。面板不编辑 `enabled`。如需改变强制禁用，请编辑 `mcp.json` 后重新加载。

项目禁用是用户本地偏好，存储在 `<agentDir>/mcp-disabled.json` 中。文件包含一个 JSON 对象，将规范化的绝对工作目录映射为排序后的区分大小写的服务器名称数组。按精确的规范化当前工作目录匹配：工作树和子目录视为独立项目，不继承上级目录条目。路径精确匹配，Windows 除外，Windows 不区分大小写。文件不保存 URL、请求头、环境变量值或凭据。文件不存在表示没有偏好。损坏、不可读或不是常规文件时，报告固定警告 `saved project disables were not applied: cannot read MCP disable preferences`，不覆盖原文件。写入失败显示固定错误，不改变活动路由。持锁时通过临时文件原子替换。拒绝符号链接目标和无效、重复或 null 数据。读取和编码数据分别限制在 1 MiB，并清理空项目条目。清除尚不存在的选择不创建或改写文件。

启用或禁用时，即使活动状态已经匹配，也先把偏好写入磁盘，再应用到同一个管理器。成功通知报告偏好状态（`disabled for this project` 或 `enabled for this project`），不表示连接已就绪。磁盘写入后管理器被替换或拒绝应用时，通知显示 `preference saved, not applied`。psi 不撤销其他写入者的选择。存储错误使用固定提示，并保持活动路由不变。常规重新加载、界面绘制和提供商请求不会重读偏好文件。另一个正在运行的 psi 会话在下次创建管理器或重启时才读取该文件，重新加载不会导入其他会话的更改。只有当前策略允许时，启用才安排后台初始化；否则发布权限原因而不发布路由。禁用立即撤下路由和诊断。

交互状态视图只检查未信任项目的 `.pi/mcp.json` 是否存在，不读取内容或名称、不插值、不启动服务器。它区分跳过启动提示和明确拒绝，并提示信任项目后重启 psi。无法取得文件状态不能证明有服务器。

### 按名称操作和重新加载

能够处理 `/mcp` 斜杠命令时，就能使用这些按名称操作的形式，不需要面板或控制台：

- `/mcp status` 始终输出文本，即使没有条目。包含安全详情、原因、限长警告和全局说明。有控制台时 `/mcp` 打开列表；否则输出相同的文本。
- `/mcp enable <name>` 和 `/mcp disable <name>` 写入并应用项目偏好。名称区分大小写，开头的连字符视为名称的一部分。配置禁用、名称未知、参数缺失或过多、编辑未完成、没有管理器或使用保留名称时拒绝。不写入文件，也不回显任意输入。
- `/mcp reconnect <name>` 显式重试符合条件的活动服务器，包括连接正常的服务器。安排一次初始化，不读取文件，重置该目标的重连额度和解析缓存，并提示重试可能再次运行其 `!command`。拒绝时不改变任何状态。不会因界面刷新自动重连。
- `/mcp reconnect all` 和列表中的重新加载配置一起调用完整的 MCP 重载。重读两个符合条件的作用域，并可能为符合条件的服务器重新执行 `!command`。报告 `scheduled`，不表示已连接，也不保证替换每个正常连接。重连命令中的 `all` 始终表示全面重载，即使有服务器也叫 `all`。保留名称 `status`、`add`、`remove`、`enable`、`disable` 和 `reconnect` 不能用作按名称操作的目标，但仍能在面板里选择。尚有编辑未完成时，拒绝重连和重载。
- `/mcp add`、`/mcp remove` 和面板的添加与移除是用户管理操作，不是模型能力。`--no-mcp` 会在读取配置或偏好前返回，不创建管理器。

手动编辑文件后，请用 `/reload` 或 `/mcp reconnect all`。管理器合并完整重载请求。`/mcp reconnect all` 不触发应用级资源重载。启用仍有缓存的服务器时重用解析结果；无缓存的初始化重新解析目标。重载成功后，为已接受的配置重置重连额度。

### 移除服务器

面板的移除操作从显示的 `Source` 作用域删除服务器名，不按 `enabled` 的作用域删除。确认标题仍为 `Remove <name>?`，移除排在第一项，默认选中取消。上下文显示作用域、说明也会尝试清除此项目对该名称的禁用偏好，并警告可能启用其他作用域的同名服务器。如果放不下完整标题、作用域和警告，psi 拒绝确认并要求扩大终端。调整大小后按 Enter 会重新检查。不会根据截断的名称前缀移除服务器。操作前重新检查当前管理器、名称和已知作用域；拒绝状态已变或作用域未知的目标。`/mcp remove` 仍先选择作用域，然后进入同一确认界面。

成功从配置中移除后，尝试清理偏好，只清理记录的工作目录中相应的名称。清理是单独写入，不是同一事务。清理失败时先显示固定警告，不撤销移除，也不将移除报告为失败；已接受的同名备用条目仍对此项目禁用。清理成功时移除活动偏好，可能启动另一作用域的同名备用服务器。配置编辑失败时不清理也不重载。移除过程中，如果列表仍接管输入，列表直接处理异步结果，显示完成通知或错误。不关闭列表即可继续下一步。等待期间 Esc 和关闭仍可用，其他更改和子菜单不可用。

如果结果到达前退出列表，缓冲的结果留给 REPL，不由面板消费。会话已变或项目未获信任时，可以保存磁盘状态，但报告 `Saved, not activated`，不改变当前管理器。移除在重新加载前先撤下匹配的来源，因此配置重载格式错误也不会恢复或启用该定义。

## 安全

MCP 服务器不在沙箱内。stdio 服务器仅收到其配置 `env` 中的解析结果，不继承 psi 的环境。Windows 上，未配置 `SYSTEMROOT` 时，stdio 启动器会添加它。受信任项目仍可以启动一个能读取 psi 进程可访问文件的服务器。MCP 输出可能包含秘密值和说明；psi 将输出视为不可信的数据，不当作指令。

单独的 `!command` 插值 shell 保留正常的父进程环境。仅使用其解析后的输出来设置配置值。这一点有意不同于 Pi 的 stdio 环境继承。

psi 不写 MCP 日志。只在内存中保留有限的 stderr 末尾。MCP 服务器不从 psi 进程的环境继承提供商凭据，但配置的 `${NAME}` 引用或 `!command` 仍可显式传递秘密值。配置脱敏不保证防止数据泄露。

如果配置的命令会下载软件包，例如 `npx -y`，stdio 启动器可能触发下载。需要可复现时请固定版本。

## stdio 传输

stdio 通过子进程的 stdin 和 stdout 交换以换行符分隔的 JSON-RPC 消息。每个传入帧最多 16 MiB。格式错误、不完整或过大的帧导致连接失败。移除帧末尾的 CR 或 LF，跳过空行。持续读取 stderr，只保留末尾的 64 KiB，使其输出不会填满管道，也不会导致诊断数据无限增长。

## 进程清理

HTTP 连接退役时，psi 取消常规请求并撤下工具，不等待服务器。有状态的会话在后台尝试 `DELETE`，采用 SDK 的五秒请求截止时间。

Unix 上，stdio 服务器在独立进程组中启动。psi 向自己管理的组发信号。启动器退出后，包括在正常关闭期间退出时，psi 终止同组剩余进程。不清理离开该组的子进程。

Windows 上，psi 在创建每个受管理的 stdio 服务器进程时，将其分配到独立的 Job Object。最后一个作业句柄关闭时，作业终止其成员。psi 保留作业和启动进程的句柄，通过允许列表只向子进程提供三条 stdio 管道句柄。关闭作业会终止启动器和该作业中的后代，不会终止无关进程或由外部代理在作业之外启动的进程。作业不是沙箱。要成功进行受管理的启动，外层作业必须允许嵌套作业。

仅启动器退出不会丢弃已完整写入 stdout 的帧。拒绝末尾不完整的帧。关闭和取消会解除阻塞的传输读写，不等待管道另一端。如果没有写入正在进行，关闭先向 stdin 提供 EOF，再按平台规定进行有时间限制的清理。取消可跳过宽限期，直接停止受管理的进程或进程组。

Unix 上正常关闭等待 500 ms 后发送 SIGTERM；再等 1.5 秒启动器仍未退出，则发送 SIGKILL。Windows 上正常关闭在 stdin EOF 后等 500 ms，然后关闭自有作业。两个信号阶段都请求关闭同一作业，第二次不会产生额外效果。启动器先退出时，等待方取得退出结果，在发布退出状态前关闭作业，以停止剩余成员。如果连接或 psi 退出时最后一个作业句柄仍打开，Windows 对该作业应用相同的关闭即终止规则。

这些有时间限制的等待观察启动器的退出结果，不等待管道读取方。关闭函数返回或管理器清理完成，不证明所有后代进程的句柄已收到退出信号。两个平台都可能有继承管道的后代进程存活，从而延迟释放管道，但不会阻止 psi 回收启动器或关闭连接。请优先使用原生可执行文件（如 `node.exe`）和显式参数。

Windows 上的可执行文件查找、环境和命令行准备、`CreateProcessW` 都在现有初始化工作单元中运行。创建前后检查取消。如果原生启动成功后才返回取消状态，psi 关闭新作业和进程句柄，不发布连接。初始化预算不能中断 Windows 的可执行文件查找或进程创建。慢速网络路径可能让初始化工作单元超出预算，直到操作系统返回。

创建作业、配置作业或设置作业列表属性失败时，仅该服务器失败，并报告安全类别 `job-setup`。复制 stdio 句柄、设置句柄列表属性或调用 `CreateProcessW` 失败时，报告 `stdio-launch`。这也包括外层作业拒绝嵌套作业或作业限制阻止创建的情况；`CreateProcessW` 无法可靠区分这些原因。这些不是可重试的临时初始化错误。psi 不回退为只启动主进程，不扫描进程 ID，不使用脱离作业或挂起创建，也不使用 shell。其他服务器和对话仍可用。

配置 `!command` 插值使用同一个受管理的启动助手。Windows 上，每个插值命令在进程创建时获得独立的关闭即终止 Job Object。正常完成、取消、排空超时和 psi 退出时终止剩余作业成员。启动或配置作业失败时返回固定诊断 `cannot start interpolation command`。Unix 上，插值使用独立的进程组和 Go 的一秒 `WaitDelay` 管道排空时间。取消时向进程组发送 SIGKILL。截止时间、输出限制和管道排空时间见[插值解析秘密值](#插值解析秘密值)。

## 与 Pi 的已知差异

- 直接声明 `codemode` 工具，不生成脚本工具。
- 不支持 `deferred` 工具和 `tool_search`。
- 不支持提示词的 `mcp_servers` 部分、资源工具和 `mcp.log`。使用 `psi mcp` 或 `psi mcp list` 检查已保存的服务器。使用 `psi mcp add/remove`、`/mcp add/remove`、交互服务器列表或按名称的命令管理。这些由用户操作，不是模型工具。
- 启动不等待服务器。Pi 最多等待 10 秒以获取直接工具。
- JSON 重复键是严格错误，不采用最后一个值。
- psi 不重放已中断的工具调用。如果副作用是否发生不明确，请检查外部状态。

## Failure regression checks

Unix tests use controlled launcher processes and loopback providers. They do
not run `npx`, download packages, or use real provider credentials.

The default suite covers a launcher that exits before initialization and one
that stalls initialization. Chat and `/mcp` remain usable. Quit stops the
stalled process before the fixture releases its gate. A deterministic SDK
regression also checks that cancellation returns while a handler ignores it,
and that another call on the same connection succeeds. Native Unix subprocess
regressions check that a same-group child cannot survive when its launcher
exits before cleanup or exits after stdin closes. A subprocess regression also
checks that final replies can be read after process exit, followed by EOF or
an error for an incomplete trailing frame.

Native Windows checks use a synthetic leader, child, grandchild, and separate
control helper. The default Windows suite covers `TestWinMCPCloseTree`,
`TestWinMCPLaunch`, `TestWinMCPLifetime`, `TestWinMCPReplyCancellation`,
`TestWinMCPReload`, and `TestWinMCPFailurePolicy` with the selector
`^(TestWinMCP|TestStdio|TestManagerStdioEndToEnd|TestManagerStderrFloodDoesNotContaminateStdout|TestCallCancellationDoesNotWaitForUncooperativeServer)`.
These checks require job membership, tree exit on close, cancellation, reload,
launcher exit, and last-handle close, launch parity, unrelated-handle
exclusion, and non-retry of job-setup and stdio-launch failures.
Configuration interpolation and managed shell launches use the same ownership
boundary: `TestWinManagedInterpolation` exercises separate stderr, output
limits, inherited output with a successful or failing leader, cancellation
during drain, and live-tree cancellation; `TestWinManagedShellLifecycle`
exercises normal completion and RPC abort over the actual application. The real
launch-rejection check is the acceptance-tagged `TestWinMCPJobRejection` in
`internal/app/mcp_job_acceptance_windows_test.go`. It runs on a Windows host
that accepts a test-owned nested job with `-tags acceptance` and selector
`^(TestWinMCP(JobRejection|SessionReplacement)|TestSessionReplacementOwnsFreshMCPManager|TestMCPListCLIReportsHealthWithoutValues)$`.

Fake-time SDK checks cover progress-renewed idle deadlines, the hard deadline,
and admission fairness between servers. Queued-call checks cover cancellation,
caller deadlines, idle deadlines, and connection withdrawal at both admission
stages. Exposure-reload checks require withdrawn tools to send no request,
re-enabled tools to work on the same connection, and pending setup to publish
the latest policy. Cross-server name-collision checks require ambiguous routes
to disappear, captured and queued calls to send no request, healthy tools to
remain usable, and resolved routes to recover without reconnecting. Reload
checks distinguish environment values from HTTP headers. Real HTTP/SSE checks
preserve notifications that arrive before discovery completes. Fake-time SDK
checks cover coalesced notifications after failed refreshes, retained catalogs,
and warning clearance. Result checks preserve embedded-resource omission
notices beside other text and read the complete saved output with `read`.
A gated SDK check retires a connection before callers consume
their completed replies. A separate check requires Stop to release an unfinished
call while its handler ignores cancellation. HTTP checks verify that routes are
withdrawn while a stateful session's `DELETE` is in flight. Invalid SSE streams
fail after a finite allowance. SSE ping replies verify that the size limit
applies per event, not per connection.

The tagged acceptance suite covers a mid-call crash, a handler that ignores
cancellation, and a server that exits immediately after its complete reply.
It checks cancellation, continued chat, durable error or success results,
no replay during a gated reconnect, and process cleanup. This check polls
`/mcp status` for initial catalog readiness. It runs in `stress.yml`, not routine CI.

Run both checks against a built executable:

```sh
mkdir -p .mcp-work
go build -o .mcp-work/psi .
go test ./internal/app \
  -run '^TestActualAppMCPLauncherFailureDoesNotBlockChat$' -count=1 \
  -args -psi-test-binary="$PWD/.mcp-work/psi"
go test -tags acceptance ./internal/app \
  -run '^TestActualAppMCPCallFailureKeepsSessionUsable$' -count=1 \
  -args -psi-test-binary="$PWD/.mcp-work/psi"
```
