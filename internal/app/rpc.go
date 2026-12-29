package app

// Headless JSONL mode for `psi --mode rpc`: a scripting utility, not a chat
// backend. One child with piped stdio speaks pi's line protocol: commands in
// on stdin, responses and events out on stdout.
//
// Only the run-and-control subset is implemented: prompt, abort, bash,
// abort_bash, get_state, get_available_models, set_model,
// get_available_thinking_levels, set_thinking_level, compact, and
// get_session_stats. Conversation management (new sessions, display names,
// skill menus) is chat chrome and answers pi's standard unknown error, like
// any other unimplemented command.
// Diagnostics go to stderr; stdout carries protocol only.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/mcp"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/skills"
)

// rpcScannerBuffer is the longest accepted stdin line: a 10 MiB JSONL bound.
const rpcScannerBuffer = 10 * 1024 * 1024

// rpcCommand is one stdin line. Only implemented fields are decoded; the
// rest of pi's command surface falls through to the unknown-command error.
type rpcCommand struct {
	ID                 *string         `json:"id"`
	Type               string          `json:"type"`
	Message            string          `json:"message"`
	StreamingBehavior  string          `json:"streamingBehavior"`
	Provider           string          `json:"provider"`
	ModelID            string          `json:"modelId"`
	Command            json.RawMessage `json:"command"`
	ExcludeFromContext json.RawMessage `json:"excludeFromContext"`
	Level              string          `json:"level"`
	CustomInstructions string          `json:"customInstructions"`
	// On is required by set_fast_mode; nil means the client omitted it.
	On *bool `json:"on"`
}

// rpcResponse is one stdout answer. The id echoes the command's when present;
// Like pi, id-less responses have no waiter, so every answer carries it through.
type rpcResponse struct {
	ID      *string `json:"id,omitempty"`
	Type    string  `json:"type"`
	Command string  `json:"command"`
	Success bool    `json:"success"`
	Data    any     `json:"data,omitempty"`
	Error   string  `json:"error,omitempty"`
}

func rpcOK(id *string, command string, data any) rpcResponse {
	return rpcResponse{ID: id, Type: "response", Command: command, Success: true, Data: data}
}

func rpcErr(id *string, command, message string) rpcResponse {
	return rpcResponse{ID: id, Type: "response", Command: command, Success: false, Error: message}
}

// rpcModel is the model object headless clients read: provider and id for
// identity, name for display with an ID fallback when the catalog has none.
type rpcModel struct {
	Provider string `json:"provider"`
	ID       string `json:"id"`
	Name     string `json:"name"`
}

func rpcModelName(models *config.ModelsFile, providerID, id string) string {
	if models != nil {
		if meta, err := models.SelectModel(providerID, id); err == nil && meta.Name != "" {
			return meta.Name
		}
	}
	return id
}

// rpcRunner owns one headless session: the store, the provider, a single
// persistent agent loop, and the locked stdout encoder. Commands run
// sequentially on the reader goroutine; only prompt submissions and agent
// events run beside it.
type rpcRunner struct {
	r    *runtime
	loop *agent.Loop

	mu            sync.Mutex
	encoder       *rpcEncoder
	transport     *rpcTransport
	outputFailed  atomic.Bool
	outputErr     error
	run           *rpcRunWorker
	shells        map[uint64]*rpcShellWorker
	shellQueue    []*rpcShellCompletion
	shellStateMu  sync.Mutex
	shellSeq      uint64
	shellRun      rpcShellRunFunc
	reservation   *rpcCompactReservation
	running       bool
	compactActive bool
	emitted       int
	streamOpen    bool
	toolIndex     int
	// shutdown closes when stdin ends or a termination signal arrives.
	// Admissions refuse once it closes; tests that drive handle directly
	// leave it nil, which never reads as shut down.
	shutdown chan struct{}
}

// rpcRunWorker tracks one prompt submission. done closes after durable
// settlement and the terminal run frame, never before.
type rpcRunWorker struct {
	done   chan struct{}
	cancel context.CancelFunc
}

// rpcCompactReservation owns the runner from compact admission until its
// terminal response. The worker waits for the outgoing run, then compacts
// unless the reservation is cancelled while it waits.
type rpcCompactReservation struct {
	id     *string
	cfg    agent.Config
	focus  string
	ctx    context.Context
	done   chan struct{}
	cancel context.CancelFunc
	// Set by the worker's event sink, before any queued turn runs.
	summaryFinished bool
	committed       bool
}

