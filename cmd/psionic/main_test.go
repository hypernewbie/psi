package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHelpDisclosesExecProviderMayRunDuringCheck(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := run([]string{"--help"}, &stdout, &stderr); err != nil {
		t.Fatalf("help: %v", err)
	}
	if !strings.Contains(stderr.String(), "may execute the configured exec token provider") {
		t.Fatalf("help does not disclose exec behavior: %q", stderr.String())
	}
}

func TestCheckDoesNotWriteOrConnect(t *testing.T) {
	agentDir := t.TempDir()
	writeTestModels(t, agentDir)
	t.Setenv("PSI_CODING_AGENT_DIR", agentDir)
	workspace := writeWorkspace(t, map[string]string{"AGENTS.md": "rules"})
	configPath := writeTestSettings(t, workspace)
	stateDir := t.TempDir()
	var stdout, stderr bytes.Buffer
	err := run([]string{"--config", configPath, "--state-dir", stateDir, "--check"}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("check: %v\n%s", err, stderr.String())
	}
	output := stdout.String()
	if !strings.Contains(output, "model: validated from Psi settings") || strings.Contains(output, "demo/large-model") {
		t.Fatalf("model selection was not reported safely: %q", output)
	}
	if strings.Contains(output, "test-token") {
		t.Fatal("token value was printed")
	}
	if _, err := os.Stat(filepath.Join(agentDir, "sessions")); !os.IsNotExist(err) {
		t.Fatal("check created a session directory")
	}
	if entries, err := os.ReadDir(stateDir); err != nil || len(entries) != 0 {
		t.Fatalf("check changed the state directory: %v, %v", entries, err)
	}
}

func TestAccessWarnings(t *testing.T) {
	const (
		owners              = `["123456789012345678"]`
		openDM              = "channels.discord.dmPolicy configures open direct-message access"
		openGuild           = "channels.discord.groupPolicy configures open guild access"
		wildcardSender      = "channels.discord.allowFrom contains a wildcard sender"
		wildcardGroupDM     = "channels.discord.dm.groupChannels contains a wildcard channel"
		wildcardGuildKey    = "channels.discord.guilds contains a wildcard guild entry"
		wildcardChannelKey  = "channels.discord.guilds[].channels contains a wildcard channel entry"
		wildcardGuildUser   = "channels.discord.guilds[].users contains a wildcard user"
		wildcardGuildRole   = "channels.discord.guilds[].roles contains a wildcard role"
		wildcardChannelUser = "channels.discord.guilds[].channels[].users contains a wildcard user"
		wildcardChannelRole = "channels.discord.guilds[].channels[].roles contains a wildcard role"
	)
	runCheck := func(t *testing.T, discord, ownerAllowFrom string, referenced bool, wantErr string, warnings ...string) string {
		t.Helper()
		configDir, agentDir, workspace, stateDir := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
		writeTestModels(t, agentDir)
		writeConfig := func(name, body string) string {
			t.Helper()
			path := filepath.Join(configDir, name)
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			return path
		}
		channels := `channels:{discord:{token:"synthetic-warning-token",` + discord + `}}`
		main := `{commands:{ownerAllowFrom:` + ownerAllowFrom + `},`
		if referenced {
			writeConfig("referenced.json5", "{"+channels+"}")
			main += `discordConfig:"referenced.json5"}`
		} else {
			main += channels + "}"
		}
		configPath := writeConfig("config.json5", main)
		var stdout, stderr bytes.Buffer
		err := run([]string{"--check", "--config", configPath, "--workspace", workspace,
			"--agent-dir", agentDir, "--state-dir", stateDir}, &stdout, &stderr)
		if wantErr == "" {
			if err != nil {
				t.Errorf("check: %v", err)
			}
		} else if err == nil || err.Error() != wantErr {
			t.Errorf("check error = %v, want %q", err, wantErr)
		}
		var want strings.Builder
		for _, warning := range warnings {
			fmt.Fprintln(&want, "psionic: warning: "+warning)
		}
		if stderr.String() != want.String() {
			t.Errorf("stderr = %q, want %q", stderr.String(), want.String())
		}
		if entries, err := os.ReadDir(stateDir); err != nil || len(entries) != 0 {
			t.Errorf("check changed state: %v, %v", entries, err)
		}
		return stdout.String()
	}
	allSettings := `dmPolicy:"open", groupPolicy:"open", allowFrom:[" * ","*","123456789012345678"],
		dm:{enabled:false,groupChannels:["*","323456789012345678"]}, guilds:{
			"*":{users:["*"],roles:["*"],channels:{"*":{users:["*"],roles:["*"]}}},
			"223456789012345678":{enabled:false,users:["*"],roles:["*"],channels:{
				"*":{enabled:false,users:["*"],roles:["*"]},
				"323456789012345678":null,
			}},
		}`
	allWarnings := []string{openDM, openGuild, wildcardSender, wildcardGroupDM, wildcardGuildKey,
		wildcardChannelKey, wildcardGuildUser, wildcardGuildRole, wildcardChannelUser, wildcardChannelRole}
	t.Run("inline and referenced", func(t *testing.T) {
		inlineOutput := runCheck(t, allSettings, owners, false, "", allWarnings...)
		if output := runCheck(t, allSettings, owners, true, "", allWarnings...); output != inlineOutput {
			t.Errorf("referenced check summary = %q, want inline summary %q", output, inlineOutput)
		}
	})
	for _, tc := range []struct {
		name, discord string
		warnings      []string
	}{
		{"narrow", `guilds:{" * ":{channels:{" * ":{tools:{allow:["*"]}}}},"223456789012345678":null}`, nil},
		{"open DM with wildcard sender", `dmPolicy:"open",allowFrom:[" * "]`, []string{openDM, wildcardSender}},
		{"open guild", `groupPolicy:"open"`, []string{openGuild}},
		{"group DM channels", `dm:{groupChannels:[" * "]}`, []string{wildcardGroupDM}},
		{"guild key", `guilds:{"*":null}`, []string{wildcardGuildKey}},
		{"channel key", `guilds:{"223456789012345678":{channels:{"*":null}}}`, []string{wildcardChannelKey}},
		{"guild users", `guilds:{"223456789012345678":{users:["*"]}}`, []string{wildcardGuildUser}},
		{"guild roles", `guilds:{"223456789012345678":{enabled:false,roles:["*"]}}`, []string{wildcardGuildRole}},
		{"channel users", `guilds:{"223456789012345678":{channels:{"323456789012345678":{users:["*"]}}}}`, []string{wildcardChannelUser}},
		{"channel roles", `guilds:{"223456789012345678":{channels:{"323456789012345678":{roles:["*"]}}}}`, []string{wildcardChannelRole}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runCheck(t, tc.discord, owners, false, "", tc.warnings...)
		})
	}
	t.Run("invalid owners", func(t *testing.T) {
		runCheck(t, `groupPolicy:"open"`, `["*"]`, false, "settings: commands.ownerAllowFrom must name explicit owners")
	})
}

