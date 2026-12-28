package agent

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/provider"
)

func TestOutputMeterRollsWindowAndRestartsAfterStall(t *testing.T) {
	start := time.Unix(1, 0)
	var meter outputMeter
	if got := meter.observe(start, "first chunk"); got != 0 {
		t.Fatalf("first chunk had no elapsed time, got %g", got)
	}
	// Even a hundred tiny deltas produce only one update per quarter second.
	for i := 1; i <= 100; i++ {
		if got := meter.observe(start.Add(time.Duration(i)*time.Millisecond), "a"); got != 0 {
			t.Fatalf("early sample at %d ms: %g", i, got)
		}
	}
	if got := meter.observe(start.Add(250*time.Millisecond), "abcd"); got != 104 {
		t.Fatalf("104 bytes in a quarter second: %g tok/s", got)
	}
	// Once the initial burst leaves the three-second window there are
	// twelve four-byte chunks in the window, irrespective of the burst.
	var got float64
	for i := 2; i <= 13; i++ {
		got = meter.observe(start.Add(time.Duration(i)*250*time.Millisecond), "abcd")
	}
	if got != 4 {
		t.Fatalf("steady output = %g tok/s, want 4", got)
	}
	if got := meter.observe(start.Add(7*time.Second), strings.Repeat("x", 4096)); got != 0 {
		t.Fatalf("buffered burst after stall = %g tok/s", got)
	}
	if got := meter.observe(start.Add(8*time.Second), "abcd"); got != 1 {
		t.Fatalf("after stall = %g tok/s, want 1", got)
	}
}

func TestFinalOutputRateUsesSuccessfulAttemptForBufferedOrHiddenOutput(t *testing.T) {
	start := time.Unix(1, 0)
	var meter outputMeter
	resp := &provider.Response{AttemptDuration: 5 * time.Second, Usage: provider.Usage{Output: 100}}
	end := start.Add(5 * time.Second)
	if got := meter.final(end, resp); got != 20 {
		t.Fatalf("tool-only rate = %g, want 20", got)
	}
	meter.observe(start.Add(4*time.Second), "buffered")
	meter.observe(start.Add(4*time.Second+time.Millisecond), "burst")
	if got := meter.final(end, resp); got != 20 {
		t.Fatalf("buffered rate = %g, want 20", got)
	}
	meter.observe(end, "done")
	reasoning := int64(80)
	resp.Usage.Reasoning = &reasoning
	if got := meter.final(end, resp); got != 20 {
		t.Fatalf("reasoning included in output = %g, want 20", got)
	}
	resp.Usage = provider.Usage{}
	if got := meter.final(end, resp); got != 0 {
		t.Fatalf("missing usage produced a final rate of %g", got)
	}
}

func TestThroughputMeasuresProviderDeltasAndSettlesWithReportedUsage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, reg, _, _, _ := testSetup(t)
		// Advance virtual time only. Do not count the initial wait, input
		// tokens or text reconciled after Send returns as streaming deltas.
		p := reviewProvider(func(_ context.Context, _ provider.Request, delta func(provider.Delta)) (*provider.Response, error) {
			<-time.After(5 * time.Second)
			delta(provider.Delta{Kind: provider.DeltaThinking, Text: "start"})
			<-time.After(time.Second)
			delta(provider.Delta{Kind: provider.DeltaText, Text: "12345678"})
			return &provider.Response{Text: "12345678 tail", Thinking: "start", StopReason: "stop",
				Usage: provider.Usage{Input: 300, Output: 12}, AttemptDuration: 6 * time.Second}, nil
		})
		var rates []event.OutputRate
		loop := New(store, reg, p, func(e event.Event) {
			if e.Type == event.ThroughputUpdate {
				rates = append(rates, *e.Rate)
			}
		})
		cfg := Config{Model: modelMeta(), Thinking: "off", MeasureThroughput: true}
		if err := loop.Submit(t.Context(), "go", cfg); err != nil {
			t.Fatal(err)
		}
		if len(rates) != 2 || rates[0].TokensPerSecond != 2 || rates[0].LiveUntil.IsZero() ||
			rates[1].TokensPerSecond != 12 || !rates[1].LiveUntil.IsZero() {
			t.Fatalf("want live estimate 2 and settled rate 12, got %+v", rates)
		}
	})
}
