package app

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/tools"
)

const subagentReportToolName = "agent_report"

type subagentStartResult struct {
	start      subagentStart
	model      provider.ModelMeta
	receivedAt time.Time
	err        error
}

type subagentFrameWriter struct {
	mu     sync.Mutex
	w      io.Writer
	broken error
}

func (w *subagentFrameWriter) writeJSON(frame any) error {
	data, err := encodeSubagentFrame(frame)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.broken != nil {
		return w.broken
	}
	if out, ok := w.w.(rpcDeadlineWriter); ok {
		if err := out.SetWriteDeadline(time.Now().Add(rpcFrameTimeout)); err != nil {
			w.broken = fmt.Errorf("set worker write deadline: %w", err)
			return w.broken
		}
		defer func() { _ = out.SetWriteDeadline(time.Time{}) }()
	}
	for len(data) > 0 {
		n, err := w.w.Write(data)
		if err != nil {
			w.broken = err
			return err
		}
		if n <= 0 {
			w.broken = io.ErrShortWrite
			return w.broken
		}
		data = data[n:]
	}
	return nil
}

type subagentWorkerStop struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	status string
	reason string
}

func (s *subagentWorkerStop) setCancel(cancel context.CancelFunc) {
	s.mu.Lock()
	s.cancel = cancel
	stopped := s.status != ""
	s.mu.Unlock()
	if stopped {
		cancel()
	}
}

func (s *subagentWorkerStop) set(status, reason string) {
	s.mu.Lock()
	if s.status != "" {
		s.mu.Unlock()
		return
	}
	s.status, s.reason = status, reason
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *subagentWorkerStop) state() (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status, s.reason
}

type subagentWorker struct {
	id       string
	language string
	writer   *subagentFrameWriter
	stop     *subagentWorkerStop
}

// runSubagentWorkerMode is the restricted internal worker entry point. It
// touches no profile, login, bridge, MCP, session store or terminal.
func runSubagentWorkerMode() error {
	// Inherited pipes are not necessarily pollable os.Files. Reuse only the
	// interruptible stdio layer, not the public RPC runner or encoder.
	transport, err := openRPCTransport()
	if err != nil {
		return fmt.Errorf("open worker stdio: %w", err)
	}
	defer transport.Close()
	return runSubagentWorker(transport)
}

// runSubagentWorker runs one private JSONL worker session and joins its input
// reader before the caller can release the transport.
func runSubagentWorker(transport *rpcTransport) error {
	started := time.Now()
	writer := &subagentFrameWriter{w: transport.out}
	if err := writer.writeJSON(subagentReadyFrame{Type: subagentFrameReady, Version: subagentProtocolVersion}); err != nil {
		return fmt.Errorf("write ready frame: %w", err)
	}

	input := make(chan subagentStartResult, 1)
	inputDone := make(chan struct{})
	stop := &subagentWorkerStop{}
	corrections := &subagentCorrectionInbox{writer: writer}
	inputCtx, cancelInput := context.WithCancel(context.Background())
	client := &subagentPipeProvider{writer: writer, reply: make(chan subagentInferenceReply)}
	go func() {
		defer close(inputDone)
		readSubagentInput(inputCtx, transport.in, input, stop, client, corrections)
	}()
	defer func() {
		cancelInput()
		transport.InterruptInput()
		<-inputDone
	}()

	startupTimer := time.NewTimer(time.Until(started.Add(subagentMaxDeadline)))
	var result subagentStartResult
	select {
	case result = <-input:
		startupTimer.Stop()
	case <-startupTimer.C:
		return errors.New("worker startup deadline exceeded")
	}
	if errors.Is(result.err, io.EOF) {
		return errors.New("worker input closed before start")
	}
	if result.err != nil {
		return result.err
	}

	start := result.start
	deadline := subagentDeadline(started, result.receivedAt, start.DeadlineMs)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	stop.setCancel(cancel)
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("resolve worker directory: %w", err)
	}
	sections := subagentWorkerSections(cwd, start)
	prompt := config.RenderSections(sections)
	store, err := session.New(session.OpenOptions{Cwd: cwd, Persist: false})
	if err != nil {
		return fmt.Errorf("create worker session: %w", err)
	}

	worker := &subagentWorker{id: start.ID, language: start.Language, writer: writer, stop: stop}

	registry := tools.NewRegistry(cwd)
	registry.Read.BlockImages = true
	loop := agent.New(store, registry, client, nil)
	corrections.mu.Lock()
	corrections.loop = loop
	corrections.mu.Unlock()
	if err := writer.writeJSON(subagentAcceptedFrame{Type: subagentFrameAccepted, ID: start.ID}); err != nil {
		return fmt.Errorf("write accepted frame: %w", err)
	}
	cfg := agent.Config{
		Model:    result.model,
		Thinking: start.Thinking,
		Tools:    subagentWorkerTools(start),
		System:   prompt,
		Sections: sections,
		Language: start.Language,
		InternalTools: map[string]agent.InternalToolHandler{
			subagentReportToolName: worker.report,
		},
		RetryAttempts: 0,
	}
	submitErr := loop.SubmitContent(ctx, agent.UserInput{Content: start.Task, Display: start.Task}, cfg)

	corrections.seal()
	status, text, reason := worker.finalOutcome(ctx, store, submitErr)
	final := subagentFinalFrame{Type: subagentFrameFinal, ID: worker.id, Status: status, Text: text, Error: reason}
	if err := writer.writeJSON(final); err != nil {
		if status == subagentStatusCompleted {
			return fmt.Errorf("write final frame: %w", err)
		}
		return errors.New(reason)
	}
	if status != subagentStatusCompleted {
		if reason == "" {
			reason = "worker failed"
		}
		return errors.New(reason)
	}
	return nil
}

