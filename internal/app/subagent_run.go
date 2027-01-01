package app

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/tools"
)

const (
	subagentStopGrace     = 5 * time.Second
	subagentParallelLimit = 8
	subagentHistoryLimit  = 8
)

const (
	subagentStarting = "starting"
	subagentRunning  = "running"
	subagentStopping = "stopping"
	subagentSettling = "settling"
)

type subagentView struct {
	ID         string                  `json:"run_id"`
	Status     string                  `json:"status"`
	Tools      []string                `json:"tools,omitzero"`
	Report     string                  `json:"untrusted_report,omitempty"`
	Answer     string                  `json:"untrusted_answer,omitempty"`
	Correction *subagentCorrectionView `json:"correction,omitempty"`
}

type subagentWriterGrant struct {
	ID                 string
	Tools              []string
	cleanupUnconfirmed bool
}

type subagentModeChange struct {
	allowed []string
	writers []subagentWriterGrant
}

func (change subagentModeChange) writerWarning() string {
	if len(change.writers) == 0 {
		return ""
	}
	var warning strings.Builder
	warning.WriteString("\nAccepted file writers keep their grants until they finish or are stopped:")
	for _, writer := range change.writers {
		warning.WriteString("\n- " + writer.ID + ": " + strings.Join(writer.Tools, ", "))
		if writer.cleanupUnconfirmed {
			warning.WriteString(" (cleanup unconfirmed; slot cannot be reused. Check files before retrying.)")
		}
	}
	return warning.String()
}

type subagentGrantRequest struct {
	present bool
	tools   []string
}

type subagentRun struct {
	view      subagentView
	cancel    context.CancelFunc
	done      chan struct{}
	account   string
	link      *subagentLink
	published bool
}

// subagentController is owned by one interactive session. The lock protects
// admission, publication and retained views, never I/O or joins.
type subagentController struct {
	mu             sync.Mutex
	limit          int
	files          bool
	switching      bool
	authTransition string
	active         []*subagentRun
	history        []subagentView
	settledWake    chan struct{}
	updates        chan struct{}
	live           *liveConfig
}

func newSubagentController(live *liveConfig) *subagentController {
	return &subagentController{live: live, updates: make(chan struct{}, 1)}
}

func (c *subagentController) enable(limit int) subagentModeChange {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.setModeLocked(limit, false, nil)
}

func (c *subagentController) enableFiles(limit int) (subagentModeChange, bool) {
	if c.live == nil {
		return subagentModeChange{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	selection := c.live.subagentSelection()
	if !selection.hasTool(tools.Read) || !subagentGrantMutates(selection.tools) {
		return subagentModeChange{}, false
	}
	change := c.setModeLocked(limit, true, subagentFileTools(selection.tools))
	return change, true
}

func (c *subagentController) setModeLocked(limit int, files bool, allowed []string) subagentModeChange {
	c.limit = limit
	c.files = files
	change := subagentModeChange{allowed: allowed}
	for _, run := range c.active {
		if files || !subagentGrantMutates(run.view.Tools) {
			continue
		}
		if run.published {
			// Clean settlement removes the run from active, so a terminal run
			// here still has unconfirmed cleanup.
			change.writers = append(change.writers, subagentWriterGrant{
				ID: run.view.ID, Tools: cloneSubagentGrant(run.view.Tools),
				cleanupUnconfirmed: subagentTerminal(run.view.Status),
			})
			continue
		}
		if run.view.Status == subagentStarting {
			c.stopLocked(run)
		}
	}
	return change
}

func (c *subagentController) disable(cancelActive bool) (bool, subagentModeChange) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change := c.setModeLocked(0, false, nil)
	active := false
	for _, run := range c.active {
		if !subagentTerminal(run.view.Status) {
			active = true
			if cancelActive {
				c.stopLocked(run)
			}
		}
	}
	return active, change
}

func (c *subagentController) occupied() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.active) != 0
}

// Quit can proceed after researcher work ends, even if unconfirmed cleanup
// keeps the slot reserved for the rest of this session.
func (c *subagentController) quitBlocked() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, run := range c.active {
		if !subagentTerminal(run.view.Status) {
			return true
		}
	}
	return false
}

