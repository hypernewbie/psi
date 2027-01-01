package app

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/provider"
)

// A failed stream must keep skill queues out of storage and the provider, then
// recover both queues as short invocations with their arguments intact.
func TestSkillBlockRecoveryAfterProviderFailure(t *testing.T) {
	r := testRuntime(t)
	steerBlock := replayedSkillText("steer", "STEER_BODY", "")
	followBlock := replayedSkillText("follow", "FOLLOW_BODY", "")
	const steer = "steer-args (/skill:steer)"
	const follow = "follow-args (/skill:follow)"
	streamErr := errors.New("scripted stream failure")
	fake := &provider.Fake{
		TextDeltas: [][]string{{"partial answer"}},
		Errors:     []error{streamErr},
	}
	var once sync.Once
	var loop *agent.Loop
	loop = agent.New(r.store, r.reg, fake, func(ev event.Event) {
		if ev.Type != event.TextDelta {
			return
		}
		once.Do(func() {
			loop.SteerContent(agent.UserInput{Content: steer, Display: steer, Invocation: steer, Source: "skill", SkillBlocks: []string{steerBlock}})
			loop.FollowUpContent(agent.UserInput{Content: follow, Display: follow, Invocation: follow, Source: "skill", SkillBlocks: []string{followBlock}})
		})
	})
	if err := loop.Submit(context.Background(), "initial", r.cfg); err == nil {
		t.Fatal("scripted stream failure did not stop the run")
	}
	if fake.CallCount() != 1 {
		t.Fatalf("provider calls = %d, want one failed stream", fake.CallCount())
	}
	for _, entry := range r.store.Entries() {
		if entry.Kind == "message" && entry.Message != nil && entry.Message.Message.User != nil {
			if user := entry.Message.Message.User; user.Content != "initial" || len(user.SkillBlocks) > 0 {
				t.Fatalf("failed stream persisted queued input: %+v", user)
			}
		}
		if entry.Kind == "custom" && entry.Custom != nil && entry.Custom.CustomType == "psi.input" {
			t.Fatalf("failed stream persisted skill provenance: %s", entry.Custom.Data)
		}
	}
	texts := r.takeSteering(loop)
	if len(texts) != 1 || texts[0] != steer {
		t.Fatalf("steering recovery = %q", texts)
	}
	if got := loop.ClearFollowUp(); len(got) != 1 || got[0] != follow {
		t.Fatalf("follow-up recovery = %q", got)
	}
	if pending := loop.PendingSteering(); len(pending) != 0 {
		t.Fatalf("steering queue = %q, want empty", pending)
	}
	if pending := loop.PendingFollowUp(); len(pending) != 0 {
		t.Fatalf("follow-up queue = %q, want empty", pending)
	}
}
