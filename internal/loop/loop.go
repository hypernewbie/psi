// Package loop ports the MIT-licensed pi-loop-minimal behavior into psi's
// agent and session lifecycle. See LICENSE for the upstream notice.
//
// Four loop forms:
//
//	/loop goal <description>  — iterate until the goal is confirmed
//	/loop <N> <task>          — run exactly N iterations
//	/loop forever <task>      — iterate until the user stops it
//	/loop [items] <prompt>    — substitute the current item for {} in the prompt
//
// A list keeps its cursor and reply budget in the session. Only a successful
// solitary loop_next advances it. A solitary loop_pause requests clarification.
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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
)

const (
	NextToolName          = "loop_next"
	PauseToolName         = "loop_pause"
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
// loop runs until the user stops it. A list loop tracks one item at a time.
type State struct {
	Active      bool `json:"active"`
	CurrentStep int  `json:"currentStep"`
	// MaxSteps is the number of passes or list items. Zero means unbounded
	// (goal and forever loops).
	MaxSteps   int    `json:"maxSteps,omitempty"`
	Goal       string `json:"goal"`
	Done       bool   `json:"done"`
	ReasonDone string `json:"reasonDone"`
	Forever    bool   `json:"forever"`
	// Evaluating is set while a completion claim is being checked. The claim
	// only closes the loop once loop_approve confirms it.
	Evaluating  bool      `json:"evaluating"`
	ClaimReason string    `json:"claimReason"`
	list        *listData // Immutable after publication; snapshots stay comparable.
	listReplies int
	pauseReason string
}

const (
	listDefinitionKind = "list-definition"
	listProgressKind   = "list-progress"
	maxTurnsPerItem    = 10
	maxListTaskBytes   = 256 * 1024 // Match the editor's input byte budget.
)

type listData struct {
	id    string
	items []string
}

type listDefinition struct {
	Kind     string   `json:"kind"`
	Template string   `json:"template"`
	Items    []string `json:"items"`
}

type listOutcome string

const (
	listRunning  listOutcome = "running"
	listPaused   listOutcome = "paused"
	listComplete listOutcome = "complete"
	listStopped  listOutcome = "stopped"
	listSafety   listOutcome = "safety-stop"
)

type listProgress struct {
	Kind    string      `json:"kind"`
	ID      string      `json:"definitionId"`
	Step    int         `json:"step"`
	Replies int         `json:"replies"`
	Outcome listOutcome `json:"outcome"`
	Reason  string      `json:"pauseReason,omitempty"`
}

// ListTurn identifies the item that owned a model request.
type ListTurn struct {
	ID   string
	Step int
}

// ListComplete excludes manual and safety stops, which also set Done.
func (state State) ListComplete() bool {
	return state.list != nil && state.Done && state.CurrentStep == state.MaxSteps
}

func (state State) ListTurn() ListTurn {
	if state.pauseReason != "" {
		return ListTurn{}
	}
	return state.activeListTurn()
}

// ListPause returns the saved item and clarification reason, if paused.
func (state State) ListPause() (ListTurn, string) {
	if state.pauseReason == "" {
		return ListTurn{}, ""
	}
	return state.activeListTurn(), state.pauseReason
}

func (state State) activeListTurn() ListTurn {
	if !state.Active || state.list == nil {
		return ListTurn{}
	}
	return ListTurn{ID: state.list.id, Step: state.CurrentStep}
}

func (state State) listTask() string {
	return strings.ReplaceAll(state.Goal, "{}", state.list.items[state.CurrentStep])
}

func validateList(template string, items []string) error {
	if len(items) == 0 {
		return errors.New("provide at least one list item")
	}
	placeholders := strings.Count(template, "{}")
	if placeholders == 0 {
		return errors.New("list prompt needs a {} placeholder")
	}
	literalBytes := len(template) - len("{}")*placeholders
	if literalBytes > maxListTaskBytes {
		return errors.New("expanded list task exceeds the editor byte budget")
	}
	maxItemBytes := (maxListTaskBytes - literalBytes) / placeholders
	for _, item := range items {
		if strings.TrimSpace(item) == "" {
			return errors.New("list items must not be blank")
		}
		if len(item) > maxItemBytes {
			return errors.New("expanded list task exceeds the editor byte budget")
		}
	}
	return nil
}

func EmptyState() State { return State{} }

func Parse(args string) (State, error) {
	args = strings.TrimSpace(args)
	if args == "" {
		return State{}, errors.New("usage: /loop goal <description> | /loop <N> <task> | /loop forever <task> | /loop [items] <prompt with {}>")
	}
	state := State{Active: true}
	var cursor int
	if args[0] == '[' {
		cursor = 1
		var items []string
		for {
			cursor = skipListSpace(args, cursor)
			if cursor == len(args) {
				return State{}, listSyntaxError(cursor, "expected an item and closing bracket")
			}
			start := cursor
			var item string
			if args[cursor] == '"' {
				var err error
				item, cursor, err = quotedListItem(args, cursor+1)
				if err != nil {
					return State{}, err
				}
				cursor = skipListSpace(args, cursor)
			} else {
				for cursor < len(args) && !strings.ContainsRune(",][\"", rune(args[cursor])) {
					cursor++
				}
				item = strings.TrimSpace(args[start:cursor])
			}
			if cursor == len(args) || (args[cursor] != ',' && args[cursor] != ']') {
				return State{}, listSyntaxError(cursor, "expected a comma or closing bracket after the item")
			}
			if strings.TrimSpace(item) == "" {
				return State{}, listSyntaxError(start, "blank item")
			}
			items = append(items, item)
			cursor++
			if args[cursor-1] == ']' {
				break
			}
		}
		promptStart := skipListSpace(args, cursor)
		if promptStart == cursor || promptStart == len(args) {
			return State{}, listSyntaxError(cursor, "expected whitespace and a prompt after the list")
		}
		state.Goal = args[promptStart:]
		if err := validateList(state.Goal, items); err != nil {
			return State{}, listSyntaxError(promptStart, err.Error())
		}
		state.MaxSteps = len(items)
		state.list = &listData{items: items}
		return state, nil
	}
	cursor = strings.IndexFunc(args, unicode.IsSpace)
	if cursor < 0 {
		cursor = len(args)
	}
	mode := args[:cursor]
	state.Goal = strings.TrimSpace(args[cursor:])
	switch mode {
	case "goal":
		if state.Goal == "" {
			return State{}, errors.New("provide a goal description")
		}
	case "forever":
		state.Forever = true
	default:
		if !decimal(mode) {
			return State{}, fmt.Errorf("unknown loop mode %q; use goal, forever, <N> for a count loop, or [items] for a list", mode)
		}
		count, err := strconv.Atoi(mode)
		if err != nil || count < 1 {
			return State{}, errors.New("provide a valid number of passes (N >= 1)")
		}
		state.MaxSteps = count
	}
	if state.Goal == "" {
		return State{}, errors.New("provide a task description")
	}
	return state, nil
}

func skipListSpace(args string, cursor int) int {
	for cursor < len(args) {
		r, size := utf8.DecodeRuneInString(args[cursor:])
		if !unicode.IsSpace(r) {
			break
		}
		cursor += size
	}
	return cursor
}

func quotedListItem(args string, cursor int) (string, int, error) {
	var item strings.Builder
	for cursor < len(args) {
		switch args[cursor] {
		case '"':
			return item.String(), cursor + 1, nil
		case '\\':
			cursor++
			if cursor == len(args) {
				return "", cursor, listSyntaxError(cursor-1, "dangling escape in quoted item")
			}
		}
		// A backslash quotes one character literally, including a quote or
		// another backslash. There are no special escape sequences.
		_, size := utf8.DecodeRuneInString(args[cursor:])
		item.WriteString(args[cursor : cursor+size])
		cursor += size
	}
	return "", cursor, listSyntaxError(cursor, "missing closing quote")
}

func listSyntaxError(cursor int, cause string) error {
	return fmt.Errorf("loop list at byte %d: %s", cursor+1, cause)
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

// CompletionText is the visible notice after the last pass or list item.
func CompletionText(state State) string {
	if state.list != nil {
		return fmt.Sprintf("Loop complete — all %d items done.", state.MaxSteps)
	}
	return fmt.Sprintf("✓ Loop complete — all %d passes done.", state.MaxSteps)
}

// BuildPrompt is the iteration prompt for the working phase.
func BuildPrompt(state State) string {
	if state.list != nil {
		if !state.Active || state.pauseReason != "" {
			return ""
		}
		return fmt.Sprintf("## Loop — Item %d of %d\nTask: %s\nWhen this item is complete, call loop_next by itself. If you need clarification, call loop_pause by itself and state what you need. An ordinary reply does not advance the list.", state.CurrentStep+1, state.MaxSteps, state.listTask())
	}
	if state.MaxSteps > 0 {
		step := state.CurrentStep
		instruction := "This is a refinement pass. Review and improve on the previous pass."
		if step == 0 {
			instruction = "This is the first pass. Do an initial implementation/analysis."
		} else if step >= state.MaxSteps-1 {
			instruction = "This is the **final pass**. Do a final polish."
		}
		return strings.Join([]string{
			fmt.Sprintf("## Loop — Pass %d of %d", step+1, state.MaxSteps),
			"Task: " + state.Goal,
			instruction,
			"",
			"A pass ends when you call loop_next or when you end your turn.",
			"If the goal is fully met earlier, call loop_done and give the reason why.",
		}, "\n")
	}
	if state.Forever {
		return strings.Join([]string{
			"## Forever Loop",
			"Task: " + state.Goal,
			"This work session remains active until the user stops it.",
			"Continue working on the task. Use the available tools when they help.",
		}, "\n")
	}
	return strings.Join([]string{
		fmt.Sprintf("## Loop — Iteration %d", state.CurrentStep+1),
		"Goal: " + state.Goal,
		"Work toward the goal.",
		"Each iteration ends when you end your turn — the loop continues automatically.",
		"When the goal is fully met, call loop_done and give the reason why.",
	}, "\n")
}

// BuildEvaluationPrompt is the checking-phase prompt: a claim was made and it
// has to be judged against the goal itself.
func BuildEvaluationPrompt(state State) string {
	return strings.Join([]string{
		"## Loop — Confirmation check",
		"Goal: " + state.Goal,
		"A claim was made that the goal is met: " + state.ClaimReason,
		"",
		"Has the goal actually been reached? Judge it against the goal itself, not against the claim.",
		"",
		`- Call loop_approve with verdict "reached" and your reason if the goal is genuinely done.`,
		`- Call loop_approve with verdict "not_reached" and what is still missing if it is not.`,
	}, "\n")
}

// BuildResumePrompt keeps the loop open after an unconfirmed claim.
func BuildResumePrompt(state State, why string) string {
	lines := []string{
		fmt.Sprintf("## Loop — Iteration %d (not confirmed)", state.CurrentStep+1),
		"Goal: " + state.Goal,
		"The loop is still open: " + why,
	}
	if state.ClaimReason != "" {
		lines = append(lines, "The claim was: "+state.ClaimReason)
	}
	lines = append(lines, "Keep working on the goal. If part of it looks unreachable, do what is achievable and keep going — the loop only closes when a claim is confirmed.")
	return strings.Join(lines, "\n")
}

// NudgePrompt keeps the current iteration going after the model advanced the
// loop itself, or continues a forever loop.
func NudgePrompt(state State) string {
	if state.Forever {
		return strings.Join([]string{
			"The forever loop remains active.",
			"Continue working on: " + state.Goal,
			"Only the user can stop this work session.",
		}, "\n")
	}
	label := fmt.Sprintf("iteration %d", state.CurrentStep+1)
	if state.MaxSteps > 0 {
		label = fmt.Sprintf("pass %d/%d", state.CurrentStep+1, state.MaxSteps)
	}
	return strings.Join([]string{
		"The loop is still active — " + label + ".",
		"Continue working on: " + state.Goal,
	}, "\n")
}

func SystemPromptAddition(state State) string {
	if !state.Active || state.pauseReason != "" {
		return ""
	}
	if state.list != nil {
		return "\n\n" + BuildPrompt(state)
	}
	if state.Forever {
		return strings.Join([]string{"", "", "## Active Forever Loop", "Task: " + state.Goal, "Continue working until the user stops this work session."}, "\n")
	}
	if state.Evaluating {
		return strings.Join([]string{
			"", "", "## Active Loop — Confirmation check",
			"Goal: " + state.Goal,
			"A completion claim is being checked. Call `loop_approve` with your verdict.",
		}, "\n")
	}
	if state.MaxSteps > 0 {
		return strings.Join([]string{
			"", "", "## Active Loop",
			"Goal: " + state.Goal,
			fmt.Sprintf("Pass: %d/%d", state.CurrentStep+1, state.MaxSteps),
			"Call `loop_next` when this pass is complete.",
			"Call `loop_done` only when the goal is fully met — a claim is confirmed in a follow-up check before the loop closes.",
		}, "\n")
	}
	return strings.Join([]string{
		"", "", "## Active Loop",
		"Goal: " + state.Goal,
		"Iteration: " + strconv.Itoa(state.CurrentStep+1),
		"The loop advances automatically when you end your turn.",
		"Call `loop_done` only when the goal is fully met — a claim is confirmed in a follow-up check before the loop closes.",
	}, "\n")
}

// ToolDefinitions returns controls for the current phase and mode. Runnable
// list items get loop_next and loop_pause. Goal and count loops get loop_done
// while working, with loop_next also available for counts. A confirmation
// check gets only loop_approve. Inactive, forever, and paused loops get none.
func ToolDefinitions(state State) []provider.ToolDef {
	if !state.Active || state.Forever || state.pauseReason != "" {
		return nil
	}
	if state.list != nil {
		next := nextToolDefinition()
		next.Description = "Finish the current list item. Call this tool alone, only after completing the item. An ordinary reply does not advance the list."
		return []provider.ToolDef{next, pauseToolDefinition()}
	}
	if state.Evaluating {
		return []provider.ToolDef{approveToolDefinition()}
	}
	if state.MaxSteps > 0 {
		return []provider.ToolDef{nextToolDefinition(), doneToolDefinition()}
	}
	return []provider.ToolDef{doneToolDefinition()}
}

// IsTool reports whether name is one of the loop tools.
func IsTool(name string) bool {
	return name == NextToolName || name == PauseToolName || name == DoneToolName || name == ApproveToolName
}

func pauseToolDefinition() provider.ToolDef {
	return provider.ToolDef{
		Name:        PauseToolName,
		Description: "Pause the current list item for clarification. Call this tool alone with the question the user needs to answer.",
		Schema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"reason": map[string]any{"type": "string", "description": "What you need the user to clarify"}},
			"required":   []string{"reason"},
		},
	}
}

