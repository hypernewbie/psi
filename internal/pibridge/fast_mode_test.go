//go:build !windows

package pibridge

import (
	"slices"
	"testing"
	"time"

	pibridgepb "github.com/hypernewbie/psi/internal/pibridge/pb"
)

func setFastModeRequest(id string, on bool) *pibridgepb.PhiToPi {
	return &pibridgepb.PhiToPi{Payload: &pibridgepb.PhiToPi_SetFastModeRequest{
		SetFastModeRequest: &pibridgepb.SetFastModeRequest{RequestId: id, On: on},
	}}
}

func waitFrameCh(t *testing.T, ch <-chan *pibridgepb.PiToPhi, what string, pred func(*pibridgepb.PiToPhi) bool) *pibridgepb.PiToPhi {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case frame := <-ch:
			if pred(frame) {
				return frame
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for %s", what)
			return nil
		}
	}
}

func TestFastModeCapabilityAndRoundTrip(t *testing.T) {
	f := startCapabilityPhi(t)
	frames := make(chan *pibridgepb.PiToPhi, 32)
	f.onFrame = func(_ pibridgepb.Integration_ConnectServer, frame *pibridgepb.PiToPhi) {
		frames <- frame
	}
	c := newTestClient(t, f, Snapshot{
		Generation:            2,
		SessionID:             "session-fast",
		ServiceTier:           "",
		ServiceTierApplies:    true,
		HasServiceTierApplies: true,
	})
	defer c.Close()

	// Hello advertises psi.fast-mode.v1 and initial applicability.
	f.waitFor(t, "hello", func(_ int, hellos, _ []*pibridgepb.PiToPhi) bool { return len(hellos) >= 1 })
	_, hellos, _, _ := f.snapshot()
	hello := hellos[0].GetHello()
	if !slices.Contains(hello.GetCapabilities(), capFastMode) {
		t.Fatalf("capabilities = %v, want %q", hello.GetCapabilities(), capFastMode)
	}
	snap := hello.GetCurrentState()
	if snap.GetServiceTier() != "" || snap.ServiceTierApplies == nil || !snap.GetServiceTierApplies() {
		t.Fatalf("initial snapshot = tier:%q applies:%v, want empty/true", snap.GetServiceTier(), snap.ServiceTierApplies)
	}

	// SetFastModeRequest reaches host, snapshot flushes, and ack correlates.
	f.inject <- setFastModeRequest("req-fast-on", true)
	var req Request
	select {
	case req = <-c.Requests():
	case <-time.After(5 * time.Second):
		t.Fatal("set-fast-mode request was not forwarded to host")
	}
	if req.Kind() != RequestSetFastMode || req.RequestID() != "req-fast-on" || !req.FastModeOn() {
		t.Fatalf("unexpected request: kind=%s id=%q on=%v", req.Kind(), req.RequestID(), req.FastModeOn())
	}
	c.Sync(Snapshot{
		Generation:            2,
		SessionID:             "session-fast",
		ServiceTier:           "fast",
		ServiceTierApplies:    true,
		HasServiceTierApplies: true,
	})
	if !req.ReplySetFastMode(true, true, true) {
		t.Fatal("ReplySetFastMode rejected")
	}

	gotSnap := waitFrameCh(t, frames, "fast state snapshot", func(frame *pibridgepb.PiToPhi) bool {
		return frame.GetStateSnapshot().GetServiceTier() == "fast"
	})
	if gotSnap.GetStateSnapshot().ServiceTierApplies == nil || !gotSnap.GetStateSnapshot().GetServiceTierApplies() {
		t.Fatalf("snapshot applicability = %v, want true", gotSnap.GetStateSnapshot().ServiceTierApplies)
	}
	gotAck := waitFrameCh(t, frames, "set-fast-mode ack", func(frame *pibridgepb.PiToPhi) bool {
		return frame.GetSetFastModeAck().GetRequestId() == "req-fast-on"
	}).GetSetFastModeAck()
	if !gotAck.GetOk() || !gotAck.GetEnabled() || !gotAck.GetApplies() {
		t.Fatalf("ack = %+v, want ok/enabled/applies all true", gotAck)
	}

	// Downgrade events carry strictly increasing per-generation sequence and run id.
	c.RunStarted()
	c.FastModeDowngraded()
	c.FastModeDowngraded()
	d1 := waitFrameCh(t, frames, "first downgrade", func(frame *pibridgepb.PiToPhi) bool {
		return frame.GetFastModeDowngraded() != nil
	}).GetFastModeDowngraded()
	d2 := waitFrameCh(t, frames, "second downgrade", func(frame *pibridgepb.PiToPhi) bool {
		return frame.GetFastModeDowngraded() != nil
	}).GetFastModeDowngraded()
	if d1.GetSequence() != 1 || d2.GetSequence() != 2 || d1.GetRunId() != 1 || d2.GetRunId() != 1 {
		t.Fatalf("downgrades = (%+v, %+v), want seq 1,2 and run 1", d1, d2)
	}

	// New generation resets downgrade sequence cleanly.
	c.Sync(Snapshot{Generation: 3, SessionID: "session-fast"})
	c.FastModeDowngraded()
	d3 := waitFrameCh(t, frames, "gen-3 downgrade", func(frame *pibridgepb.PiToPhi) bool {
		return frame.GetRuntimeGeneration() == 3 && frame.GetFastModeDowngraded() != nil
	}).GetFastModeDowngraded()
	if d3.GetSequence() != 1 {
		t.Fatalf("gen-3 downgrade sequence = %d, want 1", d3.GetSequence())
	}
}

func TestFastModeUnnegotiatedRefusesRequestAndSuppressesDowngrade(t *testing.T) {
	f := startCapabilityPhi(t)
	f.caps = []string{capLifecycle, capState}
	frames := make(chan *pibridgepb.PiToPhi, 32)
	f.onFrame = func(_ pibridgepb.Integration_ConnectServer, frame *pibridgepb.PiToPhi) {
		frames <- frame
	}
	c := newTestClient(t, f, Snapshot{Generation: 1, SessionID: "session-legacy"})
	defer c.Close()

	// Unnegotiated SetFastModeRequest is refused without reaching host.
	f.inject <- setFastModeRequest("req-legacy", true)
	ack := waitFrameCh(t, frames, "refused set-fast-mode ack", func(frame *pibridgepb.PiToPhi) bool {
		return frame.GetSetFastModeAck().GetRequestId() == "req-legacy"
	}).GetSetFastModeAck()
	if ack.GetOk() || ack.GetEnabled() || ack.GetApplies() {
		t.Fatalf("unnegotiated ack = %+v, want all false", ack)
	}

	// Downgrade notice must NOT be sent to a peer that did not negotiate psi.fast-mode.v1.
	c.FastModeDowngraded()
	c.RunStarted()
	c.RunSettled(OutcomeCompleted)
	waitFrameCh(t, frames, "settlement barrier", func(frame *pibridgepb.PiToPhi) bool {
		return frame.GetAgentSettled() != nil
	})
	_, _, recorded, _ := f.snapshot()
	for _, frame := range recorded {
		if frame.GetFastModeDowngraded() != nil {
			t.Fatalf("downgrade frame sent to legacy peer without %s", capFastMode)
		}
	}
	select {
	case req := <-c.Requests():
		t.Fatalf("unnegotiated request reached host: %s", req.Kind())
	default:
	}
}
