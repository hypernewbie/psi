package main

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/session"
)

func TestStatusReportsSavedContextWithoutStartingATurn(t *testing.T) {
	workspace := writeWorkspace(t, map[string]string{"AGENTS.md": "workspace rules"})
	stateDir := t.TempDir()
	const owner = "123456789012345678"
	msg := inboundMessage{MessageID: "223456789012345678", ChannelID: "323456789012345678", AuthorID: owner, IsDM: true}
	const route = "dm:one"
	var before routeState
	t.Run("save a measured turn", func(t *testing.T) {
		state, err := openState(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		defer state.close()
		rt := testRuntime(t, workspace, state, &recordingTransport{}, &fakeFactory{}, owner)
		chat := &conversation{key: route, rt: rt}
		chat.ctx, chat.cancel = context.WithCancel(context.Background())
		defer chat.close()
		chat.handle(sourceTurn{message: msg, text: "private question"})
		if chat.store == nil {
			t.Fatal("turn produced no session")
		}
		if _, err := chat.store.AppendMessage(session.AgentMessage{
			Role: "assistant",
			Assistant: &session.AssistantMessage{
				Role: "assistant", StopReason: "stop",
				Usage: session.Usage{Input: 12000, Output: 500, CacheRead: 3000},
			},
		}); err != nil {
			t.Fatal(err)
		}
		var found bool
		before, found, err = state.route(route)
		if err != nil || !found || before.SessionID == "" {
			t.Fatalf("no saved session: %v", err)
		}
	})
	if t.Failed() {
		return
	}

	state, err := openState(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.close()
	factory := &fakeFactory{}
	tr := &recordingTransport{}
	rt := testRuntime(t, workspace, state, tr, factory, owner)
	chat := &conversation{key: route, rt: rt}
	chat.ctx, chat.cancel = context.WithCancel(context.Background())
	defer chat.close()

	if !chat.handleCommand(sourceTurn{message: msg}, "/status", "") {
		t.Fatal("status command not handled")
	}
	want := "**Context:** ~15.5k / 128k tokens (12.1%)\n**Model:** demo/large-model\n1 turn"
	if got := tr.messages(); len(got) != 1 || got[0] != want {
		t.Fatalf("status = %q, want %q", got, want)
	}
	if chat.store != nil || len(factory.fakes) != 0 {
		t.Fatal("status initialized the conversation or the provider")
	}
	after, found, err := state.route(route)
	if err != nil || !found || after != before {
		t.Fatalf("status changed the saved route: %v", err)
	}

	// An incompatible saved scope must not contribute even aggregate counts.
	after.Scope += "-old"
	if err := state.saveRoute(route, after); err != nil {
		t.Fatal(err)
	}
	want = "**Context:** 128k token window\n**Model:** demo/large-model\nNext message starts a new chat."
	if got := chat.statusReport(msg); got != want {
		t.Errorf("status for old scope = %q, want %q", got, want)
	}
	if saved, found, err := state.route(route); err != nil || !found || saved != after {
		t.Fatalf("status reset the old scope: %v", err)
	}
}

func TestStatusForNewChatShowsWindowWithoutCreatingASession(t *testing.T) {
	state, err := openState(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer state.close()
	const owner = "123456789012345678"
	msg := inboundMessage{ChannelID: "323456789012345678", AuthorID: owner, IsDM: true}
	factory := &fakeFactory{}
	rt := testRuntime(t, t.TempDir(), state, &recordingTransport{}, factory, owner)
	chat := &conversation{key: "dm:one", rt: rt}

	want := "**Context:** 128k token window\n**Model:** demo/large-model\nNew chat — send a message to start."
	if got := chat.statusReport(msg); got != want {
		t.Errorf("status = %q, want %q", got, want)
	}
	if _, found, err := state.route(chat.key); err != nil || found {
		t.Fatalf("status wrote a route: found=%t err=%v", found, err)
	}
	if _, err := os.Lstat(state.routeDir(chat.key)); !os.IsNotExist(err) {
		t.Fatalf("status touched the transcript directory: %v", err)
	}
	if chat.store != nil || len(factory.fakes) != 0 {
		t.Fatal("status initialized the conversation or the provider")
	}

	// A persisted model preference still applies before the first message.
	if err := state.saveRoute(chat.key, routeState{Model: "demo/small-model"}); err != nil {
		t.Fatal(err)
	}
	if got := chat.statusReport(msg); !strings.Contains(got, "**Model:** demo/small-model\n") {
		t.Errorf("status ignored the saved model: %q", got)
	}
}
