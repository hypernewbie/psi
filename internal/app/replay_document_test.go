package app

import (
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"slices"
	"testing"

	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/terminal"
)

func TestLivePropertyReplay(t *testing.T) {
	type item struct {
		kind, text string
	}
	for _, tc := range []struct {
		seed   int64
		repeat bool
	}{{4107, true}, {92031, false}} {
		t.Run(fmt.Sprint(tc.seed), func(t *testing.T) {
			dir := t.TempDir()
			store, err := session.New(session.OpenOptions{Cwd: dir, SessionDir: dir, Persist: true})
			if err != nil {
				t.Fatal(err)
			}
			rng := rand.New(rand.NewSource(tc.seed))
			user := fmt.Sprintf("question %d", rng.Intn(100))
			reason := fmt.Sprintf("reason %d", rng.Intn(100))
			// Repeated blocks detect deduplication; distinct blocks detect reordering.
			second := reason
			if !tc.repeat {
				second = "reconsider " + reason
			}
			answer := fmt.Sprintf("  answer %d\n   continuation", rng.Intn(100))
			want := []item{{"user", user}, {"thinking", reason + "\n\n" + second}, {"tool", "read: done"}, {"thinking", reason}, {"assistant", answer}}
			thinking := func(text string) session.ContentBlock {
				return session.ContentBlock{Type: "thinking", Thinking: &session.ThinkingContent{Type: "thinking", Thinking: text}}
			}
			assistant := func(stop string, content ...session.ContentBlock) session.AgentMessage {
				return session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
					Role: "assistant", API: "anthropic-messages", Provider: "anthropic", Model: "synthetic", StopReason: stop, Content: content,
				}}
			}
			call := session.ContentBlock{Type: "toolCall", Call: &session.ToolCall{Type: "toolCall", ID: "synthetic-call", Name: "read", Arguments: map[string]any{"path": "fixture.txt"}}}
			result := session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{Role: "toolResult", ToolCallID: "synthetic-call", ToolName: "read"}}
			text := session.ContentBlock{Type: "text", Text: &session.TextContent{Type: "text", Text: answer}}
			for _, message := range []session.AgentMessage{
				agentMessageUser(user), assistant("toolUse", thinking(" \n"+reason+" "), thinking("\n\t  "), thinking(second+"\n"), call),
				result, assistant("stop", thinking(" "+reason), text),
			} {
				if _, err := store.AppendMessage(message); err != nil {
					t.Fatal(err)
				}
			}
			opened, err := session.OpenFile(store.File(), dir, false)
			if err != nil {
				t.Fatal(err)
			}
			var timeline []item
			complete, err := opened.Timeline(false, 0, func(it session.TranscriptItem) bool {
				timeline = append(timeline, item{string(it.Kind), it.Text})
				return true
			})
			if err != nil || !complete || !slices.Equal(timeline, want) {
				t.Fatalf("timeline got %+v, want %+v (complete=%t error=%v)", timeline, want, complete, err)
			}
			act, err := PrepareActivation(opened)
			if err != nil {
				t.Fatal(err)
			}
			var blocks []item
			if !replayActivationDocument(func(block terminal.DocumentBlock) bool {
				blocks = append(blocks, item{string(block.Kind), block.Text})
				return true
			}, act, true, "", "en") {
				t.Fatal("activation replay did not complete")
			}
			want = append([]item{{"boundary", "session " + opened.Header().ID}}, want...)
			if !slices.Equal(blocks, want) {
				t.Fatalf("activation got %+v, want %+v", blocks, want)
			}
		})
	}
}

func TestActivationReplayRetainsCompletedMessageSource(t *testing.T) {
	dir := t.TempDir()
	store, err := session.New(session.OpenOptions{Cwd: dir, SessionDir: dir, Persist: false})
	if err != nil {
		t.Fatal(err)
	}
	userText := "A resumed user message has enough words to wrap at a narrow width and return to one line when the terminal gets wider."
	assistantText := "The completed assistant paragraph must also reflow from its original source after activation, without a new model response."
	if _, err := store.AppendMessage(agentMessageUser(userText)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", API: "anthropic-messages", Provider: "anthropic", Model: "synthetic",
		StopReason: "stop", Content: []session.ContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: assistantText}}},
	}}); err != nil {
		t.Fatal(err)
	}
	activation, err := PrepareActivation(store)
	if err != nil {
		t.Fatal(err)
	}
	activation.Offline = true
	activation.OfflineErr = errors.New("provider detail sentinel")
	var blocks []terminal.DocumentBlock
	complete := replayActivationDocument(func(block terminal.DocumentBlock) bool {
		blocks = append(blocks, block)
		return true
	}, activation, true, "", "zh")
	if !complete {
		t.Fatal("activation replay stopped")
	}
	if len(blocks) < 2 || blocks[0].Text != "会话 "+store.Header().ID || blocks[1].Text != "离线：provider detail sentinel（可阅读历史，但无法继续会话）" {
		t.Fatalf("localized replay boundary/notice = %+v", blocks)
	}
	var user, assistant string
	for _, block := range blocks {
		switch block.Kind {
		case terminal.DocumentUser:
			user = block.Text
		case terminal.DocumentAssistant:
			assistant = block.Text
		}
	}
	if user != userText || assistant != assistantText {
		t.Fatalf("activation ledger lost message source: user=%q assistant=%q", user, assistant)
	}
	width := 100
	var messageRows []string
	for _, block := range blocks {
		if block.Kind == terminal.DocumentUser || block.Kind == terminal.DocumentAssistant {
			messageRows = append(messageRows, terminal.FormatDocumentBlock(block, width, terminal.PresentationSnapshot{NoColor: true})...)
		}
	}
	want := append(terminal.FormatUserMessageWithDisplay(userText, width, true, terminal.DefaultDisplaySettings()),
		terminal.FormatAssistantMessageWithDisplay(assistantText, width, true, terminal.DefaultDisplaySettings())...)
	if !reflect.DeepEqual(messageRows, want) {
		t.Fatalf("source layouts differ\n got %#v\nwant %#v", messageRows, want)
	}
	if len(terminal.FormatDocument(blocks, width, terminal.PresentationSnapshot{NoColor: true})) == 0 {
		t.Fatal("activation document produced no rows")
	}
}
