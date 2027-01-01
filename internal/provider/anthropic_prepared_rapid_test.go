//go:build rapidtrial

package provider

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"testing"

	"pgregory.net/rapid"
)

type preparedTrialTail uint8

const (
	trialUserTail preparedTrialTail = iota
	trialAdjacentUsers
	trialToolResults
	trialEmptyTail
	trialTailCount
)

type preparedTrialBudget uint8

const (
	trialBelowLimit preparedTrialBudget = iota
	trialAtLimit
	trialAboveLimit
	trialNoRoom
	trialBudgetCount
)

type preparedTrialTurn struct {
	options   byte
	tail      preparedTrialTail
	budget    preparedTrialBudget
	maxTokens int
	text      string
}

func TestRapidAnthropicPreparedTurns(t *testing.T) {
	turn := rapid.Custom(func(t *rapid.T) preparedTrialTurn {
		return preparedTrialTurn{
			options:   rapid.Byte().Draw(t, "options"),
			tail:      preparedTrialTail(rapid.IntRange(0, int(trialTailCount)-1).Draw(t, "tail")),
			budget:    preparedTrialBudget(rapid.IntRange(0, int(trialBudgetCount)-1).Draw(t, "budget")),
			maxTokens: rapid.IntRange(1024, 8192).Draw(t, "max tokens"),
			text:      rapid.StringN(0, 24, 96).Draw(t, "text"),
		}
	})
	rapid.Check(t, func(t *rapid.T) {
		checkAnthropicPreparedTurns(t, rapid.SliceOfN(turn, 3, 6).Draw(t, "turns"))
	})
}