func (s *rpcRunner) emit(v any) {
	if s.encoder == nil {
		return
	}
	_ = s.encoder.Encode(v)
}

// failTransport records a fatal stdout failure, stops intake, and cancels
// owned work. It never waits for a worker: the encoder may call it from the
// goroutine that would have to settle.
func (s *rpcRunner) failTransport(err error) {
	if err == nil {
		return
	}
	s.outputFailed.Store(true)
	s.mu.Lock()
	if s.outputErr == nil {
		s.outputErr = err
	}
	s.mu.Unlock()
	s.stopIntake()
}

// stopIntake is safe from any goroutine, including the encoder that detected
// an output failure. Only the dispatcher joins workers and closes endpoints.
func (s *rpcRunner) stopIntake() {
	s.mu.Lock()
	if s.shutdown != nil {
		select {
		case <-s.shutdown:
		default:
			close(s.shutdown)
		}
	}
	s.mu.Unlock()
	s.cancelActive()
	s.cancelShells()
	s.transport.InterruptInput()
}

func (s *rpcRunner) transportError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.outputErr
}

// runConfig copies the live configuration for one agent run. Dynamic content
// is refreshed per request, the same way the terminal loop refreshes it.
func (s *rpcRunner) runConfig() agent.Config {
	r := s.r
	cfg := r.cfg
	// Fast mode can change between runs, so the live setting, not the copy
	// configure made at startup, decides the next request's tier.
	cfg.ServiceTier = r.currentServiceTier()
	language := effectivePromptLanguage(r.options, r.settings)
	cfg.Language = language
	selectedDefinitions := r.selectedToolDefinitions(language)
	basePrompt, baseSections := r.prompt, r.sections
	mcpManager := r.mcpManager()
	var mcpToolsAtRequest []mcp.Tool
	cfg.DynamicConfig = func() (string, []config.PromptSection, []provider.ToolDef) {
		definitions := append([]provider.ToolDef(nil), selectedDefinitions...)
		if r.syncboardAvailable() {
			definitions = append(definitions, syncboardToolDefinition(language))
		}
		definitions = append(definitions, readSessionToolDefinition(language))
		var mcpDefinitions []provider.ToolDef
		mcpToolsAtRequest, mcpDefinitions = requestMCPSnapshot(mcpManager)
		definitions = append(definitions, mcpDefinitions...)
		if len(mcpToolsAtRequest) == 0 {
			return basePrompt, baseSections, definitions
		}
		sections := mcpSections(baseSections, mcpToolsAtRequest, language)
		return config.RenderSections(sections), sections, definitions
	}
	cfg.ConcurrentTools = func(name string) (agent.InternalToolHandler, bool) {
		return concurrentMCPTool(mcpManager, mcpToolsAtRequest, name)
	}
	cfg.SessionPagingAvailable = true
	cfg.InternalTools = map[string]agent.InternalToolHandler{
		syncboardToolName:   r.syncboardInternalHandler,
		readSessionToolName: r.readSessionHandler,
	}
	for name, handler := range r.webHandlers() {
		cfg.InternalTools[name] = handler
	}
	return cfg
}

// isRunning reports whether a model turn owns the loop right now.
func (s *rpcRunner) isRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

func (s *rpcRunner) pendingCount() int {
	return len(s.loop.PendingSteering()) + len(s.loop.PendingFollowUp())
}

