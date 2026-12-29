package agent

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
)

const turnPrefixSummaryPrompt = `The messages above are earlier context from an ongoing conversation. Later messages are stored separately and do not need to be reconstructed.

Create a concise checkpoint of the user's request and the progress shown above. This checkpoint will be placed before the later messages so the conversation can continue with the necessary context.

## Original Request
[What did the user ask for?]

## Progress So Far
- [Key decisions and work completed in these messages]

## Context Needed to Continue
- [Information from these messages needed to understand the later work]

Only summarize information explicitly present above. Do not infer or recreate later messages.`

const initialSummaryPrompt = `The messages above are a conversation to summarize. Create a structured context checkpoint summary that another LLM will use to continue the work.

Use this EXACT format:

## Goal
[What is the user trying to accomplish? Can be multiple items if the session covers different tasks.]

## Constraints & Preferences
- [Any constraints, preferences, or requirements mentioned by user]
- [Or "(none)" if none were mentioned]

## Progress
### Done
- [x] [Completed tasks/changes]

### In Progress
- [ ] [Current work]

### Blocked
- [Issues preventing progress, if any]

## Key Decisions
- **[Decision]**: [Brief rationale]

## Next Steps
1. [Ordered list of what should happen next]

## Critical Context
- [Any data, examples, or references needed to continue]
- [Or "(none)" if not applicable]

Keep each section concise. Preserve exact file paths, function names, and error messages.`

const updateSummaryPrompt = `The messages above are NEW conversation messages to incorporate into the existing summary provided in <previous-summary> tags.

Update the existing structured summary with new information. RULES:
- PRESERVE all existing information from the previous summary
- ADD new progress, decisions, and context from the new messages
- UPDATE the Progress section: move items from "In Progress" to "Done" when completed
- UPDATE "Next Steps" based on what was accomplished
- PRESERVE exact file paths, function names, and error messages
- If something is no longer relevant, you may remove it

Use this EXACT format:

## Goal
[Preserve existing goals, add new ones if the task expanded]

## Constraints & Preferences
- [Preserve existing, add new ones discovered]

## Progress
### Done
- [x] [Include previously done items AND newly completed items]

### In Progress
- [ ] [Current work - update based on progress]

### Blocked
- [Current blockers - remove if resolved]

## Key Decisions
- **[Decision]**: [Brief rationale] (preserve all previous, add new)

## Next Steps
1. [Update based on what was accomplished]

## Critical Context
- [Preserve important context, add new if needed]

Keep each section concise. Preserve exact file paths, function names, and error messages.`

const summarizationSystemPrompt = `You are a context summarization assistant. Your task is to read a conversation between a user and an AI assistant, then produce a structured summary following the exact format specified.

Do NOT continue the conversation. Do NOT respond to any questions in the conversation. ONLY output the structured summary.`

// Compact generates a real summary before appending any context-changing entry.
// Cancellation before the checkpoint leaves the context intact. After commit,
// cancellation stops further edits without undoing confirmed writes.
func (l *Loop) Compact(ctx context.Context, cfg Config, focus string) error {
	return l.compactAndContinueWithReason(ctx, cfg, focus, "", event.CompactionManual)
}

// CompactAndResume compacts an unfinished session, then submits one
// continuation message on the active model.
func (l *Loop) CompactAndResume(ctx context.Context, cfg Config, focus string) error {
	return l.compactAndContinueWithReason(ctx, cfg, focus, "Continue the current task from the compacted context. Do not repeat completed work.", event.CompactionManual)
}

// CompactEndTurn runs the idle end-of-turn timer's automatic summary under
// Pi's end-of-turn reason, not manual command, so notices and last-compaction
// attribution stay accurate. Like pi-ac, it never resumes with a new prompt.
func (l *Loop) CompactEndTurn(ctx context.Context, cfg Config, focus string) error {
	return l.compactAndContinueWithReason(ctx, cfg, focus, "", event.CompactionEndTurn)
}

