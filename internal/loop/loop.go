// Package loop ports the MIT-licensed pi-loop-minimal behavior into psi's
// agent and session lifecycle. See LICENSE for the upstream notice.
//
// Three loop forms:
//
//	/loop goal <description>  — iterate until the goal is confirmed
//	/loop <N> <task>          — run exactly N iterations
//	/loop forever <task>      — iterate until the user stops it
//
// A goal or count loop runs in two phases. In the working phase every loop gets
// loop_done (claim the goal is met); a count loop also gets loop_next (end this
// pass), so a goal loop has exactly one model-facing verb and the controller
// owns its iteration boundaries. A turn that ends advances the loop, so an
// iteration can never stall it, and a turn end right after loop_next does not
// count that iteration twice. Count loops close themselves after the last pass.
// A claim starts a checking phase where only loop_approve is exposed;
// "reached" closes the loop and anything else resumes the work.
package loop

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
)

const (
	NextToolName          = "loop_next"
	DoneToolName          = "loop_done"
	ApproveToolName       = "loop_approve"
	StateEntryType        = "psi.loop.state"
	NudgeMessageType      = "psi.loop.nudge"
	IterationMessageType  = "psi.loop.iteration"
	EvaluationMessageType = "psi.loop.evaluation"
	ResumeMessageType     = "psi.loop.resume"
	CompleteMessageType   = "psi.loop.complete"
)

// State is durable loop control state. A goal loop runs until a completion
// claim is confirmed; a count loop runs exactly MaxSteps iterations; a forever
// loop runs until the user stops it.
type State struct {
	Active      bool `json:"active"`
	CurrentStep int  `json:"currentStep"`
	// MaxSteps is the exact pass count for a count loop. Zero means unbounded
	// (goal and forever loops).
	MaxSteps   int    `json:"maxSteps,omitempty"`
	Goal       string `json:"goal"`
	Done       bool   `json:"done"`
	ReasonDone string `json:"reasonDone"`
	Forever    bool   `json:"forever"`
	// Evaluating is set while a completion claim is being checked. The claim
	// only closes the loop once loop_approve confirms it.
	Evaluating  bool   `json:"evaluating"`
	ClaimReason string `json:"claimReason"`
}

func EmptyState() State { return State{} }

func Parse(args string) (State, error) {
	parts := strings.Fields(strings.TrimSpace(args))
	if len(parts) == 0 {
		return State{}, errors.New("usage: /loop goal <description> | /loop <N> <task> | /loop forever <task>")
	}
	state := State{Active: true}
	switch parts[0] {
	case "goal":
		state.Goal = strings.Join(parts[1:], " ")
		if state.Goal == "" {
			return State{}, errors.New("provide a goal description")
		}
	case "forever":
		state.Goal = strings.Join(parts[1:], " ")
		if state.Goal == "" {
			return State{}, errors.New("provide a task description")
		}
		state.Forever = true
	default:
		if !decimal(parts[0]) {
			return State{}, fmt.Errorf("unknown loop mode %q; use goal, forever, or <N> for a count loop", parts[0])
		}
		count, err := strconv.Atoi(parts[0])
		if err != nil || count < 1 {
			return State{}, errors.New("provide a valid number of passes (N >= 1)")
		}
		state.MaxSteps = count
		state.Goal = strings.Join(parts[1:], " ")
		if state.Goal == "" {
			return State{}, errors.New("provide a task description")
		}
	}
	return state, nil
}