// sink translates the agent event stream to pi-compatible JSONL events. It
// runs on agent goroutines, so every write takes the encoder lock.
func (s *rpcRunner) sink(ev event.Event) {
	switch ev.Type {
	case event.RunStart:
		s.emit(map[string]any{"type": "agent_start"})
	case event.SteeringDelivered, event.FollowUpDelivered:
		s.userMessage(ev.Text)
	case event.AssistantStart:
		s.sweepDurable()
		s.emit(map[string]any{"type": "message_start", "message": map[string]any{"role": "assistant", "content": []any{}}})
	case event.TextDelta:
		if ev.Text == "" {
			return
		}
		s.mu.Lock()
		if !s.streamOpen {
			s.streamOpen = true
			s.toolIndex = 0
		}
		s.mu.Unlock()
		s.emit(map[string]any{
			"type":  "message_update",
			"usage": map[string]any{},
			"assistantMessageEvent": map[string]any{
				"type": "text_delta", "contentIndex": 0, "delta": ev.Text,
			},
		})
	// event.ThinkingDelta is intentionally ignored: RPC mode carries visible
	// assistant text only, and reasoning deltas are out of scope.
	case event.ToolStart:
		s.sweepDurable()
		s.mu.Lock()
		if !s.streamOpen {
			s.streamOpen = true
			s.toolIndex = 0
		}
		index := s.toolIndex
		s.toolIndex++
		s.mu.Unlock()
		s.emit(map[string]any{
			"type":  "message_update",
			"usage": map[string]any{},
			"assistantMessageEvent": map[string]any{
				"type": "toolcall_start", "contentIndex": index,
				"id": ev.ToolCallID, "toolName": ev.ToolName,
			},
		})
	case event.ToolEnd:
		s.emit(map[string]any{
			"type":  "message_update",
			"usage": map[string]any{},
			"assistantMessageEvent": map[string]any{
				"type": "toolcall_end", "contentIndex": 0,
				"id": ev.ToolCallID, "toolName": ev.ToolName,
			},
		})
	case event.Retry:
		s.emit(map[string]any{
			"type": "auto_retry_start", "attempt": ev.RetryAttempt,
			"maxAttempts": ev.RetryMaximum, "delayMs": ev.RetryDelayMs,
			"errorMessage": ev.RetryClass,
		})
	case event.AutoRetryStart:
		// Pi emits the failed response's message_end before auto_retry_start.
		s.publishOmittedAttempt(ev.CommittedID)
		s.emit(map[string]any{
			"type": "auto_retry_start", "attempt": ev.RetryAttempt,
			"maxAttempts": ev.RetryMaximum, "delayMs": ev.RetryDelayMs,
			"errorMessage": ev.Text,
		})
	case event.AutoRetryEnd:
		// Pi emits message_end for the response that ended the retries before
		// auto_retry_end. That response is durable already, so publish it now
		// instead of at the next sweep.
		s.sweepDurable()
		end := map[string]any{"type": "auto_retry_end", "success": ev.Err == nil, "attempt": ev.RetryAttempt}
		if ev.Err != nil {
			end["finalError"] = ev.Err.Error()
		}
		s.emit(end)
	case event.ServiceTierDowngraded:
		// The provider served a Fast request at the standard tier; the client
		// is told, as the terminal is, instead of the reply passing as Fast.
		s.emit(map[string]any{"type": "fast_mode_downgraded", "message": ev.Text})
	case event.SummarizationRetryScheduled:
		s.emit(map[string]any{
			"type": "summarization_retry_scheduled", "attempt": ev.RetryAttempt,
			"maxAttempts": ev.RetryMaximum, "delayMs": ev.RetryDelayMs,
			"errorMessage": ev.Text,
		})
	case event.SummarizationRetryAttemptStart:
		s.emit(map[string]any{"type": "summarization_retry_attempt_start", "source": "compaction", "reason": rpcCompactionReason(ev.State)})
	case event.SummarizationRetryFinished:
		s.emit(map[string]any{"type": "summarization_retry_finished"})
	case event.CompactionStart:
		s.mu.Lock()
		s.compactActive = true
		s.mu.Unlock()
		s.sweepDurable()
		s.emit(map[string]any{"type": "compaction_start", "reason": rpcCompactionReason(ev.State)})
	case event.CompactionEnd:
		s.mu.Lock()
		s.compactActive = false
		res := s.reservation
		s.mu.Unlock()
		manual := ev.State == event.CompactionManual
		if manual && res != nil {
			res.summaryFinished = true
			res.committed = ev.Err == nil
		}
		if ev.Err == nil {
			if proj, err := s.r.store.Projection(); err == nil {
				s.emitted = len(proj.Flat)
			}
		}
		result := map[string]any{"type": "compaction_end", "reason": rpcCompactionReason(ev.State), "aborted": manual && errors.Is(ev.Err, context.Canceled)}
		if ev.Err != nil {
			result["errorMessage"] = ev.Err.Error()
		} else {
			result["result"] = map[string]any{}
		}
		s.emit(result)
	}
}

func rpcCompactionReason(state string) string {
	switch state {
	case event.CompactionManual, event.CompactionThreshold, event.CompactionOverflow:
		return state
	case event.CompactionAdaptive, event.CompactionEndTurn:
		return event.CompactionThreshold
	default:
		return event.CompactionManual
	}
}