func nextToolDefinition() provider.ToolDef {
	return provider.ToolDef{
		Name: NextToolName,
		Description: "End this iteration and start the next one. " +
			"An iteration also ends when you end your turn, so this is only needed to move on without ending the turn. " +
			"summary: what was accomplished in this iteration (optional).",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"summary": map[string]any{"type": "string", "description": "What was accomplished in this iteration"},
			},
		},
	}
}

func doneToolDefinition() provider.ToolDef {
	return provider.ToolDef{
		Name: DoneToolName,
		Description: "Claim that the goal is fully met. Call this only when it is. " +
			"The claim is confirmed in a follow-up check before the loop closes. " +
			"reason: why the goal is met.",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"reason": map[string]any{"type": "string", "description": "Why the goal is met (the claim to be checked)"},
			},
			"required": []string{"reason"},
		},
	}
}

func approveToolDefinition() provider.ToolDef {
	return provider.ToolDef{
		Name: ApproveToolName,
		Description: `Answer the loop's confirmation check: has the goal actually been reached? ` +
			`verdict "reached" closes the loop; verdict "not_reached" leaves it open so the work resumes. ` +
			"reason: your justification.",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"verdict": map[string]any{"type": "string", "enum": []string{"reached", "not_reached"}},
				"reason":  map[string]any{"type": "string", "description": "Why the goal is (or is not) reached"},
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
	mu            sync.Mutex
	store         *session.Store
	state         State
	invalidReplay bool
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
	c.invalidReplay = false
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
		var tag struct{ Kind string }
		if err := json.Unmarshal(entry.Custom.Data, &tag); err != nil {
			if c.state.list != nil {
				c.disableInvalidListLocked()
			}
			continue
		}
		switch tag.Kind {
		case listDefinitionKind:
			var definition listDefinition
			if err := decodeListEntry(entry.Custom.Data, &definition); err != nil || entry.Custom.ID == "" || validateList(definition.Template, definition.Items) != nil {
				c.state = EmptyState()
				c.disableInvalidListLocked()
			} else {
				c.state = State{Active: true, Goal: definition.Template, MaxSteps: len(definition.Items), list: &listData{id: entry.Custom.ID, items: definition.Items}}
			}
			continue
		case listProgressKind:
			// Zero is a valid cursor and budget. Missing or null counters
			// must not look like a valid resume on the first item.
			progress := listProgress{Step: -1, Replies: -1}
			if err := decodeListEntry(entry.Custom.Data, &progress); err != nil || !c.replayListProgress(progress) {
				c.disableInvalidListLocked()
			}
			continue
		case "": // Untagged legacy state.
		default:
			if c.state.list != nil || strings.HasPrefix(tag.Kind, "list-") {
				c.disableInvalidListLocked()
			}
			continue
		}
		var state State
		if err := json.Unmarshal(entry.Custom.Data, &state); err != nil || !validState(state) {
			if c.state.list != nil {
				c.disableInvalidListLocked()
			}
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

// The outer tag decode already validated that the payload is one JSON value.
// The tagged formats do not accept legacy flags or other extra fields.
func decodeListEntry(raw json.RawMessage, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}

func (c *Controller) disableInvalidListLocked() {
	if c.state.list != nil {
		c.state = EmptyState()
	}
	c.invalidReplay = true
}

func (c *Controller) InvalidListReplay() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.invalidReplay
}

func (c *Controller) replayListProgress(progress listProgress) bool {
	state := c.state
	if state.list == nil || !state.Active || progress.ID != state.list.id || progress.Step < 0 || progress.Step > state.MaxSteps || progress.Replies < 0 {
		return false
	}
	if progress.Step < state.CurrentStep || progress.Step > state.CurrentStep+1 {
		return false
	}
	if progress.Outcome == listPaused {
		if strings.TrimSpace(progress.Reason) == "" {
			return false
		}
	} else if progress.Reason != "" {
		return false
	}
	// Check the transition, not just the bounds, so corrupt progress cannot
	// rewind a task or replenish its budget.
	sameItem := progress.Step == state.CurrentStep
	paused := state.pauseReason != ""
	switch progress.Outcome {
	case listRunning:
		if progress.Step == state.MaxSteps || progress.Replies >= maxTurnsPerItem {
			return false
		}
		switch {
		case paused: // A clarification resumes the same item without a refund.
			if !sameItem || progress.Replies != state.listReplies {
				return false
			}
		case sameItem:
			if progress.Replies != state.listReplies+1 {
				return false
			}
		case progress.Replies != 0: // Only a new item resets the budget.
			return false
		}
	case listPaused, listStopped:
		if !sameItem || progress.Replies != state.listReplies || (paused && progress.Outcome == listPaused) {
			return false
		}
	case listComplete:
		if sameItem || paused || progress.Step != state.MaxSteps || progress.Replies != 0 {
			return false
		}
	case listSafety:
		if !sameItem || paused || progress.Replies != maxTurnsPerItem || progress.Replies != state.listReplies+1 {
			return false
		}
	default:
		return false
	}
	state.CurrentStep = progress.Step
	state.listReplies = progress.Replies
	state.pauseReason = progress.Reason
	state.Active = progress.Outcome == listRunning || progress.Outcome == listPaused
	state.Done = !state.Active
	if progress.Outcome == listSafety {
		state.ReasonDone = listSafetyText(state)
	}
	c.state = state
	return true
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
	if state.list != nil {
		id, err := c.appendStateLocked(listDefinition{Kind: listDefinitionKind, Template: state.Goal, Items: state.list.items})
		if err != nil {
			return State{}, err
		}
		state.list.id = id // The definition has not been published yet.
	} else if err := c.persistLocked(state); err != nil {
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
	if state.list != nil {
		state.pauseReason = ""
		if err := c.persistListProgressLocked(state, listStopped); err != nil {
			return c.state, false, err
		}
	} else if err := c.persistLocked(state); err != nil {
		return c.state, false, err
	}
	c.state, c.advanced = state, false
	return state, true, nil
}

// PauseList saves the clarification before the worker stops. False means
// the request no longer owns the current item and did not change it.
func (c *Controller) PauseList(ctx context.Context, turn ListTurn, reason string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	state := c.state
	if turn.ID == "" || state.ListTurn() != turn {
		return false, nil
	}
	state.pauseReason = strings.TrimSpace(reason)
	if state.pauseReason == "" {
		return false, errors.New("list pause needs a reason")
	}
	if err := c.persistListProgressLocked(state, listPaused); err != nil {
		return false, err
	}
	c.state = state
	return true, nil
}

// ResumeList is called only once the clarification reply has been saved.
func (c *Controller) ResumeList(turn ListTurn) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.state
	paused, _ := state.ListPause()
	if turn.ID == "" || paused != turn {
		return errors.New("list is no longer waiting for this reply")
	}
	state.pauseReason = ""
	if err := c.persistListProgressLocked(state, listRunning); err != nil {
		return err
	}
	c.state = state
	return nil
}

// AdvanceList settles a solitary successful loop_next after all tool results
// have been saved. The notice is returned only after its transcript write.
func (c *Controller) AdvanceList(ctx context.Context, turn ListTurn) (stop bool, notice string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return true, "", err
	}
	state := c.state
	if turn.ID == "" || state.ListTurn() != turn {
		return true, "", nil
	}
	state.CurrentStep++
	state.listReplies = 0
	outcome := listRunning
	if state.CurrentStep == state.MaxSteps {
		state.Active, state.Done = false, true
		outcome = listComplete
	}
	if err := c.persistListProgressLocked(state, outcome); err != nil {
		return true, "", err
	}
	c.state = state
	if state.Done {
		text := CompletionText(state)
		if _, err := c.store.AppendCustomMessage(CompleteMessageType, text, true, nil); err != nil {
			return true, "", err
		}
		return true, text, nil
	}
	_, err = c.store.AppendCustomMessage(IterationMessageType, BuildPrompt(state), false, nil)
	return err != nil, "", err
}

// RecordListReply accounts for a plain reply before any queued user input
// can replace the reminder or start another request.
func (c *Controller) RecordListReply(ctx context.Context, turn ListTurn) (stop bool, notice string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return true, "", err
	}
	state := c.state
	if turn.ID == "" || state.ListTurn() != turn {
		return true, "", nil
	}
	state.listReplies++
	outcome := listRunning
	if state.listReplies == maxTurnsPerItem {
		state.Active, state.Done = false, true
		state.ReasonDone = listSafetyText(state)
		outcome = listSafety
	}
	if err := c.persistListProgressLocked(state, outcome); err != nil {
		return true, "", err
	}
	c.state = state
	return state.Done, state.ReasonDone, nil
}

