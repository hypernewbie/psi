package agent

import (
	"context"
	"testing"

	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/tools"
)

// Fast mode follows the live settings: a request carries the tier only for a
// model whose API takes one, and a reply the provider served at the standard
// tier is reported instead of passing as Fast mode.
func TestFastModeFollowsLiveSettingsAndReportsDowngrade(t *testing.T) {
	ws := t.TempDir()
	store, err := session.New(session.OpenOptions{Cwd: ws, SessionDir: t.TempDir(), Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	fake := &provider.Fake{}
	var events []event.Event
	loop := New(store, tools.NewRegistry(ws), fake, func(e event.Event) { events = append(events, e) })
	fake.Responses = []*provider.Response{
		{Text: "downgraded", StopReason: "stop", ServiceTier: "default"},
		{Text: "other model", StopReason: "stop", ServiceTier: "priority"},
		{Text: "served fast", StopReason: "stop", ServiceTier: "priority"},
	}
	gpt := provider.ModelMeta{ID: "gpt-6.3-astra", Provider: "openai", API: "openai-responses", MaxTokens: 1000}
	claude := modelMeta()
	cfg := Config{Model: gpt, Thinking: "off", System: "base", ServiceTier: provider.ServiceTierFast}
	if err := loop.Submit(context.Background(), "one", cfg); err != nil {
		t.Fatal(err)
	}
	// The setting stays on a model that cannot take a tier; the request does not.
	cfg.Model = claude
	if err := loop.Submit(context.Background(), "two", cfg); err != nil {
		t.Fatal(err)
	}
	// A live tier set while no run is active reaches the next request, and a
	// tier that was served raises no report.
	cfg.Model, cfg.ServiceTier = claude, ""
	cfg.LiveSettings = func() LiveSettings {
		return LiveSettings{Provider: fake, Model: gpt, ServiceTier: provider.ServiceTierFast}
	}
	if err := loop.Submit(context.Background(), "three", cfg); err != nil {
		t.Fatal(err)
	}

	requests := fake.Requests()
	if len(requests) != 3 {
		t.Fatalf("requests = %d, want 3", len(requests))
	}
	want := []string{provider.ServiceTierFast, "", provider.ServiceTierFast}
	for i, tier := range want {
		if requests[i].ServiceTier != tier {
			t.Errorf("request %d service tier = %q, want %q", i+1, requests[i].ServiceTier, tier)
		}
	}
	var reports []event.Event
	for _, e := range events {
		if e.Type == event.ServiceTierDowngraded {
			reports = append(reports, e)
		}
	}
	if len(reports) != 1 || reports[0].Text == "" {
		t.Fatalf("downgrade reports = %d, want one with an explanation", len(reports))
	}
}
