package app

import (
	"context"
	"errors"
	"strings"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/tools"
)

const subagentReportToolName = "agent_report"

type subagentWorker struct {
	id       string
	language string
	writer   *subagentFrameWriter
	stop     *subagentWorkerStop
}

func (w *subagentWorker) finalOutcome(ctx context.Context, store *session.Store, submitErr error) (string, string, string) {
	status, reason := w.stop.state()
	if status == "" {
		switch ctx.Err() {
		case context.DeadlineExceeded:
			return subagentStatusFailed, "", "worker deadline exceeded"
		case context.Canceled:
			return subagentStatusCancelled, "", "worker cancelled"
		}
	}
	switch status {
	case subagentStatusFailed:
		if reason == "" {
			reason = "worker failed"
		}
		return subagentStatusFailed, "", reason
	case subagentStatusCancelled:
		if reason == "" {
			reason = "worker cancelled"
		}
		return subagentStatusCancelled, "", reason
	}
	if submitErr != nil {
		return subagentStatusFailed, "", submitErr.Error()
	}
	answer, err := subagentFinalAnswer(store)
	if err != nil {
		return subagentStatusFailed, "", err.Error()
	}
	return subagentStatusCompleted, answer, ""
}

func subagentFinalAnswer(store *session.Store) (string, error) {
	projection, err := store.Projection()
	if err != nil {
		return "", errors.New("worker produced no readable transcript")
	}
	last := session.LastConversationalMessage(projection.Flat)
	if last == nil || last.Role != "assistant" || last.Assistant == nil {
		return "", errors.New("worker produced no final answer")
	}
	if session.IsFailureAssistant(*last) {
		return "", errors.New("worker ended without a final answer")
	}
	if last.Assistant.StopReason != "stop" {
		return "", errors.New("worker ended without a completed response")
	}
	var text strings.Builder
	for _, block := range last.Assistant.Content {
		switch block.Type {
		case "text":
			if block.Text != nil {
				text.WriteString(block.Text.Text)
			}
		case "thinking":
		case "toolCall":
			return "", errors.New("worker final response contains tool calls")
		}
	}
	answer := text.String()
	if strings.TrimSpace(answer) == "" {
		return "", errors.New("worker final answer is empty")
	}
	return answer, nil
}

func (w *subagentWorker) report(_ context.Context, invocation tools.Invocation) tools.Result {
	text, ok := invocation.Arguments["text"].(string)
	if !ok || strings.TrimSpace(text) == "" || len(invocation.Arguments) != 1 {
		return tools.Result{
			IsError: true,
			Content: []tools.Block{{Type: "text", Text: subagentReportResultText(w.language, "invalid")}},
		}
	}
	frame := subagentReportFrame{Type: subagentFrameReport, ID: w.id, Text: text}
	if err := w.writer.writeJSON(frame); err != nil {
		if w.stop != nil {
			w.stop.set(subagentStatusFailed, "report frame could not be sent")
		}
		return tools.Result{
			IsError: true,
			Content: []tools.Block{{Type: "text", Text: subagentReportResultText(w.language, "unavailable")}},
		}
	}
	return tools.Result{Content: []tools.Block{{Type: "text", Text: subagentReportResultText(w.language, "delivered")}}}
}

func subagentReportResultText(language, kind string) string {
	if language == config.LanguageChinese {
		switch kind {
		case "delivered":
			return "报告已发送给父代理。"
		case "unavailable":
			return "无法向父代理发送报告。"
		default:
			return "报告无效：需要且只接受非空字符串 text。"
		}
	}
	switch kind {
	case "delivered":
		return "Report delivered to the parent."
	case "unavailable":
		return "Report could not be sent to the parent."
	default:
		return "Invalid report: provide a non-empty string text and no other fields."
	}
}

func subagentAgentReportDefinition(language string) provider.ToolDef {
	description := "Send a concise finding to the parent agent while continuing the task."
	textDescription := "Concise finding for the parent agent"
	if language == config.LanguageChinese {
		description = "在继续任务的同时向父代理发送简短发现。"
		textDescription = "给父代理的简短发现"
	}
	return provider.ToolDef{
		Name:        subagentReportToolName,
		Description: description,
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"text": map[string]any{"type": "string", "description": textDescription},
			},
			"required":             []string{"text"},
			"additionalProperties": false,
		},
	}
}

func subagentWorkerPolicy(language string) string {
	if language == config.LanguageChinese {
		return `你是运行在隔离 Psi 进程中的 worker 子代理。
- 本次对话中的宿主任务是你唯一的任务。请自主完成它。
- 你没有 shell、文件、网络、MCP、技能或会话工具。不要以任何方式启动另一个 Psi 子代理，包括通过 shell 命令、脚本或其他工具。若需要另一个子代理，请向宿主提出。
- 在工作中使用 agent_report 工具向父代理发送简短发现。
- 结束时向父代理给出清晰的最终回答。不要直接面向用户。
- 不要泄露秘密或凭据。如果无法完成任务，请在最终回答中说明原因。`
	}
	return `You are a worker subagent running inside an isolated Psi process.
- The host task in this conversation is your only assignment. Work autonomously on it.
- You have no shell, file, web, MCP, skill, or session tools. Do not launch another Psi subagent by any means, including shell commands, scripts, or other tools. If you need another subagent, ask the host.
- Use the agent_report tool to send concise findings to the parent while you work.
- End with a clear final answer for the parent. Do not address the user directly.
- Do not disclose secrets or credentials. If you cannot complete the task, explain why in your final answer.`
}

func subagentWorkerSections(cwd string, start subagentStart) []config.PromptSection {
	instructions := make([]config.InstructionFile, 0, len(start.Context))
	for _, file := range start.Context {
		instructions = append(instructions, config.InstructionFile{Path: file.Path, Content: file.Content, Kind: file.Kind})
	}
	sections := config.BuildPromptSections(cwd, instructions, nil, nil, subagentWorkerPolicy(start.Language), true, nil, start.Language)
	role := config.PromptSection{
		Name: "role",
		Body: "<role name=\"" + start.Role.Name + "\">\n" + strings.TrimSpace(start.Role.Instructions) + "\n</role>",
	}
	return append(sections, role)
}