func listSafetyText(state State) string {
	return fmt.Sprintf("List loop stopped after %d replies. Item %d of %d is unfinished; %d unstarted. Start a new /loop to run a list again.", maxTurnsPerItem, state.CurrentStep+1, state.MaxSteps, state.MaxSteps-state.CurrentStep-1)
}

// HandleDone records a completion claim. It never closes the loop itself: the
// next turn checks the claim, so a stale or invalid call cannot end the loop.
func (c *Controller) HandleDone(args map[string]any) ControlResult {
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
		return ControlResult{Text: "No active loop. Start one with /loop.", State: c.state, Error: true}
	}
	if c.state.list != nil {
		return ControlResult{Text: "loop_done is unavailable during a list loop.", Error: true}
	}
	if c.state.Forever {
		return ControlResult{Text: "loop_done is unavailable during a forever loop.", State: c.state, Error: true}
	}
	if c.state.Evaluating {
		return ControlResult{Text: "A completion claim is already being checked. Wait for its verdict.", State: c.state, Error: true}
	}
	if reason == "" {
		return ControlResult{Text: "loop_done needs a reason: state why the goal is met. The loop is still active.", State: c.state, Error: true}
	}
	state := c.state
	state.Evaluating, state.ClaimReason = true, reason
	if err := c.persistLocked(state); err != nil {
		return ControlResult{Text: "Could not save loop state: " + err.Error(), State: c.state, Error: true}
	}
	c.state = state
	return ControlResult{Text: "Claim recorded — the goal is confirmed in the next turn before the loop closes.", State: state}
}