func decimal(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// advanceState counts one finished iteration. A count loop closes itself when
// it reaches its cap; every other loop keeps going.
func advanceState(state State) State {
	completed := state.CurrentStep + 1
	if state.MaxSteps > 0 && completed >= state.MaxSteps {
		state.CurrentStep = completed
		state.Active, state.Done = false, true
		state.ReasonDone = "Completed all passes"
		return state
	}
	state.CurrentStep = completed
	return state
}

// CompletionText is the visible notice for a count loop that finished all of
// its passes.
func CompletionText(state State, language string) string {
	return loopText(language, "complete.passes", state.MaxSteps)
}

// BuildPrompt is the iteration prompt for the working phase.
func BuildPrompt(state State, language string) string {
	if state.MaxSteps > 0 {
		step := state.CurrentStep
		instruction := loopText(language, "pass.refine")
		if step == 0 {
			instruction = loopText(language, "pass.first")
		} else if step >= state.MaxSteps-1 {
			instruction = loopText(language, "pass.final")
		}
		return strings.Join([]string{
			loopText(language, "pass.header", step+1, state.MaxSteps),
			loopText(language, "task", state.Goal),
			instruction,
			"",
			loopText(language, "pass.end"),
			loopText(language, "pass.done"),
		}, "\n")
	}
	if state.Forever {
		return strings.Join([]string{
			loopText(language, "forever.header"),
			loopText(language, "task", state.Goal),
			loopText(language, "forever.active"),
			loopText(language, "forever.work"),
		}, "\n")
	}
	return strings.Join([]string{
		loopText(language, "iteration.header", state.CurrentStep+1),
		loopText(language, "goal", state.Goal),
		loopText(language, "iteration.work"),
		loopText(language, "iteration.end"),
		loopText(language, "iteration.done"),
	}, "\n")
}

// BuildEvaluationPrompt is the checking-phase prompt: a claim was made and it
// has to be judged against the goal itself.
func BuildEvaluationPrompt(state State, language string) string {
	return strings.Join([]string{
		loopText(language, "check.header"),
		loopText(language, "goal", state.Goal),
		loopText(language, "check.claim", state.ClaimReason),
		"",
		loopText(language, "check.judge"),
		"",
		loopText(language, "check.yes"),
		loopText(language, "check.no"),
	}, "\n")
}

// BuildResumePrompt keeps the loop open after an unconfirmed claim.
func BuildResumePrompt(state State, why, language string) string {
	lines := []string{
		loopText(language, "resume.header", state.CurrentStep+1),
		loopText(language, "goal", state.Goal),
		loopText(language, "resume.reason", why),
	}
	if state.ClaimReason != "" {
		lines = append(lines, loopText(language, "resume.claim", state.ClaimReason))
	}
	lines = append(lines, loopText(language, "resume.work"))
	return strings.Join(lines, "\n")
}

// NudgePrompt keeps the current iteration going after the model advanced the
// loop itself, or continues a forever loop.
func NudgePrompt(state State, language string) string {
	if state.Forever {
		return strings.Join([]string{
			loopText(language, "nudge.forever"),
			loopText(language, "nudge.continue", state.Goal),
			loopText(language, "nudge.stop"),
		}, "\n")
	}
	label := loopText(language, "nudge.iteration", state.CurrentStep+1)
	if state.MaxSteps > 0 {
		label = loopText(language, "nudge.pass", state.CurrentStep+1, state.MaxSteps)
	}
	return strings.Join([]string{
		loopText(language, "nudge.active", label),
		loopText(language, "nudge.continue", state.Goal),
	}, "\n")
}

func SystemPromptAddition(state State, language string) string {
	if !state.Active {
		return ""
	}
	if state.Forever {
		return strings.Join([]string{
			"", "", loopText(language, "active.forever.header"),
			loopText(language, "task", state.Goal),
			loopText(language, "active.forever.work"),
		}, "\n")
	}
	if state.Evaluating {
		return strings.Join([]string{
			"", "", loopText(language, "active.check.header"),
			loopText(language, "goal", state.Goal),
			loopText(language, "active.check.work"),
		}, "\n")
	}
	if state.MaxSteps > 0 {
		return strings.Join([]string{
			"", "", loopText(language, "active.header"),
			loopText(language, "goal", state.Goal),
			loopText(language, "active.pass", state.CurrentStep+1, state.MaxSteps),
			loopText(language, "active.next"),
			loopText(language, "active.done"),
		}, "\n")
	}
	return strings.Join([]string{
		"", "", loopText(language, "active.header"),
		loopText(language, "goal", state.Goal),
		loopText(language, "active.iteration", state.CurrentStep+1),
		loopText(language, "active.end"),
		loopText(language, "active.done"),
	}, "\n")
}

// ToolDefinitions returns the tools the current phase and mode expose. The
// working phase gets loop_done, plus loop_next in a count loop; the checking
// phase gets loop_approve alone; a forever loop and an inactive loop expose
// none.
func ToolDefinitions(state State, language string) []provider.ToolDef {
	if !state.Active || state.Forever {
		return nil
	}
	if state.Evaluating {
		return []provider.ToolDef{approveToolDefinition(language)}
	}
	if state.MaxSteps > 0 {
		return []provider.ToolDef{nextToolDefinition(language), doneToolDefinition(language)}
	}
	return []provider.ToolDef{doneToolDefinition(language)}
}

// IsTool reports whether name is one of the loop tools.
func IsTool(name string) bool {
	return name == NextToolName || name == DoneToolName || name == ApproveToolName
}

func nextToolDefinition(language string) provider.ToolDef {
	return provider.ToolDef{
		Name:        NextToolName,
		Description: loopText(language, "tool.next"),
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"summary": map[string]any{"type": "string", "description": loopText(language, "tool.next.summary")},
			},
		},
	}
}

