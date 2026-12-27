package main

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"testing"
	"testing/synctest"
	"time"
)

func TestTypingIndicatorRenewalLimits(t *testing.T) {
	for _, tc := range []struct {
		name string
		max  time.Duration
		err  error
		want int
	}{
		// An immediate request and two renewals before the five-second cutoff.
		{"deadline", 5 * time.Second, nil, 3},
		{"consecutive failures", time.Minute, errors.New("synthetic failure"), typingMaxFailures},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				calls := 0
				stop := startTyping(t.Context(), "channel-1", 2*time.Second, tc.max, func(channelID string) error {
					if channelID != "channel-1" {
						t.Errorf("channel = %q", channelID)
					}
					calls++
					return tc.err
				}, nil)
				// Advance the fake clock past the first prohibited renewal.
				<-time.After(9 * time.Second)
				stop()
				if calls != tc.want {
					t.Fatalf("typing requests = %d, want %d", calls, tc.want)
				}
			})
		})
	}
}

func TestTurnCancellationReachesTypingRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, err := newDiscordTransport("test", mustSettings(t, `{channels:{discord:{}}}`), log.New(io.Discard, "", 0))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		release := make(chan struct{})
		calls := 0
		d.session.Client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			<-release
			if req.Context().Err() != context.Canceled {
				t.Error("typing request outlived the turn")
			}
			return nil, context.Canceled
		})
		stop := d.startTyping(ctx, "channel-1")
		synctest.Wait()
		cancel()
		close(release)
		stop()
		if calls != 1 {
			t.Fatalf("typing requests = %d, want 1", calls)
		}
	})
}

// TestTypingIndicatorIgnoresAnEmptyChannel proves no request is made without
// a channel.
func TestTypingIndicatorIgnoresAnEmptyChannel(t *testing.T) {
	called := false
	stop := startTyping(context.Background(), "", time.Millisecond, time.Minute, func(string) error {
		called = true
		return nil
	}, nil)
	stop()
	if called {
		t.Fatal("a typing request was sent without a channel")
	}
}

// TestConversationShowsTheWorkingIndicator proves an ordinary turn starts
// the indicator in its channel.
func TestConversationShowsTheWorkingIndicator(t *testing.T) {
	workspace := writeWorkspace(t, map[string]string{"AGENTS.md": "rules"})
	state, err := openState(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer state.close()
	owner := "123456789012345678"
	tr := &recordingTransport{}
	rt := testRuntime(t, workspace, state, tr, &fakeFactory{replies: []string{"reply"}}, owner)
	chat := &conversation{key: "dm:one", rt: rt}
	chat.ctx, chat.cancel = context.WithCancel(context.Background())
	defer chat.close()

	dm := inboundMessage{MessageID: "223456789012345678", ChannelID: "323456789012345678", AuthorID: owner, IsDM: true}
	chat.handle(sourceTurn{message: dm, text: "hello", replyTo: dm.MessageID})

	tr.mu.Lock()
	defer tr.mu.Unlock()
	if len(tr.typing) != 1 || tr.typing[0] != dm.ChannelID {
		t.Fatalf("typing = %v", tr.typing)
	}
}

// TestCommandTurnsDoNotShowTheWorkingIndicator proves a command reply, which
// is immediate, does not flash the indicator.
func TestCommandTurnsDoNotShowTheWorkingIndicator(t *testing.T) {
	workspace := writeWorkspace(t, map[string]string{"AGENTS.md": "rules"})
	state, err := openState(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer state.close()
	owner := "123456789012345678"
	tr := &recordingTransport{}
	rt := testRuntime(t, workspace, state, tr, &fakeFactory{}, owner)
	chat := &conversation{key: "dm:one", rt: rt}
	chat.ctx, chat.cancel = context.WithCancel(context.Background())
	defer chat.close()

	dm := inboundMessage{MessageID: "223456789012345678", ChannelID: "323456789012345678", AuthorID: owner, IsDM: true}
	chat.handle(sourceTurn{message: dm, text: "/status"})
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if len(tr.typing) != 0 {
		t.Fatalf("typing = %v", tr.typing)
	}
}