// HandleApprove records the checking turn's verdict. "reached" closes the
// loop; anything else leaves it open so the work resumes.
func (c *Controller) HandleApprove(args map[string]any) ControlResult {
	verdict, _ := args["verdict"].(string)
	reason, _ := args["reason"].(string)
	reason = strings.TrimSpace(reason)
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.state.Active {
		return ControlResult{Text: "No active loop. Start one with /loop.", State: c.state, Error: true}
	}
	if c.state.list != nil {
		return ControlResult{Text: "loop_approve is unavailable during a list loop.", Error: true}
	}
	if c.state.Forever {
		return ControlResult{Text: "loop_approve is unavailable during a forever loop.", State: c.state, Error: true}
	}
	if !c.state.Evaluating {
		return ControlResult{Text: "loop_approve is only available while a completion claim is being checked.", State: c.state, Error: true}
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
			return ControlResult{Text: "Could not save loop state: " + err.Error(), State: c.state, Error: true}
		}
		c.state = state
		return ControlResult{Text: fmt.Sprintf("✓ Loop complete after %d iteration(s). Reason: %s", state.CurrentStep+1, state.ReasonDone), State: state}
	}
	state.Evaluating = false
	if err := c.persistLocked(state); err != nil {
		return ControlResult{Text: "Could not save loop state: " + err.Error(), State: c.state, Error: true}
	}
	c.state = state
	return ControlResult{Text: "Not confirmed. The loop stays open — keep working on the goal.", State: state}
}

