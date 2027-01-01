package app

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/tools"
)

const subagentStopGrace = 5 * time.Second

const (
	subagentStarting = "starting"
	subagentRunning  = "running"
	subagentStopping = "stopping"
	subagentSettling = "settling"
)

type subagentView struct {
	ID         string                  `json:"run_id"`
	Status     string                  `json:"status"`
	Report     string                  `json:"untrusted_report,omitempty"`
	Answer     string                  `json:"untrusted_answer,omitempty"`
	Correction *subagentCorrectionView `json:"correction,omitempty"`
}

type subagentRun struct {
	view    subagentView
	cancel  context.CancelFunc
	done    chan struct{}
	account string
	link    *subagentLink
}

// subagentController is owned by one interactive session. The lock protects
// admission, publication and retained views, never I/O or joins.
type subagentController struct {
	mu             sync.Mutex
	enabled        bool
	switching      bool
	authTransition string
	active         *subagentRun
	latest         subagentView
	updates        chan struct{}
	live           *liveConfig
}

func newSubagentController(live *liveConfig) *subagentController {
	return &subagentController{live: live, updates: make(chan struct{}, 1)}
}

func (c *subagentController) enable() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.enabled = true
}

func (c *subagentController) disable(cancelActive bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.enabled = false
	if c.active == nil {
		return false
	}
	if cancelActive {
		c.stopLocked(c.active.view.ID)
	}
	return true
}

func (c *subagentController) occupied() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active != nil
}

// Quit can proceed after researcher work ends, even if unconfirmed cleanup
// keeps the slot reserved for the rest of this session.
func (c *subagentController) quitBlocked() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active == nil {
		return false
	}
	select {
	case <-c.active.done:
		return false
	default:
		return true
	}
}

func (c *subagentController) beginSessionChange() (func(bool), error) {
	if c == nil {
		return func(bool) {}, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active != nil {
		return nil, errors.New("Stop the researcher or wait for it to finish before switching sessions.")
	}
	c.switching = true
	return func(changed bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if changed {
			c.enabled = false
			c.latest = subagentView{}
			c.notify()
		}
		c.switching = false
	}, nil
}

func (c *subagentController) beginAccountChange(account string) (func(), error) {
	if c == nil {
		return func() {}, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active != nil && c.active.account == account {
		return nil, errors.New("Stop the researcher or wait for it to finish before changing this account.")
	}
	if c.authTransition != "" {
		return nil, errors.New("Finish the current account operation first.")
	}
	c.authTransition = account
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.authTransition = ""
	}, nil
}

func (c *subagentController) available() bool {
	if c.live == nil || !c.live.subagentSelection().read {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.enabled
}

func (c *subagentController) view() subagentView {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active != nil {
		return c.active.view
	}
	return c.latest
}

func (c *subagentController) stop(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stopLocked(id)
}

func (c *subagentController) stopLocked(id string) bool {
	if c.active == nil || c.active.view.ID != id {
		return false
	}
	switch c.active.view.Status {
	case subagentStarting, subagentRunning, subagentSettling:
		c.active.view.Status = subagentStopping
		c.active.cancel()
		return true
	case subagentStopping:
		return true
	}
	return false
}

func (c *subagentController) close() {
	c.mu.Lock()
	c.enabled = false
	run := c.active
	if run != nil {
		c.stopLocked(run.view.ID)
	}
	c.mu.Unlock()
	if run != nil {
		<-run.done
	}
}

func (c *subagentController) notify() {
	select {
	case c.updates <- struct{}{}:
	default:
	}
}

func (c *subagentController) reserve(caller context.Context) (context.Context, *subagentRun, subagentSelection, error) {
	if c.live == nil {
		return nil, nil, subagentSelection{}, errors.New("Researcher is unavailable.")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	selection := c.live.subagentSelection()
	if !c.enabled || c.switching || !selection.read || selection.live.AuthErr != nil || selection.live.Provider == nil || caller.Err() != nil {
		return nil, nil, subagentSelection{}, errors.New("Researcher is disabled or the required read tool or model is unavailable.")
	}
	if c.active != nil {
		return nil, nil, subagentSelection{}, errors.New("The researcher slot is occupied.")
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
	run := &subagentRun{view: subagentView{ID: rand.Text(), Status: subagentStarting}, cancel: cancel, done: make(chan struct{}), account: account}
	c.active = run
	return ctx, run, selection, nil
}

func (c *subagentController) spawn(caller context.Context, invocation tools.Invocation) tools.Result {
	task, ok := invocation.Arguments["task"].(string)
	if !ok || len(invocation.Arguments) != 1 || strings.TrimSpace(task) == "" {
		return subagentToolError("Researcher requires a nonblank task with paths to inspect.")
	}
	ctx, run, selection, err := c.reserve(caller)
	if err != nil {
		return subagentToolError(err.Error())
	}

	// The parent call owns cancellation only until acceptance is published.
	cancelStartup := context.AfterFunc(caller, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if run.view.Status == subagentStarting {
			run.view.Status = subagentStopping
			run.cancel()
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
	c.mu.Lock()
	view := c.latest
	if c.active != nil && c.active.view.ID == id {
		view = c.active.view
	}
	c.mu.Unlock()
	if view.ID != id {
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
	return true
}

func (c *subagentController) settle(run *subagentRun, published, settled bool, final subagentFrame) {
	c.mu.Lock()
	if correction := run.view.Correction; correction != nil && correction.State != subagentCorrectionApplied {
		state := subagentCorrectionUnknown
		if settled && final.Status == subagentStatusCompleted {
			state = subagentCorrectionUnapplied
		}
		run.view.Correction = &subagentCorrectionView{Command: correction.Command, State: state}
	}
	if run.view.Status == subagentStopping {
		final.Status = subagentStatusCancelled
		final.Text = ""
	}
	run.view.Status, run.view.Answer = final.Status, boundSubagentText(final.Text)
	if settled {
		c.active = nil
		if published {
			c.latest = run.view
		}
	}
	c.mu.Unlock()
	run.cancel()
	close(run.done)
	c.notify()
}

func (c *subagentController) execute(ctx, caller context.Context, run *subagentRun, selection subagentSelection, task string, admission chan<- bool) {
	published, settled := false, true
	final := subagentFrame{Status: subagentStatusFailed}
	defer func() {
		c.settle(run, published, settled, final)
		if !published {
			admission <- false
		}
	}()
	client, request, err := selection.assignmentClient()
	if err != nil {
		return
	}
	defer client.CloseIdle()
	start := subagentStart{
		Type: subagentFrameStart, Version: subagentProtocolVersion, ID: run.view.ID,
		Task: task, Role: subagentRole{Name: "researcher", Instructions: "Inspect the named files and cite their paths in your findings."},
		DeadlineMs: subagentMaxDeadline.Milliseconds(), Language: selection.language,
		Thinking: request.Thinking, Model: subagentStartModelFrom(request.Model),
		Context: selection.context, Policy: subagentPolicy{Tools: []string{"read"}},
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
			published = c.accept(ctx, caller, run)
			if !published {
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
