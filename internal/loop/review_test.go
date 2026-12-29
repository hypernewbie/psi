package loop

import (
	"context"
	"errors"
	"testing"

	"github.com/hypernewbie/psi/internal/session"
)

func TestListLoopReconstructFromActiveBranch(t *testing.T) {
	store, controller := newTestController(t)
	ctx := context.Background()
	root, err := store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: "root"}})
	if err != nil {
		t.Fatal(err)
	}
	state, err := controller.Start("[alpha,beta] Review {}")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := controller.SettleList(ctx, state.ListTurn(), ListResponse{Calls: 1, Control: NextToolName}); err != nil {
		t.Fatal(err)
	}
	beta := controller.Snapshot().ListTurn()
	if _, err := controller.SettleList(ctx, beta, ListResponse{}); err != nil {
		t.Fatal(err)
	}
	if ok, err := controller.SettleList(ctx, beta, ListResponse{Calls: 1, Control: PauseToolName, Reason: "Which files?"}); !ok || err != nil {
		t.Fatalf("pause = %v, %v", ok, err)
	}
	path, err := store.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	pausedLeaf := path[len(path)-1].Custom.ID
	reopen := func() *Controller {
		t.Helper()
		reopened, err := session.OpenFile(store.File(), store.Cwd(), true)
		if err != nil {
			t.Fatal(err)
		}
		c := NewController(reopened)
		if err := c.Reconstruct(); err != nil {
			t.Fatal(err)
		}
		return c
	}
	if restored := reopen().Snapshot(); restored.listReplies != 1 || !restored.Active {
		t.Fatalf("paused reply budget = %+v", restored)
	} else if turn, reason := restored.ListPause(); turn != beta || reason != "Which files?" {
		t.Fatalf("restored pause = %+v, %q", turn, reason)
	}
	if err := store.Branch(root); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendCustomEntry(StateEntryType, listProgress{Kind: listProgressKind, ID: beta.ID, Step: 1, Outcome: listRunning}); err != nil {
		t.Fatal(err)
	}
	if err := controller.Reconstruct(); err != nil || controller.Snapshot().Active {
		t.Fatalf("unrelated branch restored list, err=%v", err)
	}
	if err := store.Branch(pausedLeaf); err != nil {
		t.Fatal(err)
	}
	if err := controller.Reconstruct(); err != nil {
		t.Fatal(err)
	}
	if err := controller.ResumeList(beta); err != nil {
		t.Fatal(err)
	}
	for replies := 2; replies <= maxTurnsPerItem; replies++ {
		stop, err := controller.SettleList(ctx, beta, ListResponse{})
		if err != nil || stop != (replies == maxTurnsPerItem) {
			t.Fatalf("reply %d: stop=%v err=%v", replies, stop, err)
		}
	}
	stopped := reopen()
	if state := stopped.Snapshot(); state.Active || !state.Done || state.CurrentStep != 1 || state.listReplies != maxTurnsPerItem {
		t.Fatalf("safety stop not restored: %+v", state)
	}
	if next, err := stopped.Start("[fresh] Review {}"); err != nil || next.CurrentStep != 0 || next.ListTurn().ID == beta.ID {
		t.Fatalf("fresh list = %+v, %v", next, err)
	}
}