func (c *subagentController) beginSessionChange() (func(bool), error) {
	if c == nil {
		return func(bool) {}, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.active) != 0 {
		return nil, errors.New("Stop the researchers or wait for them to finish before switching sessions.")
	}
	c.switching = true
	return func(changed bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if changed {
			c.limit = 0
			c.files = false
			c.history = nil
			c.notify()
		}
		c.switching = false
	}, nil
}

func (c *subagentController) beginAccountChange(account string, chinese bool) (func(), error) {
	if c == nil {
		return func() {}, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, run := range c.active {
		if run.account == account {
			return nil, errors.New(noticeText(chinese, "login.account-in-use"))
		}
	}
	if c.authTransition != "" {
		return nil, errors.New(noticeText(chinese, "login.account-busy"))
	}
	c.authTransition = account
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.authTransition = ""
	}, nil
}

func (c *subagentController) available() bool {
	if c.live == nil {
		return false
	}
	selection := c.live.subagentSelection()
	if !selection.hasTool(tools.Read) {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.limit == 0 {
		return false
	}
	return !c.files || subagentGrantMutates(selection.tools)
}

func subagentTerminal(status string) bool {
	return status == subagentStatusCompleted || status == subagentStatusFailed || status == subagentStatusCancelled
}

// snapshot lists published reservations in admission order, followed by
// retained outcomes, most recent first.
func (c *subagentController) snapshot() ([]subagentView, int, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	views := make([]subagentView, 0, len(c.active)+len(c.history))
	for _, run := range c.active {
		if run.published {
			views = append(views, run.view)
		}
	}
	for i := len(c.history) - 1; i >= 0; i-- {
		views = append(views, c.history[i])
	}
	return views, c.limit, c.files
}

func (c *subagentController) view(id string) subagentView {
	c.mu.Lock()
	defer c.mu.Unlock()
	if view, _ := c.lookupLocked(id); view != nil {
		return *view
	}
	return subagentView{}
}

// The view is borrowed only until unlock. A retained result has no run.
func (c *subagentController) lookupLocked(id string) (*subagentView, *subagentRun) {
	for _, run := range c.active {
		if run.published && run.view.ID == id {
			return &run.view, run
		}
	}
	for i := range c.history {
		if c.history[i].ID == id {
			return &c.history[i], nil
		}
	}
	return nil, nil
}

func (c *subagentController) stop(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, run := c.lookupLocked(id)
	return c.stopLocked(run)
}

func (c *subagentController) stopLocked(run *subagentRun) bool {
	if run == nil {
		return false
	}
	switch run.view.Status {
	case subagentStarting, subagentRunning, subagentSettling:
		run.view.Status = subagentStopping
		run.cancel()
		return true
	case subagentStopping:
		return true
	}
	return false
}

func (c *subagentController) close() {
	c.mu.Lock()
	c.limit = 0
	c.files = false
	runs := slices.Clone(c.active)
	for _, run := range runs {
		c.stopLocked(run)
	}
	c.mu.Unlock()
	for _, run := range runs {
		<-run.done
	}
}

func (c *subagentController) notify() {
	select {
	case c.updates <- struct{}{}:
	default:
	}
}

func (c *subagentController) reserve(caller context.Context, request subagentGrantRequest) (context.Context, *subagentRun, subagentSelection, error) {
	if c.live == nil {
		return nil, nil, subagentSelection{}, errors.New("Researcher is unavailable.")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	selection := c.live.subagentSelection()
	if c.limit == 0 || c.switching || !selection.hasTool(tools.Read) || selection.live.AuthErr != nil || selection.live.Provider == nil || caller.Err() != nil {
		return nil, nil, subagentSelection{}, errors.New("Researcher is disabled or the required read tool or model is unavailable.")
	}
	if c.files && !subagentGrantMutates(selection.tools) {
		return nil, nil, subagentSelection{}, errors.New("Researcher file tools are unavailable.")
	}
	if request.present && !c.files {
		return nil, nil, subagentSelection{}, errors.New("Researcher tools require file mode.")
	}
	grant := []string{tools.Read}
	if request.present {
		if err := validateSubagentGrant(request.tools); err != nil {
			return nil, nil, subagentSelection{}, errors.New("Researcher tools must be a non-null list of distinct read, edit, or write names.")
		}
		for _, name := range request.tools {
			if !selection.hasTool(name) {
				return nil, nil, subagentSelection{}, errors.New("Requested researcher tools are not available to the parent.")
			}
		}
		grant = cloneSubagentGrant(request.tools)
	}
	if len(c.active) >= c.limit {
		if c.limit == 1 {
			return nil, nil, subagentSelection{}, errors.New("The researcher slot is occupied.")
		}
		return nil, nil, subagentSelection{}, errors.New("All researcher slots are occupied.")
	}
	account := selection.live.Model.ProviderID()
	if selection.live.Model.API == "openai-codex-responses" {
		// Codex resolves its built-in OAuth entry even for a custom route.
		account = "openai-codex"
	}
	if c.authTransition != "" && c.authTransition == account {
		return nil, nil, subagentSelection{}, errors.New("Researcher cannot start during a change to this account.")
	}
	ctx, cancel := context.WithTimeout(context.Background(), subagentMaxDeadline)
	run := &subagentRun{view: subagentView{ID: rand.Text(), Status: subagentStarting, Tools: grant}, cancel: cancel, done: make(chan struct{}), account: account}
	c.active = append(c.active, run)
	return ctx, run, selection, nil
}

func parseSubagentGrantRequest(args map[string]any) (subagentGrantRequest, error) {
	raw, present := args["tools"]
	if !present {
		if len(args) != 1 {
			return subagentGrantRequest{}, errors.New("Researcher accepts only task and optional tools.")
		}
		return subagentGrantRequest{}, nil
	}
	if len(args) != 2 {
		return subagentGrantRequest{}, errors.New("Researcher accepts only task and optional tools.")
	}
	items, ok := raw.([]any)
	if !ok {
		return subagentGrantRequest{}, errors.New("Researcher tools must be a non-null list of distinct read, edit, or write names.")
	}
	names := make([]string, len(items))
	for i, item := range items {
		name, ok := item.(string)
		if !ok {
			return subagentGrantRequest{}, errors.New("Researcher tools must be a non-null list of distinct read, edit, or write names.")
		}
		names[i] = name
	}
	if err := validateSubagentGrant(names); err != nil {
		return subagentGrantRequest{}, errors.New("Researcher tools must be a non-null list of distinct read, edit, or write names.")
	}
	return subagentGrantRequest{present: true, tools: names}, nil
}

func (c *subagentController) spawn(caller context.Context, invocation tools.Invocation) tools.Result {
	task, ok := invocation.Arguments["task"].(string)
	if !ok || strings.TrimSpace(task) == "" {
		return subagentToolError("Researcher requires a nonblank task.")
	}
	request, err := parseSubagentGrantRequest(invocation.Arguments)
	if err != nil {
		return subagentToolError(err.Error())
	}
	ctx, run, selection, err := c.reserve(caller, request)
	if err != nil {
		return subagentToolError(err.Error())
	}

	// The parent call owns cancellation only until acceptance is published.
	cancelStartup := context.AfterFunc(caller, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if run.view.Status == subagentStarting {
			c.stopLocked(run)
		}
	})
	defer cancelStartup()
	admission := make(chan bool, 1)
	go c.execute(ctx, caller, run, selection, task, admission)
	if !<-admission {
		return subagentToolError("Researcher did not accept the assignment.")
	}
	data, _ := json.Marshal(struct {
		ID string `json:"run_id"`
	}{run.view.ID})
	return subagentToolText(string(data))
}

func (c *subagentController) inspect(_ context.Context, invocation tools.Invocation) tools.Result {
	id, ok := invocation.Arguments["run_id"].(string)
	if !ok || len(invocation.Arguments) != 1 || !validSubagentID(id) || !c.available() {
		return subagentToolError("Researcher inspection is unavailable or the run ID is invalid.")
	}
	view := c.view(id)
	if view.ID == "" {
		return subagentToolError("Unknown researcher run ID.")
	}
	data, _ := json.Marshal(view)
	return subagentToolText(string(data))
}

func subagentToolText(text string) tools.Result {
	return tools.Result{Content: []tools.Block{{Type: "text", Text: text}}}
}

func subagentToolError(text string) tools.Result {
	result := subagentToolText(text)
	result.IsError = true
	return result
}

func (c *subagentController) accept(ctx, caller context.Context, run *subagentRun) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if caller.Err() != nil || ctx.Err() != nil || run.view.Status != subagentStarting {
		return false
	}
	run.view.Status = subagentRunning
	run.published = true
	return true
}