func TestCheckOutputOmitsConfiguredIdentifiers(t *testing.T) {
	settings := &fileSettings{
		Channels: &channelsSettings{Discord: &discordSettings{
			Guilds: map[string]*guildSettings{"synthetic-guild-identifier": nil},
		}},
	}
	loaded := &loaded{
		settings: settings,
		agent: selectedAgent{
			ID: "synthetic-agent-identifier", Model: "demo/private-model-identifier",
			Compaction: "demo/private-compaction-identifier", Fallbacks: []string{"demo/private-fallback"},
			Tools: toolPolicy{Deny: []string{"private-tool-identifier"}},
		},
	}
	var output bytes.Buffer
	if err := printCheck(&output, loaded); err != nil {
		t.Fatal(err)
	}
	for _, privateValue := range []string{
		"synthetic-agent-identifier", "synthetic-guild-identifier", "demo/private-model-identifier",
		"demo/private-compaction-identifier", "demo/private-fallback", "private-tool-identifier",
	} {
		if strings.Contains(output.String(), privateValue) {
			t.Fatalf("check output exposed %q: %q", privateValue, output.String())
		}
	}
	for _, safeSummary := range []string{"agent: selected", "model: validated from Psi settings", "denied tools: 1 configured"} {
		if !strings.Contains(output.String(), safeSummary) {
			t.Fatalf("check output omitted %q: %q", safeSummary, output.String())
		}
	}
}

