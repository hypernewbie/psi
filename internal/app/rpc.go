package app

// Headless JSONL mode for `psi --mode rpc`: a scripting utility, not a chat
// backend. One child with piped stdio speaks pi's line protocol: commands in
// on stdin, responses and events out on stdout.
//
// Only the run-and-control subset is implemented: prompt, abort, get_state,
// get_available_models, set_model, get_available_thinking_levels,
// set_thinking_level, compact, and get_session_stats. Conversation management
// (new sessions, display names, skill menus) is chat chrome and answers pi's
// standard unknown error, like any other unimplemented command.
// Diagnostics go to stderr; stdout carries protocol only.

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"time"

	"psi/internal/agent"
	"psi/internal/config"
	"psi/internal/event"
	"psi/internal/provider"
	"psi/internal/skills"
	"psi/internal/tools"
)

// rpcScannerBuffer is the longest accepted stdin line: a 10 MiB JSONL bound.
const rpcScannerBuffer = 10 * 1024 * 1024

// rpcCommand is one stdin line. Only implemented fields are decoded; the
// rest of pi's command surface falls through to the unknown-command error.
type rpcCommand struct {
	ID                 *string `json:"id"`
	Type               string  `json:"type"`
	Message            string  `json:"message"`
	StreamingBehavior  string  `json:"streamingBehavior"`
	Provider           string  `json:"provider"`
	ModelID            string  `json:"modelId"`
	Level              string  `json:"level"`
	CustomInstructions string  `json:"customInstructions"`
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
	out           *json.Encoder
	outMu         sync.Mutex
	run           *rpcRunWorker
	reservation   *rpcCompactReservation
	running       bool
	compacting    bool
	compactActive bool
	summarizing   bool
	emitted       int
	streamOpen    bool
	toolIndex     int
	// compactionReason carries the last CompactionStart state to the explicit
	// compact command, which publishes compaction_end with the real outcome.
	compactionReason string
	// shutdown closes when stdin ends or a termination signal arrives.
	// Intake stops, read-ahead commands are dropped, and admissions under
	// the state mutex refuse. Tests that drive handle directly leave it nil,
	// which never reads as shut down.
	shutdown chan struct{}
}

// rpcRunWorker tracks one prompt submission. done closes after durable
// settlement and the terminal run frame, never before.
type rpcRunWorker struct {
	done    chan struct{}
	cancel  context.CancelFunc
	started bool // guarded by rpcRunner.mu
}

// rpcCompactReservation owns the runner from compact admission until its
// terminal response. The worker waits for the outgoing run, then compacts
// unless an abort lands while it waits.
type rpcCompactReservation struct {
	id     *string
	cfg    agent.Config
	focus  string
	done   chan struct{}
	cancel context.CancelFunc
}

func (s *rpcRunner) emit(v any) {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	_ = s.out.Encode(v)
}