func TestListLoopStopRevokesPendingControls(t *testing.T) {
	store, c := newTestController(t)
	state, err := c.Start("[alpha,beta] Review {}")
	if err != nil {
		t.Fatal(err)
	}
	turn := state.ListTurn()
	next := ListResponse{Calls: 1, Control: NextToolName}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	before := store.EntryCount()
	if stop, err := c.SettleList(cancelled, turn, next); !stop || !errors.Is(err, context.Canceled) || store.EntryCount() != before || c.Snapshot() != state {
		t.Fatalf("cancelled advance: stop=%v, err=%v, state=%+v", stop, err, c.Snapshot())
	}
	if stop, err := c.SettleList(t.Context(), turn, ListResponse{Calls: 1, Control: PauseToolName, Reason: "Which file?"}); !stop || err != nil {
		t.Fatalf("pause: stop=%v, err=%v", stop, err)
	}
	before = store.EntryCount()
	if _, err := c.Start("goal replace paused list"); err == nil || store.EntryCount() != before {
		t.Fatal("a second loop displaced the pause")
	}
	if _, stopped, err := c.Stop("manual"); err != nil || !stopped {
		t.Fatalf("manual stop: stopped=%v, err=%v", stopped, err)
	}
	if err := c.Reconstruct(); err != nil || c.InvalidListReplay() || !c.Snapshot().Done || c.Snapshot().Active || c.Snapshot().ListComplete() {
		t.Fatalf("manual stop lost on replay: state=%+v, err=%v", c.Snapshot(), err)
	}
	fresh, err := c.Start("[fresh] Review {}")
	if err != nil {
		t.Fatal(err)
	}
	before = store.EntryCount()
	if err := c.ResumeList(turn); err == nil {
		t.Fatal("stale clarification resumed another list")
	}
	if stop, err := c.SettleList(t.Context(), turn, next); !stop || err != nil || c.Snapshot() != fresh || store.EntryCount() != before {
		t.Fatalf("late control changed a new list at the same cursor: stop=%v err=%v", stop, err)
	}
}

func TestListLoopInvalidDefinitionDisablesPreviousList(t *testing.T) {
	for _, tc := range []struct {
		name  string
		entry any
	}{
		{"empty", listDefinition{Kind: listDefinitionKind, Template: "{}"}},
		{"blank", listDefinition{Kind: listDefinitionKind, Template: "{}", Items: []string{"alpha", " "}}},
		{"no_placeholder", listDefinition{Kind: listDefinitionKind, Template: "task", Items: []string{"alpha"}}},
		{"legacy_flags", map[string]any{"kind": listDefinitionKind, "items": []string{"alpha"}, "template": "{}", "forever": true}},
		{"unknown_kind", map[string]any{"kind": "list-unknown"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, c := newTestController(t)
			if _, err := c.Start("[previous] Review {}"); err != nil {
				t.Fatal(err)
			}
			if _, err := store.AppendCustomEntry(StateEntryType, tc.entry); err != nil {
				t.Fatal(err)
			}
			if err := c.Reconstruct(); err != nil || !c.InvalidListReplay() || c.Snapshot().Active {
				t.Fatalf("unsafe replay: state=%+v err=%v", c.Snapshot(), err)
			}
		})
	}
}

func TestListLoopCorruptProgressDoesNotRollBack(t *testing.T) {
	for _, tc := range []struct {
		name     string
		progress listProgress
	}{
		{"rewound", listProgress{Step: 0, Outcome: listRunning}},
		{"range", listProgress{Step: 5, Outcome: listRunning}},
		{"budget", listProgress{Step: 1, Replies: 10, Outcome: listRunning}},
		{"missing_pause_reason", listProgress{Step: 1, Outcome: listPaused}},
		{"invalid_completion", listProgress{Step: 1, Outcome: listComplete}},
		{"running_past_end", listProgress{Step: 2, Outcome: listRunning}},
		{"premature_safety_stop", listProgress{Step: 1, Replies: 1, Outcome: listSafety}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, controller := newTestController(t)
			state, err := controller.Start("[alpha,beta] Review {}")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := controller.SettleList(t.Context(), state.ListTurn(), ListResponse{Calls: 1, Control: NextToolName}); err != nil {
				t.Fatal(err)
			}
			tc.progress.Kind, tc.progress.ID = listProgressKind, state.ListTurn().ID
			if _, err := store.AppendCustomEntry(StateEntryType, tc.progress); err != nil {
				t.Fatal(err)
			}
			if err := controller.Reconstruct(); err != nil || !controller.InvalidListReplay() || controller.Snapshot() != EmptyState() {
				t.Fatalf("corrupt progress was not rejected: %+v err=%v", controller.Snapshot(), err)
			}
		})
	}
}