// sweepDurable publishes every newly stored assistant and tool message as a
// start/end pair. User messages are published optimistically at submission,
// so the sweep covers only model-side records and each one exactly once.
func (s *rpcRunner) sweepDurable() {
	proj, err := s.r.store.Projection()
	if err != nil {
		return
	}
	for s.emitted < len(proj.Flat) {
		msg := proj.Flat[s.emitted]
		s.emitted++
		if msg.Role != "assistant" && msg.Role != "toolResult" {
			continue
		}
		body := rpcMessageBody(msg)
		if body == nil {
			continue
		}
		if msg.Role != "assistant" {
			s.emit(map[string]any{"type": "message_start", "message": body})
		}
		s.emit(map[string]any{"type": "message_end", "message": body})
	}
}

// rpcMessageBody is one durable message in pi's wire shape, or nil when it
// cannot be encoded.
func rpcMessageBody(msg session.AgentMessage) any {
	raw, err := json.Marshal(msg)
	if err != nil {
		return nil
	}
	var body any
	if json.Unmarshal(raw, &body) != nil {
		return nil
	}
	return body
}

// publishOmittedAttempt closes the failed response that an automatic retry
// just omitted from the projection. The durable sweep reads the projection,
// so it can no longer see this entry; it is read by ID instead. Its
// message_start already went out when the attempt began.
func (s *rpcRunner) publishOmittedAttempt(entryID string) {
	entry := s.r.store.GetEntry(entryID)
	if entry == nil {
		return
	}
	for _, msg := range session.EntryToContextMessages(entry) {
		if body := rpcMessageBody(msg); body != nil {
			s.emit(map[string]any{"type": "message_end", "message": body})
		}
	}
}

// userMessage publishes one caller-side message immediately, the way Pi's
// agent emits message_start before the run and message_end at persistence.
func (s *rpcRunner) userMessage(text string) {
	body := map[string]any{"role": "user", "content": text, "timestamp": time.Now().UnixMilli()}
	s.emit(map[string]any{"type": "message_start", "message": body})
	s.emit(map[string]any{"type": "message_end", "message": body})
}

// expandSkill expands a /skill:name invocation into Pi's skill block.
// Non-skill text passes through unchanged. Expansion failures are returned so
// the prompt is refused before any user event, queue, store, or provider call.
func (s *rpcRunner) expandSkill(text string) (string, error) {
	if !strings.HasPrefix(text, "/skill:") {
		return text, nil
	}
	rest := strings.TrimSpace(strings.TrimPrefix(text, "/skill:"))
	name, args := rest, ""
	if i := strings.IndexAny(rest, " \t"); i >= 0 {
		name, args = rest[:i], strings.TrimSpace(rest[i+1:])
	}
	return skills.Invoke(s.r.skills, name, args)
}

// handle runs one command. Prompt is the one async exception: its response
// is the preflight disposition, never completion.
func (s *rpcRunner) handle(cmd rpcCommand) *rpcResponse {
	select {
	case <-s.shutdown:
		out := rpcErr(cmd.ID, cmd.Type, "Server is shutting down.")
		return &out
	default:
	}
	switch cmd.Type {
	case "prompt":
		return s.prompt(cmd)
	case "bash":
		return s.bash(cmd)
	case "abort_bash":
		return s.abortBash(cmd)
	case "abort":
		s.cancelActive()
		out := rpcOK(cmd.ID, "abort", nil)
		return &out
	case "get_state":
		return s.getState(cmd)
	case "get_available_models":
		out := rpcOK(cmd.ID, "get_available_models", map[string]any{"models": rpcAvailableModels(s.r)})
		return &out
	case "set_model":
		return s.setModel(cmd)
	case "get_available_thinking_levels":
		out := rpcOK(cmd.ID, "get_available_thinking_levels", map[string]any{"levels": provider.SupportedThinking(s.r.cfg.Model)})
		return &out
	case "set_thinking_level":
		return s.setThinking(cmd)
	case "set_fast_mode":
		return s.setFastMode(cmd)
	case "compact":
		return s.compact(cmd)
	case "get_session_stats":
		return s.sessionStats(cmd)
	case "extension_ui_response":
		// No extension UI channel exists headlessly; the response has no waiter.
		return nil
	default:
		out := rpcErr(cmd.ID, cmd.Type, "Unknown command: "+cmd.Type)
		return &out
	}
}