// runConfig copies the live configuration for one agent run. Dynamic content
// is refreshed per request, the same way the terminal loop refreshes it.
func (s *rpcRunner) runConfig() agent.Config {
	r := s.r
	cfg := r.cfg
	cfg.LiveSettings = func() agent.LiveSettings {
		return r.liveSettings()
	}
	if r.live != nil {
		cfg.SelectionMu = &r.live.selection
	}
	cfg.DynamicConfig = func() (string, []config.PromptSection, []provider.ToolDef) {
		definitions := append(tools.Definitions(r.settings.DefaultTools), r.webDefinitions()...)
		if r.syncboardAvailable() {
			definitions = append(definitions, syncboardToolDefinition())
		}
		return r.prompt, r.sections, definitions
	}
	cfg.InternalTools = map[string]agent.InternalToolHandler{
		syncboardToolName: r.syncboardInternalHandler,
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
		// ContinuePending can start another loop inside one RPC prompt
		// worker. Keep its wire lifecycle paired with one agent_settled.
		s.mu.Lock()
		if s.running && s.run != nil {
			if s.run.started {
				s.mu.Unlock()
				return
			}
			s.run.started = true
		}
		s.mu.Unlock()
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
		s.sweepDurable()
		reason := rpcCompactionReason(ev.State)
		s.mu.Lock()
		s.summarizing = true
		if s.compactActive {
			s.compactionReason = reason
		}
		s.mu.Unlock()
		s.emit(map[string]any{"type": "compaction_start", "reason": reason})
	case event.CompactionEnd:
		if ev.Err == nil {
			if proj, err := s.r.store.Projection(); err == nil {
				s.emitted = len(proj.Flat)
			}
		}
		s.mu.Lock()
		s.summarizing = false
		explicit := s.compactActive
		s.mu.Unlock()
		// Explicit compact publishes its outcome when Compact returns.
		// Automatic summaries from an outgoing run route normally even
		// while a compact reservation waits: only the worker inside
		// Loop.Compact suppresses and captures.
		if explicit {
			return
		}
		result := map[string]any{"type": "compaction_end", "reason": rpcCompactionReason(ev.State), "aborted": false}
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
		raw, err := json.Marshal(msg)
		if err != nil {
			continue
		}
		var body any
		if err := json.Unmarshal(raw, &body); err != nil {
			continue
		}
		if msg.Role != "assistant" {
			s.emit(map[string]any{"type": "message_start", "message": body})
		}
		s.emit(map[string]any{"type": "message_end", "message": body})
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
	switch cmd.Type {
	case "prompt":
		return s.prompt(cmd)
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

// prompt validates synchronously, then submits on a goroutine so the command
// loop stays responsive to abort.
func (s *rpcRunner) prompt(cmd rpcCommand) *rpcResponse {
	// A summary in flight owns the context: queueing now would append to
	// a prompt queue the summary may strand, so refuse before validating
	// or appending anything. This covers the reservation and an automatic
	// summary from the running turn alike.
	if s.promptBlockedByCompaction() {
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
	if resp := s.queuePrompt(cmd, text); resp != nil {
		return resp
	}
	// Compaction or an imported session can change the active projection.
	// Only publish messages written by this new run.
	proj, err := s.r.store.Projection()
	if err != nil {
		out := rpcErr(cmd.ID, "prompt", err.Error())
		return &out
	}
	s.emitted = len(proj.Flat)
	ctx, cancel := context.WithCancel(context.Background())
	// Sync the live snapshot with the starting configuration so turn
	// boundaries see the provider this run actually uses. Tests replace
	// r.prov directly; production always publishes via install.
	s.r.publishLive()
	cfg := s.runConfig()
	worker := &rpcRunWorker{done: make(chan struct{}), cancel: cancel}
	s.mu.Lock()
	select {
	case <-s.shutdown:
		s.mu.Unlock()
		cancel()
		out := rpcErr(cmd.ID, "prompt", "Server is shutting down.")
		return &out
	default:
	}
	s.run, s.running = worker, true
	s.mu.Unlock()
	s.userMessage(text)
	go func() {
		err := s.loop.Submit(ctx, text, cfg)
		for err == nil && s.hasLatePrompts(ctx) {
			err = s.loop.ContinuePending(ctx, cfg)
		}
		s.sweepDurable()
		if err != nil && ctx.Err() == nil {
			s.emit(map[string]any{"type": "extension_error", "error": err.Error()})
		}
		// Pair the terminal frame with the idle state so a client acting
		// on settlement cannot be refused by stale run ownership.
		s.mu.Lock()
		s.emit(map[string]any{"type": "agent_settled", "aborted": ctx.Err() != nil})
		if s.run == worker {
			s.running = false
		}
		s.streamOpen, s.toolIndex = false, 0
		close(worker.done)
		s.mu.Unlock()
	}()
	out := rpcOK(cmd.ID, "prompt", map[string]any{"disposition": "started"})
	return &out
}

func (s *rpcRunner) queuePrompt(cmd rpcCommand, text string) *rpcResponse {
	// Pair admission with the worker's last queue check. Loop.Running can
	// turn false at any time, but an accepted enqueue must precede that check.
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.compacting || s.summarizing {
		out := rpcErr(cmd.ID, "prompt", "Cannot submit a prompt while compaction is in progress. Wait for compaction to finish and retry.")
		return &out
	}
	if !s.running {
		return nil
	}
	if !s.loop.Running() || s.isShutdown() {
		out := rpcErr(cmd.ID, "prompt", "Agent is starting or settling; retry the prompt.")
		return &out
	}
	switch cmd.StreamingBehavior {
	case "followUp":
		s.loop.FollowUp(text)
	case "":
		out := rpcErr(cmd.ID, "prompt", "Agent is already processing. Specify streamingBehavior ('steer' or 'followUp') to queue the message.")
		return &out
	default:
		s.loop.Steer(text)
	}
	out := rpcOK(cmd.ID, "prompt", map[string]any{"disposition": "queued"})
	return &out
}

func (s *rpcRunner) hasLatePrompts(ctx context.Context) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	// If a compact is waiting, it owns the queue after this run settles.
	return ctx.Err() == nil && !s.isShutdown() && s.reservation == nil && s.pendingCount() > 0
}

func (s *rpcRunner) promptBlockedByCompaction() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.compacting || s.summarizing
}

// getState answers with the live runtime shape pi's wire format defines.
func (s *rpcRunner) getState(cmd rpcCommand) *rpcResponse {
	s.mu.Lock()
	running, compacting := s.running, s.compacting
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
	// Publish the candidate without replacing the loop or losing its queues.
	if err := r.selectModel(&cand); err != nil {
		cand.prov.CloseIdle()
		out := rpcErr(cmd.ID, "set_model", err.Error())
		return &out
	}
	out := rpcOK(cmd.ID, "set_model", rpcModel{Provider: providerID, ID: modelID, Name: rpcModelName(r.models, providerID, modelID)})
	return &out
}

// setThinking changes the level for the live model. Thinking is per-request
// state, so no provider rebuild is needed.
func (s *rpcRunner) setThinking(cmd rpcCommand) *rpcResponse {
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
	r.lockSelection()
	if _, err := r.store.AppendThinkingLevelChange(level); err != nil {
		r.unlockSelection()
		out := rpcErr(cmd.ID, "set_thinking_level", err.Error())
		return &out
	}
	r.ov.Thinking = level
	r.cfg.Thinking = level
	r.publishLive()
	r.unlockSelection()
	out := rpcOK(cmd.ID, "set_thinking_level", nil)
	return &out
}

// compact admits one explicit compaction and answers it from a worker, so
// the reader stays responsive while the compact owns the runner. The
// terminal response is the ownership release; no second compact is admitted
// before it. A compact admitted mid-run cancels the run first and the
// worker waits for it; the interrupted prompt is not replayed.
func (s *rpcRunner) compact(cmd rpcCommand) *rpcResponse {
	// Capture the response ID and the starting configuration before the
	// worker launches; the command value does not outlive admission.
	var id *string
	if cmd.ID != nil {
		held := *cmd.ID
		id = &held
	}
	cfg := s.runConfig()
	ctx, cancel := context.WithCancel(context.Background())
	res := &rpcCompactReservation{id: id, cfg: cfg, focus: cmd.CustomInstructions, done: make(chan struct{}), cancel: cancel}
	s.mu.Lock()
	select {
	case <-s.shutdown:
		s.mu.Unlock()
		cancel()
		out := rpcErr(cmd.ID, "compact", "Server is shutting down.")
		return &out
	default:
	}
	if s.reservation != nil {
		s.mu.Unlock()
		cancel()
		out := rpcErr(cmd.ID, "compact", "Cannot compact while compaction is in progress.")
		return &out
	}
	oldRun := s.run
	running := s.running
	s.reservation = res
	s.compacting = true
	s.compactionReason = ""
	s.mu.Unlock()
	if running && oldRun != nil {
		oldRun.cancel()
	}
	go s.compactWorker(res, oldRun, ctx)
	return nil
}

func (s *rpcRunner) compactWorker(res *rpcCompactReservation, oldRun *rpcRunWorker, ctx context.Context) {
	if oldRun != nil {
		<-oldRun.done
	}
	if ctx.Err() != nil {
		// Aborted while waiting: no summary starts. With no summary
		// started there is no compaction_end either, the same way a
		// no-work compact answers with the terminal response only.
		// The terminal response precedes the release: shutdown waits on
		// done, so done must not close before the response goes out.
		s.finishCompact(res, rpcErr(res.id, "compact", "compaction aborted"))
		return
	}
	s.mu.Lock()
	s.compactActive = true
	s.mu.Unlock()
	compactErr := s.loop.Compact(ctx, res.cfg, res.focus)
	s.mu.Lock()
	s.compactActive = false
	reason := s.compactionReason
	s.mu.Unlock()
	aborted := compactErr != nil && ctx.Err() != nil
	if compactErr != nil {
		if reason != "" {
			s.emit(map[string]any{
				"type": "compaction_end", "reason": reason,
				"aborted": aborted, "errorMessage": compactErr.Error(),
			})
			s.emit(map[string]any{"type": "agent_settled", "aborted": aborted})
		}
		s.finishCompact(res, rpcErr(res.id, "compact", compactErr.Error()))
		return
	}
	s.emit(map[string]any{
		"type": "compaction_end", "reason": reason,
		"aborted": false, "result": map[string]any{},
	})
	s.emit(map[string]any{"type": "agent_settled", "aborted": false})
	s.finishCompact(res, rpcOK(res.id, "compact", map[string]any{}))
}

// Order the terminal response before worker completion, while preventing
// commands acting on that response from observing the old reservation.
func (s *rpcRunner) finishCompact(res *rpcCompactReservation, response rpcResponse) {
	s.mu.Lock()
	s.emit(response)
	close(res.done)
	if s.reservation == res {
		s.reservation = nil
		s.compacting = false
	}
	s.mu.Unlock()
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
			"tokens":        agent.EstimatedContext(proj, r.cfg),
			"contextWindow": r.cfg.Model.ContextWindow,
		},
	}
	out := rpcOK(cmd.ID, "get_session_stats", data)
	return &out
}

