package app

import (
	"context"
	"encoding/json"
	"strings"
	"sync"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/tools"
)

const (
	subagentFrameCorrection    = "correction"
	subagentFrameCorrectionAck = "correction_ack"
	// Limit the correction independently of the larger inference frame budget.
	subagentMaxCorrectionBytes  = 16 << 10
	subagentCorrectionPending   = "pending"
	subagentCorrectionQueued    = "queued"
	subagentCorrectionApplied   = "applied"
	subagentCorrectionUnapplied = "unapplied"
	subagentCorrectionUnknown   = "unknown"
)

type subagentCorrection struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Command uint64 `json:"command_id"`
	Text    string `json:"text"`
}

type subagentCorrectionAck struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Command uint64 `json:"command_id"`
	State   string `json:"state"`
}

type subagentCorrectionView struct {
	Command uint64 `json:"command_id"`
	State   string `json:"state"`
}

func dispatchSubagentParentFrame(ctx context.Context, line []byte, client *subagentPipeProvider, inbox *subagentCorrectionInbox) error {
	reply, replyErr := decodeSubagentInferenceReply(line)
	if replyErr == nil {
		return client.receive(ctx, reply)
	}
	// Successful inference replies stay on the single-decode fast path.
	payload, err := subagentPayload(line)
	if err != nil {
		return err
	}
	var correction subagentCorrection
	if err := decodeStrictSubagentJSON(payload, &correction); err != nil || correction.Type != subagentFrameCorrection {
		return replyErr
	}
	return inbox.receive(correction, client.id)
}

func validSubagentCorrection(text string) bool {
	return len(text) <= subagentMaxCorrectionBytes && strings.TrimSpace(text) != ""
}

// The input pump and agent loop share a writer. Seal under the same lock as
// queueing so no receipt can follow the final frame.
type subagentCorrectionInbox struct {
	mu     sync.Mutex
	loop   *agent.Loop
	writer *subagentFrameWriter
	last   uint64
	sealed bool
}

func (in *subagentCorrectionInbox) receive(frame subagentCorrection, id string) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	if frame.ID != id || frame.Command != in.last+1 || !validSubagentCorrection(frame.Text) || in.loop == nil {
		return subagentProtocolError("invalid worker correction")
	}
	if in.sealed {
		return nil // A clean final marks an in-flight correction unapplied.
	}
	in.last = frame.Command
	ack := subagentCorrectionAck{Type: subagentFrameCorrectionAck, ID: id, Command: frame.Command, State: subagentCorrectionQueued}
	in.loop.SteerContent(agent.UserInput{Content: frame.Text, Display: frame.Text, OnSteeringAppend: func() {
		in.mu.Lock()
		defer in.mu.Unlock()
		applied := ack
		applied.State = subagentCorrectionApplied
		_ = in.writer.writeJSON(applied) // A broken writer cannot emit a successful final.
	}})
	return in.writer.writeJSON(ack)
}

func (in *subagentCorrectionInbox) seal() {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.sealed = true
}

func (c *subagentController) sendTool(ctx context.Context, invocation tools.Invocation) tools.Result {
	id, idOK := invocation.Arguments["run_id"].(string)
	text, textOK := invocation.Arguments["text"].(string)
	if !idOK || !textOK || len(invocation.Arguments) != 2 || !c.available() {
		return subagentToolError("Correction requires an enabled researcher, run ID and text.")
	}
	return c.send(ctx, id, text)
}

func (c *subagentController) send(ctx context.Context, id, text string) tools.Result {
	if !validSubagentCorrection(text) {
		return subagentToolError("Correction must be nonblank and at most 16 KiB.")
	}
	c.mu.Lock()
	_, run := c.lookupLocked(id)
	if run == nil || run.view.Status != subagentRunning || run.link == nil {
		c.mu.Unlock()
		return subagentToolError("No running researcher with that ID.")
	}
	previous := run.view.Correction
	if previous != nil && previous.State != subagentCorrectionApplied {
		c.mu.Unlock()
		return subagentToolError("The preceding correction is not confirmed applied. Inspect it; do not resend.")
	}
	command := uint64(1)
	if previous != nil {
		command = previous.Command + 1
	}
	pending := &subagentCorrectionView{Command: command, State: subagentCorrectionPending}
	run.view.Correction = pending
	link := run.link
	c.mu.Unlock()
	data, err := encodeSubagentFrame(subagentCorrection{Type: subagentFrameCorrection, ID: id, Command: command, Text: text})
	var handedOff bool
	if err == nil {
		handedOff, err = link.writeFrame(ctx, data)
	}
	c.mu.Lock()
	if !handedOff {
		// Settlement can copy this command into the retained view before
		// the rejected writer returns. Neither view should consume the ID.
		if run.view.Correction != nil && run.view.Correction.Command == command {
			run.view.Correction = previous
			if view, _ := c.lookupLocked(id); view != nil && view.Correction != nil && view.Correction.Command == command {
				view.Correction = previous
			}
			c.notify()
		}
		c.mu.Unlock()
		return subagentToolError("Correction was not sent.")
	}
	if err != nil && run.view.Correction == pending {
		run.view.Correction = &subagentCorrectionView{Command: command, State: subagentCorrectionUnknown}
	}
	receipt := run.view.Correction
	if receipt.Command != command {
		// A later send can start only after this command was applied.
		// Return our receipt, not the next sender's, even after settlement.
		receipt = &subagentCorrectionView{Command: command, State: subagentCorrectionApplied}
	}
	view := subagentView{ID: id, Status: run.view.Status, Correction: receipt}
	c.mu.Unlock()
	result, _ := json.Marshal(view)
	return subagentToolText(string(result))
}

func (c *subagentController) acknowledgeCorrection(run *subagentRun, ack subagentCorrectionAck) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	prev := run.view.Correction
	if prev == nil || prev.Command != ack.Command {
		return false
	}
	switch ack.State {
	case subagentCorrectionQueued:
		if prev.State != subagentCorrectionPending && prev.State != subagentCorrectionUnknown {
			return false
		}
	case subagentCorrectionApplied:
		if prev.State != subagentCorrectionQueued {
			return false
		}
	default:
		return false
	}
	run.view.Correction = &subagentCorrectionView{Command: ack.Command, State: ack.State}
	c.notify()
	return true
}
