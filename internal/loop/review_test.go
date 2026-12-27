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
	if _, _, err := controller.AdvanceList(ctx, state.ListTurn()); err != nil {
		t.Fatal(err)
	}
	beta := controller.Snapshot().ListTurn()
	if _, _, err := controller.RecordListReply(ctx, beta); err != nil {
		t.Fatal(err)
	}
	if ok, err := controller.PauseList(ctx, beta, "Which files?"); !ok || err != nil {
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
		stop, _, err := controller.RecordListReply(ctx, beta)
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, controller := newTestController(t)
			state, err := controller.Start("[alpha,beta] Review {}")
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := controller.AdvanceList(context.Background(), state.ListTurn()); err != nil {
				t.Fatal(err)
			}
			tc.progress.Kind, tc.progress.ID = listProgressKind, state.ListTurn().ID
			if _, err := store.AppendCustomEntry(StateEntryType, tc.progress); err != nil {
				t.Fatal(err)
			}
			if err := controller.Reconstruct(); err != nil || controller.Snapshot().Active {
				t.Fatalf("corrupt progress restored active state: %+v err=%v", controller.Snapshot(), err)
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
			if ok, err := controller.PauseList(t.Context(), state.ListTurn(), "Which file?"); !ok || err != nil {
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
	for _, operation := range []string{"progress", "iteration", "completion", "safety"} {
		t.Run(operation, func(t *testing.T) {
			store, controller := newTestController(t)
			if _, err := store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: "start"}}); err != nil {
				t.Fatal(err)
			}
			args := "[alpha,beta] Review {}"
			if operation == "completion" {
				args = "[alpha] Review {}"
			}
			state, err := controller.Start(args)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			injected := errors.New("test storage failure")
			if operation == "safety" {
				for i := 1; i < maxTurnsPerItem; i++ {
					if _, _, err := controller.RecordListReply(ctx, state.ListTurn()); err != nil {
						t.Fatal(err)
					}
				}
			}
			before := controller.Snapshot()
			var stop bool
			var text string
			switch operation {
			case "progress", "safety":
				store.FailWritesForTest(injected)
			case "iteration", "completion":
				store.FailWritesAfterForTest(1, injected)
			}
			if operation == "safety" {
				stop, text, err = controller.RecordListReply(ctx, state.ListTurn())
			} else {
				stop, text, err = controller.AdvanceList(ctx, state.ListTurn())
			}
			if !stop || text != "" || !errors.Is(err, injected) {
				t.Fatalf("settlement = %v, %q, %v", stop, text, err)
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
				if result := controller.HandleDone(map[string]any{"reason": "claim"}); result.Error {
					t.Fatal(result.Text)
				}
			}
			before := controller.Snapshot()
			storageErr := errors.New("injected storage failure")
			store.FailWritesForTest(storageErr)
			_, _, ok, err := controller.ContinuePrompt()
			if ok || !errors.Is(err, storageErr) {
				t.Fatalf("ContinuePrompt: ok=%v err=%v", ok, err)
			}
			if after := controller.Snapshot(); after != before {
				t.Fatalf("state advanced without persistence: before=%+v after=%+v", before, after)
			}
		})
	}
}