// runRPCLoop reads commands until stdin ends or shutdown arrives. The
// scanner feeds a line channel so shutdown never blocks on a stuck read;
// read-ahead lines after shutdown are dropped and never own the runner.
// Commands run sequentially; malformed input answers pi's parse error and
// never kills the session.
func (s *rpcRunner) runLoop(stdin io.Reader) {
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
		if atEOF && len(data) > 0 {
			line := data
			if len(line) > 0 && line[len(line)-1] == '\r' {
				line = line[:len(line)-1]
			}
			return len(data), line, nil
		}
		return 0, nil, nil
	}
	lines := make(chan string)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(stdin)
		sc.Buffer(make([]byte, 64*1024), rpcScannerBuffer)
		sc.Split(split)
		for sc.Scan() {
			select {
			case lines <- sc.Text():
			case <-s.shutdown:
				return
			}
		}
	}()
	for {
		select {
		case <-s.shutdown:
			return
		case line, ok := <-lines:
			if !ok {
				return
			}
			if s.isShutdown() {
				continue
			}
			if strings.TrimSpace(line) == "" {
				continue
			}
			var cmd rpcCommand
			if err := json.Unmarshal([]byte(line), &cmd); err != nil {
				s.emit(rpcErr(nil, "parse", "Failed to parse command: "+err.Error()))
				continue
			}
			if resp := s.handle(cmd); resp != nil {
				s.emit(resp)
			}
		}
	}
}

func (s *rpcRunner) isShutdown() bool {
	select {
	case <-s.shutdown:
		return true
	default:
		return false
	}
}