func TestDiscordTokenFallbackRequiresAbsentExplicitToken(t *testing.T) {
	t.Setenv("DISCORD_BOT_TOKEN", "synthetic-fallback-token")
	settings := &fileSettings{Channels: &channelsSettings{Discord: &discordSettings{}}}
	got, err := botToken(settings, "", "")
	if err != nil || got != "synthetic-fallback-token" {
		t.Fatalf("fallback token = %q, %v", got, err)
	}

	settings.Channels.Discord.Token = &secretRef{env: "SYNTHETIC_MISSING_TOKEN"}
	got, err = botToken(settings, "", "")
	if err == nil || got != "" {
		t.Fatalf("explicit missing reference fell back: token=%q err=%v", got, err)
	}
	if strings.Contains(err.Error(), "SYNTHETIC_MISSING_TOKEN") || strings.Contains(err.Error(), "synthetic-fallback-token") {
		t.Fatalf("token diagnostic exposed a value: %v", err)
	}
}

func TestPrepareUsesPsiModelInsteadOfExternalModelSettings(t *testing.T) {
	agentDir := t.TempDir()
	writeTestModels(t, agentDir)
	workspace := t.TempDir()
	path := filepath.Join(t.TempDir(), "settings.json5")
	body := fmt.Sprintf(`{
		agents: { defaults: { workspace: %q, model: { primary: "other/missing" }, compaction: { model: "other/missing" } } },
		models: { providers: { demo: { auth: "unsupported", apiKey: { source: "exec", id: "ignored" } } } },
		channels: { discord: { token: "test-token" } }
	}`, workspace)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := prepare(options{configPath: path, agentDir: agentDir, stateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if loaded.agent.Model != "demo/large-model" || loaded.agent.Compaction != "" {
		t.Fatalf("unexpected model selection: %+v", loaded.agent)
	}
}

func TestCheckStateDirRejectsOverlaps(t *testing.T) {
	agentDir := t.TempDir()
	t.Setenv("PSI_CODING_AGENT_DIR", agentDir)
	workspace := t.TempDir()
	sessions := filepath.Join(agentDir, "sessions")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := checkStateDir(filepath.Join(sessions, "psionic"), workspace, agentDir, agentDir); err == nil {
		t.Fatal("state inside the Psi session root was accepted")
	}
	if err := checkStateDir(filepath.Join(workspace, "state"), workspace, agentDir, agentDir); err == nil {
		t.Fatal("state inside the workspace was accepted")
	}
	if err := checkStateDir(t.TempDir(), workspace, agentDir, agentDir); err != nil {
		t.Fatalf("separate state: %v", err)
	}
}

func TestPrepareUsesOnlyThePsionicSessionDirectory(t *testing.T) {
	agentDir := t.TempDir()
	writeTestModels(t, agentDir)
	t.Setenv("PSI_CODING_AGENT_DIR", agentDir)
	psiSessions := filepath.Join(agentDir, "sessions")
	if err := os.MkdirAll(psiSessions, 0o700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(psiSessions, "sentinel.jsonl")
	if err := os.WriteFile(sentinel, []byte("sentinel\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	workspace := writeWorkspace(t, map[string]string{"AGENTS.md": "rules"})
	settings, err := decodeSettings([]byte(`{
  agents: { defaults: { model: "demo/large-model" } },
  channels: { discord: { token: "test-token" } },
}`), func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	models, err := loadTestModels(t, agentDir)
	if err != nil {
		t.Fatal(err)
	}
	state, err := openState(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer state.close()
	rt := newRuntime(settings, selectedAgent{Workspace: workspace, Model: "demo/large-model"}, models, agentDir, filepath.Join(agentDir, "auth.json"), state, configDefaults(), nil, log.New(io.Discard, "", 0))
	chat := &conversation{key: "dm:1", rt: rt}
	chat.ctx, chat.cancel = context.WithCancel(context.Background())
	defer chat.close()
	defer chat.cancel()
	if err := chat.prepare(inboundMessage{IsDM: true, ChannelID: "123456789012345678", AuthorID: "223456789012345678"}); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	store := chat.store
	if store == nil {
		t.Fatal("no store")
	}
	if store.Header().ID == "" {
		t.Fatal("missing session ID")
	}
	entries, err := os.ReadDir(psiSessions)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "sentinel.jsonl" {
		t.Fatalf("Psi session directory changed: %v", entries)
	}
	data, err := os.ReadFile(sentinel)
	if err != nil || string(data) != "sentinel\n" {
		t.Fatalf("sentinel changed: %q, %v", data, err)
	}
	chat.retireLocked()
}

func TestCheckRejectsExplicitReplyModeWithoutMessageTool(t *testing.T) {
	agentDir := t.TempDir()
	writeTestModels(t, agentDir)
	t.Setenv("PSI_CODING_AGENT_DIR", agentDir)
	workspace := writeWorkspace(t, map[string]string{"AGENTS.md": "rules"})
	path := filepath.Join(t.TempDir(), "settings.json5")
	body := `{
  agents: { defaults: { workspace: ` + fmt.Sprintf("%q", workspace) + `, model: "demo/large-model", tools: { deny: ["message"] } } },
  channels: { discord: { token: "test-token" } },
  messages: { visibleReplies: "message_tool" },
}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := run([]string{"--config", path, "--state-dir", t.TempDir(), "--check"}, &stdout, &stderr); err == nil {
		t.Fatal("check accepted a reply mode without its required tool")
	}
}

func TestCheckRejectsProfileWithoutMessageToolForExplicitReplies(t *testing.T) {
	agentDir := t.TempDir()
	writeTestModels(t, agentDir)
	t.Setenv("PSI_CODING_AGENT_DIR", agentDir)
	workspace := writeWorkspace(t, map[string]string{"AGENTS.md": "rules"})
	for profile, wantError := range map[string]bool{"coding": true, "messaging": false} {
		path := filepath.Join(t.TempDir(), "settings.json5")
		body := `{
  agents: { defaults: { workspace: ` + fmt.Sprintf("%q", workspace) + `, model: "demo/large-model", tools: { profile: ` + fmt.Sprintf("%q", profile) + ` } } },
  channels: { discord: { token: "test-token" } },
  messages: { visibleReplies: "message_tool" },
}`
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		err := run([]string{"--config", path, "--state-dir", t.TempDir(), "--check"}, &stdout, &stderr)
		if (err != nil) != wantError {
			t.Fatalf("profile %s: err = %v, wantError %v", profile, err, wantError)
		}
	}
}

func TestCheckStateDirRejectsSymlinkedStateDirectory(t *testing.T) {
	target := t.TempDir()
	alias := filepath.Join(t.TempDir(), "state")
	if err := os.Symlink(target, alias); err != nil {
		t.Skip("symlinks unavailable")
	}
	if err := checkStateDir(alias, t.TempDir(), "", ""); err == nil {
		t.Fatal("symlinked state directory was accepted")
	}
}

func TestCheckStateDirRejectsUnmarkedContents(t *testing.T) {
	workspace := t.TempDir()
	for name, setup := range map[string]func(string) error{
		"empty": func(dir string) error { return nil },
		"marked": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, stateMarker), []byte(stateMarkerContents), 0o600)
		},
		"unmarked": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "other"), []byte("x"), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := setup(dir); err != nil {
				t.Fatal(err)
			}
			err := checkStateDir(dir, workspace, "", "")
			if name == "unmarked" && err == nil {
				t.Fatal("unmarked state directory was accepted")
			}
			if name != "unmarked" && err != nil {
				t.Fatalf("state directory rejected: %v", err)
			}
		})
	}
}

func TestCheckStateDirRejectsSymlinkAlias(t *testing.T) {
	agentDir := t.TempDir()
	t.Setenv("PSI_CODING_AGENT_DIR", agentDir)
	workspace := t.TempDir()
	sessions := filepath.Join(agentDir, "sessions")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(sessions, alias); err != nil {
		t.Skip("symlinks unavailable")
	}
	if err := checkStateDir(filepath.Join(alias, "psionic"), workspace, agentDir, agentDir); err == nil {
		t.Fatal("symlinked state inside the Psi session root was accepted")
	}
}

func TestCheckRejectsAChannelThatDisablesExplicitReplies(t *testing.T) {
	agentDir := t.TempDir()
	writeTestModels(t, agentDir)
	t.Setenv("PSI_CODING_AGENT_DIR", agentDir)
	workspace := writeWorkspace(t, map[string]string{"AGENTS.md": "rules"})
	path := filepath.Join(t.TempDir(), "settings.json5")
	body := `{
  agents: { defaults: { workspace: ` + fmt.Sprintf("%q", workspace) + `, model: "demo/large-model" } },
  channels: { discord: { token: "test-token", groupPolicy: "open", guilds: { "323456789012345678": { channels: { "423456789012345678": { tools: { deny: ["message"] } } } } } } },
  messages: { groupChat: { visibleReplies: "message_tool" } },
}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := run([]string{"--config", path, "--state-dir", t.TempDir(), "--check"}, &stdout, &stderr); err == nil {
		t.Fatal("check accepted a channel without the message tool")
	}
}