func (c *subagentController) settle(run *subagentRun, settled bool, final subagentFrame) {
	c.mu.Lock()
	if run.view.Status == subagentStopping {
		final.Status = subagentStatusCancelled
		final.Text = ""
	}
	if correction := run.view.Correction; correction != nil && correction.State != subagentCorrectionApplied {
		state := subagentCorrectionUnknown
		if settled && final.Status == subagentStatusCompleted {
			state = subagentCorrectionUnapplied
		}
		run.view.Correction = &subagentCorrectionView{Command: correction.Command, State: state}
	}
	run.view.Status, run.view.Answer = final.Status, boundSubagentText(final.Text)
	run.link = nil
	if settled {
		if i := slices.Index(c.active, run); i >= 0 {
			c.active = slices.Delete(c.active, i, i+1)
		}
		if run.published {
			if len(c.history) == subagentHistoryLimit {
				c.history = slices.Delete(c.history, 0, 1)
			}
			c.history = append(c.history, run.view)
		}
	}
	run.cancel()
	close(run.done)
	if c.settledWake != nil {
		close(c.settledWake)
		c.settledWake = nil
	}
	c.mu.Unlock()
	c.notify()
}

func subagentStartRole(grant []string) subagentRole {
	if subagentGrantMutates(grant) {
		return subagentRole{Name: "executor", Instructions: "Carry out the assigned file changes and report the paths you changed in your findings."}
	}
	if slices.Contains(grant, tools.Read) {
		return subagentRole{Name: "researcher", Instructions: "Inspect the named files and cite their paths in your findings."}
	}
	return subagentRole{Name: "researcher", Instructions: "Complete the assignment from the supplied task and context without file tools."}
}

