package app

import (
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/provider"
)

func boolptr(b bool) *bool { return &b }

func fastModeView(t *testing.T, resp *rpcResponse) map[string]any {
	t.Helper()
	data, _ := resp.Data.(map[string]any)
	view, _ := data["fastMode"].(map[string]any)
	if view == nil {
		t.Fatalf("response carries no fastMode view: %+v", resp)
	}
	return view
}

// set_fast_mode changes what the next run sends without waiting for a run
// boundary, reports whether the active model sends the tier, and get_state
// carries the same view. The fixture model is Claude, which takes no tier.
func TestRPCSetFastModeReachesTheNextRun(t *testing.T) {
	s, _, _ := newRPCTestRunner(t, &provider.Fake{}, nil)
	missing := s.handle(rpcCommand{ID: strptr("f0"), Type: "set_fast_mode"})
	if missing == nil || missing.Success || !strings.Contains(missing.Error, "on must be true or false") {
		t.Fatalf("omitted on = %+v", missing)
	}

	on := s.handle(rpcCommand{ID: strptr("f1"), Type: "set_fast_mode", On: boolptr(true)})
	if on == nil || !on.Success {
		t.Fatalf("on = %+v", on)
	}
	if view := fastModeView(t, on); view["enabled"] != true || view["applies"] != false {
		t.Fatalf("fastMode for a model without the tier = %v, want kept but not sent", view)
	}
	if tier := s.runConfig().ServiceTier; tier != provider.ServiceTierFast {
		t.Fatalf("next run would request tier %q, want fast", tier)
	}

	s.r.cfg.Model = provider.ModelMeta{ID: "gpt-6.3-astra", Provider: "openai", API: "openai-responses"}
	state := s.handle(rpcCommand{ID: strptr("f2"), Type: "get_state"})
	if view := fastModeView(t, state); view["enabled"] != true || view["applies"] != true {
		t.Fatalf("get_state fastMode for a GPT model = %v", view)
	}

	// Unlike set_thinking_level, Fast mode is accepted while a run streams:
	// it only changes the next request.
	s.mu.Lock()
	s.running = true
	s.mu.Unlock()
	off := s.handle(rpcCommand{ID: strptr("f3"), Type: "set_fast_mode", On: boolptr(false)})
	s.mu.Lock()
	s.running = false
	s.mu.Unlock()
	if off == nil || !off.Success {
		t.Fatalf("off during a run = %+v", off)
	}
	if view := fastModeView(t, off); view["enabled"] != false {
		t.Fatalf("fastMode after off = %v", view)
	}
	if tier := s.runConfig().ServiceTier; tier != "" {
		t.Fatalf("next run would still request tier %q", tier)
	}
}

// The wire shape: a JSONL command turns it on, an omitted on is refused, and
// a reply the provider served at the standard tier reaches the client as an
// event instead of passing as Fast mode.
func TestRPCSetFastModeOnTheWire(t *testing.T) {
	s, _, log := newRPCTestRunner(t, &provider.Fake{}, nil)
	s.runLoop(strings.NewReader(`{"id":"on","type":"set_fast_mode","on":true}` + "\n" +
		`{"id":"bad","type":"set_fast_mode","on":"yes"}` + "\n"))
	s.sink(event.Event{Type: event.ServiceTierDowngraded, Text: "Fast mode was not applied: the provider served the reply at the standard tier."})

	var answers, downgrades []map[string]any
	var refused bool
	for _, obj := range log.objects(t) {
		switch {
		case obj["type"] == "response" && obj["command"] == "set_fast_mode":
			answers = append(answers, obj)
		case obj["type"] == "response" && obj["command"] == "parse":
			// Parse errors carry no id; the message names the field.
			refused = obj["success"] == false && strings.Contains(obj["error"].(string), "rpcCommand.on")
		case obj["type"] == "fast_mode_downgraded":
			downgrades = append(downgrades, obj)
		}
	}
	if len(answers) != 1 || answers[0]["success"] != true || answers[0]["id"] != "on" {
		t.Fatalf("set_fast_mode answers = %v", answers)
	}
	if !refused {
		t.Fatalf("a non-boolean on was not refused: %v", log.objects(t))
	}
	if s.r.currentServiceTier() != provider.ServiceTierFast {
		t.Fatalf("tier after the loop = %q", s.r.currentServiceTier())
	}
	if len(downgrades) != 1 || !strings.Contains(downgrades[0]["message"].(string), "served the reply at the standard tier") {
		t.Fatalf("downgrade events = %v", downgrades)
	}
}
