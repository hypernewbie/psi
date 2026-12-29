# 技能

[English](../skills.md)

技能是 psi 按需加载的说明文件。系统提示词只列出描述，任务匹配时才读取正文。因此，在使用某个技能之前，整组技能只占几行上下文。

## 创建技能

一个技能是含有 `SKILL.md` 的目录：

```text
~/.pi/agent/skills/pdf-report/SKILL.md
```

```markdown
---
name: pdf-report
description: Build a PDF report from markdown notes
---

# PDF report

1. Read the notes with the read tool.
2. Generate the report with `scripts/build.py` in this directory.
```

文件开头元数据的键：

| 键 | 必需 | 含义 |
|---|---|---|
| `name` | 是 | 命令名，例如 `/skill:pdf-report` |
| `description` | 是 | 一行，最多 1024 个字符 |
| `disable-model-invocation` | 否 | `true` 时不在提示词中列出 |

技能正文中的相对路径以技能目录为基准。加载正文时，psi 给出技能文件名，并告诉模型引用是相对于该目录的。

## 发现技能

psi 按以下顺序查找：

1. `<agentDir>/skills`
2. `<cwd>/.pi/skills`（项目授权后）
3. `<cwd>/.agents/skills`（项目授权后）
4. `~/.agents/skills`
5. `skills` 设置中列出的路径

如果目录根含有 `SKILL.md`，将整个目录作为一个技能；否则遍历子目录，并接受顶层的 `*.md` 文件。跟随符号链接时检测循环。

最多 256 个技能，每个文件最多 256 KiB，名称必须唯一。重名时保留首个文件并报告诊断；文件不可读或过大时，跳过该文件并报告诊断，不中止启动。

## 设置

```json
{
  "skills": ["~/work/skills", "-legacy-*"],
  "enableSkillCommands": true
}
```

- 普通路径添加技能文件或目录。
- 以 `-` 或 `!` 开头的路径按路径或通配符排除匹配的技能。
- 为兼容 Pi 而解析 `enableSkillCommands`，但它在 psi 中不生效。无论取何值，始终注册 `/skill:<name>` 的补全和命令分派。

`--no-skills` 在本次运行禁用技能发现。只有信任工作区后才加载项目路径。

## 使用技能

```text
/skill:pdf-report summarize notes/2026-01.md
```

psi 将调用展开为与 Pi 一致的块结构：

```text
<skill name="pdf-report" location="/home/me/.pi/agent/skills/pdf-report/SKILL.md">
References are relative to /home/me/.pi/agent/skills/pdf-report.

# PDF report

1. Read the notes with the read tool.
2. Generate the report with `scripts/build.py` in this directory.
</skill>

summarize notes/2026-01.md
```

移除开头的元数据，裁去正文和参数末尾部分两端的空白。仅当参数内容非空时才追加。psi 将输入的 `/skill:name args` 作为 `psi.input` 来源记录，因此即使传给模型的是整个块，编辑器召回和重新提交也保留调用形式。

记录区保留折叠的技能块：

```text
[skill] pdf-report (ctrl+o to expand)
› summarize notes/2026-01.md
```

`Ctrl+O` 展开或折叠当前进程中的所有技能块。参数在技能组外保留为单独的用户消息行。展开状态只保留在内存中，不保存，重启时为折叠。实时输入、已送达的引导和后续队列、回放（包括 Pi 写入的会话）都使用同一格式化方式。保存的完整块优先于 `psi.input`。不是有效块的文本，如果有 `psi.input` 仍优先显示当时的调用；否则原样显示。旧版 psi 调用（旧 `Skill directory:` 开头）仍显示其 `/skill:` 来源记录；不迁移已有会话。

TUI、RPC 模式和 Phi 桥接都会拒绝未知名称、不可读文件和超过 256 KiB 的文件。恢复提交前的草稿，不排队、不保存、不发送给提供商。

运行期间，`Enter` 将展开的块作为引导排队，`Alt+Enter` 则作为后续任务排队。取消或运行失败后恢复输入的 `/skill:name args`，不恢复展开正文；重新提交时重新读取技能文件。`/reload` 后自动重试时沿用原展开内容和调用，不重新读取技能文件。单份草稿上限为 256 KiB。放不下的未交付消息按顺序完整保留在内存中，请在切换会话或退出前用 `/dequeue` 取回。

项目授权和本地文件规则不变：只有信任工作区后才加载项目技能，不通过网络抓取正文。`Ctrl+O` 同时切换技能块和网页工具卡片；其他工具行保持单行，不展开。

任务与描述匹配时，模型也可以用 `read` 直接阅读技能文件。

## 不支持的功能

没有技能安装器、软件包分发或远程抓取。技能是本地文件。见[限制](limitations.md)。
