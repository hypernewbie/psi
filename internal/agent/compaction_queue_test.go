package agent

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/provider"
)

func TestCompactorSetupFailureLeavesQueuedInputForRecovery(t *testing.T) {
	store, _, fake, loop, _ := testSetup(t)
	if _, err := store.AppendMessage(userMsg("older task")); err != nil {
		t.Fatal(err)
	}
	appendAssistantText(t, store, strings.Repeat("older work ", 300))
	if _, err := store.AppendMessage(userMsg("current task")); err != nil {
		t.Fatal(err)
	}
	before := len(store.Entries())
	offline := errors.New("compactor unavailable")
	cfg := Config{
		Model: modelMeta(), KeepRecentTokens: 10,
		CompactionProvider: func() (provider.Provider, provider.ModelMeta, func(), error) {
			loop.Steer("first")
			loop.FollowUpWithProvenance("expanded body", "/skill:demo second", "skill")
			return nil, provider.ModelMeta{}, nil, offline
		},
	}
	if err := loop.Compact(t.Context(), cfg, ""); !errors.Is(err, offline) {
		t.Fatalf("compaction error = %v, want setup failure", err)
	}
	if fake.CallCount() != 0 || len(store.Entries()) != before {
		t.Fatal("failed compactor setup sent or persisted input")
	}
	if got := loop.ClearSteering(); !slices.Equal(got, []string{"first"}) {
		t.Fatalf("recovered steering = %q", got)
	}
	if got := loop.ClearFollowUp(); !slices.Equal(got, []string{"/skill:demo second"}) {
		t.Fatalf("recovered follow-up = %q", got)
	}
}