func (s *rpcRunner) reportRunError(err error, aborted bool) {
	if err == nil {
		return
	}
	if aborted {
		// An abort can follow a failed edit, or the write that records
		// the interruption can fail. Only cancellation itself is silent.
		if !errors.Is(err, agent.ErrCheckpointEdit) {
			return
		}
		if errors.Is(err, context.Canceled) && s.r.store.WriteError() == nil {
			return
		}
	}
	s.emit(map[string]any{"type": "extension_error", "error": err.Error()})
}

// prompt validates synchronously, then submits on a goroutine so the command
// loop stays responsive to abort.
func (s *rpcRunner) prompt(cmd rpcCommand) *rpcResponse {
	if s.isCompacting() {
		out := rpcErr(cmd.ID, "prompt", "Cannot submit a prompt while compaction is in progress. Wait for compaction to finish and retry.")
		return &out
	}
	text, err := s.expandSkill(cmd.Message)
	if err != nil {
		out := rpcErr(cmd.ID, "prompt", err.Error())
		return &out
	}
	if strings.TrimSpace(text) == "" {
		out := rpcErr(cmd.ID, "prompt", "empty submission rejected")
		return &out
	}
	if s.r.authErr != nil {
		out := rpcErr(cmd.ID, "prompt", s.r.authErr.Error())
		return &out
	}
	if s.isRunning() {
		// Submission and settlement have small windows outside Loop.Running.
		// Do not accept a queue entry that the loop may never deliver.
		if !s.loop.Running() {
			out := rpcErr(cmd.ID, "prompt", "Agent is starting or settling; retry the prompt.")
			return &out
		}
		switch cmd.StreamingBehavior {
		case "followUp":
			s.loop.FollowUp(text)
		case "steer":
			s.loop.Steer(text)
		case "":
			out := rpcErr(cmd.ID, "prompt", "Agent is already processing. Specify streamingBehavior ('steer' or 'followUp') to queue the message.")
			return &out
		default:
			s.loop.Steer(text)
		}
		out := rpcOK(cmd.ID, "prompt", map[string]any{"disposition": "queued"})
		return &out
	}
	ctx, cancel := context.WithCancel(context.Background())
	cfg := s.runConfig()
	worker := &rpcRunWorker{done: make(chan struct{}), cancel: cancel}
	s.shellStateMu.Lock()
	if writeErr := s.r.store.WriteError(); writeErr != nil {
		s.shellStateMu.Unlock()
		cancel()
		out := rpcErr(cmd.ID, "prompt", writeErr.Error())
		return &out
	}
	// Project after the previous boundary append, under its admission fence.
	proj, err := s.r.store.Projection()
	if err != nil {
		s.shellStateMu.Unlock()
		cancel()
		out := rpcErr(cmd.ID, "prompt", err.Error())
		return &out
	}
	s.emitted = len(proj.Flat)
	s.mu.Lock()
	select {
	case <-s.shutdown:
		s.mu.Unlock()
		s.shellStateMu.Unlock()
		cancel()
		out := rpcErr(cmd.ID, "prompt", "Server is shutting down.")
		return &out
	default:
	}
	s.run, s.running = worker, true
	s.mu.Unlock()
	s.shellStateMu.Unlock()
	s.userMessage(text)
	go func() {
		if ctx.Err() == nil {
			err := s.loop.Submit(ctx, text, cfg)
			s.sweepDurable()
			s.reportRunError(err, ctx.Err() != nil)
		}
		s.emit(map[string]any{"type": "agent_settled", "aborted": ctx.Err() != nil})
		// Publish the terminal frame before allowing a new prompt. Hold the
		// shell boundary fence until the deferred appends are decided.
		s.shellStateMu.Lock()
		s.drainShellQueueLocked()
		cancel()
		s.mu.Lock()
		s.run, s.running = nil, false
		s.streamOpen, s.toolIndex = false, 0
		close(worker.done)
		s.mu.Unlock()
		s.shellStateMu.Unlock()
	}()
	out := rpcOK(cmd.ID, "prompt", map[string]any{"disposition": "started"})
	return &out
}

func (s *rpcRunner) isCompacting() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reservation != nil
}