func doneToolDefinition(language string) provider.ToolDef {
	return provider.ToolDef{
		Name:        DoneToolName,
		Description: loopText(language, "tool.done"),
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"reason": map[string]any{"type": "string", "description": loopText(language, "tool.done.reason")},
			},
			"required": []string{"reason"},
		},
	}
}

func approveToolDefinition(language string) provider.ToolDef {
	return provider.ToolDef{
		Name:        ApproveToolName,
		Description: loopText(language, "tool.approve"),
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"verdict": map[string]any{"type": "string", "enum": []string{"reached", "not_reached"}},
				"reason":  map[string]any{"type": "string", "description": loopText(language, "tool.approve.reason")},
			},
			"required": []string{"verdict", "reason"},
		},
	}
}

type ControlResult struct {
	Text  string
	State State
	Error bool
}

type Controller struct {
	mu    sync.Mutex
	store *session.Store
	state State
	// advanced is runtime-only: the model called loop_next during the current
	// run. A turn end must not count that iteration a second time.
	advanced bool
}

func NewController(store *session.Store) *Controller {
	return &Controller{store: store, state: EmptyState()}
}

func (c *Controller) SetStore(store *session.Store) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.store, c.state, c.advanced = store, EmptyState(), false
	return c.reconstructLocked()
}

func (c *Controller) Reconstruct() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reconstructLocked()
}

func (c *Controller) reconstructLocked() error {
	c.state = EmptyState()
	c.advanced = false
	if c.store == nil {
		return nil
	}
	path, err := c.store.ActiveCustomEntries(StateEntryType)
	if err != nil {
		return err
	}
	for _, entry := range path {
		if entry.Kind != "custom" || entry.Custom == nil || entry.Custom.CustomType != StateEntryType {
			continue
		}
		var state State
		if err := json.Unmarshal(entry.Custom.Data, &state); err != nil || !validState(state) {
			continue
		}
		c.state = state
	}
	// Like the reference extension, a pending confirmation is abandoned on
	// session reconstruction; it must not approve a stale claim after restart.
	c.state.Evaluating = false
	c.state.ClaimReason = ""
	return nil
}

func validState(state State) bool {
	if state.CurrentStep < 0 || strings.TrimSpace(state.Goal) == "" {
		return false
	}
	// A claim is only meaningful inside an active loop.
	if state.Evaluating && (!state.Active || state.Forever) {
		return false
	}
	// A count needs at least one pass and cannot combine with a forever loop.
	if state.MaxSteps < 0 || (state.MaxSteps > 0 && state.Forever) {
		return false
	}
	if state.MaxSteps > 0 && state.CurrentStep > state.MaxSteps {
		return false
	}
	return true
}

func (c *Controller) Snapshot() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

