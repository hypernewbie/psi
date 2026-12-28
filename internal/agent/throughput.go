package agent

import (
	"time"

	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/provider"
)

const (
	rateWindow   = 3 * time.Second
	rateInterval = time.Second / 4 // at most four live footer updates per second
)

type rateSample struct {
	at    time.Time
	bytes int64
}

// One meter per provider request. Keep cumulative byte counts, not text or
// delta counts: the same output can arrive in very different chunk sizes.
type outputMeter struct {
	first, last, sampled time.Time
	bytes                int64
	samples              [rateWindow / rateInterval]rateSample
	next                 int
}

// observe returns zero between updates and while waiting for a baseline.
// The first chunk after a long stall may be a buffered burst. Start a new
// baseline there rather than attributing the burst to a single interval.
func (m *outputMeter) observe(now time.Time, text string) float64 {
	if text == "" {
		return 0
	}
	if m.first.IsZero() {
		m.first = now
	}
	m.last = now
	m.bytes += int64(len(text))
	if now.Sub(m.sampled) < rateInterval {
		return 0
	}
	var oldest rateSample
	for _, sample := range m.samples {
		if !sample.at.IsZero() && now.Sub(sample.at) <= rateWindow && (oldest.at.IsZero() || sample.at.Before(oldest.at)) {
			oldest = sample
		}
	}
	m.samples[m.next] = rateSample{at: now, bytes: m.bytes}
	m.next = (m.next + 1) % len(m.samples)
	m.sampled = now
	if oldest.at.IsZero() {
		return 0
	}
	// Four UTF-8 bytes per token is only a live approximation. Do not round
	// individual fragments up to whole tokens.
	const bytesPerToken = 4
	return float64(m.bytes-oldest.bytes) / bytesPerToken / now.Sub(oldest.at).Seconds()
}

func (m *outputMeter) final(end time.Time, resp *provider.Response) float64 {
	// Reported output already includes reasoning. Hidden reasoning can
	// predate the first delta, and a buffered or tool-only reply may have
	// no measurable stream at all. Use the successful attempt in those cases.
	elapsed := end.Sub(m.first)
	if m.last.Sub(m.first) < rateInterval || (resp.Usage.Reasoning != nil && *resp.Usage.Reasoning > 0) {
		elapsed = resp.AttemptDuration
	}
	if resp.Usage.Output <= 0 || elapsed <= 0 {
		return 0
	}
	return float64(resp.Usage.Output) / elapsed.Seconds()
}

func (l *Loop) reportRate(req *provider.Request, rate float64, liveUntil time.Time) {
	l.sink(event.Event{Type: event.ThroughputUpdate, Rate: &event.OutputRate{
		Provider: req.Model.ProviderID(), Model: req.Model.ID, ServiceTier: req.ServiceTier,
		TokensPerSecond: rate, LiveUntil: liveUntil,
	}})
}