func (l *Loop) compactAndContinue(ctx context.Context, cfg Config, focus, resumePrompt string) error {
	return l.compactAndContinueWithReason(ctx, cfg, focus, resumePrompt, event.CompactionManual)
}

// ContinuePending drains a message that arrived after a run's final queue poll
// but before the application processed its settled event.
func (l *Loop) ContinuePending(ctx context.Context, cfg Config) error {
	if err := l.begin(); err != nil {
		return err
	}
	defer l.end()
	applyLiveSettings(&cfg, l)
	if err := ctx.Err(); err != nil {
		return err
	}
	if cfg.continuationStopped() {
		return nil
	}
	delivered, err := l.deliverQueuedSteering()
	if err != nil {
		return err
	}
	if !delivered {
		delivered, err = l.deliverFollowUp()
		if err != nil {
			return err
		}
	}
	if !delivered {
		return nil
	}
	return l.run(ctx, cfg, true)
}

// compactAndContinueWithReason runs one compaction with Pi's reason attribution
// (manual command versus end-of-turn timer) before optional continuation.
func (l *Loop) compactAndContinueWithReason(ctx context.Context, cfg Config, focus, resumePrompt, reason string) error {
	if err := l.begin(); err != nil {
		return err
	}
	defer l.end()
	if err := l.compactWithReason(ctx, cfg, focus, reason); err != nil {
		return err
	}
	// A checkpoint may have committed just as cancellation arrived. Keep it,
	// but do not consume queued input or inject a new continuation afterward.
	if err := ctx.Err(); err != nil {
		return err
	}
	if cfg.continuationStopped() {
		return nil
	}
	if resumePrompt != "" && cfg.LiveSettings != nil {
		if err := cfg.LiveSettings().AuthErr; err != nil {
			return fmt.Errorf("compaction saved, but continuation is unavailable: %w", err)
		}
	}
	queued, err := l.deliverQueuedSteering()
	if err != nil {
		return err
	}
	if resumePrompt != "" {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := l.store.AppendMessage(userMsg(resumePrompt)); err != nil {
			return fmt.Errorf("storage failure, stopping: %w", err)
		}
		l.sink(event.Event{Type: event.SteeringDelivered, Text: resumePrompt})
		return l.run(ctx, cfg, true)
	}
	if !queued {
		queued, err = l.deliverFollowUp()
		if err != nil {
			return err
		}
	}
	if queued {
		return l.run(ctx, cfg, true)
	}
	return nil
}

// CheckCompaction performs the same read-only preparation used by Compact.
// The application uses it before showing activity or acquiring credentials.
func (l *Loop) CheckCompaction(cfg Config) (CompactionPreparation, error) {
	if err := l.store.WriteError(); err != nil {
		return CompactionPreparation{}, err
	}
	path, err := l.store.ActivePath()
	if err != nil {
		return CompactionPreparation{}, err
	}
	proj, err := l.store.Projection()
	if err != nil {
		return CompactionPreparation{}, err
	}
	if err := session.CheckContinuable(proj.Flat, proj.Entries); err != nil {
		return CompactionPreparation{}, err
	}
	prepared, err := PrepareCompaction(path, proj, cfg.KeepRecentTokens)
	if err != nil {
		return CompactionPreparation{}, err
	}
	if prepared.Disposition != CompactionEligible {
		return prepared, &CompactionNoWorkError{Disposition: prepared.Disposition}
	}
	prepared.TokensBefore = l.projectedContextTokens(proj, cfg)
	return prepared, nil
}

// ErrCheckpointEdit marks a stop after the checkpoint was saved, before the
// next provider turn, even when no tool results need editing. Hosts must not
// replay this work on cancellation.
var ErrCheckpointEdit = errors.New("checkpoint saved; stopped before continuing")

