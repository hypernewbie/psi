//go:build unix

package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/hypernewbie/psi/internal/ac"
	"github.com/hypernewbie/psi/internal/attachments"
	"github.com/hypernewbie/psi/internal/loop"
	pibridgepb "github.com/hypernewbie/psi/internal/pibridge/pb"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/skills"
	"github.com/hypernewbie/psi/internal/terminal"
)

func TestReloadOverflowRecovery(t *testing.T) {
	t.Run("whole messages in order", func(t *testing.T) {
		r := &runtime{}
		e := terminal.NewEditor()
		first := strings.Repeat("a", 128<<10)
		second := strings.Repeat("b", 128<<10)
		if n := r.restoreQueuedText(e, []string{first, second}, false); n != 1 || e.Text() != first {
			t.Fatal("did not restore exactly the fitting prefix")
		}
		if n := r.restoreQueuedText(e, []string{"third"}, false); n != 0 || e.Text() != first {
			t.Fatal("a later message jumped ahead of the retained prefix")
		}
		if n := r.restoreQueuedText(e, nil, true); n != 0 || e.Text() != first {
			t.Fatal("zero-fit dequeue changed the draft or skipped a message")
		}
		e.Clear()
		if n := r.restoreQueuedText(e, nil, true); n != 2 || e.Text() != second+"\n\nthird" {
			t.Fatal("dequeue did not restore all retained messages in order")
		}
		if n := r.restoreQueuedText(e, nil, true); n != 0 {
			t.Fatal("dequeue repeated already restored messages")
		}
	})
	t.Run("explicit idle dequeue", func(t *testing.T) {
		const pending = "retained draft marker"
		fake := &provider.Fake{Responses: []*provider.Response{{Text: "UNRELATED_REPLY", StopReason: "stop"}}}
		p := &settleNotifyProvider{Provider: fake, notified: make(chan struct{}, 1)}
		r, _ := compactCleanFinishRuntime(t, p, t.TempDir())
		r.state = StateIdle
		r.queuedTextRecovery = []string{pending}
		_, out, send, finish := startBumpREPL(t, r)
		send("unrelated prompt\r")
		waitBumpSettlement(t, p.notified)
		waitBumpOutput(t, out, "UNRELATED_REPLY")
		send("/dequeue\r")
		waitBumpOutput(t, out, "Restored 1 queued message to editor")
		waitBumpOutput(t, out, pending)
		send("\x03/dequeue\r")
		waitBumpOutput(t, out, "No queued messages to restore")
		send("/quit\r")
		finish()
		requests := fake.Requests()
		if len(requests) != 1 {
			t.Fatalf("provider requests = %d, want one unrelated turn", len(requests))
		}
		for _, msg := range requests[0].Messages {
			if msg.Role != "user" {
				continue
			}
			for _, block := range msg.Content {
				if strings.Contains(block.Text, pending) {
					t.Fatal("retained text reached the provider")
				}
			}
		}
	})
}

// reloadProvider holds the first worker after cancellation. Later requests
// have independent responses and cannot pass the first worker's gate.
type reloadProvider struct {
	*gatedCancelProvider
	before     *compactCleanFinishProvider // Optional completed turn before the interrupted request.
	calls      atomic.Int32
	original   provider.Request // Set by the first call; inspect after shutdown.
	later      provider.Fake
	onDone     func()
	settled    chan struct{}
	retrying   chan struct{}
	allowRetry chan struct{}
	lateOK     bool
}

func newReloadProvider() *reloadProvider {
	return &reloadProvider{gatedCancelProvider: &gatedCancelProvider{
		started: make(chan context.Context, 1), cancelled: make(chan struct{}), settle: make(chan struct{}),
	}, settled: make(chan struct{}, 4)}
}

