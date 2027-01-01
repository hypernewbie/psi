package app

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/hypernewbie/psi/internal/agent"
)

func TestSubagentSlotSettlement(t *testing.T) {
	for _, mode := range []string{"stop before acceptance", "stop before settlement", "exit unconfirmed"} {
		t.Run(mode, func(t *testing.T) {
			live := newLiveConfig()
			live.publish(agent.LiveSettings{Provider: subagentBenchmarkProvider{}}, nil, subagentProfile{read: true})
			controller := newSubagentController(live)
			controller.enable()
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
				if !controller.stop(oldID) || !controller.stop(oldID) || !errors.Is(accepted.ctx.Err(), context.Canceled) {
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
				controller.settle(accepted.run, true, false, subagentFrame{Status: subagentStatusFailed})
				if controller.quitBlocked() {
					t.Error("quit was blocked after researcher work ended with unconfirmed cleanup")
				}
				if _, another, _, err := controller.reserve(t.Context()); err == nil {
					another.cancel()
					t.Fatal("slot was reused without confirmed exit")
				}
				return
			}
			controller.settle(accepted.run, published, true, subagentFrame{Status: subagentStatusCompleted, Text: "late answer"})
			if published {
				view := controller.view()
				if view.ID != oldID || view.Status != subagentStatusCancelled || view.Answer != "" {
					t.Fatalf("stop lost to a late final: %+v", view)
				}
			} else if view := controller.view(); view.ID != "" {
				t.Fatalf("rejected run was published: %+v", view)
			}
			_, current, _, err := controller.reserve(t.Context())
			if err != nil {
				t.Fatalf("slot was not reusable after confirmed exit: %v", err)
			}
			defer current.cancel()
			if current.view.ID == oldID || controller.stop(oldID) {
				t.Fatal("stale ID can affect the next researcher")
			}
		})
	}
}