func (l *Loop) compactWithReason(ctx context.Context, cfg Config, focus, reason string) error {
	applyLiveSettings(&cfg, l)
	checkpoint, err := l.saveCompactionCheckpoint(ctx, cfg, focus, reason)
	if err != nil {
		return err
	}
	evict := cfg.EvictToolResults && cfg.SessionPagingAvailable && cfg.InternalTools["read_session"] != nil
	overflow := reason == event.CompactionOverflow
	// A session change can move the leaf after CompactionEnd. Use the saved
	// checkpoint ID for both passes and shorten only the updated projection.
	if evict {
		err = evictRetainedToolResults(ctx, l.store, checkpoint, cfg.KeepRecentToolResults, l.store.AppendContextEdit)
	}
	if err == nil && overflow {
		err = pruneOverflowToolResults(ctx, l.store, checkpoint, cfg.Language)
	}
	if evict || overflow {
		// Even a partial set of replacements invalidates the cached projection.
		if _, projectionErr := l.store.Projection(); projectionErr != nil {
			err = errors.Join(err, projectionErr)
		}
	}
	if err == nil {
		err = ctx.Err()
	}
	// A session command can fail after CompactionEnd even if no edit runs.
	// Preserve the storage failure alongside cancellation or an edit error.
	if writeErr := l.store.WriteError(); writeErr != nil && !errors.Is(err, writeErr) {
		err = errors.Join(err, fmt.Errorf("storage failure, stopping: %w", writeErr))
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCheckpointEdit, err)
	}
	return nil
}

func (l *Loop) saveCompactionCheckpoint(ctx context.Context, cfg Config, focus, reason string) (checkpoint string, runErr error) {
	prepared, err := l.CheckCompaction(cfg)
	if err != nil {
		return "", err
	}
	if cfg.ACPolicy != nil {
		cfg.ACPolicy.SetCompacting(true)
	}
	l.compacting.Store(true)
	l.sink(event.Event{Type: event.CompactionStart, State: reason})
	defer func() {
		l.compacting.Store(false)
		l.sink(event.Event{Type: event.CompactionEnd, State: reason, Err: runErr})
	}()
	record := func(err error) {
		if cfg.ACPolicy == nil {
			return
		}
		if err != nil && (ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			// Cancellation is not a failed summary and must not pause AC.
			cfg.ACPolicy.SetCompacting(false)
			return
		}
		cfg.ACPolicy.RecordCompaction(err == nil, compactionSourceName(reason), prepared.TokensBefore)
	}

	summaryProvider, summaryModel := l.prov, cfg.Model
	overrideUsed := false
	if cfg.CompactionProvider != nil {
		resolvedProvider, resolvedModel, closeProvider, resolveErr := cfg.CompactionProvider()
		if resolveErr != nil {
			record(resolveErr)
			return "", resolveErr
		}
		if resolvedProvider != nil {
			summaryProvider = resolvedProvider
			overrideUsed = true
		}
		if resolvedModel.ID != "" {
			summaryModel = resolvedModel
			overrideUsed = true
		}
		if closeProvider != nil {
			defer closeProvider()
		}
	}
	cfg.SummaryRetryReason = reason
	checkpoint, err = l.compactPrepared(ctx, cfg, focus, prepared, summaryProvider, summaryModel, overrideUsed)
	// A cancelled stream can end with a transport error. After recording
	// partial usage, report cancellation to the caller without masking a
	// storage failure or discarding a committed checkpoint.
	if ctx.Err() != nil && IsSummaryFailure(err) {
		err = ctx.Err()
	}
	record(err)
	return checkpoint, err
}

func compactionSourceName(reason string) string {
	switch reason {
	case event.CompactionManual:
		return "command"
	case event.CompactionAdaptive, event.CompactionThreshold:
		return "automatic"
	case event.CompactionEndTurn:
		return "end-of-turn"
	case event.CompactionOverflow:
		return "overflow"
	default:
		return reason
	}
}