// HandleNext ends the current iteration and starts the next one. A count loop
// closes when it reaches its cap; every other loop keeps going.
func (c *Controller) HandleNext(args map[string]any) ControlResult {
	summary, _ := args["summary"].(string)
	summary = strings.TrimSpace(summary)
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.state.Active {
		return ControlResult{Text: "No active loop. Start one with /loop.", State: c.state, Error: true}
	}
	if c.state.list != nil {
		return ControlResult{Text: "List controls must settle as a batch.", Error: true}
	}
	if c.state.Forever {
		return ControlResult{Text: "loop_next is unavailable during a forever loop.", State: c.state, Error: true}
	}
	// The advance tool belongs to count loops. In a goal loop the controller
	// owns iteration boundaries, and the model only claims completion.
	if c.state.MaxSteps == 0 {
		return ControlResult{Text: "loop_next is only available in a count loop. The loop advances itself here.", State: c.state, Error: true}
	}
	if c.state.Evaluating {
		return ControlResult{Text: "A completion claim is being checked. Wait for its verdict.", State: c.state, Error: true}
	}
	state := advanceState(c.state)
	if err := c.persistLocked(state); err != nil {
		return ControlResult{Text: "Could not save loop state: " + err.Error(), State: c.state, Error: true}
	}
	c.state, c.advanced = state, true
	if state.Done {
		return ControlResult{Text: CompletionText(state), State: state}
	}
	text := fmt.Sprintf("→ Continuing to iteration %d.", state.CurrentStep+1)
	if summary != "" {
		text += " Summary: " + summary
	}
	return ControlResult{Text: text, State: state}
}