// getState answers with the live runtime shape pi's wire format defines.
func (s *rpcRunner) getState(cmd rpcCommand) *rpcResponse {
	s.mu.Lock()
	running, compacting := s.running, s.reservation != nil
	s.mu.Unlock()
	r := s.r
	pending := s.pendingCount()
	var count int
	if proj, err := r.store.Projection(); err == nil {
		count = len(proj.Flat)
	}
	steering, followUp := r.settings.SteeringMode, r.settings.FollowUpMode
	if s.loop != nil {
		steering, followUp = s.loop.QueueModes()
	}
	data := map[string]any{
		"model": map[string]any{
			"provider": r.ov.Provider, "id": r.ov.Model,
			"name": rpcModelName(r.models, r.ov.Provider, r.ov.Model),
		},
		"thinkingLevel":         r.ov.Thinking,
		"isStreaming":           running,
		"isCompacting":          compacting,
		"steeringMode":          steering,
		"followUpMode":          followUp,
		"sessionFile":           r.store.File(),
		"sessionId":             r.store.Header().ID,
		"sessionName":           r.store.SessionName(),
		"autoCompactionEnabled": r.settings.Compaction.Enabled,
		"fastMode":              s.rpcFastMode(),
		"messageCount":          count,
		"pendingMessageCount":   pending,
	}
	out := rpcOK(cmd.ID, "get_state", data)
	return &out
}

// rpcAvailableModels enumerates the same selectable, credentialed catalog the
// bridge and /model offer, with display names for clients that list models.
func rpcAvailableModels(r *runtime) []rpcModel {
	var out []rpcModel
	if r.models == nil {
		return nil
	}
	for _, model := range r.usableModels() {
		name := model.option.Model.Name
		if name == "" {
			name = model.option.Model.ID
		}
		out = append(out, rpcModel{Provider: model.provider, ID: model.option.Model.ID, Name: name})
	}
	return out
}

// setModel switches the provider configuration synchronously: the command
// loop is already serialized, so no preparation worker is needed.
func (s *rpcRunner) setModel(cmd rpcCommand) *rpcResponse {
	s.shellStateMu.Lock()
	defer s.shellStateMu.Unlock()
	if s.shellActive() {
		out := rpcErr(cmd.ID, "set_model", "Cannot change model while a shell command is unsettled.")
		return &out
	}
	if s.isRunning() || s.isCompacting() || s.pendingCount() > 0 {
		out := rpcErr(cmd.ID, "set_model", "Cannot change model while a run is active or queued")
		return &out
	}
	r := s.r
	providerID, modelID := strings.TrimSpace(cmd.Provider), strings.TrimSpace(cmd.ModelID)
	if providerID == "" || modelID == "" {
		out := rpcErr(cmd.ID, "set_model", "Model not found: "+cmd.Provider+"/"+cmd.ModelID)
		return &out
	}
	if _, err := r.models.SelectModel(providerID, modelID); err != nil {
		out := rpcErr(cmd.ID, "set_model", "Model not found: "+providerID+"/"+modelID)
		return &out
	}
	if providerID == r.ov.Provider && modelID == r.ov.Model {
		out := rpcOK(cmd.ID, "set_model", rpcModel{Provider: providerID, ID: modelID, Name: rpcModelName(r.models, providerID, modelID)})
		return &out
	}
	next := r.ov
	next.Provider, next.Model = providerID, modelID
	next.ThinkingExplicit = false
	cand := *r
	cand.prov = nil
	if err := cand.configure(next); err != nil {
		out := rpcErr(cmd.ID, "set_model", err.Error())
		return &out
	}
	if cand.authErr != nil {
		cand.prov.CloseIdle()
		out := rpcErr(cmd.ID, "set_model", cand.authErr.Error())
		return &out
	}
	if _, err := r.store.AppendModelChange(cand.ov.Provider, cand.ov.Model); err != nil {
		cand.prov.CloseIdle()
		out := rpcErr(cmd.ID, "set_model", err.Error())
		return &out
	}
	if r.prov != nil {
		r.prov.CloseIdle()
	}
	r.ov, r.cfg, r.prov, r.authErr, r.reg = cand.ov, cand.cfg, cand.prov, cand.authErr, cand.reg
	s.loop = r.newLoop(s.sink)
	out := rpcOK(cmd.ID, "set_model", rpcModel{Provider: providerID, ID: modelID, Name: rpcModelName(r.models, providerID, modelID)})
	return &out
}

