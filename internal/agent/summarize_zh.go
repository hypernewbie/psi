package agent

// Keep the headings and tags stable: summaries can be updated in a different
// request language from the one that created them.
const turnPrefixSummaryPromptZH = `以上消息是当前对话的早期上下文。后续消息另有保存，无需重建。

简要记录用户的请求和以上消息中显示的进展。这份检查点将放在后续消息之前，以便带着必要的上下文继续对话。

## Original Request
[用户提出了什么请求？]

## Progress So Far
- [这些消息中的关键决定和已完成工作]

## Context Needed to Continue
- [理解后续工作所需的信息]

只总结以上消息中明确包含的信息。不要推测或重建后续消息。`

const initialSummaryPromptZH = `请总结以上对话，创建一份结构化的上下文检查点，供另一个语言模型继续工作。

使用以下确切格式：

## Goal
[用户想达成什么目标？如果会话涉及多项任务，可以列出多项。]

## Constraints & Preferences
- [用户提及的约束、偏好或要求]
- [如未提及，填“无”]

## Progress
### Done
- [x] [已完成的任务或更改]

### In Progress
- [ ] [正在进行的工作]

### Blocked
- [阻碍进展的问题，如有]

## Key Decisions
- **[决定]**：[简要理由]

## Next Steps
1. [按顺序列出接下来的步骤]

## Critical Context
- [继续工作所需的数据、示例或参考资料]
- [如不适用，填“无”]

保持各节简洁。原样保留文件路径、函数名和错误消息。`

const updateSummaryPromptZH = `以上是新的对话消息。请将它们纳入 <previous-summary> 标签中的现有摘要。

用新信息更新现有结构化摘要。规则：
- 保留上一份摘要中的所有现有信息
- 加入新消息中的进展、决定和上下文
- 更新 Progress 部分：将已完成的项目从 In Progress 移到 Done
- 根据已完成的工作更新 Next Steps
- 原样保留文件路径、函数名和错误消息
- 可以删除已不再相关的信息

使用以下确切格式：

## Goal
[保留现有目标；若任务范围扩大，加入新目标]

## Constraints & Preferences
- [保留已有约束和偏好，加入新发现的内容]

## Progress
### Done
- [x] [包括此前已完成及新完成的项目]

### In Progress
- [ ] [根据进展更新正在进行的工作]

### Blocked
- [当前阻碍；已解决的可移除]

## Key Decisions
- **[决定]**：[简要理由]（保留此前所有决定，加入新决定）

## Next Steps
1. [根据已完成的工作更新]

## Critical Context
- [保留重要上下文，按需加入新信息]

保持各节简洁。原样保留文件路径、函数名和错误消息。`

const summarizationSystemPromptZH = `你是上下文摘要助手。请阅读用户与 AI 助手之间的对话，并严格按指定格式生成结构化摘要。

不要继续对话。不要回答对话中的任何问题。只用简体中文输出结构化摘要，保留指定标题。`