func (c *Controller) Start(args string) (State, error) {
	state, err := Parse(args)
	if err != nil {
		return State{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state.Active {
		return State{}, errors.New("a loop is already active; use /loop-stop first")
	}
	if err := c.persistLocked(state); err != nil {
		return State{}, err
	}
	c.state, c.advanced = state, false
	return state, nil
}

func (c *Controller) Stop(reason string) (State, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.state.Active {
		return c.state, false, nil
	}
	state := c.state
	state.Active, state.Done, state.ReasonDone = false, true, reason
	// A stop during a check abandons the claim rather than resurrecting it.
	state.Evaluating, state.ClaimReason = false, ""
	if err := c.persistLocked(state); err != nil {
		return c.state, false, err
	}
	c.state, c.advanced = state, false
	return state, true, nil
}

// HandleDone records a completion claim. It never closes the loop itself: the
// next turn checks the claim, so a stale or invalid call cannot end the loop.
func (c *Controller) HandleDone(args map[string]any, language string) ControlResult {
	reason, _ := args["reason"].(string)
	// Older sessions stored { status: "done", summary, reason } calls. Fold
	// them into the current shape; a legacy "next" call has no equivalent any
	// more, so it folds to an empty reason and is rejected below.
	if reason == "" {
		if status, _ := args["status"].(string); status == "done" {
			reason, _ = args["summary"].(string)
		}
	}
	reason = strings.TrimSpace(reason)
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.state.Active {
		return ControlResult{Text: loopText(language, "result.inactive"), State: c.state, Error: true}
	}
	if c.state.Forever {
		return ControlResult{Text: loopText(language, "result.done.forever"), State: c.state, Error: true}
	}
	if c.state.Evaluating {
		return ControlResult{Text: loopText(language, "result.done.checking"), State: c.state, Error: true}
	}
	if reason == "" {
		return ControlResult{Text: loopText(language, "result.done.reason"), State: c.state, Error: true}
	}
	state := c.state
	state.Evaluating, state.ClaimReason = true, reason
	if err := c.persistLocked(state); err != nil {
		return ControlResult{Text: loopText(language, "result.save", err.Error()), State: c.state, Error: true}
	}
	c.state = state
	return ControlResult{Text: loopText(language, "result.done.recorded"), State: state}
}

// HandleApprove records the checking turn's verdict. "reached" closes the
// loop; anything else leaves it open so the work resumes.
func (c *Controller) HandleApprove(args map[string]any, language string) ControlResult {
	verdict, _ := args["verdict"].(string)
	reason, _ := args["reason"].(string)
	reason = strings.TrimSpace(reason)
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.state.Active {
		return ControlResult{Text: loopText(language, "result.inactive"), State: c.state, Error: true}
	}
	if c.state.Forever {
		return ControlResult{Text: loopText(language, "result.approve.forever"), State: c.state, Error: true}
	}
	if !c.state.Evaluating {
		return ControlResult{Text: loopText(language, "result.approve.phase"), State: c.state, Error: true}
	}
	state := c.state
	if verdict == "reached" {
		state.Active, state.Done, state.Evaluating = false, true, false
		state.ReasonDone = reason
		if state.ReasonDone == "" {
			state.ReasonDone = state.ClaimReason
		}
		if state.ReasonDone == "" {
			state.ReasonDone = "Goal met"
		}
		state.ClaimReason = ""
		if err := c.persistLocked(state); err != nil {
			return ControlResult{Text: loopText(language, "result.save", err.Error()), State: c.state, Error: true}
		}
		c.state = state
		return ControlResult{Text: loopText(language, "complete.iterations", state.CurrentStep+1, state.ReasonDone), State: state}
	}
	state.Evaluating = false
	if err := c.persistLocked(state); err != nil {
		return ControlResult{Text: loopText(language, "result.save", err.Error()), State: c.state, Error: true}
	}
	c.state = state
	return ControlResult{Text: loopText(language, "result.approve.no"), State: state}
}

// HandleNext ends the current iteration and starts the next one. A count loop
// closes when it reaches its cap; every other loop keeps going.
func (c *Controller) HandleNext(args map[string]any, language string) ControlResult {
	summary, _ := args["summary"].(string)
	summary = strings.TrimSpace(summary)
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.state.Active {
		return ControlResult{Text: loopText(language, "result.inactive"), State: c.state, Error: true}
	}
	if c.state.Forever {
		return ControlResult{Text: loopText(language, "result.next.forever"), State: c.state, Error: true}
	}
	// The advance tool belongs to count loops. In a goal loop the controller
	// owns iteration boundaries, and the model only claims completion.
	if c.state.MaxSteps == 0 {
		return ControlResult{Text: loopText(language, "result.next.mode"), State: c.state, Error: true}
	}
	if c.state.Evaluating {
		return ControlResult{Text: loopText(language, "result.next.checking"), State: c.state, Error: true}
	}
	state := advanceState(c.state)
	if err := c.persistLocked(state); err != nil {
		return ControlResult{Text: loopText(language, "result.save", err.Error()), State: c.state, Error: true}
	}
	c.state, c.advanced = state, true
	if state.Done {
		return ControlResult{Text: CompletionText(state, language), State: state}
	}
	text := loopText(language, "result.next.continue", state.CurrentStep+1)
	if summary != "" {
		text += loopText(language, "result.next.summary", summary)
	}
	return ControlResult{Text: text, State: state}
}

// IterationPrompt is appended after loop_next so the same run starts working
// on the iteration it moved to.
func (c *Controller) IterationPrompt(language string) (string, bool) {
	state := c.Snapshot()
	if !state.Active || state.Forever || state.Evaluating {
		return "", false
	}
	return BuildPrompt(state, language), true
}

// ContinuePrompt advances the loop when a turn ends and returns the message
// to append. A turn end right after loop_next must not count the same
// iteration twice: it keeps the current iteration going instead. A count loop
// that reaches its cap appends its visible completion notice and returns no
// continuation.
func (c *Controller) ContinuePrompt(language string) (messageType, content string, ok bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.state.Active {
		return "", "", false, nil
	}
	if c.state.Forever {
		return NudgeMessageType, NudgePrompt(c.state, language), true, nil
	}
	if c.state.Evaluating {
		// A check turn ended without a verdict; resume rather than accepting it.
		state := c.state
		state.Evaluating = false
		if err := c.persistLocked(state); err != nil {
			return "", "", false, err
		}
		c.state = state
		return ResumeMessageType, BuildResumePrompt(state, loopText(language, "resume.unconfirmed-claim"), language), true, nil
	}
	if c.advanced {
		// The model already advanced the loop during this run. Keep working on
		// the iteration it moved to instead of counting it again.
		c.advanced = false
		return NudgeMessageType, NudgePrompt(c.state, language), true, nil
	}
	state := advanceState(c.state)
	// Never advance in memory when the durable state could not be saved.
	if err := c.persistLocked(state); err != nil {
		return "", "", false, err
	}
	c.state = state
	if state.Done {
		if _, err := c.store.AppendCustomMessage(CompleteMessageType, CompletionText(state, language), true, nil); err != nil {
			return "", "", false, err
		}
		return "", "", false, nil
	}
	return IterationMessageType, BuildPrompt(state, language), true, nil
}

// EvaluationPrompt is appended after a recorded claim so the same run checks
// it before the loop can close.
func (c *Controller) EvaluationPrompt(language string) (string, bool) {
	state := c.Snapshot()
	if !state.Active || state.Forever || !state.Evaluating {
		return "", false
	}
	return BuildEvaluationPrompt(state, language), true
}

// ResumePrompt is appended after a rejected verdict so the work continues in
// the same run.
func (c *Controller) ResumePrompt(reason, language string) (string, bool) {
	state := c.Snapshot()
	if !state.Active || state.Forever || state.Evaluating {
		return "", false
	}
	if strings.TrimSpace(reason) == "" {
		reason = loopText(language, "resume.unconfirmed-goal")
	}
	return BuildResumePrompt(state, strings.TrimSpace(reason), language), true
}

func (c *Controller) StatusLine() string {
	state := c.Snapshot()
	if !state.Active {
		return ""
	}
	label := fmt.Sprintf("iter %d", state.CurrentStep+1)
	if state.MaxSteps > 0 {
		label = fmt.Sprintf("pass %d/%d", state.CurrentStep+1, state.MaxSteps)
	}
	if state.Forever {
		label = "forever"
	} else if state.Evaluating {
		label = "evaluating"
	}
	return fmt.Sprintf("loop · %s · %s · Ctrl+X to stop", label, state.Goal)
}

func (c *Controller) persistLocked(state State) error {
	if c.store == nil {
		return errors.New("loop session is unavailable")
	}
	if err := c.store.WriteError(); err != nil {
		return err
	}
	_, err := c.store.AppendCustomEntry(StateEntryType, state)
	return err
}