func subagentDeadline(started, now time.Time, deadlineMs int64) time.Time {
	limit := started.Add(subagentMaxDeadline)
	if deadlineMs <= 0 {
		return limit
	}
	requested := now.Add(time.Duration(deadlineMs) * time.Millisecond)
	if requested.Before(limit) {
		return requested
	}
	return limit
}

func readSubagentInput(ctx context.Context, r io.Reader, start chan<- subagentStartResult, stop *subagentWorkerStop, client *subagentPipeProvider, corrections *subagentCorrectionInbox) {
	reader := bufio.NewReaderSize(r, 64<<10)
	first := readSubagentStartResult(reader)
	client.id = first.start.ID
	start <- first
	if first.err != nil {
		return
	}
	for {
		line, err := readSubagentLine(reader, subagentMaxFrameBytes)
		if errors.Is(err, io.EOF) {
			stop.set(subagentStatusCancelled, "parent closed input")
			return
		}
		if err == nil {
			err = dispatchSubagentParentFrame(ctx, line, client, corrections)
		}
		if err != nil {
			stop.set(subagentStatusFailed, "invalid or interrupted parent input")
			return
		}
	}
}

func readSubagentStartResult(reader *bufio.Reader) subagentStartResult {
	line, err := readSubagentLine(reader, subagentMaxFrameBytes)
	if err != nil {
		return subagentStartResult{err: err}
	}
	receivedAt := time.Now()
	start, model, err := decodeSubagentStartLine(line)
	if err != nil {
		return subagentStartResult{err: err}
	}
	return subagentStartResult{start: start, model: model, receivedAt: receivedAt}
}

func readSubagentLine(reader *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		fragment, err := reader.ReadSlice('\n')
		if len(line)+len(fragment) > limit {
			return nil, subagentProtocolError("input frame exceeds limit")
		}
		line = append(line, fragment...)
		switch {
		case err == nil:
			return line, nil
		case errors.Is(err, bufio.ErrBufferFull):
		default:
			if errors.Is(err, io.EOF) {
				if len(line) == 0 {
					return nil, io.EOF
				}
				return nil, subagentProtocolError("input stream ended inside a frame")
			}
			return nil, err
		}
	}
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
		return subagentStatusFailed, "", "researcher did not complete its assignment"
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

func subagentWorkerTools(start subagentStart) []provider.ToolDef {
	return append(tools.DefinitionsForLanguage(start.Policy.Tools, start.Language), subagentAgentReportDefinition(start.Language))
}

func subagentWorkerPolicy(language string, grant []string) string {
	if language == config.LanguageChinese {
		files := "你没有文件工具。"
		if len(grant) != 0 {
			files = "你只能使用获准的文件工具：" + strings.Join(grant, ", ") + "。未列出的文件工具不可用。"
		}
		return `你是运行在隔离 Psi 进程中的 worker 子代理。
- 本次对话中的宿主任务是你唯一的任务。请自主完成它。
- ` + files + `你没有 shell、网络、MCP、技能或会话工具。不要以任何方式启动另一个 Psi 子代理，包括通过 shell 命令、脚本或其他工具。若需要另一个子代理，请向宿主提出。
- 在工作中使用 agent_report 工具向父代理发送简短发现。
- 结束时向父代理给出清晰的最终回答。不要直接面向用户。
- 不要泄露秘密或凭据。如果无法完成任务，请在最终回答中说明原因。`
	}
	files := "You have no file tools."
	if len(grant) != 0 {
		files = "You may use only these granted file tools: " + strings.Join(grant, ", ") + ". Unlisted file tools are unavailable."
	}
	return `You are a worker subagent running inside an isolated Psi process.
- The host task in this conversation is your only assignment. Work autonomously on it.
- ` + files + ` You have no shell, web, MCP, skill, or session tools. Do not launch another Psi subagent by any means, including shell commands, scripts, or other tools. If you need another subagent, ask the host.
- Use the agent_report tool to send concise findings to the parent while you work.
- End with a clear final answer for the parent. Do not address the user directly.
- Do not disclose secrets or credentials. If you cannot complete the task, explain why in your final answer.`
}

func subagentWorkerSections(cwd string, start subagentStart) []config.PromptSection {
	instructions := make([]config.InstructionFile, 0, len(start.Context))
	for _, file := range start.Context {
		instructions = append(instructions, config.InstructionFile{Path: file.Path, Content: file.Content, Kind: file.Kind})
	}
	sections := config.BuildPromptSections(cwd, instructions, nil, nil, subagentWorkerPolicy(start.Language, start.Policy.Tools), true, nil, start.Language)
	role := config.PromptSection{
		Name: "role",
		Body: "<role name=\"" + start.Role.Name + "\">\n" + strings.TrimSpace(start.Role.Instructions) + "\n</role>",
	}
	return append(sections, role)
}
