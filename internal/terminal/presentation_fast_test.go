package terminal

import (
	"strings"
	"testing"
)

// The Fast mode marker follows the thinking level on the model side and is
// absent while the host reports no tier, so an idle session shows no trace of
// a setting that is off or does not apply to the model.
func TestFooterShowsFastModeMarker(t *testing.T) {
	base := PresentationSnapshot{
		Provider: "openai", ProviderCount: 1, Model: "gpt-6.3-astra", Thinking: "high",
		ContextEstimate: "8%/1.0M", ContextPercent: 8, ContextUsageLabel: "8%", ContextWindowLabel: "1.0M",
		NoColor: true,
	}
	withFast := base
	withFast.ServiceTier = "fast"
	rows, _ := formatFooter(withFast, 100, 3, true)
	line := Sanitize(rows[1])
	if !strings.HasSuffix(line, "gpt-6.3-astra • high • fast") {
		t.Fatalf("Fast mode footer = %q", line)
	}
	rows, _ = formatFooter(base, 100, 3, true)
	if line := Sanitize(rows[1]); !strings.HasSuffix(line, "gpt-6.3-astra • high") || strings.Contains(line, "fast") {
		t.Fatalf("footer without Fast mode = %q", line)
	}
}