func (c *subagentController) execute(ctx, caller context.Context, run *subagentRun, selection subagentSelection, task string, admission chan<- bool) {
	settled := true
	final := subagentFrame{Status: subagentStatusFailed}
	defer func() {
		c.settle(run, settled, final)
		if !run.published {
			admission <- false
		}
	}()
	client, request, err := selection.assignmentClient()
	if err != nil {
		return
	}
	defer client.CloseIdle()
	grant := cloneSubagentGrant(run.view.Tools)
	start := subagentStart{
		Type: subagentFrameStart, Version: subagentProtocolVersion, ID: run.view.ID,
		Task: task, Role: subagentStartRole(grant),
		DeadlineMs: subagentMaxDeadline.Milliseconds(), Language: selection.language,
		Thinking: request.Thinking, Model: subagentStartModelFrom(request.Model),
		Context: selection.context, Policy: subagentPolicy{Tools: grant},
	}
	request.System = config.RenderSections(subagentWorkerSections(selection.cwd, start))
	request.Tools = subagentWorkerTools(start)
	executable, err := os.Executable()
	if err != nil {
		return
	}
	proc, err := launchSubagentWorker(ctx, subagentLaunchSpec{Executable: executable, Dir: selection.cwd, Start: start})
	if err != nil {
		settled = !errors.Is(err, errSubagentCleanupUnconfirmed)
		return
	}
	final, settled = serveSubagent(ctx, proc, client, request, func(frame subagentFrame) bool {
		switch frame.Type {
		case subagentFrameAccepted:
			c.mu.Lock()
			run.link = proc.link
			c.mu.Unlock()
			if !c.accept(ctx, caller, run) {
				return false
			}
			admission <- true
		case subagentFrameFinal:
			c.mu.Lock()
			if run.view.Status == subagentRunning {
				run.view.Status = subagentSettling
			}
			c.mu.Unlock()
		case subagentFrameCorrectionAck:
			return c.acknowledgeCorrection(run, *frame.Correction)
		case subagentFrameReport:
			c.mu.Lock()
			run.view.Report = boundSubagentText(frame.Text)
			c.mu.Unlock()
			c.notify()
		}
		return true
	})
}

