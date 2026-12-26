//go:build unix

package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	pibridgepb "github.com/hypernewbie/psi/internal/pibridge/pb"
)

// End-to-end bridge proof covering all psi Fast mode acceptance criteria:
//  1. Bridge toggle on while idle publishes StateSnapshot immediately AND updates
//     the terminal footer to "gpt-synthetic fast" (one setting, two surfaces).
//  2. Prompt sent while on carries service_tier: "priority"; a standard-tier
//     downgrade response emits FastModeDowngraded once over the bridge.
//  3. Bridge toggle off mid-run (between tool call turn 1 and turn 2) succeeds
//     without busy refusal and drops service_tier on turn 2.
//  4. On a non-GPT model, ack reports applies:false, snapshot reports
//     service_tier:"fast" with service_tier_applies:false, footer has no "fast",
//     and switching back to GPT makes it apply again.
func TestBridgeProcessFastModeEndToEnd(t *testing.T) {
	bodies := make(chan map[string]any, 8)
	release := make(chan struct{}, 4)
	var requests atomic.Int32
	var mu sync.Mutex
	servedTiers := map[int]string{1: "default", 2: "priority", 3: "priority"}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
			return
		}
		turn := int(requests.Add(1))
		select {
		case bodies <- body:
		case <-req.Context().Done():
			return
		}
		// Hold turn 2 (the tool-call turn) until the test toggles Fast mode off mid-run.
		if turn == 2 {
			select {
			case <-release:
			case <-req.Context().Done():
				return
			}
		}
		mu.Lock()
		tier := servedTiers[turn]
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if turn == 2 {
			// Emit a tool call for read so the active run issues turn 3 immediately.
			_, _ = fmt.Fprint(w,
				responsesPTYEvent("response.output_item.done", map[string]any{
					"output_index": 0,
					"item": map[string]any{
						"type":      "function_call",
						"id":        "fc_1",
						"call_id":   "call_read_1",
						"name":      "read",
						"arguments": `{"path":"fixture.txt"}`,
					},
				})+
					responsesPTYEvent("response.completed", map[string]any{
						"response": map[string]any{
							"id":           "resp_fast_2",
							"model":        "gpt-synthetic",
							"status":       "completed",
							"service_tier": tier,
							"output":       []any{},
						},
					}))
			return
		}
		_, _ = fmt.Fprint(w,
			responsesPTYEvent("response.output_item.done", map[string]any{
				"output_index": 0,
				"item": map[string]any{
					"type":    "message",
					"id":      fmt.Sprintf("msg_fast_%d", turn),
					"role":    "assistant",
					"content": []any{map[string]any{"type": "output_text", "text": fmt.Sprintf("BRIDGE_FAST_DONE_%d", turn)}},
				},
			})+
				responsesPTYEvent("response.completed", map[string]any{
					"response": map[string]any{
						"id":           fmt.Sprintf("resp_fast_%d", turn),
						"model":        "gpt-synthetic",
						"status":       "completed",
						"service_tier": tier,
						"output":       []any{},
					},
				}))
	}))
	defer server.Close()
	defer close(release)

	home, ws := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, ".pi", "agent")
	writeAppFile(t, filepath.Join(ws, "fixture.txt"), "FAST_TOOL_BODY")
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"fast-test","defaultModel":"gpt-synthetic","defaultThinkingLevel":"off","defaultTools":["read"],"compaction":{"enabled":false}}`)
	writeAppFile(t, filepath.Join(agentDir, "models.json"), `{"providers":{"fast-test":{"api":"openai-responses","baseUrl":"`+server.URL+`/v1","models":[`+
		`{"id":"gpt-synthetic","contextWindow":65536,"maxTokens":4096,"reasoning":false,"input":["text"]},`+
		`{"id":"o3-synthetic","contextWindow":65536,"maxTokens":4096,"reasoning":false,"input":["text"]}]}}}`)

	f := startBridgePhi(t)
	q := startReviewProcessEnv(t, home, ws, agentDir, *reviewBinary, "", []string{
		"PHI_PI_BRIDGE_ENDPOINT=" + f.target,
		"PHI_PI_BRIDGE_PANE_ID=pane-fast",
		"PHI_PI_BRIDGE_PROCESS_ID=proc-fast",
		"PHI_PI_BRIDGE_TOKEN=" + strings.Repeat("cd", 32),
		"TMPDIR=" + os.TempDir(),
	}, "--deny-project", "--tools", "read")
	q.prompt()

	// 1. Toggle Fast mode ON while idle -> immediate snapshot + TUI footer update.
	f.inject <- &pibridgepb.PhiToPi{Payload: &pibridgepb.PhiToPi_SetFastModeRequest{
		SetFastModeRequest: &pibridgepb.SetFastModeRequest{RequestId: "fast-on-1", On: true},
	}}
	ack1 := f.waitFrame(t, "fast-on-1 ack", func(frame *pibridgepb.PiToPhi) bool {
		return frame.GetSetFastModeAck().GetRequestId() == "fast-on-1"
	}).GetSetFastModeAck()
	if !ack1.GetOk() || !ack1.GetEnabled() || !ack1.GetApplies() {
		t.Fatalf("fast-on-1 ack = %+v, want ok/enabled/applies true", ack1)
	}
	f.waitFrame(t, "fast-on-1 snapshot", func(frame *pibridgepb.PiToPhi) bool {
		snap := frame.GetStateSnapshot()
		return snap != nil && snap.GetServiceTier() == "fast" && snap.ServiceTierApplies != nil && snap.GetServiceTierApplies()
	})
	q.waitScreen("gpt-synthetic fast")

	// 2. Prompt carries service_tier:"priority"; server downgrades -> one bridge event.
	q.write("hello fast\r")
	req1 := liveWaitBody(t, bodies)
	if req1["service_tier"] != "priority" {
		t.Fatalf("turn 1 service_tier = %v, want priority", req1["service_tier"])
	}
	down := f.waitFrame(t, "fast mode downgrade", func(frame *pibridgepb.PiToPhi) bool {
		return frame.GetFastModeDowngraded() != nil
	}).GetFastModeDowngraded()
	if down.GetSequence() != 1 || down.GetRunId() == 0 {
		t.Fatalf("downgrade = %+v, want seq=1 run>0", down)
	}
	q.wait("BRIDGE_FAST_DONE_1")
	q.prompt()

	// 3. Toggle Fast mode OFF during an active run -> turn 2 had priority, turn 3 drops it.
	q.write("read fixture.txt\r")
	req2 := liveWaitBody(t, bodies)
	if req2["service_tier"] != "priority" {
		t.Fatalf("turn 2 service_tier = %v, want priority", req2["service_tier"])
	}
	f.inject <- &pibridgepb.PhiToPi{Payload: &pibridgepb.PhiToPi_SetFastModeRequest{
		SetFastModeRequest: &pibridgepb.SetFastModeRequest{RequestId: "fast-off-midrun", On: false},
	}}
	ack2 := f.waitFrame(t, "fast-off-midrun ack", func(frame *pibridgepb.PiToPhi) bool {
		return frame.GetSetFastModeAck().GetRequestId() == "fast-off-midrun"
	}).GetSetFastModeAck()
	if !ack2.GetOk() || ack2.GetEnabled() || !ack2.GetApplies() {
		t.Fatalf("fast-off-midrun ack = %+v, want ok=true enabled=false applies=true", ack2)
	}
	release <- struct{}{}
	req3 := liveWaitBody(t, bodies)
	if _, present := req3["service_tier"]; present {
		t.Fatalf("turn 3 after mid-run toggle off still sent service_tier: %v", req3["service_tier"])
	}
	q.wait("BRIDGE_FAST_DONE_3")
	q.prompt()

	// 4. Non-GPT model: toggle ON -> applies:false, setting kept across model switch back to GPT.
	f.inject <- &pibridgepb.PhiToPi{Payload: &pibridgepb.PhiToPi_SetModelRequest{
		SetModelRequest: &pibridgepb.SetModelRequest{RequestId: "switch-non-gpt", Provider: "fast-test", Model: "o3-synthetic"},
	}}
	mAck := f.waitFrame(t, "switch-non-gpt ack", func(frame *pibridgepb.PiToPhi) bool {
		return frame.GetSetModelAck().GetRequestId() == "switch-non-gpt"
	}).GetSetModelAck()
	if !mAck.GetOk() {
		t.Fatalf("switch to o3-synthetic failed: %+v", mAck)
	}
	f.inject <- &pibridgepb.PhiToPi{Payload: &pibridgepb.PhiToPi_SetFastModeRequest{
		SetFastModeRequest: &pibridgepb.SetFastModeRequest{RequestId: "fast-on-non-gpt", On: true},
	}}
	ack3 := f.waitFrame(t, "fast-on-non-gpt ack", func(frame *pibridgepb.PiToPhi) bool {
		return frame.GetSetFastModeAck().GetRequestId() == "fast-on-non-gpt"
	}).GetSetFastModeAck()
	if !ack3.GetOk() || !ack3.GetEnabled() || ack3.GetApplies() {
		t.Fatalf("non-GPT ack = %+v, want ok=true enabled=true applies=false", ack3)
	}
	f.waitFrame(t, "non-gpt fast snapshot", func(frame *pibridgepb.PiToPhi) bool {
		snap := frame.GetStateSnapshot()
		return snap != nil && snap.GetModel().GetModel() == "o3-synthetic" &&
			snap.GetServiceTier() == "fast" && snap.ServiceTierApplies != nil && !snap.GetServiceTierApplies()
	})
	if strings.Contains(q.screen.Text(), "o3-synthetic fast") {
		t.Fatalf("non-GPT footer unexpectedly showed fast suffix:\n%s", q.screen.Text())
	}

	// Switch back to GPT: stored Fast mode setting persists and now applies!
	f.inject <- &pibridgepb.PhiToPi{Payload: &pibridgepb.PhiToPi_SetModelRequest{
		SetModelRequest: &pibridgepb.SetModelRequest{RequestId: "switch-gpt-again", Provider: "fast-test", Model: "gpt-synthetic"},
	}}
	f.waitFrame(t, "switch-gpt-again ack", func(frame *pibridgepb.PiToPhi) bool {
		return frame.GetSetModelAck().GetRequestId() == "switch-gpt-again"
	})
	f.waitFrame(t, "gpt restored fast snapshot", func(frame *pibridgepb.PiToPhi) bool {
		snap := frame.GetStateSnapshot()
		return snap != nil && snap.GetModel().GetModel() == "gpt-synthetic" &&
			snap.GetServiceTier() == "fast" && snap.ServiceTierApplies != nil && snap.GetServiceTierApplies()
	})
	q.waitScreen("gpt-synthetic fast")

	// /fast off in TUI publishes service_tier:"" back over the bridge.
	q.write("/fast off\r")
	q.wait("Fast mode off.")
	f.waitFrame(t, "tui /fast off snapshot", func(frame *pibridgepb.PiToPhi) bool {
		snap := frame.GetStateSnapshot()
		return snap != nil && snap.GetModel().GetModel() == "gpt-synthetic" &&
			snap.GetServiceTier() == "" && snap.ServiceTierApplies != nil && snap.GetServiceTierApplies()
	})

	q.prompt()
	q.write("/quit\r")
	q.finish()

	// Exactly one downgrade event across the entire session.
	f.mu.Lock()
	downgradeCount := 0
	for _, frame := range f.frames {
		if frame.GetFastModeDowngraded() != nil {
			downgradeCount++
		}
	}
	f.mu.Unlock()
	if downgradeCount != 1 {
		t.Fatalf("bridge downgrade events = %d, want 1", downgradeCount)
	}
}