func (l *Loop) compactPrepared(ctx context.Context, cfg Config, focus string, prepared CompactionPreparation, summaryProvider provider.Provider, summaryModel provider.ModelMeta, overrideUsed bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	summaryCfg := cfg
	summaryCfg.Model = summaryModel
	historyText := prepared.PreviousSummary
	type summaryUsage struct {
		model provider.ModelMeta
		usage provider.Usage
	}
	var completed []summaryUsage
	recordCompleted := func(note string) error {
		for _, result := range completed {
			if err := l.persistCompactionUsage(result.model, result.usage, note); err != nil {
				return err
			}
		}
		return nil
	}
	failAfterSummary := func(cause error, note string) (string, error) {
		if err := recordCompleted(note); err != nil {
			return "", err // storage errors are terminal, not retryable summary failures
		}
		return "", cause
	}
	const cancelledBeforeCommit = "summary completed but compaction was cancelled before commit"
	if len(prepared.Messages) > 0 {
		transcript := summaryTranscript(session.ConvertToLLM(prepared.Messages))
		if strings.TrimSpace(transcript) == "" {
			return "", &SummaryFailure{Err: fmt.Errorf("no conversation text to summarize; original context is unchanged")}
		}
		resp, err := l.requestSummary(ctx, summaryProvider, summaryCfg, focus, transcript, prepared.PreviousSummary, false)
		if err != nil {
			return "", err
		}
		historyText = resp.Text
		completed = append(completed, summaryUsage{summaryCfg.Model, resp.Usage})
	}
	if prepared.SplitTurn {
		// A split-turn compaction issues two distinct summary requests. A model
		// change during the first summary must reach the second, unless an
		// explicit compactor override pins the summary model.
		if !overrideUsed {
			liveCfg := cfg
			applyLiveSettings(&liveCfg, l)
			summaryCfg.Model = liveCfg.Model
			summaryProvider = l.prov
		} else if cfg.LiveSettings != nil {
			// Keep the normal run's provider current for post-compaction
			// requests, even though summaries stay on the override.
			liveCfg := cfg
			applyLiveSettings(&liveCfg, l)
		}
		if len(prepared.TurnPrefix) == 0 {
			failure := &SummaryFailure{Err: fmt.Errorf("split-turn preparation has no prefix messages; original context is unchanged")}
			return failAfterSummary(failure, "history summary completed but turn prefix was missing")
		}
		if historyText == "" {
			historyText = "No prior history."
		}
		transcript := summaryTranscript(session.ConvertToLLM(prepared.TurnPrefix))
		if strings.TrimSpace(transcript) == "" {
			failure := &SummaryFailure{Err: fmt.Errorf("no turn-prefix conversation to summarize; original context is unchanged")}
			return failAfterSummary(failure, "history summary completed but turn prefix was empty")
		}
		resp, err := l.requestSummary(ctx, summaryProvider, summaryCfg, focus, transcript, "", true)
		if err != nil {
			return failAfterSummary(err, "history summary completed; split-turn summary did not complete")
		}
		historyText += "\n\n---\n\n**Turn Context (split turn):**\n\n" + resp.Text
		completed = append(completed, summaryUsage{summaryCfg.Model, resp.Usage})
	}
	if strings.TrimSpace(historyText) == "" {
		return "", &SummaryFailure{Err: fmt.Errorf("summary is incomplete; original context is unchanged")}
	}
	if err := ctx.Err(); err != nil {
		return failAfterSummary(err, cancelledBeforeCommit)
	}
	var checkpointUsage *session.Usage
	if len(completed) == 2 && (completed[0].model.ProviderID() != completed[1].model.ProviderID() || completed[0].model.ID != completed[1].model.ID) {
		// The checkpoint cannot name both models. Keep attributed records
		// instead, and omit the checkpoint totals to avoid counting twice.
		if err := recordCompleted("split-turn summary used different models"); err != nil {
			return "", err
		}
	} else {
		var total provider.Usage
		for _, result := range completed {
			total = combineProviderUsage(total, result.usage)
		}
		usage := sessionUsage(total)
		checkpointUsage = &usage
	}
	checkpoint, err := Compact(ctx, l.store, historyText, prepared.FirstKeptEntryID, float64(prepared.TokensBefore), checkpointUsage)
	if checkpointUsage != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return failAfterSummary(err, cancelledBeforeCommit)
	}
	return checkpoint, err
}