func boundSubagentText(text string) string {
	const limit = 16 << 10
	if len(text) <= limit {
		return text
	}
	end := limit - len(" [truncated]")
	for !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + " [truncated]"
}

func serveSubagent(ctx context.Context, proc *subagentProc, client provider.Provider, base provider.Request, onFrame func(subagentFrame) bool) (subagentFrame, bool) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	exit := make(chan subagentExit, 1)
	go func() { exit <- proc.wait() }()
	shutdown := make(chan struct{})
	finalReceived := make(chan struct{})
	go func() {
		defer close(shutdown)
		select {
		case <-proc.leaderDone:
			return
		case <-ctx.Done():
		case <-finalReceived:
		}
		grace := time.NewTimer(subagentStopGrace)
		defer grace.Stop()
		// A clean final can race the writer acknowledging its last frame.
		// Give the process time to exit without interrupting that write.
		stop := ctx.Done()
		for {
			select {
			case <-stop:
				proc.link.closeInput()
				proc.stdio.stopInput()
				stop = nil
			case <-proc.leaderDone:
				return
			case <-grace.C:
				proc.terminate()
				return
			}
		}
	}()

	type pendingCall struct {
		done          chan error
		terminalWrite atomic.Bool
	}
	var call *pendingCall
	var final subagentFrame
	failed := false
	for {
		// Continue draining after stop. The independent waiter bounds drain
		// lifetime after exit and the shutdown watcher bounds cooperative exit.
		frame, err := proc.next(context.Background())
		if err != nil {
			failed = failed || !errors.Is(err, io.EOF)
			break
		}
		if frame.Type == subagentFrameFinal {
			if call != nil && !call.terminalWrite.Load() {
				failed = true
				cancel()
			}
			final = frame
			onFrame(frame)
			close(finalReceived)
			continue
		}
		if ctx.Err() != nil {
			continue
		}
		if frame.Type != subagentFrameInference {
			if !onFrame(frame) {
				failed = true
				cancel()
			}
			continue
		}
		if call != nil {
			if !call.terminalWrite.Load() {
				failed = true
				cancel()
				continue
			}
			// A new call can arrive before Go gets the write acknowledgement
			// for the previous terminal reply. That write has its own bound.
			previous := call
			call = nil
			if err := <-previous.done; err != nil {
				failed = true
				cancel()
				continue
			}
		}
		call = &pendingCall{done: make(chan error, 1)}
		go func(call *pendingCall, frame subagentFrame) {
			err := sendSubagentCall(ctx, proc, client, base, frame.Request, &call.terminalWrite)
			if err != nil {
				cancel()
			}
			call.done <- err
		}(call, frame)
	}
	if failed || final.Type != subagentFrameFinal {
		cancel()
	}
	if call != nil {
		failed = <-call.done != nil || failed
	}
	cancel()
	<-shutdown
	result := <-exit
	settled := result.settled()
	if failed || !settled || result.Code != 0 || result.Err != nil || final.Status == "" {
		return subagentFrame{Status: subagentStatusFailed}, settled
	}
	return final, settled
}

func sendSubagentCall(ctx context.Context, proc *subagentProc, client provider.Provider, base provider.Request, call *subagentInferenceRequest, terminalWrite *atomic.Bool) error {
	request, err := subagentRequest(base, call.Messages)
	if err != nil {
		return err
	}
	return relaySubagentInference(ctx, client, request, call.ID, call.Call, func(frame subagentInferenceReply) error {
		data, err := encodeSubagentFrame(frame)
		if err != nil {
			return err
		}
		if terminalWrite != nil && frame.Delta == nil {
			terminalWrite.Store(true)
		}
		_, err = proc.link.writeFrame(ctx, data)
		return err
	})
}
