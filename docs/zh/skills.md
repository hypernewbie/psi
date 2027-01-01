# 技能

[English](../skills.md)

技能是 psi 按需加载的说明文件。系统提示词列出可用技能的名称、描述和路径，不包含正文。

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
| `name` | 是 | 引用名，例如 `/skill:pdf-report` |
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
- 为兼容 Pi 而解析 `enableSkillCommands`，但它在 psi 中不生效。`/skill:<name>` 的补全和提示词引用不受该值影响。

`--no-skills` 在本次运行禁用技能发现。只有信任工作区后才加载项目路径。

## 使用技能

```text
请总结 notes/2026-01.md（使用 /skill:pdf-report）。
```

将 `/skill:name` 放在提示词开头、空白之后，或 ASCII 左括号 `(`、`[`、`{` 之后。名称后可接句子标点。引号、行内代码、围栏代码块和转义的斜杠使引用保留为字面文本。无效名称、路径和 URL 不加载技能。

psi 先发送原始提示词，再按首次引用顺序将各个可用技能的指令作为独立的用户消息发送。同一名称在一条提示词中只加载一次。技能正文不触发进一步加载。开头的引用也遵循相同规则：名称之后的文字是原提示词的一部分，不是技能的参数。

记录区先显示原提示词，再显示折叠的技能块：

```text
› 请总结 notes/2026-01.md（使用 /skill:pdf-report）。
[skill] pdf-report (ctrl+o to expand)
```

`Ctrl+O` 展开或折叠技能块、shell 输出和网页卡片，不发送请求。重启时恢复折叠。

## 可用范围与警告

引用适用于终端提示词、引导消息、后续消息、命令行位置参数、RPC 的 `prompt` 和 Phi 附件提示词。项目授权和本地文件大小限制仍适用。psi 不从网络抓取技能。每条提示词可引用任意数量的已发现技能，但提示词和指令合计必须放得进模型的上下文。

技能未知、不可读或超过 256 KiB 时，psi 跳过该技能，仍发送原提示词和其他可用技能。每个不可用的名称只警告一次。警告留在宿主记录区，或出现在 RPC 响应的 `data.warnings` 数组中，不进入模型上下文。Phi 单独提供的按名称调用功能仍拒绝不可用技能。

## 历史与恢复

psi 在同一条会话记录中保存原始提示词和技能指令快照，每个快照都是完整的 `<skill …>` 块。编辑器召回和记录搜索使用原始提示词。回放和重试使用已保存的快照，不重新读取文件。旧版读者可以显示提示词，但不一定加载快照。psi 仍显示与 Pi 兼容的旧技能块和 psi 的旧调用格式，不迁移已有会话。

运行期间，`Enter` 排入引导消息，`Alt+Enter` 排入后续消息。如果排队的提示词尚未持久保存，取消或运行失败可将原始文字放回草稿。`/dequeue` 也可取回排队的文字。重新提交时，psi 重新读取技能文件。超过 256 KiB 草稿上限而放不下的未交付消息完整保留在内存中，可用 `/dequeue` 取回。切换会话或退出前请先取回。

如果某项匹配的技能尚未进入上下文，模型也可以用 `read` 读取对应文件，前提是该工具可用。

## 不支持的功能

没有技能安装器、软件包分发或远程抓取。技能是本地文件。见[限制](limitations.md)。