// SummaryFailure marks a compaction failure caused by summary generation:
// provider errors, interrupted streams, or an unusable summary response.
// Storage failures and cancellation are never wrapped. Manual compaction
// surfaces the error; automatic compaction reports it and keeps the run
// alive, like Pi's auto-compaction catch-all.
type SummaryFailure struct{ Err error }

func (e *SummaryFailure) Error() string { return e.Err.Error() }
func (e *SummaryFailure) Unwrap() error { return e.Err }

// IsSummaryFailure reports whether err came from summary generation.
func IsSummaryFailure(err error) bool {
	var sf *SummaryFailure
	return errors.As(err, &sf)
}

// sendSummaryRequest runs one summary request under Pi's agent-level retry
// policy: transient provider or stream failures are retried with exponential
// backoff, while deterministic errors and cancellation return immediately.
// Each scheduled retry is reported through the event sink so the UI can show
// Pi's retry indicator.
func (l *Loop) sendSummaryRequest(ctx context.Context, prov provider.Provider, req provider.Request, cfg Config) (*provider.Response, error) {
	retried := false
	defer func() {
		if retried {
			l.sink(event.Event{Type: event.SummarizationRetryFinished})
		}
	}()
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		resp, err := prov.Send(ctx, req, nil)
		if err == nil || ctx.Err() != nil {
			return resp, err
		}
		if attempt >= cfg.RetryAttempts || !provider.IsRetryableError(err) {
			return resp, err
		}
		delay := retryDelayMs(cfg.RetryBaseDelayMs, attempt+1, cfg.RetryMaxAgentDelayMs)
		retried = true
		l.sink(event.Event{Type: event.SummarizationRetryScheduled, RetryAttempt: attempt + 1,
			RetryMaximum: cfg.RetryAttempts, RetryDelayMs: delay.Milliseconds(), Text: err.Error()})
		if delay <= 0 {
			l.sink(event.Event{Type: event.SummarizationRetryAttemptStart, State: summaryRetryReason(cfg.SummaryRetryReason)})
			continue
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return resp, ctx.Err()
		case <-timer.C:
			l.sink(event.Event{Type: event.SummarizationRetryAttemptStart, State: summaryRetryReason(cfg.SummaryRetryReason)})
		}
	}
}

func summaryRetryReason(reason string) string {
	switch reason {
	case event.CompactionOverflow:
		return event.CompactionOverflow
	case event.CompactionThreshold, event.CompactionAdaptive, event.CompactionEndTurn:
		return event.CompactionThreshold
	default:
		return event.CompactionManual
	}
}

