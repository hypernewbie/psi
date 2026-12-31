package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/tools"
)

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
	go func() {
		defer close(inputDone)
		readSubagentInput(transport.in, input, stop)
	}()
	defer func() {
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
	client, err := newSubagentCompletionsClient(result.model)
	if err != nil {
		return fmt.Errorf("create worker client: %w", err)
	}
	defer client.CloseIdle()

	if err := writer.writeJSON(subagentAcceptedFrame{Type: subagentFrameAccepted, ID: start.ID}); err != nil {
		return fmt.Errorf("write accepted frame: %w", err)
	}

	worker := &subagentWorker{id: start.ID, language: start.Language, writer: writer, stop: stop}

	loop := agent.New(store, tools.NewRegistry(cwd), client, nil)
	cfg := agent.Config{
		Model:    result.model,
		Thinking: provider.ClampThinkingLevel(result.model, start.Thinking),
		Tools:    []provider.ToolDef{subagentAgentReportDefinition(start.Language)},
		System:   prompt,
		Sections: sections,
		Language: start.Language,
		InternalTools: map[string]agent.InternalToolHandler{
			subagentReportToolName: worker.report,
		},
		RetryAttempts: 0,
	}
	submitErr := loop.SubmitContent(ctx, agent.UserInput{Content: start.Task, Display: start.Task}, cfg)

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
