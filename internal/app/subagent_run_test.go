package app

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestSubagentSlotSettlement(t *testing.T) {
	for _, mode := range []string{"stop before acceptance", "stop before settlement", "exit unconfirmed"} {
		t.Run(mode, func(t *testing.T) {
			controller, _, _ := subagentWaitFixture(t)
			controller.enable(subagentParallelLimit)
			// The fixture holds one slot. Leave the last slot for the race.
			for occupied := 1; occupied < subagentParallelLimit-1; occupied++ {
				acceptedSubagentFixture(t, controller)
			}
			type reservation struct {
				ctx context.Context
				run *subagentRun
				err error
			}
			var wg sync.WaitGroup
			start := make(chan struct{})
			attempts := make(chan reservation, 2)
			for range 2 {
				wg.Go(func() {
					<-start
					ctx, run, _, err := controller.reserve(t.Context())
					attempts <- reservation{ctx: ctx, run: run, err: err}
				})
			}
			close(start)
			wg.Wait()
			close(attempts)
			var accepted reservation
			for attempt := range attempts {
				if attempt.err == nil {
					t.Cleanup(attempt.run.cancel)
					if accepted.run != nil {
						t.Fatal("two admissions reserved one slot")
					}
					accepted = attempt
				}
			}
			if accepted.run == nil {
				t.Fatal("neither admission reserved the slot")
			}
			oldID := accepted.run.view.ID
			published := mode != "stop before acceptance"
			if published && !controller.accept(accepted.ctx, t.Context(), accepted.run) {
				t.Fatal("worker did not publish after acceptance")
			}
			unconfirmed := mode == "exit unconfirmed"
			if !unconfirmed {
				if published {
					if !controller.stop(oldID) || !controller.stop(oldID) {
						t.Fatal("stop was not idempotent")
					}
				} else {
					// An unpublished start has no visible ID. Cancel it through
					// off cancel, then allow admissions to test slot ownership.
					controller.disable(true)
					controller.enable(subagentParallelLimit)
				}
				if !errors.Is(accepted.ctx.Err(), context.Canceled) {
					t.Fatal("stop did not cancel the reserved context")
				}
				if !published && controller.accept(accepted.ctx, t.Context(), accepted.run) {
					t.Fatal("worker published after stop")
				}
			}
			if _, another, _, err := controller.reserve(t.Context()); err == nil {
				another.cancel()
				t.Fatal("slot was reused before settlement")
			}
			if !controller.quitBlocked() {
				t.Fatal("quit was allowed before the researcher finished")
			}
			if unconfirmed {
				controller.settle(accepted.run, false, subagentFrame{Status: subagentStatusFailed})
				if view := controller.view(oldID); view.Status != subagentStatusFailed {
					t.Error("unconfirmed exit hid the failed assignment")
				}
				if _, another, _, err := controller.reserve(t.Context()); err == nil {
					another.cancel()
					t.Fatal("slot was reused without confirmed exit")
				}
				return
			}
			controller.settle(accepted.run, true, subagentFrame{Status: subagentStatusCompleted, Text: "late answer"})
			if published {
				view := controller.view(oldID)
				if view.ID != oldID || view.Status != subagentStatusCancelled || view.Answer != "" {
					t.Fatalf("stop lost to a late final: %+v", view)
				}
			} else if view := controller.view(oldID); view.ID != "" {
				t.Fatalf("rejected run was published: %+v", view)
			}
			_, current := acceptedSubagentFixture(t, controller)
			if current.view.ID == oldID || controller.stop(oldID) {
				t.Fatal("stale ID can affect the next researcher")
			}
		})
	}
	t.Run("downgrade and disable", func(t *testing.T) {
		controller, ctxA, a := subagentWaitFixture(t)
		controller.enable(subagentParallelLimit)
		ctxB, b := acceptedSubagentFixture(t, controller)
		blocked := func() {
			t.Helper()
			if _, run, _, err := controller.reserve(t.Context()); err == nil {
				run.cancel()
				t.Fatal("reserved a slot despite the new limit")
			}
		}
		controller.enable(1)
		if ctxA.Err() != nil || ctxB.Err() != nil {
			t.Fatal("downgrade stopped an existing researcher")
		}
		blocked()
		controller.enable(subagentParallelLimit)
		controller.disable(false)
		blocked()
		if ctxA.Err() != nil || ctxB.Err() != nil {
			t.Fatal("off finish stopped an existing researcher")
		}
		controller.enable(subagentParallelLimit)
		controller.disable(true)
		blocked()
		if !errors.Is(ctxA.Err(), context.Canceled) || !errors.Is(ctxB.Err(), context.Canceled) {
			t.Fatal("off cancel did not stop both researchers")
		}
		controller.enable(1)
		controller.settle(a, true, subagentFrame{Status: subagentStatusCancelled})
		blocked()
		controller.settle(b, true, subagentFrame{Status: subagentStatusCancelled})
		acceptedSubagentFixture(t, controller)
	})
}