func (l *Loop) requestSummary(ctx context.Context, summaryProvider provider.Provider, cfg Config, focus, transcript, previous string, turnPrefix bool) (*provider.Response, error) {
	system := summarizationSystemPrompt
	initial, update, prefix := initialSummaryPrompt, updateSummaryPrompt, turnPrefixSummaryPrompt
	focusLabel := "Additional focus: "
	if cfg.Language == config.LanguageChinese {
		system = summarizationSystemPromptZH
		initial, update, prefix = initialSummaryPromptZH, updateSummaryPromptZH, turnPrefixSummaryPromptZH
		focusLabel = "补充重点："
	}
	base := initial
	if turnPrefix {
		base = prefix
	} else if previous != "" {
		base = update
	}
	if focus != "" {
		base += "\n\n" + focusLabel + focus
	}

	var prompt string
	if turnPrefix {
		prompt = "# Conversation\n" + transcript + "\n\n# Instructions\n" + base
	} else {
		prompt = "<conversation>\n" + transcript + "\n</conversation>\n\n"
		if previous != "" {
			prompt += "<previous-summary>\n" + previous + "\n</previous-summary>\n\n"
		}
		prompt += base
	}
	maxOutput := summaryOutputTokenLimit(cfg.Model, system, prompt)
	resp, err := l.sendSummaryRequest(ctx, summaryProvider, provider.Request{
		Model: cfg.Model, Thinking: "off", MaxTokens: maxOutput, System: system,
		Messages:          []provider.Message{{Role: "user", Content: []provider.Block{{Type: "text", Text: prompt}}}},
		ServiceTier:       requestServiceTier(cfg.Model, cfg.ServiceTier),
		CompactionSummary: true,
	}, cfg)
	if err != nil {
		// Compaction calls persist known partial usage but never mutate context on failure.
		if perr := l.persistStreamUsage(cfg, err); perr != nil {
			return nil, perr
		}
		return nil, &SummaryFailure{Err: fmt.Errorf("summary failed; original context is unchanged: %w", err)}
	}
	if resp == nil {
		return nil, &SummaryFailure{Err: fmt.Errorf("summary provider returned no response; original context is unchanged")}
	}
	if resp.StopReason == "length" {
		if err := l.persistCompactionUsage(cfg.Model, resp.Usage, "incomplete compaction summary; original context unchanged"); err != nil {
			return nil, err
		}
		return nil, &SummaryFailure{Err: fmt.Errorf("summary hit the output token limit and is incomplete; original context is unchanged")}
	}
	if resp.StopReason == "error" {
		if err := l.persistCompactionUsage(cfg.Model, resp.Usage, "compaction summary stopped with an error"); err != nil {
			return nil, err
		}
		return nil, &SummaryFailure{Err: fmt.Errorf("summary provider reported an error; original context is unchanged")}
	}

	text := resp.Text
	hasToolCall := len(resp.ToolCalls) > 0
	if len(resp.Content) > 0 {
		var textContent strings.Builder
		for _, block := range resp.Content {
			switch block.Type {
			case "text":
				textContent.WriteString(block.Text)
			case "toolCall":
				hasToolCall = true
			}
		}
		text = textContent.String()
	}
	if hasToolCall {
		if err := l.persistCompactionUsage(cfg.Model, resp.Usage, "compaction summary attempted a tool call"); err != nil {
			return nil, err
		}
		return nil, &SummaryFailure{Err: fmt.Errorf("summary attempted to call a tool; original context is unchanged")}
	}
	if strings.TrimSpace(text) == "" {
		if err := l.persistCompactionUsage(cfg.Model, resp.Usage, "compaction summary returned no text"); err != nil {
			return nil, err
		}
		return nil, &SummaryFailure{Err: fmt.Errorf("summary returned no text; original context is unchanged")}
	}
	if resp.StopReason != "stop" && resp.StopReason != "" {
		if err := l.persistCompactionUsage(cfg.Model, resp.Usage, "compaction summary stopped before completion"); err != nil {
			return nil, err
		}
		return nil, &SummaryFailure{Err: fmt.Errorf("summary stopped before completion (%s); original context is unchanged", resp.StopReason)}
	}
	if text != resp.Text {
		copy := *resp
		copy.Text = text
		resp = &copy
	}
	return resp, nil
}

// summaryOutputTokenLimit mirrors Pi's default maxTokens policy: use the model's
// output limit, then reduce it only when the prompt plus Pi's 4096-token context
// safety margin would exceed the model context window.
func summaryOutputTokenLimit(model provider.ModelMeta, system, prompt string) int {
	limit := model.MaxTokens
	if model.ContextWindow <= 0 {
		return limit
	}
	inputChars := piStringChars(system) + piStringChars(prompt)
	inputTokens := int(math.Ceil(float64(inputChars) / 3.5))
	available := max(1, model.ContextWindow-inputTokens-4096)
	if limit <= 0 || available < limit {
		return available
	}
	return limit
}

