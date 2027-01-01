package session

import (
	"iter"
	"time"
)

// TransformMessagesForAPI matches Pi's API replay repair. Tool calls that have
// no durable result receive a synthetic error result in the request context;
// the result is never written to the session and the tool is never rerun.
func TransformMessagesForAPI(messages []AgentMessage) []AgentMessage {
	out := make([]AgentMessage, 0, len(messages))
	for message := range MessagesForAPI(messages) {
		out = append(out, message)
	}
	return out
}

// VisitMessagesForAPI emits messages in request order. The source is the
// input index, or -1 for a synthetic tool result with no input message.
func VisitMessagesForAPI(messages []AgentMessage, visit func(message AgentMessage, source int)) {
	for message, source := range MessagesForAPI(messages) {
		visit(message, source)
	}
}

// MessagesForAPI yields repaired replay messages and their source indices.
// System messages can move past tool results but stay in order with each other.
func MessagesForAPI(messages []AgentMessage) iter.Seq2[AgentMessage, int] {
	return func(yield func(AgentMessage, int) bool) {
		var pending []ToolCall
		results := map[string]bool{}
		var heldSystem []int

		closePending := func() bool {
			for _, call := range pending {
				if results[call.ID] {
					continue
				}
				if !yield(AgentMessage{Role: "toolResult", ToolResult: &ToolResultMessage{
					Role:       "toolResult",
					ToolCallID: call.ID,
					ToolName:   call.Name,
					Content:    []UserContentBlock{{Type: "text", Text: &TextContent{Type: "text", Text: "No result provided"}}},
					IsError:    true,
					Timestamp:  time.Now().UnixMilli(),
				}}, -1) {
					return false
				}
			}
			pending = nil
			results = map[string]bool{}
			for _, source := range heldSystem {
				if !yield(messages[source], source) {
					return false
				}
			}
			heldSystem = nil
			return true
		}

		for source, message := range messages {
			switch message.Role {
			case "assistant":
				if !closePending() {
					return
				}
				if message.Assistant == nil || message.Assistant.StopReason == "error" || message.Assistant.StopReason == "aborted" {
					continue
				}
				for _, block := range message.Assistant.Content {
					if block.Type == "toolCall" && block.Call != nil {
						pending = append(pending, *block.Call)
					}
				}
			case "toolResult":
				if message.ToolResult != nil {
					results[message.ToolResult.ToolCallID] = true
				}
			case "system":
				if len(pending) > 0 {
					heldSystem = append(heldSystem, source)
					continue
				}
			case "user":
				if !closePending() {
					return
				}
			}
			if !yield(message, source) {
				return
			}
		}
		closePending()
	}
}