// setThinking changes the level for the live model. Thinking is per-request
// state, so no provider rebuild is needed.
func (s *rpcRunner) setThinking(cmd rpcCommand) *rpcResponse {
	s.shellStateMu.Lock()
	defer s.shellStateMu.Unlock()
	if s.shellActive() {
		out := rpcErr(cmd.ID, "set_thinking_level", "Cannot change thinking level while a shell command is unsettled.")
		return &out
	}
	if s.isRunning() || s.isCompacting() {
		out := rpcErr(cmd.ID, "set_thinking_level", "Cannot change thinking level while a run is active")
		return &out
	}
	r := s.r
	level := strings.TrimSpace(cmd.Level)
	if level == "" {
		out := rpcErr(cmd.ID, "set_thinking_level", "unsupported thinking level")
		return &out
	}
	// An unadvertised level is applied, not refused: the provider clamps it.
	if !provider.SupportsThinking(r.cfg.Model, level) {
		out := rpcErr(cmd.ID, "set_thinking_level", "unsupported thinking level: "+level)
		return &out
	}
	if level == r.ov.Thinking {
		out := rpcOK(cmd.ID, "set_thinking_level", nil)
		return &out
	}
	if _, err := r.store.AppendThinkingLevelChange(level); err != nil {
		out := rpcErr(cmd.ID, "set_thinking_level", err.Error())
		return &out
	}
	r.ov.Thinking = level
	r.cfg.Thinking = level
	out := rpcOK(cmd.ID, "set_thinking_level", nil)
	return &out
}

// setFastMode turns the session's Fast mode on or off: the same setting as
// /fast in the terminal, so the TUI shows it too when both drive one runtime.
// It is not a session entry and needs no run boundary; it reaches the next
// request, including a queued one. A model that takes no tier keeps the
// setting without sending it, which the answer's applies reports.
func (s *rpcRunner) setFastMode(cmd rpcCommand) *rpcResponse {
	if cmd.On == nil {
		out := rpcErr(cmd.ID, "set_fast_mode", "on must be true or false")
		return &out
	}
	tier := ""
	if *cmd.On {
		tier = provider.ServiceTierFast
	}
	s.r.setServiceTier(tier)
	out := rpcOK(cmd.ID, "set_fast_mode", map[string]any{"fastMode": s.rpcFastMode()})
	return &out
}

// rpcFastMode is the Fast mode view that get_state and set_fast_mode report:
// whether the session asks for the tier and whether the active model sends it.
func (s *rpcRunner) rpcFastMode() map[string]any {
	return map[string]any{
		"enabled": s.r.currentServiceTier() != "",
		"applies": provider.SupportsServiceTier(s.r.cfg.Model),
	}
}

// compact admits one explicit compaction and answers it from a worker, so
// the reader stays responsive while the compact owns the runner. The
// terminal response is the ownership release; no second compact is admitted
// before it. A compact admitted mid-run cancels that run first and the
// worker waits for it; the interrupted prompt is not replayed.
func (s *rpcRunner) compact(cmd rpcCommand) *rpcResponse {
	s.shellStateMu.Lock()
	defer s.shellStateMu.Unlock()
	if s.shellActive() {
		out := rpcErr(cmd.ID, "compact", "Cannot compact while a shell command is unsettled.")
		return &out
	}
	// Capture the response ID and the starting configuration before the
	// worker launches; the command value does not outlive admission.
	var id *string
	if cmd.ID != nil {
		held := *cmd.ID
		id = &held
	}
	ctx, cancel := context.WithCancel(context.Background())
	res := &rpcCompactReservation{id: id, cfg: s.runConfig(), focus: cmd.CustomInstructions, ctx: ctx, done: make(chan struct{}), cancel: cancel}
	s.mu.Lock()
	select {
	case <-s.shutdown:
		s.mu.Unlock()
		cancel()
		out := rpcErr(cmd.ID, "compact", "Server is shutting down.")
		return &out
	default:
	}
	if s.reservation != nil || s.compactActive {
		s.mu.Unlock()
		cancel()
		out := rpcErr(cmd.ID, "compact", "Cannot compact while compaction is in progress.")
		return &out
	}
	oldRun := s.run
	if s.running && oldRun == nil {
		// The settling window has no worker to wait for. Refuse instead of
		// starting a summary beside work that still owns the loop.
		s.mu.Unlock()
		cancel()
		out := rpcErr(cmd.ID, "compact", "Agent is starting or settling; retry the compact.")
		return &out
	}
	s.reservation = res
	s.mu.Unlock()
	if oldRun != nil {
		oldRun.cancel()
	}
	go s.compactWorker(res, oldRun)
	return nil
}

