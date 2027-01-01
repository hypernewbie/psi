package app

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/tools"
)

const (
	subagentFrameInference = "inference"
	subagentFrameReply     = "inference_reply"
)

var errSubagentInference = errors.New("researcher inference failed")

type subagentInferenceRequest struct {
	Type     string             `json:"type"`
	ID       string             `json:"id"`
	Call     uint64             `json:"call"`
	Messages []provider.Message `json:"messages"`
}

type subagentInferenceReply struct {
	Type     string             `json:"type"`
	ID       string             `json:"id"`
	Call     uint64             `json:"call"`
	Delta    *provider.Delta    `json:"delta,omitempty"`
	Response *provider.Response `json:"response,omitempty"`
	Failure  bool               `json:"failure,omitempty"`
	Usage    *provider.Usage    `json:"usage,omitempty"`
}

func decodeSubagentInferenceReply(line []byte) (subagentInferenceReply, error) {
	var frame subagentInferenceReply
	payload, err := subagentPayload(line)
	if err != nil {
		return frame, err
	}
	if err := decodeStrictSubagentJSON(payload, &frame); err != nil || frame.Type != subagentFrameReply || !validSubagentID(frame.ID) || frame.Call == 0 {
		return frame, subagentProtocolError("malformed inference reply")
	}
	switch {
	case frame.Delta != nil && frame.Response == nil && !frame.Failure && frame.Usage == nil:
		if frame.Delta.Kind == provider.DeltaText || frame.Delta.Kind == provider.DeltaThinking {
			return frame, nil
		}
	case frame.Response != nil && frame.Delta == nil && !frame.Failure && frame.Usage == nil:
		return frame, nil
	case frame.Failure && frame.Response == nil && frame.Delta == nil:
		return frame, nil
	}
	return frame, subagentProtocolError("invalid inference reply contents")
}

// relaySubagentInference runs off the reader. The writer provides backpressure
// at the provider callback so ordered deltas cannot outrun the pipe.
func relaySubagentInference(ctx context.Context, client provider.Provider, req provider.Request, id string, call uint64, write func(subagentInferenceReply) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	frame := subagentInferenceReply{Type: subagentFrameReply, ID: id, Call: call}
	var writeErr error
	response, err := client.Send(ctx, req, func(delta provider.Delta) {
		if writeErr == nil {
			update := frame
			update.Delta = &delta
			writeErr = write(update)
			if writeErr != nil {
				cancel()
			}
		}
	})
	if writeErr != nil {
		return writeErr
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || response == nil {
		frame.Failure = true
		var interrupted *provider.StreamInterrupt
		if errors.As(err, &interrupted) && interrupted.KnownUsage() {
			frame.Usage = &interrupted.Partial.Usage
		}
	} else if subagentUnconfirmedFileChange(req, response) {
		frame.Failure = true
		if response.Usage != (provider.Usage{}) {
			frame.Usage = &response.Usage
		}
	} else {
		frame.Response = response
	}
	return write(frame)
}

// Chat Completions compatibility can treat EOF as success without a finish
// reason. A valid tool argument object does not prove the turn finished.
func subagentUnconfirmedFileChange(req provider.Request, response *provider.Response) bool {
	if req.Model.API != "openai-completions" || response.RawStopReason != "" {
		return false
	}
	calls := response.ToolCalls
	if len(response.Content) != 0 {
		calls = response.Content // The agent loop treats Content as authoritative.
	}
	for _, call := range calls {
		if call.Type == "toolCall" && (call.Name == tools.Edit || call.Name == tools.Write) &&
			slices.ContainsFunc(req.Tools, func(tool provider.ToolDef) bool { return tool.Name == call.Name }) {
			return true
		}
	}
	return false
}

// subagentPipeProvider belongs to the child. The input reader delivers replies
// for the current call; the agent loop alone can issue a new call.
type subagentPipeProvider struct {
	id     string
	writer *subagentFrameWriter
	mu     sync.Mutex
	call   uint64
	active bool
	reply  chan subagentInferenceReply
}

func (p *subagentPipeProvider) CloseIdle() {}

func (p *subagentPipeProvider) ValidateRequest(req provider.Request) error {
	_, err := subagentRequest(req, req.Messages)
	return err
}

func (p *subagentPipeProvider) Send(ctx context.Context, req provider.Request, onDelta func(provider.Delta)) (*provider.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	if p.active {
		p.mu.Unlock()
		return nil, subagentProtocolError("overlapping inference calls")
	}
	p.call++
	call := p.call
	p.active = true
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.active = false
		p.mu.Unlock()
	}()
	frame := subagentInferenceRequest{Type: subagentFrameInference, ID: p.id, Call: call, Messages: req.Messages}
	if err := p.writer.writeJSON(frame); err != nil {
		return nil, errSubagentInference
	}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case reply := <-p.reply:
			switch {
			case reply.Failure:
				if reply.Usage != nil {
					return nil, &provider.StreamInterrupt{Partial: &provider.Response{Usage: *reply.Usage}, Err: errSubagentInference}
				}
				return nil, errSubagentInference
			case reply.Response != nil:
				return reply.Response, nil
			case onDelta != nil:
				onDelta(*reply.Delta)
			}
		}
	}
}

func (p *subagentPipeProvider) receive(ctx context.Context, reply subagentInferenceReply) error {
	p.mu.Lock()
	valid := p.active && reply.ID == p.id && reply.Call == p.call
	if valid && reply.Delta == nil {
		p.active = false
	}
	p.mu.Unlock()
	if !valid {
		return subagentProtocolError("unsolicited inference reply")
	}
	select {
	case p.reply <- reply:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