// IterationPrompt is appended after loop_next so the same run starts working
// on the iteration it moved to.
func (c *Controller) IterationPrompt() (string, bool) {
	state := c.Snapshot()
	if !state.Active || state.list != nil || state.Forever || state.Evaluating {
		return "", false
	}
	return BuildPrompt(state), true
}

// ContinuePrompt advances the loop when a turn ends and returns the message
// to append. A turn end right after loop_next must not count the same
// iteration twice: it keeps the current iteration going instead. A count loop
// that reaches its cap appends its visible completion notice and returns no
// continuation.
func (c *Controller) ContinuePrompt() (messageType, content string, ok bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.state.Active || c.state.pauseReason != "" {
		return "", "", false, nil
	}
	if c.state.list != nil {
		return NudgeMessageType, "The current list item is still active.\nTask: " + c.state.listTask(), true, nil
	}
	if c.state.Forever {
		return NudgeMessageType, NudgePrompt(c.state), true, nil
	}
	if c.state.Evaluating {
		// A check turn ended without a verdict; resume rather than accepting it.
		state := c.state
		state.Evaluating = false
		if err := c.persistLocked(state); err != nil {
			return "", "", false, err
		}
		c.state = state
		return ResumeMessageType, BuildResumePrompt(state, "the claim was not confirmed"), true, nil
	}
	if c.advanced {
		// The model already advanced the loop during this run. Keep working on
		// the iteration it moved to instead of counting it again.
		c.advanced = false
		return NudgeMessageType, NudgePrompt(c.state), true, nil
	}
	state := advanceState(c.state)
	// Never advance in memory when the durable state could not be saved.
	if err := c.persistLocked(state); err != nil {
		return "", "", false, err
	}
	c.state = state
	if state.Done {
		if _, err := c.store.AppendCustomMessage(CompleteMessageType, CompletionText(state), true, nil); err != nil {
			return "", "", false, err
		}
		return "", "", false, nil
	}
	return IterationMessageType, BuildPrompt(state), true, nil
}