func (s *rpcRunner) compactWorker(res *rpcCompactReservation, oldRun *rpcRunWorker) {
	defer s.finishCompact(res)
	if oldRun != nil {
		<-oldRun.done
	}
	if res.ctx.Err() != nil {
		// An aborted reservation never starts a summary or emits its events.
		s.emit(rpcErr(res.id, "compact", "compaction aborted"))
		return
	}
	compactErr := s.loop.Compact(res.ctx, res.cfg, res.focus)
	if res.summaryFinished {
		aborted := errors.Is(compactErr, context.Canceled)
		if res.committed {
			// A queued turn is separate from the checkpoint. Its failure
			// must not turn a committed compact into a retryable failure.
			s.sweepDurable()
			s.reportRunError(compactErr, aborted)
		}
		s.emit(map[string]any{"type": "agent_settled", "aborted": aborted})
	}
	if compactErr != nil && !res.committed {
		s.emit(rpcErr(res.id, "compact", compactErr.Error()))
		return
	}
	s.emit(rpcOK(res.id, "compact", map[string]any{}))
}

// finishCompact releases ownership only after the terminal response was written.
func (s *rpcRunner) finishCompact(res *rpcCompactReservation) {
	res.cancel()
	s.mu.Lock()
	s.reservation = nil
	close(res.done)
	s.mu.Unlock()
}

// projectedSessionTokens anchors on provider-reported usage for the active
// projection, matching Pi's estimateProjectedContextTokens.
func projectedSessionTokens(r *runtime, proj *session.Projection) int {
	usage, usageID, hasUsage := r.store.LastContextUsage()
	return agent.ProjectedContextTokens(proj, r.cfg, usage, usageID, hasUsage)
}

// sessionStats answers with stored token accounting and a live context
// estimate for headless observability.
func (s *rpcRunner) sessionStats(cmd rpcCommand) *rpcResponse {
	r := s.r
	acc, err := r.store.Accounting()
	if err != nil {
		out := rpcErr(cmd.ID, "get_session_stats", err.Error())
		return &out
	}
	proj, err := r.store.Projection()
	if err != nil {
		out := rpcErr(cmd.ID, "get_session_stats", err.Error())
		return &out
	}
	data := map[string]any{
		"tokens": map[string]any{
			"input": acc.Usage.Input, "output": acc.Usage.Output,
			"cacheRead": acc.Usage.CacheRead, "cacheWrite": acc.Usage.CacheWrite,
		},
		"contextUsage": map[string]any{
			"tokens":        projectedSessionTokens(r, proj),
			"contextWindow": r.cfg.Model.ContextWindow,
		},
	}
	out := rpcOK(cmd.ID, "get_session_stats", data)
	return &out
}

// runRPCLoop reads commands until stdin ends. Commands run sequentially;
// malformed input answers pi's parse error and never kills the session.
func (s *rpcRunner) runLoop(stdin io.Reader) error {
	sc := bufio.NewScanner(stdin)
	sc.Buffer(make([]byte, 64*1024), rpcScannerBuffer)
	split := func(data []byte, atEOF bool) (int, []byte, error) {
		for i, b := range data {
			if b == '\n' {
				line := data[:i]
				if len(line) > 0 && line[len(line)-1] == '\r' {
					line = line[:len(line)-1]
				}
				return i + 1, line, nil
			}
		}
		// Scanner sets atEOF on read failures too. Only clean EOF may
		// terminate a command that has no newline delimiter.
		if atEOF && len(data) > 0 && sc.Err() == nil {
			line := data
			if len(line) > 0 && line[len(line)-1] == '\r' {
				line = line[:len(line)-1]
			}
			return len(data), line, nil
		}
		return 0, nil, nil
	}
	sc.Split(split)
	for sc.Scan() {
		if s.outputFailed.Load() {
			return nil
		}
		select {
		case <-s.shutdown:
			return nil
		default:
		}
		line := sc.Bytes()
		if len(bytesTrimSpace(line)) == 0 {
			continue
		}
		var cmd rpcCommand
		if err := json.Unmarshal(line, &cmd); err != nil {
			s.emit(rpcErr(nil, "parse", "Failed to parse command: "+err.Error()))
			continue
		}
		if resp := s.handle(cmd); resp != nil {
			s.emit(resp)
		}
	}
	if err := sc.Err(); err != nil && !s.outputFailed.Load() {
		return err
	}
	return nil
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}