func TestListLoopIncompleteProgressCannotResumePause(t *testing.T) {
	for _, field := range []string{"step", "replies"} {
		t.Run(field, func(t *testing.T) {
			store, controller := newTestController(t)
			state, err := controller.Start("[alpha] Review {}")
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := controller.SettleList(t.Context(), state.ListTurn(), ListResponse{Calls: 1, Control: PauseToolName, Reason: "Which file?"}); !ok || err != nil {
				t.Fatalf("pause = %v, %v", ok, err)
			}
			progress := map[string]any{"kind": listProgressKind, "definitionId": state.ListTurn().ID, "step": 0, "replies": 0, "outcome": listRunning}
			delete(progress, field)
			if _, err := store.AppendCustomEntry(StateEntryType, progress); err != nil {
				t.Fatal(err)
			}
			if err := controller.Reconstruct(); err != nil || controller.Snapshot().Active || !controller.InvalidListReplay() {
				t.Fatalf("incomplete progress silently resumed a paused list: %+v, err=%v", controller.Snapshot(), err)
			}
		})
	}
}

func TestListLoopSettlementWriteFailures(t *testing.T) {
	for _, operation := range []string{"definition", "manual stop", "progress", "iteration", "completion", "safety"} {
		t.Run(operation, func(t *testing.T) {
			store, controller := newTestController(t)
			if _, err := store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: "start"}}); err != nil {
				t.Fatal(err)
			}
			injected := errors.New("test storage failure")
			args := "[alpha,beta] Review {}"
			if operation == "definition" {
				store.FailWritesForTest(injected)
				if _, err := controller.Start(args); !errors.Is(err, injected) || controller.Snapshot().Active {
					t.Fatalf("failed definition activated list: err=%v", err)
				}
				return
			}
			if operation == "completion" {
				args = "[alpha] Review {}"
			}
			state, err := controller.Start(args)
			if err != nil {
				t.Fatal(err)
			}
			if operation == "manual stop" {
				store.FailWritesForTest(injected)
				if _, stopped, err := controller.Stop("manual"); !errors.Is(err, injected) || stopped || controller.Snapshot() != state {
					t.Fatalf("failed stop changed list: stopped=%v err=%v", stopped, err)
				}
				return
			}
			ctx := context.Background()
			response := ListResponse{Calls: 1, Control: NextToolName}
			if operation == "safety" {
				response = ListResponse{}
				for i := 1; i < maxTurnsPerItem; i++ {
					if _, err := controller.SettleList(ctx, state.ListTurn(), response); err != nil {
						t.Fatal(err)
					}
				}
			}
			before := controller.Snapshot()
			switch operation {
			case "progress", "safety":
				store.FailWritesForTest(injected)
			case "iteration", "completion":
				store.FailWritesAfterForTest(1, injected)
			}
			stop, err := controller.SettleList(ctx, state.ListTurn(), response)
			if !stop || !errors.Is(err, injected) {
				t.Fatalf("settlement = %v, %v", stop, err)
			}
			got := controller.Snapshot()
			if operation == "progress" || operation == "safety" {
				if got != before {
					t.Fatal("failed progress write changed state")
				}
			} else if got.CurrentStep != 1 || got.Done != (operation == "completion") {
				t.Fatalf("message failure lost saved progress: %+v", got)
			}
		})
	}
}

func TestContinueDoesNotAdvanceWhenStateCannotBeSaved(t *testing.T) {
	for _, checking := range []bool{false, true} {
		name := "working"
		if checking {
			name = "checking"
		}
		t.Run(name, func(t *testing.T) {
			store, controller := newTestController(t)
			if _, err := controller.Start("goal complete work"); err != nil {
				t.Fatal(err)
			}
			// Setup-only state entries are in memory until the first conversation message.
			if _, err := store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: "start"}}); err != nil {
				t.Fatal(err)
			}
			if checking {
				if result := controller.HandleDone(map[string]any{"reason": "claim"}, "en"); result.Error {
					t.Fatal(result.Text)
				}
			}
			before := controller.Snapshot()
			storageErr := errors.New("injected storage failure")
			store.FailWritesForTest(storageErr)
			_, _, ok, err := controller.ContinuePrompt("en")
			if ok || !errors.Is(err, storageErr) {
				t.Fatalf("ContinuePrompt: ok=%v err=%v", ok, err)
			}
			if after := controller.Snapshot(); after != before {
				t.Fatalf("state advanced without persistence: before=%+v after=%+v", before, after)
			}
		})
	}
}