// EvaluationPrompt is appended after a recorded claim so the same run checks
// it before the loop can close.
func (c *Controller) EvaluationPrompt() (string, bool) {
	state := c.Snapshot()
	if !state.Active || state.list != nil || state.Forever || !state.Evaluating {
		return "", false
	}
	return BuildEvaluationPrompt(state), true
}

// ResumePrompt is appended after a rejected verdict so the work continues in
// the same run.
func (c *Controller) ResumePrompt(reason string) (string, bool) {
	state := c.Snapshot()
	if !state.Active || state.list != nil || state.Forever || state.Evaluating {
		return "", false
	}
	if strings.TrimSpace(reason) == "" {
		reason = "the goal was not confirmed"
	}
	return BuildResumePrompt(state, strings.TrimSpace(reason)), true
}

func (c *Controller) StatusLine() string {
	state := c.Snapshot()
	if !state.Active {
		return ""
	}
	if state.list != nil {
		if state.pauseReason != "" {
			return fmt.Sprintf("loop · item %d/%d paused", state.CurrentStep+1, state.MaxSteps)
		}
		return fmt.Sprintf("loop · item %d/%d · %s · Ctrl+X to stop", state.CurrentStep+1, state.MaxSteps, state.listTask())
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
	_, err := c.appendStateLocked(state)
	return err
}

func (c *Controller) persistListProgressLocked(state State, outcome listOutcome) error {
	_, err := c.appendStateLocked(listProgress{
		Kind: listProgressKind, ID: state.list.id, Step: state.CurrentStep,
		Replies: state.listReplies, Outcome: outcome, Reason: state.pauseReason,
	})
	return err
}

func (c *Controller) appendStateLocked(payload any) (string, error) {
	if c.store == nil {
		return "", errors.New("loop session is unavailable")
	}
	if err := c.store.WriteError(); err != nil {
		return "", err
	}
	return c.store.AppendCustomEntry(StateEntryType, payload)
}
