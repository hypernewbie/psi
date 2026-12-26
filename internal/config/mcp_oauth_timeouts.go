package config

import (
	"encoding/json"
	"fmt"
	"math"
	"time"
)

// MCPOAuthTimeouts is the user-wide time budget for MCP OAuth operations.
// A zero field in a Go value uses the built-in default, not an unlimited wait.
type MCPOAuthTimeouts struct {
	Consent          time.Duration
	Refresh          time.Duration
	Request          time.Duration
	Dial             time.Duration
	StoreLock        time.Duration
	Cleanup          time.Duration
	CallbackShutdown time.Duration
}

type mcpOAuthTimeoutField struct {
	name     string
	value    *time.Duration
	fallback time.Duration
}

func (p *MCPOAuthTimeouts) fields() []mcpOAuthTimeoutField {
	return []mcpOAuthTimeoutField{
		{"consent", &p.Consent, 5 * time.Minute},
		{"refresh", &p.Refresh, 20 * time.Second},
		{"request", &p.Request, 15 * time.Second},
		{"dial", &p.Dial, 5 * time.Second},
		{"storeLock", &p.StoreLock, 5 * time.Second},
		{"cleanup", &p.Cleanup, 5 * time.Second},
		{"callbackShutdown", &p.CallbackShutdown, time.Second},
	}
}

// WithDefaults fills missing durations, including for managers constructed
// directly by callers that do not load settings.json.
func (p MCPOAuthTimeouts) WithDefaults() MCPOAuthTimeouts {
	for _, field := range p.fields() {
		if *field.value <= 0 {
			*field.value = field.fallback
		}
	}
	return p
}

func applyMCPOAuthTimeouts(data map[string]any, out *Settings, sources map[string]string, src string, user bool) error {
	raw, present := data["timeouts"]
	if !present {
		return nil
	}
	sections, ok := raw.(map[string]any)
	if !ok {
		if !user {
			return nil // A project does not own any timeouts settings.
		}
		return fmt.Errorf("timeouts must be an object")
	}
	const key = "timeouts.mcpOAuth"
	raw, present = sections["mcpOAuth"]
	if !present {
		return nil
	}
	if !user {
		out.Warnings = append(out.Warnings, key+" is user-only and was ignored")
		return nil
	}
	values, ok := raw.(map[string]any)
	if !ok {
		return fmt.Errorf("%s must be an object", key)
	}
	policy := out.MCPOAuthTimeouts
	known := 0
	for _, field := range policy.fields() {
		value, present := values[field.name]
		if !present {
			continue
		}
		known++
		number, ok := value.(json.Number)
		seconds, err := number.Float64()
		nanos := seconds * float64(time.Second)
		if !ok || err != nil || nanos < 1 || nanos >= float64(math.MaxInt64) {
			return fmt.Errorf("%s.%s must be a positive finite number of seconds that fits in a duration", key, field.name)
		}
		*field.value = time.Duration(nanos)
	}
	if known != len(values) {
		return fmt.Errorf("%s contains an unknown field", key)
	}
	out.MCPOAuthTimeouts = policy
	sources[key] = src
	return nil
}