func (l *Loop) persistCompactionUsage(model provider.ModelMeta, usage provider.Usage, note string) error {
	if usage.Input == 0 && usage.Output == 0 && usage.CacheRead == 0 && usage.CacheWrite == 0 && usage.TotalTokens == 0 && (usage.CacheWrite1h == nil || *usage.CacheWrite1h == 0) && (usage.Reasoning == nil || *usage.Reasoning == 0) {
		return nil
	}
	if _, err := l.store.AppendUsage("compaction-summary", model.ProviderID(), model.ID, sessionUsage(usage), note); err != nil {
		return fmt.Errorf("storage failure, stopping: %w", err)
	}
	return nil
}

func combineProviderUsage(a, b provider.Usage) provider.Usage {
	out := provider.Usage{
		Input: a.Input + b.Input, Output: a.Output + b.Output,
		CacheRead: a.CacheRead + b.CacheRead, CacheWrite: a.CacheWrite + b.CacheWrite,
		TotalTokens: a.TotalTokens + b.TotalTokens,
	}
	if a.CacheWrite1h != nil || b.CacheWrite1h != nil {
		var n int64
		if a.CacheWrite1h != nil {
			n += *a.CacheWrite1h
		}
		if b.CacheWrite1h != nil {
			n += *b.CacheWrite1h
		}
		out.CacheWrite1h = &n
	}
	if a.Reasoning != nil || b.Reasoning != nil {
		var n int64
		if a.Reasoning != nil {
			n += *a.Reasoning
		}
		if b.Reasoning != nil {
			n += *b.Reasoning
		}
		out.Reasoning = &n
	}
	return out
}

// IsCompactionNoWork lets the app distinguish an expected manual no-op from a failure.
func IsCompactionNoWork(err error) bool {
	var noWork *CompactionNoWorkError
	return errors.As(err, &noWork)
}

func summaryTranscript(messages []session.AgentMessage) string {
	var out strings.Builder
	for _, m := range messages {
		switch m.Role {
		case "user":
			if m.User == nil {
				continue
			}
			blocks, _ := session.UserBlocks(m.User.Content)
			out.WriteString("\n[User]\n")
			for _, b := range blocks {
				if b.Text != nil {
					out.WriteString(b.Text.Text + "\n")
				}
			}
		case "assistant":
			if m.Assistant == nil {
				continue
			}
			out.WriteString("\n[Assistant]\n")
			for _, b := range m.Assistant.Content {
				if b.Text != nil {
					out.WriteString(b.Text.Text + "\n")
				}
				if b.Call != nil {
					fmt.Fprintf(&out, "Tool call: %s %v\n", b.Call.Name, b.Call.Arguments)
				}
			}
		case "toolResult":
			if m.ToolResult == nil {
				continue
			}
			out.WriteString("\n[Tool result: " + m.ToolResult.ToolName + "]\n")
			for _, b := range m.ToolResult.Content {
				if b.Text != nil {
					out.WriteString(truncateSummaryText(b.Text.Text) + "\n")
				}
			}
		}
	}
	return out.String()
}

func truncateSummaryText(s string) string {
	const maxChars = 2000
	totalChars := piStringChars(s)
	if totalChars <= maxChars {
		return s
	}
	var prefix strings.Builder
	usedChars := 0
	for _, r := range s {
		width := 1
		if r > 0xFFFF {
			width = 2
		}
		if usedChars+width > maxChars {
			break
		}
		prefix.WriteRune(r)
		usedChars += width
	}
	return fmt.Sprintf("%s\n\n[... %d more characters truncated]", prefix.String(), totalChars-usedChars)
}
