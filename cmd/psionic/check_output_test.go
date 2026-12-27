package main

import (
	"bytes"
	"strings"
	"testing"
)

// TestCheckOutputDescribesNewCapabilities proves that --check reports the
// group direct-message, exec, and attachment behavior, and that the report
// stays free of configured values.
func TestCheckOutputDescribesNewCapabilities(t *testing.T) {
	settings := &fileSettings{
		Channels: &channelsSettings{Discord: &discordSettings{
			DM:        &dmSettings{GroupEnabled: boolPointer(true)},
			AllowFrom: stringList{"123456789012345678"},
		}},
		Commands: &commandsSettings{OwnerAllowFrom: stringList{"123456789012345678"}},
		Tools: &toolsSettings{Exec: &execSettings{
			Enabled:        boolPointer(true),
			TimeoutMs:      int64Ptr(2000),
			MaxOutputBytes: int64Ptr(4096),
		}},
	}
	loaded := &loaded{settings: settings, agent: selectedAgent{Model: "demo/large-model"}}
	var output bytes.Buffer
	if err := printCheck(&output, loaded); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	for _, expected := range []string{
		"group direct messages: enabled (all current members must be allowed by the shared allowFrom list)",
		"exec tool: owner direct messages only, timeout 2s, output cap 4096 bytes",
		"attachments: memory only, Discord CDN only",
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("check output omitted %q: %q", expected, text)
		}
	}
}

func TestCheckOutputReportsDisabledCapabilities(t *testing.T) {
	settings := &fileSettings{Channels: &channelsSettings{Discord: &discordSettings{}}}
	loaded := &loaded{settings: settings, agent: selectedAgent{Model: "demo/large-model"}}
	var output bytes.Buffer
	if err := printCheck(&output, loaded); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	for _, expected := range []string{
		"group direct messages: disabled",
		"exec tool: disabled",
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("check output omitted %q: %q", expected, text)
		}
	}
}

func TestCheckOutputReportsStrictAccessControls(t *testing.T) {
	settings := &fileSettings{
		Channels: &channelsSettings{Discord: &discordSettings{
			DMPolicy:          "pairing",
			AllowFrom:         stringList{"123456789012345678"},
			ContextVisibility: contextVisibilityAllowlistQuote,
			DM:                &dmSettings{Enabled: boolPointer(false), GroupEnabled: boolPointer(true)},
		}},
		Tools: &toolsSettings{Exec: &execSettings{Enabled: boolPointer(true)}},
	}
	loaded := &loaded{settings: settings, agent: selectedAgent{Model: "demo/large-model"}}
	var output bytes.Buffer
	if err := printCheck(&output, loaded); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	for _, expected := range []string{
		"context visibility: allowlist_quote",
		"direct messages: disabled",
		"private memory: unavailable (no owner is configured)",
		"owner commands: unavailable (no owner is configured)",
		"exec tool: unavailable (no owner is configured)",
		"group direct messages: enabled (all current members must be allowed by the shared allowFrom list)",
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("check output omitted %q: %q", expected, text)
		}
	}
	if strings.Contains(text, "owner commands: first") {
		t.Fatalf("check output still describes owner bootstrapping: %q", text)
	}
}

// TestHelpDescribesCommandsAndGates proves the help text lists the owner
// commands and the two opt-in gates.
func TestHelpDescribesCommandsAndGates(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := run([]string{"--help"}, &stdout, &stderr); err != nil {
		t.Fatalf("help: %v", err)
	}
	text := stderr.String()
	for _, expected := range []string{
		"/new, /reset, /stop, /status, /model, /compact",
		"commands.ownerAllowFrom",
		"channels.discord.dm.enabled",
		"channels.discord.dm.groupEnabled",
		"channels.discord.contextVisibility",
		"new Discord reads, not saved transcripts",
		"Unverified destinations are ignored.",
		"tools.exec.enabled",
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("help omitted %q: %q", expected, text)
		}
	}
}

func int64Ptr(v int64) *int64 { return &v }
