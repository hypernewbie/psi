package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/hypernewbie/psi/internal/tools"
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
					ctx, run, _, err := controller.reserve(t.Context(), subagentGrantRequest{})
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
			if _, another, _, err := controller.reserve(t.Context(), subagentGrantRequest{}); err == nil {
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
				if _, another, _, err := controller.reserve(t.Context(), subagentGrantRequest{}); err == nil {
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
			if _, run, _, err := controller.reserve(t.Context(), subagentGrantRequest{}); err == nil {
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
	t.Run("file mode downgrade before acceptance", func(t *testing.T) {
		controller := newSubagentToolController(tools.Read, tools.Edit, tools.Write)
		if _, ok := controller.enableFiles(1); !ok {
			t.Fatal("file mode did not enable for read and edit")
		}
		ctx, run, _, err := controller.reserve(t.Context(), subagentGrantRequest{present: true, tools: []string{tools.Edit}})
		if err != nil {
			t.Fatal(err)
		}
		id := run.view.ID
		if change := controller.enable(1); len(change.writers) != 0 {
			t.Fatalf("unpublished writer appeared in the downgrade warning: %+v", change.writers)
		}
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatal("downgrade did not cancel the unpublished writer")
		}
		if controller.accept(ctx, t.Context(), run) {
			t.Fatal("stopped writer was published after downgrade")
		}
		if view := controller.view(id); view.ID != "" {
			t.Fatalf("unpublished writer became visible: %+v", view)
		}
		if _, stale, _, err := controller.reserve(t.Context(), subagentGrantRequest{present: true, tools: []string{tools.Edit}}); err == nil {
			stale.cancel()
			t.Fatal("stale file request was accepted after downgrade")
		} else if !strings.Contains(err.Error(), "file mode") {
			t.Fatalf("stale file request refusal = %v", err)
		}
		controller.settle(run, true, subagentFrame{Status: subagentStatusFailed})
		if controller.accept(ctx, t.Context(), run) {
			t.Fatal("late accept succeeded after settlement")
		}
		if view := controller.view(id); view.ID != "" {
			t.Fatalf("rejected writer entered history: %+v", view)
		}
		if _, stale, _, err := controller.reserve(t.Context(), subagentGrantRequest{present: true, tools: []string{tools.Write}}); err == nil {
			stale.cancel()
			t.Fatal("stale file request was accepted after settlement")
		} else if !strings.Contains(err.Error(), "file mode") {
			t.Fatalf("stale file request refusal = %v", err)
		}
		_, next, _, err := controller.reserve(t.Context(), subagentGrantRequest{})
		if err != nil {
			t.Fatalf("read-only admission failed after refusal: %v", err)
		}
		controller.settle(next, true, subagentFrame{Status: subagentStatusFailed})
	})
	t.Run("file mode downgrade after unconfirmed exit", func(t *testing.T) {
		controller := newSubagentToolController(tools.Read, tools.Edit)
		if _, ok := controller.enableFiles(subagentParallelLimit); !ok {
			t.Fatal("file mode did not enable for read and edit")
		}
		ctx, run, _, err := controller.reserve(t.Context(), subagentGrantRequest{present: true, tools: []string{tools.Edit}})
		if err != nil {
			t.Fatal(err)
		}
		if !controller.accept(ctx, t.Context(), run) {
			t.Fatal("writer was not accepted")
		}
		id := run.view.ID
		controller.settle(run, false, subagentFrame{Status: subagentStatusFailed})
		if view := controller.view(id); view.Status != subagentStatusFailed {
			t.Fatalf("unconfirmed writer status = %q, want %q", view.Status, subagentStatusFailed)
		}
		downgrade := controller.enable(subagentParallelLimit)
		if len(downgrade.writers) != 1 || downgrade.writers[0].ID != id || !slices.Equal(downgrade.writers[0].Tools, []string{tools.Edit}) {
			t.Fatalf("unconfirmed writer missing from downgrade warning: %+v", downgrade.writers)
		}
		warning := downgrade.writerWarning()
		if !strings.Contains(warning, "cleanup unconfirmed") || !strings.Contains(warning, "slot cannot be reused") {
			t.Fatalf("downgrade warning does not explain the unconfirmed writer's slot: %q", warning)
		}
	})
	t.Run("file mode downgrade after acceptance", func(t *testing.T) {
		controller := newSubagentToolController(tools.Read, tools.Edit, tools.Write)
		if _, ok := controller.enableFiles(subagentParallelLimit); !ok {
			t.Fatal("parallel file mode did not enable")
		}
		grant := []string{tools.Write, tools.Edit}
		ctx, run, _, err := controller.reserve(t.Context(), subagentGrantRequest{present: true, tools: grant})
		if err != nil {
			t.Fatal(err)
		}
		if !controller.accept(ctx, t.Context(), run) {
			t.Fatal("writer was not accepted")
		}
		id := run.view.ID
		downgrade := controller.enable(subagentParallelLimit)
		if len(downgrade.writers) != 1 || downgrade.writers[0].ID != id || !slices.Equal(downgrade.writers[0].Tools, grant) {
			t.Fatalf("downgrade warning did not identify the accepted writer: %+v", downgrade.writers)
		}
		if warning := downgrade.writerWarning(); strings.Contains(warning, "cleanup unconfirmed") {
			t.Fatalf("downgrade warning misidentified a running writer: %q", warning)
		}
		if ctx.Err() != nil {
			t.Fatal("downgrade cancelled an accepted writer")
		}
		views, limit, files := controller.snapshot()
		if limit != subagentParallelLimit || files || len(views) != 1 || views[0].ID != id || views[0].Status != subagentRunning || !slices.Equal(views[0].Tools, grant) {
			t.Fatalf("accepted writer lost visibility or grant after downgrade: %+v limit=%d files=%v", views, limit, files)
		}
		active, _ := controller.disable(false)
		if !active || ctx.Err() != nil {
			t.Fatal("off finish cancelled or hid the accepted writer")
		}
		if _, another, _, err := controller.reserve(t.Context(), subagentGrantRequest{}); err == nil {
			another.cancel()
			t.Fatal("off finish admitted a new assignment")
		}
		active, _ = controller.disable(true)
		if !active || !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatal("off cancel did not stop the accepted writer")
		}
		controller.settle(run, true, subagentFrame{Status: subagentStatusFailed})
		views, limit, files = controller.snapshot()
		if len(views) != 1 || views[0].ID != id || views[0].Status != subagentStatusCancelled || !slices.Equal(views[0].Tools, grant) {
			t.Fatalf("settled writer was not retained with its grant: %+v limit=%d files=%v", views, limit, files)
		}
		change, err := controller.beginSessionChange()
		if err != nil {
			t.Fatal(err)
		}
		change(true)
		views, limit, files = controller.snapshot()
		if limit != 0 || files || len(views) != 0 || controller.available() {
			t.Fatalf("session change did not disable and clear file mode: views=%+v limit=%d files=%v", views, limit, files)
		}
	})
}