func FuzzAnthropicPreparedTurns(f *testing.F) {
	// Each five-byte group supplies options, tail, budget, output cap and text.
	const bytesPerTurn = 5
	f.Add([]byte{0, 0, 0, 0, 'a', 0, 0, 0, 0, 'b', 0, 0, 0, 0, 'c'})
	f.Add([]byte{33, 2, 1, 0, 0xff, 6, 1, 2, 31, '\n', 25, 3, 3, 63, 0, 16, 0, 0, 63, 'd'})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 3*bytesPerTurn || len(data) > 6*bytesPerTurn || len(data)%bytesPerTurn != 0 {
			return
		}
		turns := make([]preparedTrialTurn, 0, len(data)/bytesPerTurn)
		for len(data) > 0 {
			turns = append(turns, preparedTrialTurn{
				options:   data[0],
				tail:      preparedTrialTail(data[1]) % trialTailCount,
				budget:    preparedTrialBudget(data[2]) % trialBudgetCount,
				maxTokens: 1024 + 28*int(data[3]),
				text:      string(data[4:5]),
			})
			data = data[bytesPerTurn:]
		}
		checkAnthropicPreparedTurns(t, turns)
	})
}
func checkAnthropicPreparedTurns(t interface {
	Helper()
	Fatalf(string, ...any)
}, turns []preparedTrialTurn) {
	t.Helper()
	const (
		toolRound byte = 1 << iota
		signedThinking
		rejectTail
		switchEffort
		leaveUnsealed
		parallelTools
	)
	user := func(text string) Message {
		return Message{Role: "user", Content: []Block{{Type: "text", Text: text}}}
	}
	client := &Client{}
	full := Request{
		Model: ModelMeta{ID: "synthetic", API: "anthropic-messages", Reasoning: true,
			AdaptiveThinking: true, MidConvoEffort: true},
		Thinking: "off",
		Messages: []Message{user("first question")},
	}
	var prefix AnthropicPreparedPrefix
	var priorPolicy AnthropicReplayPolicy
	var first AnthropicPreparedRequest
	var firstBytes []byte
	boundary := 0
	for turn, step := range turns {
		op := step.options
		text := fmt.Sprintf("turn %d: \"<fixture>\" %s", turn, step.text)
		full.System = "instructions for " + text
		full.Tools = []ToolDef{{Name: "read", Description: "read for " + text, Schema: map[string]any{"type": "object"}}}
		if turn > 0 && turns[turn-1].tail == trialEmptyTail {
			full.Messages = append(full.Messages, user("resume after the last answer"))
		}
		// Keep the first extension warm; later turns can force a cold rebuild.
		if turn >= 2 && op&switchEffort != 0 {
			if full.Thinking == "off" {
				full.Thinking = "medium"
			} else {
				full.Thinking = "off"
			}
		}
		if op&toolRound != 0 {
			count := 1
			if op&parallelTools != 0 {
				count = 2
			}
			full.Messages = appendPreparedTrialToolResults(full.Messages, fmt.Sprintf("before_%d", turn), text, count)
		}
		reply := Message{Role: "assistant", Provider: "anthropic", API: "anthropic-messages", Model: full.Model.ID, ThinkingLevel: "medium"}
		if op&signedThinking != 0 {
			reply.Content = append(reply.Content, Block{Type: "thinking", Thinking: text, ThinkingSignature: "synthetic-signature"})
		}
		reply.Content = append(reply.Content, Block{Type: "text", Text: text})
		full.Messages = append(full.Messages, reply)
		nextBoundary := len(full.Messages)
		switch step.tail {
		case trialUserTail:
			full.Messages = append(full.Messages, user("next question: "+text))
		case trialAdjacentUsers:
			full.Messages = append(full.Messages, user("next question: "+text), user("additional instructions"))
		case trialToolResults:
			full.Messages = append(full.Messages, user("look up two files"))
			full.Messages = appendPreparedTrialToolResults(full.Messages, fmt.Sprintf("after_%d", turn), text, 2)
		}

		// Put the output room on either side of the clamp boundary using the
		// full request's token estimate. Wire parity checks suffix accounting.
		full.MaxTokens = step.maxTokens
		room := full.MaxTokens
		switch step.budget {
		case trialBelowLimit:
			room--
		case trialAboveLimit:
			room++
		case trialNoRoom:
			room = 0
		}
		full.Model.ContextWindow = estimateRequestTokens(full) + contextSafetyTokens + room

		policy, ok := ResolveAnthropicReplayPolicy(full.Model, full.Thinking)
		if !ok {
			t.Fatalf("turn %d: generated an invalid policy", turn)
		}
		if policy != priorPolicy {
			prefix, boundary = AnthropicPreparedPrefix{}, 0
		}
		suffix := full
		suffix.Messages = full.Messages[boundary:]
		seal := nextBoundary - boundary
		if prefix.RetainedChunks() > 0 && op&leaveUnsealed != 0 {
			seal = 0
		}

		if op&rejectTail != 0 {
			invalid := full
			// Length-cap the slice so the rejected attempt cannot alter the valid history.
			invalid.Messages = append(full.Messages[:len(full.Messages):len(full.Messages)], Message{
				Role: "user", Content: []Block{{Type: "unsupported"}},
			})
			invalidSuffix := invalid
			invalidSuffix.Messages = invalid.Messages[boundary:]
			_, wantErr := BuildAnthropicRequest(invalid)
			_, gotErr := client.PrepareAnthropic(invalidSuffix, prefix, seal)
			if wantErr == nil || gotErr == nil || gotErr.Error() != wantErr.Error() {
				t.Fatalf("turn %d: rejected tail error = %v, ordinary = %v", turn, gotErr, wantErr)
			}
		}

		expected, err := BuildAnthropicRequest(full)
		if err != nil {
			t.Fatalf("turn %d: ordinary build: %v", turn, err)
		}
		if wantLimit := min(full.MaxTokens, max(1, room)); expected["max_tokens"] != wantLimit {
			t.Fatalf("turn %d: ordinary output limit = %v, want %d", turn, expected["max_tokens"], wantLimit)
		}
		want, err := json.Marshal(expected)
		if err != nil {
			t.Fatalf("turn %d: ordinary marshal: %v", turn, err)
		}
		prepared, err := client.PrepareAnthropic(suffix, prefix, seal)
		if err != nil {
			t.Fatalf("turn %d: prepared build: %v", turn, err)
		}
		got, err := io.ReadAll(&anthropicPreparedReader{body: prepared.Request})
		if err != nil || !bytes.Equal(got, want) || prepared.Request.size != int64(len(want)) {
			t.Fatalf("turn %d: prepared body (size %d, err %v) = %s; ordinary = %s", turn, prepared.Request.size, err, got, want)
		}
		if prepared.Bypass || prepared.Prefix.RetainedChunks() == 0 {
			t.Fatalf("turn %d: short history did not retain a prefix", turn)
		}
		if turn == 0 {
			first, firstBytes = prepared.Request, got
		} else if replay, err := io.ReadAll(&anthropicPreparedReader{body: first}); err != nil || !bytes.Equal(replay, firstBytes) {
			t.Fatalf("turn %d: earlier snapshot changed (read error %v)", turn, err)
		}
		boundary += seal
		prefix, priorPolicy = prepared.Prefix, policy
	}
}

func appendPreparedTrialToolResults(messages []Message, id, text string, count int) []Message {
	call := Message{Role: "assistant", StopReason: "toolUse"}
	results := make([]Message, 0, count)
	for i := range count {
		callID := fmt.Sprintf("%s_%d", id, i)
		call.Content = append(call.Content, Block{Type: "toolCall", ID: callID, Name: "read", Arguments: map[string]any{"path": text}})
		results = append(results, Message{Role: "toolResult", ToolCallID: callID, Content: []Block{{Type: "text", Text: text}}})
	}
	return append(append(messages, call), results...)
}