func (p *reloadProvider) Send(ctx context.Context, req provider.Request, sink func(provider.Delta)) (*provider.Response, error) {
	if p.before != nil && p.before.calls.Load() == 0 {
		return p.before.Send(ctx, req, sink)
	}
	n := p.calls.Add(1)
	if n != 1 {
		if n == 2 && p.retrying != nil {
			close(p.retrying)
			select {
			case <-p.allowRetry:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return p.later.Send(ctx, req, sink)
	}
	p.original = req
	resp, err := p.gatedCancelProvider.Send(ctx, req, sink)
	if p.lateOK {
		return &provider.Response{Text: quitPartial + " COMPLETE_ANSWER", StopReason: "stop"}, nil
	}
	return resp, err
}

func (p *reloadProvider) SetRetryObserver(observer func(provider.RetryInfo)) {
	if observer != nil {
		return
	}
	if p.onDone != nil {
		p.onDone()
		p.onDone = nil
	}
	select {
	case p.settled <- struct{}{}:
	default:
	}
}

// summaryReloadProvider sends a complete answer before holding the summary.
type summaryReloadProvider struct {
	*reloadProvider
	requests       atomic.Int32
	summaryStarted chan struct{}
	firstResponse  *provider.Response
	saveSummary    bool
}

func (p *summaryReloadProvider) Send(ctx context.Context, req provider.Request, sink func(provider.Delta)) (*provider.Response, error) {
	requestNumber := p.requests.Add(1)
	if requestNumber == 1 {
		if p.firstResponse != nil {
			return p.firstResponse, nil
		}
		return &provider.Response{Text: "SAVED_BEFORE_SUMMARY", StopReason: "stop", Usage: provider.Usage{Input: 21000, Output: 10}}, nil
	}
	if requestNumber == 2 {
		close(p.summaryStarted)
		if p.saveSummary {
			return &provider.Response{Text: "SAVED_LIST_SUMMARY", StopReason: "stop"}, nil
		}
		<-ctx.Done()
		close(p.cancelled)
		<-p.settle
		return nil, ctx.Err()
	}
	if p.saveSummary && requestNumber == 3 {
		// The retained iteration splits the active turn; compaction also
		// summarizes the prefix before continuing to the next model turn.
		return &provider.Response{Text: "SAVED_LIST_TURN_PREFIX", StopReason: "stop"}, nil
	}
	return p.later.Send(ctx, req, sink)
}

func TestReloadSettlement(t *testing.T) {
	t.Run("automatic summary origin", func(t *testing.T) {
		for _, endTurn := range []bool{false, true} {
			name := "inside prompt"
			if endTurn {
				name = "standalone end turn"
			}
			t.Run(name, func(t *testing.T) {
				p := &summaryReloadProvider{reloadProvider: newReloadProvider(), summaryStarted: make(chan struct{})}
				p.later.Responses = []*provider.Response{{Text: "AFTER_SUMMARY_RETRY", StopReason: "stop"}}
				r, store := compactCleanFinishRuntime(t, p, t.TempDir())
				r.cfg.AutoCompact = true
				r.settings.Compaction.Enabled = true
				if endTurn {
					r.ac = ac.NewController()
					r.ac.SetEnabled(true)
					r.ac.SetEndOfTurnThreshold(&ac.EndOfTurnThreshold{Unit: "tokens", Value: 18000}, false)
					r.ac.SetEndOfTurnDelay(0)
				} else {
					r.cfg.ReserveTokens = 2000
					// The interrupted summary's old usage still crosses the old
					// threshold. Give the retry a larger window to reach inference.
					p.onDone = func() { r.cfg.Model.ContextWindow = 100000 }
				}
				_, out, send, finish := startBumpREPL(t, r)
				release := sync.OnceFunc(func() { close(p.settle) })
				t.Cleanup(release)
				const original = "prompt with automatic summary"
				send(original + "\r")
				waitBumpSettlement(t, p.summaryStarted)
				send("/reload\r")
				waitBumpSettlement(t, p.cancelled)
				release()
				waitBumpOutput(t, out, "Reloaded themes")
				want := int32(2)
				if !endTurn {
					want++
					waitBumpOutput(t, out, "AFTER_SUMMARY_RETRY")
				}
				send("/quit\r")
				finish()
				if got := p.requests.Load(); got != want {
					t.Fatalf("provider requests = %d, want %d", got, want)
				}
				if !endTurn && rpcLastUserText(t, p.later.Requests()[0]) != original {
					t.Fatal("retry did not receive the original prompt")
				}
				if _, _, checkpoints := compactTranscript(t, store.File()); checkpoints != 0 {
					t.Fatal("cancelled automatic summary committed a checkpoint")
				}
			})
		}
	})
	t.Run("retry owns settlement before startup", func(t *testing.T) {
		p := newReloadProvider()
		p.retrying, p.allowRetry = make(chan struct{}), make(chan struct{})
		p.later.Responses = []*provider.Response{{Text: "RETRY_REPLY", StopReason: "stop"}, {Text: "STARTUP_REPLY", StopReason: "stop"}}
		r, _ := compactCleanFinishRuntime(t, p, t.TempDir())
		r.options.Messages = []string{"ORIGINAL_STARTUP", "NEXT_STARTUP"}
		_, out, send, finish := startBumpREPL(t, r)
		release := sync.OnceFunc(func() { close(p.settle) })
		t.Cleanup(release)
		waitBumpOutput(t, out, quitPartial)
		send("/reload\r")
		waitBumpSettlement(t, p.cancelled)
		send("/reload\r")
		waitBumpOutput(t, out, "Reload is not available while another operation is pending.")
		send("\x15/compact\r")
		waitBumpOutput(t, out, "wait for the pending reload")
		send("\x15/hotkeys\r") // Clear the refused compact and confirm the REPL consumed the input.
		waitBumpOutput(t, out, "Keys (fixed, no Kitty required):")
		if got := p.calls.Load(); got != 1 {
			t.Fatalf("started another request before settlement: %d calls", got)
		}
		releaseRetry := sync.OnceFunc(func() { close(p.allowRetry) })
		t.Cleanup(releaseRetry)
		release()
		waitBumpSettlement(t, p.retrying)
		send("/session\r")
		waitBumpOutput(t, out, "continuation:")
		if got := p.calls.Load(); got != 2 {
			t.Fatalf("startup overlapped the retry: %d calls", got)
		}
		releaseRetry()
		waitBumpOutput(t, out, "RETRY_REPLY")
		waitBumpOutput(t, out, "STARTUP_REPLY")
		send("/quit\r")
		finish()
		var users []string
		for _, req := range p.later.Requests() {
			users = append(users, rpcLastUserText(t, req))
		}
		if want := []string{"ORIGINAL_STARTUP", "NEXT_STARTUP"}; !slices.Equal(users, want) {
			t.Fatalf("last user text after interruption = %q, want %q", users, want)
		}
	})

	t.Run("delivered follow-up supersedes the original prompt", func(t *testing.T) {
		p := newReloadProvider()
		p.before = &compactCleanFinishProvider{first: make(chan struct{}), release: make(chan struct{})}
		p.later.Responses = []*provider.Response{{Text: "FOLLOWUP_RETRIED", StopReason: "stop"}}
		r, store := compactCleanFinishRuntime(t, p, t.TempDir())
		_, out, send, finish := startBumpREPL(t, r)
		releaseFirst := sync.OnceFunc(func() { close(p.before.release) })
		t.Cleanup(releaseFirst)
		close(p.settle)
		send("already answered\r")
		waitBumpSettlement(t, p.before.first)
		send("next question\x1b\r")
		waitBumpOutput(t, out, "Follow-up: next question")
		releaseFirst()
		waitBumpOutput(t, out, quitPartial)
		send("/reload\r")
		waitBumpOutput(t, out, "FOLLOWUP_RETRIED")
		send("/quit\r")
		finish()
		reqs := p.later.Requests()
		if len(reqs) != 1 || rpcLastUserText(t, reqs[0]) != "next question" {
			t.Fatal("reload did not resume the interrupted follow-up")
		}
		users := rpcStoredUserTexts(store)
		if !slices.Equal(users, []string{"seed", "already answered", "next question"}) {
			t.Fatalf("reload duplicated a saved user turn: %q", users)
		}
	})

	t.Run("completion after cancellation", func(t *testing.T) {
		p := newReloadProvider()
		p.lateOK = true
		r, store := compactCleanFinishRuntime(t, p, t.TempDir())
		_, out, send, finish := startBumpREPL(t, r)
		release := sync.OnceFunc(func() { close(p.settle) })
		t.Cleanup(release)
		send("complete this work\r")
		waitBumpOutput(t, out, quitPartial)
		send("/reload\r")
		waitBumpSettlement(t, p.cancelled)
		const steering = "STEERING_AFTER_CANCEL"
		send(steering + "\r")
		waitBumpOutput(t, out, "Steering: "+steering)
		release()
		waitBumpOutput(t, out, "Reloaded themes")
		proj, err := store.Projection()
		if err != nil {
			t.Fatal(err)
		}
		for _, message := range proj.Flat {
			if message.User != nil && message.User.Content == steering {
				t.Fatal("steering was appended after cancellation")
			}
		}
		// Insertion at the front distinguishes the restored editor draft
		// from a stale queue row. Clear it without sending it.
		send("\x1b[1;5H#")
		waitBumpOutput(t, out, "#"+steering)
		send("\x03/quit\r")
		finish()
		if got := p.calls.Load(); got != 1 {
			t.Fatalf("saved completed response retried: %d calls", got)
		}
		proj, err = store.Projection()
		if err != nil {
			t.Fatal(err)
		}
		last := session.LastConversationalMessage(proj.Flat)
		if last == nil || last.Assistant == nil || last.Assistant.StopReason != "stop" ||
			len(last.Assistant.Content) != 1 || last.Assistant.Content[0].Text == nil || last.Assistant.Content[0].Text.Text != quitPartial+" COMPLETE_ANSWER" {
			t.Fatal("valid late completion was not saved intact")
		}
	})

	t.Run("clean finish with late steering", func(t *testing.T) {
		p := &compactCleanFinishProvider{first: make(chan struct{}), release: make(chan struct{})}
		r, _ := compactCleanFinishRuntime(t, p, t.TempDir())
		var armed atomic.Bool
		atSync, releaseSync := make(chan struct{}), make(chan struct{})
		r.modelSyncHook = func() {
			if armed.CompareAndSwap(true, false) {
				close(atSync)
				<-releaseSync
			}
		}
		_, out, send, finish := startBumpREPL(t, r)
		releaseRun := sync.OnceFunc(func() { close(p.release) })
		releaseSettlement := sync.OnceFunc(func() { close(releaseSync) })
		t.Cleanup(releaseRun)
		t.Cleanup(releaseSettlement)
		send("finish before reload\r")
		waitBumpSettlement(t, p.first)
		armed.Store(true)
		releaseRun()
		waitBumpSettlement(t, atSync)
		send("LATE_STEERING\r")
		waitBumpOutput(t, out, "Steering: LATE_STEERING")
		send("/reload\r")
		waitBumpOutput(t, out, "Cancelling the run for reload.")
		releaseSettlement()
		waitBumpOutput(t, out, "Reloaded themes")
		send("\x1b[1;5H#")
		waitBumpOutput(t, out, "#LATE_STEERING")
		// Clear the draft; it must never be sent automatically.
		send("\x03/quit\r")
		finish()
		if got := p.calls.Load(); got != 1 {
			t.Fatalf("clean finish started an extra provider request: %d", got)
		}
	})
}

func freshBridgeState(t *testing.T, f *bridgePhi, id string) *pibridgepb.StateSnapshot {
	t.Helper()
	f.inject <- &pibridgepb.PhiToPi{Payload: &pibridgepb.PhiToPi_StateRequest{StateRequest: &pibridgepb.StateRequest{RequestId: id}}}
	return f.waitFrame(t, "state "+id, func(frame *pibridgepb.PiToPhi) bool {
		return frame.GetStateSnapshot().GetRequestId() == id
	}).GetStateSnapshot()
}

func TestReloadInputRecovery(t *testing.T) {
	t.Run("original prompt with new instructions", func(t *testing.T) {
		const original = "original work"
		const steering = "STRANDED_STEERING"
		const initial = "INITIAL_INSTRUCTIONS_MARKER"
		const updated = "UPDATED_INSTRUCTIONS_MARKER"
		p := newReloadProvider()
		close(p.settle)
		p.retrying, p.allowRetry = make(chan struct{}), make(chan struct{})
		p.later.Responses = []*provider.Response{{Text: "RETRY_DONE", StopReason: "stop"}}
		r, store := compactCleanFinishRuntime(t, p, t.TempDir())
		r.state = StateIdle
		instructions := filepath.Join(store.Cwd(), "AGENTS.md")
		writeAppFile(t, instructions, initial)
		if err := r.reloadResources(); err != nil {
			t.Fatal(err)
		}
		_, out, send, finish := startBumpREPL(t, r)
		send(original + "\r")
		waitBumpOutput(t, out, quitPartial)
		send(steering + "\r")
		waitBumpOutput(t, out, "Steering: "+steering)
		writeAppFile(t, instructions, updated)
		send("/reload\r")
		waitBumpSettlement(t, p.settled)
		waitBumpSettlement(t, p.retrying)
		assertAbortedQuitPartial(t, store.File())
		close(p.allowRetry)
		// The draft can appear while the retry is still running.
		waitBumpSettlement(t, p.settled)
		send("\x1b[1;5H#")
		waitBumpOutput(t, out, "#"+steering)
		send("\x03/quit\r")
		finish()

		retries := p.later.Requests()
		if len(retries) != 1 || rpcLastUserText(t, p.original) != original || rpcLastUserText(t, retries[0]) != original {
			t.Fatal("expected exactly one retry of the original prompt")
		}
		if !strings.Contains(p.original.System, initial) || strings.Contains(p.original.System, updated) ||
			!strings.Contains(retries[0].System, updated) || strings.Contains(retries[0].System, initial) {
			t.Fatal("retry did not replace the original instructions")
		}
		if users := rpcStoredUserTexts(store); !slices.Equal(users, []string{"seed", original, original}) {
			t.Fatalf("unexpected saved prompts after reload: %q", users)
		}
	})

	for _, fail := range []bool{false, true} {
		name := "retry"
		if fail {
			name = "recover"
		}
		t.Run("skill/"+name, func(t *testing.T) {
			const invoke = "/skill:demo do this"
			p := newReloadProvider()
			p.later.Responses = []*provider.Response{
				{Text: "SKILL_RETRY_REPLY", StopReason: "stop"},
				{Text: "FRESH_REPLY", StopReason: "stop"},
			}
			r, store := compactCleanFinishRuntime(t, p, t.TempDir())
			r.state = StateIdle
			skill := filepath.Join(r.agentDir, "skills", "demo", "SKILL.md")
			const header = "---\nname: demo\ndescription: Synthetic skill\n---\n"
			writeAppFile(t, skill, header+"OLD_SKILL_BODY\n")
			if err := r.reloadResources(); err != nil {
				t.Fatal(err)
			}
			_, out, send, finish := startBumpREPL(t, r)
			release := sync.OnceFunc(func() { close(p.settle) })
			t.Cleanup(release)
			send(invoke + "\r")
			waitBumpOutput(t, out, quitPartial)
			writeAppFile(t, skill, header+"CHANGED_SKILL_BODY\n")
			if fail {
				if err := os.Mkdir(filepath.Join(store.Cwd(), "AGENTS.md"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			send("/reload\r")
			waitBumpSettlement(t, p.cancelled)
			release()
			if fail {
				waitBumpOutput(t, out, "Resource reload failed")
				send("\x1b[1;5H#")
				waitBumpOutput(t, out, "#"+invoke)
				send("\x03")
			} else {
				waitBumpSettlement(t, p.settled) // interrupted attempt
				waitBumpOutput(t, out, "SKILL_RETRY_REPLY")
				waitBumpSettlement(t, p.settled)
				send(invoke + "\r")
				waitBumpOutput(t, out, "FRESH_REPLY")
			}
			send("/quit\r")
			finish()
			want := int32(3)
			if fail {
				want = 1
			}
			if got := p.calls.Load(); got != want {
				t.Fatalf("skill requests = %d, want %d", got, want)
			}
			if !fail {
				text := rpcLastUserText(t, p.later.Requests()[0])
				if text != rpcLastUserText(t, p.original) || strings.Count(text, "OLD_SKILL_BODY") != 1 || strings.Contains(text, "CHANGED_SKILL_BODY") {
					t.Fatal("retry did not use the original skill expansion exactly once")
				}
				if fresh := rpcLastUserText(t, p.later.Requests()[1]); !strings.Contains(fresh, "CHANGED_SKILL_BODY") || strings.Contains(fresh, "OLD_SKILL_BODY") {
					t.Fatal("fresh prompt did not load the changed skill")
				}
			}
			provenance := 0
			for _, entry := range mustActivePath(t, store) {
				if entry.Custom == nil || entry.Custom.CustomType != "psi.input" {
					continue
				}
				var input struct{ Invocation, Source string }
				if err := json.Unmarshal(entry.Custom.Data, &input); err != nil {
					t.Fatal(err)
				}
				if input.Invocation != invoke || input.Source != "skill" {
					t.Fatal("skill provenance changed")
				}
				provenance++
			}
			if provenance != int(want) {
				t.Fatalf("skill provenance count = %d, want %d", provenance, want)
			}
		})

		t.Run("attachment/"+name, func(t *testing.T) {
			p := newReloadProvider()
			p.later.Responses = []*provider.Response{{Text: "IMAGE_RETRY_REPLY", StopReason: "stop"}}
			r, store := compactCleanFinishRuntime(t, p, t.TempDir())
			r.cfg.Model.InputImage = true
			root := t.TempDir()
			data := writeAttachmentPNG(t, root)
			t.Setenv("PHI_PI_ATTACHMENT_ROOT", root)
			f, _ := startBridgeRuntime(t, r)
			if !fail {
				// Sample readiness when snapshots are built on the REPL thread.
				// The bridge can coalesce intermediate snapshots on the wire.
				p.onDone = func() {
					busy := r.bridgeWork
					r.bridgeWork = func() bool {
						if p.calls.Load() == 1 && r.state == StateIdle && !r.reloadPending {
							t.Error("bridge advertised idle between reload and retry")
						}
						return busy()
					}
				}
			}
			_, out, send, finish := startBumpREPL(t, r)
			release := sync.OnceFunc(func() { close(p.settle) })
			t.Cleanup(release)
			submit := func(id string, refs ...*pibridgepb.AttachmentRef) *pibridgepb.AttachmentPromptAck {
				snap := freshBridgeState(t, f, "state-"+id)
				f.inject <- &pibridgepb.PhiToPi{Payload: &pibridgepb.PhiToPi_AttachmentPromptRequest{
					AttachmentPromptRequest: &pibridgepb.AttachmentPromptRequest{
						RequestId: id, ExpectedSessionId: snap.GetSessionId(), ExpectedLeafId: snap.GetLeafId(),
						ExpectedModel: snap.GetModel(), Text: "inspect test image", Attachments: refs,
					},
				}}
				return attachmentAck(t, f, id)
			}
			if ack := submit("1", attachmentImageRef("a.png", data)); ack.GetOutcome() != pibridgepb.AttachmentPromptOutcome_ATTACHMENT_PROMPT_OUTCOME_DISPATCHED {
				t.Fatalf("original attachment did not dispatch: %s", ack.GetReason())
			}
			waitBumpOutput(t, out, quitPartial)
			first, second := attachmentImageRef("missing-a.png", data), attachmentImageRef("missing-b.png", data)
			first.SizeBytes = attachments.MaxFileBytes
			second.SizeBytes = attachments.MaxFileBytes - uint64(len(data))
			if ack := submit("2", first, second); ack.GetReason() != "missing-item" {
				t.Fatalf("exact budget did not reach preparation: %s", ack.GetReason())
			}
			second.SizeBytes++
			if ack := submit("3", first, second); ack.GetReason() != "limit" {
				t.Fatalf("one byte over retained-image budget: %s, want limit", ack.GetReason())
			}
			if err := os.Remove(filepath.Join(root, "a.png")); err != nil {
				t.Fatal(err)
			}
			if fail {
				if err := os.Mkdir(filepath.Join(store.Cwd(), "AGENTS.md"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			send("/reload\r")
			waitBumpSettlement(t, p.cancelled)
			release()
			if fail {
				waitBumpOutput(t, out, "An interrupted attachment prompt was not retried.")
			} else {
				waitBumpOutput(t, out, "IMAGE_RETRY_REPLY")
			}
			send("/dequeue\r")
			waitBumpOutput(t, out, "No queued messages to restore")
			send("/quit\r")
			finish()
			if fail {
				if p.calls.Load() != 1 || len(r.recovery) != 1 || !r.recovery[0].Structured() {
					t.Fatal("failed reload did not retain exactly one undelivered structured prompt")
				}
				return
			}
			reqs := p.later.Requests()
			if len(reqs) != 1 || len(r.recovery) != 0 || !reflect.DeepEqual(lastUserBlocks(p.original), lastUserBlocks(reqs[0])) {
				t.Fatal("retry did not resend the verified blocks exactly once")
			}
		})
	}
}

func TestListLoopPausedInputSources(t *testing.T) {
	for _, source := range []string{"native skill", "bridge skill", "bridge attachment"} {
		t.Run(source, func(t *testing.T) {
			p := &provider.Fake{Responses: []*provider.Response{{Text: "UNRELATED_RESULT", StopReason: "stop"}, {Text: "FINAL_REPLY", StopReason: "stop"}}}
			settled := make(chan struct{}, 1)
			r, store := compactCleanFinishRuntime(t, &settleNotifyProvider{Provider: p, notified: settled}, t.TempDir())
			r.skills = []skills.Skill{bridgeSkill(t, "demo", "demo", "SKILL_BODY")}
			r.cfg.Model.InputImage = true
			state := seedList(t, r, "[alpha] Review {}", 9)
			if _, err := r.loops.SettleList(t.Context(), state.ListTurn(), loop.ListResponse{Calls: 1, Control: loop.PauseToolName, Reason: "Which file?"}); err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			data := writeAttachmentPNG(t, root)
			t.Setenv("PHI_PI_ATTACHMENT_ROOT", root)
			f, _ := startBridgeRuntime(t, r)
			_, out, send, finish := startBumpREPL(t, r)
			waitBumpOutput(t, out, "List loop paused: Which file?")
			switch source {
			case "native skill":
				send("/skill:demo\r")
			case "bridge skill":
				f.inject <- invokeSkillRequest("skill", "demo")
			case "bridge attachment":
				snap := freshBridgeState(t, f, "paused")
				f.inject <- &pibridgepb.PhiToPi{Payload: &pibridgepb.PhiToPi_AttachmentPromptRequest{AttachmentPromptRequest: &pibridgepb.AttachmentPromptRequest{
					RequestId: "1", ExpectedSessionId: snap.GetSessionId(), ExpectedLeafId: snap.GetLeafId(), ExpectedModel: snap.GetModel(),
					Text: "inspect (/skill:demo) /skill:missing", Attachments: []*pibridgepb.AttachmentRef{attachmentImageRef("a.png", data)},
				}}}
				if ack := attachmentAck(t, f, "1"); ack.GetOutcome() != pibridgepb.AttachmentPromptOutcome_ATTACHMENT_PROMPT_OUTCOME_DISPATCHED {
					t.Fatalf("attachment refused: %s", ack.GetReason())
				}
				waitBumpOutput(t, out, `Skill "missing" unavailable; skipped.`)
			}
			waitBumpSettlement(t, settled)
			const answer = "THE_ANSWER (/skill:demo)"
			send(answer + "\r")
			waitBumpOutput(t, out, "List loop stopped after 10 replies")
			send("/quit\r")
			finish()
			reqs := p.Requests()
			if len(reqs) != 2 || strings.Contains(reqs[0].System, "<loop>") || !strings.Contains(reqs[1].System, "Review alpha") || userMessages(store) != 3 {
				t.Fatalf("non-editor input consumed the pause or budget: requests=%d", len(reqs))
			}
			if got := rpcLastUserText(t, reqs[1]); !strings.Contains(got, "SKILL_BODY") {
				t.Fatalf("clarification lost its skill: %q", got)
			}
			if users := rpcStoredUserTexts(store); users[len(users)-1] != answer || source == "native skill" && users[len(users)-2] != "/skill:demo" {
				t.Fatalf("saved prompts were changed: %q", users)
			}
			if source == "bridge attachment" {
				var users []provider.Message
				for _, message := range reqs[0].Messages {
					if message.Role == "user" {
						users = append(users, message)
					}
				}
				if len(users) < 2 {
					t.Fatal("attachment request is missing the prompt group")
				}
				prompt, block := users[len(users)-2].Content, users[len(users)-1].Content
				if len(prompt) != 2 || prompt[0].Text != "inspect (/skill:demo) /skill:missing" || prompt[1].Type != "image" || len(block) != 1 || !strings.Contains(block[0].Text, "SKILL_BODY") {
					t.Fatalf("attachment request lost ordered prompt, image or skill: %v %v", prompt, block)
				}
			}
			for _, tool := range reqs[0].Tools {
				if loop.IsTool(tool.Name) {
					t.Fatalf("paused request advertised %s", tool.Name)
				}
			}
		})
	}
}

func TestListLoopPausedCompactionKeepsDraft(t *testing.T) {
	for _, command := range []string{"/compact", "/minicompact", "/ac compact"} {
		t.Run(command, func(t *testing.T) {
			gate := listReplyGate{make(chan struct{}), make(chan struct{})}
			p := &listReplyProvider{
				Fake:  &provider.Fake{Responses: []*provider.Response{{Text: "SUMMARY", StopReason: "stop"}}},
				gates: map[int]listReplyGate{1: gate},
			}
			settled := make(chan struct{}, 1)
			r, store := compactCleanFinishRuntime(t, &settleNotifyProvider{Provider: p, notified: settled}, t.TempDir())
			state := seedList(t, r, "[alpha] Review {}", 0)
			appendBumpUser(t, store, loop.BuildPrompt(state, "en"))
			if _, err := r.loops.SettleList(t.Context(), state.ListTurn(), loop.ListResponse{Calls: 1, Control: loop.PauseToolName, Reason: "Which file?"}); err != nil {
				t.Fatal(err)
			}
			_, out, send, finish := startBumpREPL(t, r)
			waitBumpOutput(t, out, "List loop paused: Which file?")
			send(command + "\r")
			waitBumpSettlement(t, gate.started)
			send("KEEP_DRAFT\x1b\r")
			waitBumpOutput(t, out, "Follow-up: KEEP_DRAFT")
			close(gate.release)
			waitBumpSettlement(t, settled)
			send("\x01#")
			waitBumpOutput(t, out, "#KEEP_DRAFT")
			send("\x05\x15/quit\r")
			finish()
			if turn, _ := r.loops.Snapshot().ListPause(); turn != state.ListTurn() || p.CallCount() != 1 || store.CompactionCount() != 1 || strings.Count(out.String(), "List loop paused: Which file?") != 1 {
				t.Fatalf("lost or repeated pause: item=%v requests=%d checkpoints=%d", turn, p.CallCount(), store.CompactionCount())
			}
		})
	}
}

func TestListLoopStopDuringCompactDefersContinuation(t *testing.T) {
	gate := listReplyGate{make(chan struct{}), make(chan struct{})}
	p := &listReplyProvider{
		Fake:  &provider.Fake{Responses: []*provider.Response{{Text: "SUMMARY", StopReason: "stop"}}},
		gates: map[int]listReplyGate{1: gate},
	}
	settled := make(chan struct{}, 1)
	r, store := compactCleanFinishRuntime(t, &settleNotifyProvider{Provider: p, notified: settled}, t.TempDir())
	state := seedList(t, r, "[alpha] Review {}", 0)
	appendBumpUser(t, store, loop.BuildPrompt(state, "en"))
	_, out, send, finish := startBumpREPL(t, r)
	send("/ac compact\r")
	waitBumpSettlement(t, gate.started)
	send("KEEP_DRAFT\r/loop-stop\r")
	waitBumpOutput(t, out, "Loop stopped")
	close(gate.release)
	waitBumpSettlement(t, settled)
	send("\x01#")
	waitBumpOutput(t, out, "#KEEP_DRAFT")
	send("\x05\x15/quit\r")
	finish()
	if got := p.CallCount(); got != 1 || store.CompactionCount() != 1 || len(rpcStoredUserTexts(store)) != 2 {
		t.Fatalf("after stop: requests=%d, checkpoints=%d, users=%d", got, store.CompactionCount(), len(rpcStoredUserTexts(store)))
	}
}

func TestListLoopCompletionAfterCompactRestoresQueuedInput(t *testing.T) {
	gate := listReplyGate{make(chan struct{}), make(chan struct{})}
	p := &listReplyProvider{
		Fake: &provider.Fake{Responses: []*provider.Response{
			{Text: "SUMMARY", StopReason: "stop"},
			listNext("finish"),
		}},
		gates: map[int]listReplyGate{2: gate},
	}
	r, store := compactCleanFinishRuntime(t, p, t.TempDir())
	state := seedList(t, r, "[alpha] Review {}", 0)
	appendBumpUser(t, store, loop.BuildPrompt(state, "en"))
	_, out, send, finish := startBumpREPL(t, r)
	send("/ac compact\r")
	waitBumpSettlement(t, gate.started)
	send("KEEP_DRAFT\r")
	waitBumpOutput(t, out, "Steering: KEEP_DRAFT")
	close(gate.release)
	waitBumpOutput(t, out, "Loop complete — all 1 items done.")
	// Prefix the draft to distinguish it from the earlier steering row.
	send("\x1b[1;5H#")
	waitBumpOutput(t, out, "#KEEP_DRAFT")
	send("\x03/quit\r")
	finish()
	if got := p.CallCount(); got != 2 {
		t.Fatalf("requests = %d, want only summary and resumed list", got)
	}
}

func TestListLoopStopDuringAutomaticSummary(t *testing.T) {
	for _, reason := range []string{"adaptive", "threshold", "failed threshold", "overflow"} {
		t.Run(reason, func(t *testing.T) {
			advance := listNext("first")
			gate := listReplyGate{make(chan struct{}), make(chan struct{})}
			p := &listReplyProvider{Fake: &provider.Fake{Responses: []*provider.Response{advance}}}
			settled := make(chan struct{}, 1)
			r, store := compactCleanFinishRuntime(t, &settleNotifyProvider{Provider: p, notified: settled}, t.TempDir())
			r.cfg.AutoCompact, r.settings.Compaction.Enabled, r.cfg.ReserveTokens = true, true, 2000
			r.ac = ac.NewController()
			r.ac.SetEnabled(reason == "adaptive")
			switch reason {
			case "overflow":
				p.Errors = []error{nil, &provider.ProviderError{Kind: provider.ErrContextLimit, Status: 400, Message: "context limit"}}
				p.Responses = append(p.Responses, nil)
			case "adaptive":
				// Above the 50% policy target but below the native 20k threshold.
				advance.Usage = provider.Usage{Input: 15000, Output: 10}
			case "threshold", "failed threshold":
				advance.Usage = provider.Usage{Input: 21000, Output: 10}
			}
			// The split turn needs history and prefix summaries. Neither permits
			// another work request or delivery of steering after a stop.
			workRequests := len(p.Responses)
			p.gates = map[int]listReplyGate{workRequests + 1: gate}
			wantCheckpoints := 1
			if reason == "failed threshold" {
				// Normally a failed threshold summary falls back to the original context.
				p.Errors = []error{nil, errors.New("summary unavailable")}
				p.Responses = append(p.Responses, nil)
				wantCheckpoints = 0
			} else {
				p.Responses = append(p.Responses, &provider.Response{Text: "SUMMARY", StopReason: "stop"}, &provider.Response{Text: "PREFIX", StopReason: "stop"})
			}
			_, out, send, finish := startBumpREPL(t, r)
			send("/loop [alpha,beta] Review {}\r")
			waitBumpSettlement(t, gate.started)
			send("KEEP_DRAFT\r/loop-stop\r")
			waitBumpOutput(t, out, "Loop stopped")
			close(gate.release)
			waitBumpSettlement(t, settled)
			send("\x01#")
			waitBumpOutput(t, out, "#KEEP_DRAFT")
			send("\x05\x15/quit\r")
			finish()
			for i, req := range p.Requests() {
				if req.CompactionSummary != (i >= workRequests) {
					t.Fatalf("request %d: summary=%v", i+1, req.CompactionSummary)
				}
			}
			if p.CallCount() != len(p.Responses) || store.CompactionCount() != wantCheckpoints || r.loops.Snapshot().Active || userMessages(store) != 2 {
				t.Fatalf("after stop: requests=%d checkpoints=%d users=%d", p.CallCount(), store.CompactionCount(), userMessages(store))
			}
		})
	}
}

func TestListLoopReloadDuringAutomaticSummary(t *testing.T) {
	for _, reload := range []bool{false, true} {
		name := "committed_summary"
		if reload {
			name = "cancelled_summary"
		}
		t.Run(name, func(t *testing.T) {
			p := &summaryReloadProvider{
				reloadProvider: newReloadProvider(), summaryStarted: make(chan struct{}), saveSummary: !reload,
				firstResponse: listNext("advance-before-summary"),
			}
			p.firstResponse.Usage = provider.Usage{Input: 21000, Output: 10}
			p.later.Responses = []*provider.Response{listNext("finish-after-summary")}
			r, store := compactCleanFinishRuntime(t, p, t.TempDir())
			r.cfg.AutoCompact = true
			r.settings.Compaction.Enabled = true
			r.cfg.ReserveTokens = 2000
			if reload {
				p.onDone = func() { r.cfg.Model.ContextWindow = 100000 }
			}
			_, out, send, finish := startBumpREPL(t, r)
			release := sync.OnceFunc(func() { close(p.settle) })
			t.Cleanup(release)
			send("/loop [alpha,beta] Review {}\r")
			waitBumpSettlement(t, p.summaryStarted)
			if reload {
				send("/reload\r")
				waitBumpSettlement(t, p.cancelled)
				release()
			}
			waitBumpOutput(t, out, "Loop complete — all 2 items done.")
			send("/quit\r")
			finish()
			requests := p.later.Requests()
			wantCalls := int32(4) // Work, history summary, turn-prefix summary, work.
			if reload {
				wantCalls = 3
			}
			if p.requests.Load() != wantCalls || len(requests) != 1 || !strings.Contains(requests[0].System, "Review beta") || strings.Contains(requests[0].System, "Review alpha") {
				t.Fatalf("after summary: calls=%d continuation requests=%d", p.requests.Load(), len(requests))
			}
			wantCheckpoints := 1
			if reload {
				wantCheckpoints = 0
			}
			if _, _, checkpoints := compactTranscript(t, store.File()); checkpoints != wantCheckpoints {
				t.Fatalf("checkpoints=%d, want %d", checkpoints, wantCheckpoints)
			}
			entries, err := store.ActiveCustomEntries(loop.StateEntryType)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 3 {
				t.Fatalf("list updates=%d, want definition and two advances", len(entries))
			}
		})
	}
}

func TestListLoopReloadClarification(t *testing.T) {
	for _, phase := range []string{"idle_pause", "before_admission", "saved_answer"} {
		t.Run(phase, func(t *testing.T) {
			p := newReloadProvider()
			p.later.Responses = []*provider.Response{{Text: "SAVED_ANSWER_RETRIED", StopReason: "stop"}}
			r, store := compactCleanFinishRuntime(t, p, t.TempDir())
			state := seedList(t, r, "[alpha,beta] Review {}", 9)
			if paused, err := r.loops.SettleList(t.Context(), state.ListTurn(), loop.ListResponse{Calls: 1, Control: loop.PauseToolName, Reason: "DETAIL_NEEDED"}); !paused || err != nil {
				t.Fatalf("pause=%v err=%v", paused, err)
			}
			atAdmission, allowAdmission := make(chan struct{}), make(chan struct{})
			if phase == "before_admission" {
				// Here the initial synchronization is the admission barrier.
				r.modelSyncHook = sync.OnceFunc(func() { close(atAdmission); <-allowAdmission })
			}
			_, out, send, finish := startBumpREPL(t, r)
			releaseAdmission := sync.OnceFunc(func() { close(allowAdmission) })
			releaseProvider := sync.OnceFunc(func() { close(p.settle) })
			t.Cleanup(releaseAdmission)
			t.Cleanup(releaseProvider)
			waitBumpOutput(t, out, "List loop paused: DETAIL_NEEDED")
			const answer = "NATIVE_CLARIFICATION"
			switch phase {
			case "idle_pause":
				send("/reload\r")
				waitBumpOutput(t, out, "Reloaded themes")
				send("\r/bump\r")
			case "before_admission":
				send(answer + "\r")
				waitBumpSettlement(t, atAdmission)
				send("/reload\r")
				waitBumpOutput(t, out, "Cancelling the run for reload.")
				releaseAdmission()
				waitBumpOutput(t, out, "Reloaded themes")
				send("\x1b[1;5H#")
				waitBumpOutput(t, out, "#"+answer)
				send("\x03")
			case "saved_answer":
				send(answer + "\r")
				waitBumpOutput(t, out, quitPartial)
				send("/reload\r")
				waitBumpSettlement(t, p.cancelled)
				releaseProvider()
				waitBumpOutput(t, out, "List loop stopped after 10 replies")
			}
			send("/quit\r")
			finish()
			users := rpcStoredUserTexts(store)
			if phase == "saved_answer" {
				requests := p.later.Requests()
				if p.calls.Load() != 2 || !slices.Equal(users, []string{"seed", answer}) || len(requests) != 1 ||
					rpcLastUserText(t, requests[0]) != answer || !strings.Contains(requests[0].System, "Review alpha") {
					t.Fatalf("saved reply duplicated or not resumed: calls=%d users=%q", p.calls.Load(), users)
				}
				if state := r.loops.Snapshot(); state.Active || state.CurrentStep != 0 || !state.Done {
					t.Fatalf("did not stop unfinished after the next plain reply: %+v", state)
				}
			} else if _, reason := r.loops.Snapshot().ListPause(); reason != "DETAIL_NEEDED" || p.calls.Load() != 0 || !slices.Equal(users, []string{"seed"}) {
				t.Fatalf("reload consumed a paused answer: calls=%d users=%q pause=%q", p.calls.Load(), users, reason)
			}
		})
	}
}

func TestListLoopReloadKeepsSettledOutcome(t *testing.T) {
	for _, outcome := range []string{"pause", "stop after pause", "completion", "safety"} {
		t.Run(outcome, func(t *testing.T) {
			response := &provider.Response{StopReason: "toolUse"}
			priorReplies := 0
			var notice string
			switch outcome {
			case "pause", "stop after pause":
				response.ToolCalls = []provider.Block{{Type: "toolCall", Name: "loop_pause", ID: "pause", Arguments: map[string]any{"reason": "CLARIFICATION_PENDING"}}}
				notice = "List loop paused: CLARIFICATION_PENDING"
			case "completion":
				response = listNext("finish")
				notice = "Loop complete — all 1 items done."
			case "safety":
				priorReplies = 9
				response = &provider.Response{Text: "TENTH_REPLY", StopReason: "stop"}
				notice = "List loop stopped after 10 replies"
			}
			gate := listReplyGate{make(chan struct{}), make(chan struct{})}
			p := &listReplyProvider{Fake: &provider.Fake{Responses: []*provider.Response{response}}, gates: map[int]listReplyGate{1: gate}}
			r, store := compactCleanFinishRuntime(t, p, t.TempDir())
			state := seedList(t, r, "[alpha] Review {}", priorReplies)
			r.options.Messages = []string{loop.BuildPrompt(state, "en"), "KEEP_STARTUP_QUEUED"}
			var armed atomic.Bool
			atSync, allowSync := make(chan struct{}), make(chan struct{})
			r.modelSyncHook = func() {
				if armed.CompareAndSwap(true, false) {
					close(atSync)
					<-allowSync
				}
			}
			_, out, send, finish := startBumpREPL(t, r)
			release := sync.OnceFunc(func() { close(allowSync) })
			t.Cleanup(release)
			waitBumpSettlement(t, gate.started)
			armed.Store(true)
			close(gate.release)
			waitBumpSettlement(t, atSync)
			if outcome == "stop after pause" {
				send("/loop-stop\r")
				waitBumpOutput(t, out, "Loop stopped")
			}
			send("AFTER_SETTLEMENT\r")
			waitBumpOutput(t, out, "Steering: AFTER_SETTLEMENT")
			send("/reload\r")
			waitBumpOutput(t, out, "Cancelling the run for reload.")
			release()
			waitBumpOutput(t, out, "Reloaded themes")
			send("\x1b[1;5H#")
			waitBumpOutput(t, out, "#AFTER_SETTLEMENT")
			send("\x03/quit\r")
			finish()
			wantNotices := 1
			if outcome == "stop after pause" {
				wantNotices = 0
			}
			if got := strings.Count(out.String(), notice); p.CallCount() != 1 || got != wantNotices || len(rpcStoredUserTexts(store)) != 2 {
				t.Fatalf("calls=%d, notices=%d (want %d), users=%d", p.CallCount(), got, wantNotices, len(rpcStoredUserTexts(store)))
			}
		})
	}
}

func TestListLoopReloadDoesNotFallBackToSavedPrompt(t *testing.T) {
	for _, tc := range []struct{ name, notice string }{
		{"stop", "Reloaded themes"}, {"bump refusal", "TEST_BUMP_REFUSED"},
		{"resource failure", "Resource reload failed"}, {"storage failure", "Storage is blocked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newReloadProvider()
			r, store := compactCleanFinishRuntime(t, p, t.TempDir())
			if tc.name == "bump refusal" {
				p.onDone = func() { r.authErr = errors.New("TEST_BUMP_REFUSED") }
			}
			_, out, send, finish := startBumpREPL(t, r)
			release := sync.OnceFunc(func() { close(p.settle) })
			t.Cleanup(release)
			send("/loop [alpha,beta] Review {}\r")
			waitBumpOutput(t, out, quitPartial)
			send("/reload\r")
			waitBumpSettlement(t, p.cancelled)
			const steering = "KEEP_DRAFT_ONLY"
			send(steering + "\r")
			waitBumpOutput(t, out, "Steering: "+steering)
			switch tc.name {
			case "stop":
				send("/loop-stop\r")
				waitBumpOutput(t, out, "Loop stopped")
			case "resource failure":
				if err := os.Mkdir(filepath.Join(store.Cwd(), "AGENTS.md"), 0o700); err != nil {
					t.Fatal(err)
				}
			case "storage failure":
				store.FailWritesForTest(errors.New("TEST_WRITE_BLOCKED"))
			}
			release()
			waitBumpOutput(t, out, tc.notice)
			send("\x1b[1;5H#")
			waitBumpOutput(t, out, "#"+steering)
			send("\x03/quit\r")
			finish()
			if users := rpcStoredUserTexts(store); p.calls.Load() != 1 || len(users) != 2 || !strings.Contains(users[1], "Review alpha") {
				t.Fatalf("saved prompt was resubmitted: calls=%d users=%q", p.calls.Load(), users)
			}
		})
	}
}

func lastUserBlocks(req provider.Request) []provider.Block {
	for _, msg := range slices.Backward(req.Messages) {
		if msg.Role == "user" {
			return msg.Content
		}
	}
	return nil
}

func TestReloadFailureRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, notice string
		calls        int32
		recoverInput bool
	}{
		{"write failure", "Storage is blocked", 1, false},
		{"resource failure", "Resource reload failed", 1, true},
		{"offline refusal", "synthetic offline refusal", 1, true},
		{"request validation", "unsupported-api", 1, true},
		{"retry transport error", "unexpected EOF", 2, false},
		{"abort pending reload", "interrupted", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newReloadProvider()
			r, store := compactCleanFinishRuntime(t, p, t.TempDir())
			r.cfg.RetryAttempts = 0
			switch tc.name {
			case "offline refusal":
				p.onDone = func() { r.authErr = errors.New("synthetic offline refusal") }
			case "request validation":
				p.onDone = func() { r.cfg.Model.API = "unsupported-api" }
			case "retry transport error":
				p.later.Errors = []error{io.ErrUnexpectedEOF}
			}
			_, out, send, finish := startBumpREPL(t, r)
			release := sync.OnceFunc(func() { close(p.settle) })
			t.Cleanup(release)
			const original = "reload interrupted original"
			const steering = "RECOVER_AFTER_ORIGINAL"
			send(original + "\r")
			waitBumpOutput(t, out, quitPartial)
			send("/reload\r")
			waitBumpSettlement(t, p.cancelled)
			if tc.name == "abort pending reload" {
				send("\x03")
			}
			send(steering + "\r")
			waitBumpOutput(t, out, "Steering: "+steering)
			switch tc.name {
			case "write failure":
				store.FailWritesForTest(errors.New("synthetic append error"))
			case "resource failure":
				if err := os.Mkdir(filepath.Join(store.Cwd(), "AGENTS.md"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			release()
			waitBumpOutput(t, out, tc.notice)
			waitBumpSettlement(t, p.settled)
			if tc.recoverInput {
				// Insert at the start of the whole draft, not at the end on
				// the steering row. The original must be the first item.
				send("\x1b[1;5H#")
				waitBumpOutput(t, out, "#"+original)
			}
			send("\x03/quit\r")
			finish()
			if n := p.calls.Load(); n != tc.calls {
				t.Fatalf("provider calls = %d, want %d", n, tc.calls)
			}
		})
	}
}
