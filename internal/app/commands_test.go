package app

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	goruntime "runtime"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/terminal"
	"github.com/hypernewbie/psi/internal/testutil/leakcheck"
)

func TestCommandMetadataDescribesAuthenticationCommands(t *testing.T) {
	commands := make(map[string]terminal.CommandSpec)
	for _, command := range terminal.CommandMetadata() {
		commands[command.Name] = command
	}
	if got := commands["login"]; got.ArgumentHint != "[provider]" || !strings.Contains(got.Description, "authentication") {
		t.Fatalf("login metadata=%+v", got)
	}
	if got := commands["logout"]; got.ArgumentHint != "" || !strings.Contains(got.Description, "stored API key") {
		t.Fatalf("logout metadata=%+v", got)
	}
}

func TestContextOverviewDuringBlockedRequest(t *testing.T) {
	r := testRuntime(t)
	r.state, r.authErr = StateIdle, nil
	prov := &blockingBumpProvider{entered: make(chan struct{}), release: make(chan struct{})}
	settlement := &settleNotifyProvider{Provider: prov, notified: make(chan struct{}, 1)}
	r.prov = settlement
	_, out, send, finish := startBumpREPL(t, r)
	defer prov.freeRun()
	send("hello\r")
	waitShellSignal(t, prov.entered, "provider request")
	leaf := r.store.LeafID()
	send("/context\r")
	waitBumpOutput(t, out, "Composition total")
	// Ctrl+C must close the panel, not cancel the outstanding request.
	send("\x03/hotkeys\r")
	waitBumpOutput(t, out, "Keys (fixed")
	if r.store.LeafID() != leaf {
		t.Fatal("opening and closing /context changed the active session")
	}
	prov.freeRun()
	waitBumpSettlement(t, settlement.notified)
	waitBumpOutput(t, out, "ANSWER")
	send("/quit\r")
	finish()
	if prov.CallCount() != 1 || userMessages(r.store) != 1 {
		t.Fatal("/context submitted another request or user message")
	}
}

// The command table mirrors Pi's BUILTIN_SLASH_COMMANDS. Unknown commands
// remain ordinary prompt text.
func TestCommandTable(t *testing.T) {
	cmds := []string{"settings", "model", "thinking", "name", "session", "usage", "context", "hotkeys", "clone", "trust", "login", "logout", "new", "compact", "resume", "reload", "mcp", "quit", "ac", "autocompact", "loop", "loop-stop"}
	for _, c := range cmds {
		if _, ok := terminal.ParseCommand("/" + c); !ok {
			t.Errorf("parser rejects /%s", c)
		}
	}
	if _, ok := terminal.ParseCommand("/context all"); ok {
		t.Error("/context all must remain ordinary prompt text")
	}
	// /usage keeps the provider argument for the async report handler.
	if cmd, ok := terminal.ParseCommand("/usage zai"); !ok || cmd.Name != "usage" || cmd.Arg != "zai" {
		t.Errorf("/usage zai parse = %+v/%t", cmd, ok)
	}
	if cmd, ok := terminal.ParseCommand("/usage"); !ok || cmd.Name != "usage" || cmd.Arg != "" {
		t.Errorf("/usage parse = %+v/%t", cmd, ok)
	}
	// Pi has no /help, /version, or /history command.
	// Pi commands psi does not implement stay absent; psi keeps its minimal
	// command set.
	for _, c := range []string{"help", "version", "history", "export", "tree", "fork"} {
		if _, ok := terminal.ParseCommand("/" + c); ok {
			t.Errorf("/%s is not part of psi's command set", c)
		}
	}
	if !strings.Contains(terminal.HotkeysText(), "\n") || strings.Contains(terminal.HotkeysText(), `\n`) {
		t.Errorf("/hotkeys must render separate lines: %q", terminal.HotkeysText())
	}
	if !strings.Contains(terminal.HotkeysText(), "!command") || !strings.Contains(terminal.HotkeysText(), "!!command") {
		t.Errorf("/hotkeys must document interactive shell commands: %q", terminal.HotkeysText())
	}
	if help := helpText("test"); !strings.Contains(help, "!command") || !strings.Contains(help, "!!command") {
		t.Errorf("CLI help must document interactive shell commands: %q", help)
	}
	// Skill + unknown.
	if cmd, ok := terminal.ParseCommand("/skill:review fix"); !ok || cmd.Name != "skill:review" {
		t.Errorf("skill parse: %v %v", cmd, ok)
	}
	if cmd, ok := terminal.ParseCommand("/nope"); ok || cmd != nil {
		t.Errorf("unknown must be ordinary text, got %v %v", cmd, ok)
	}
	if _, ok := terminal.ParseCommand("/logout x"); ok {
		t.Error("/logout with an argument must be ordinary text")
	}
	if _, ok := terminal.ParseCommand("/trust yes"); ok {
		t.Error("/trust with an argument must be ordinary text")
	}
	// Plain text is not a command.
	if _, ok := terminal.ParseCommand("hello"); ok {
		t.Error("text parsed as command")
	}
	if _, ok := terminal.ParseCommand(""); ok {
		t.Error("empty parsed as command")
	}
}

func TestRuntimeCommandsDirectly(t *testing.T) {
	t.Cleanup(func() {
		leakcheck.Verify(t)
	})
	r := testRuntime(t)
	var out bytes.Buffer

	// /hotkeys
	quit, err := r.command(&terminal.Command{Name: "hotkeys"}, &out)
	if err != nil || quit || !strings.Contains(out.String(), "Keys") {
		t.Errorf("/hotkeys failed: quit=%v, err=%v, out=%q", quit, err, out.String())
	}
	out.Reset()

	// /hotkeys takes no argument; "/hotkeys x" is ordinary text, like Pi.
	if _, ok := terminal.ParseCommand("/hotkeys x"); ok {
		t.Errorf("/hotkeys with arg must be ordinary text")
	}
	out.Reset()

	// /session
	quit, err = r.command(&terminal.Command{Name: "session"}, &out)
	if err != nil || quit || !strings.Contains(out.String(), "session ") {
		t.Errorf("/session failed: quit=%v, err=%v, out=%q", quit, err, out.String())
	}
	out.Reset()

	// /name without arg (none set yet)
	quit, err = r.command(&terminal.Command{Name: "name"}, &out)
	if err != nil || quit {
		t.Errorf("/name empty failed: quit=%v, err=%v", quit, err)
	}
	out.Reset()

	// /name with arg
	quit, err = r.command(&terminal.Command{Name: "name", Arg: "my-test-session"}, &out)
	if err != nil || quit || !strings.Contains(out.String(), "Session name set: my-test-session") {
		t.Errorf("/name with arg failed: quit=%v, err=%v, out=%q", quit, err, out.String())
	}
	out.Reset()

	// /name again should print current name
	quit, err = r.command(&terminal.Command{Name: "name"}, &out)
	if err != nil || quit || !strings.Contains(out.String(), "Session name: my-test-session") {
		t.Errorf("/name query failed: quit=%v, err=%v, out=%q", quit, err, out.String())
	}
	out.Reset()

	// /name with newlines gets normalized
	quit, err = r.command(&terminal.Command{Name: "name", Arg: "multi\nline\nname"}, &out)
	if err != nil || quit || !strings.Contains(out.String(), "Session name set: multi line name") {
		t.Errorf("/name newline normalization failed: quit=%v, err=%v, out=%q", quit, err, out.String())
	}
	out.Reset()

	// /new prints Pi's message and swaps the session.
	oldID := r.store.Header().ID
	quit, err = r.command(&terminal.Command{Name: "new"}, &out)
	if err != nil || quit || !strings.Contains(out.String(), "✓ New session started") {
		t.Errorf("/new failed: quit=%v, err=%v, out=%q", quit, err, out.String())
	}
	newID := r.store.Header().ID
	if oldID == newID {
		t.Errorf("/new did not update session ID")
	}
	out.Reset()

	// /clone: invalid arg
	_, err = r.command(&terminal.Command{Name: "clone", Arg: "bad-arg"}, &out)
	if err == nil || !strings.Contains(err.Error(), "use /clone") {
		t.Errorf("/clone with arg should fail: %v", err)
	}
	out.Reset()

	// /clone: empty session produces "Nothing to clone yet" without accessing disk
	sessionDir := filepath.Dir(r.store.File())
	if err := os.Chmod(sessionDir, 0000); err == nil {
		quit, err = r.command(&terminal.Command{Name: "clone"}, &out)
		_ = os.Chmod(sessionDir, 0700)
		if err != nil || quit || !strings.Contains(out.String(), "Nothing to clone yet") {
			t.Errorf("/clone on empty session failed without disk access: quit=%v, err=%v, out=%q", quit, err, out.String())
		}
	} else {
		quit, err = r.command(&terminal.Command{Name: "clone"}, &out)
		if err != nil || quit || !strings.Contains(out.String(), "Nothing to clone yet") {
			t.Errorf("/clone on empty session failed: quit=%v, err=%v, out=%q", quit, err, out.String())
		}
	}
	out.Reset()

	// Append a message to make session non-empty
	if _, err := r.store.AppendMessage(session.AgentMessage{
		Role: "user",
		User: &session.UserMessage{Role: "user", Content: "clonable content 1"},
	}); err != nil {
		t.Fatal(err)
	}

	// /clone: file stat error
	// POSIX-only: chmod 0000 does not make stat fail on Windows.
	if goruntime.GOOS != "windows" {
		if err := os.Chmod(sessionDir, 0000); err == nil {
			out.Reset()
			_, statErr := r.command(&terminal.Command{Name: "clone"}, &out)
			_ = os.Chmod(sessionDir, 0700)
			if statErr == nil {
				t.Errorf("/clone on inaccessible directory should return stat error")
			}
		}
	}
	out.Reset()

	// /clone: non-empty session succeeds
	preCloneID := r.store.Header().ID
	quit, err = r.command(&terminal.Command{Name: "clone"}, &out)
	if err != nil || quit {
		t.Fatalf("/clone failed on non-empty session: %v", err)
	}
	postCloneID := r.store.Header().ID
	if preCloneID == postCloneID {
		t.Errorf("/clone did not create a fresh session ID: %s vs %s", preCloneID, postCloneID)
	}
	if len(r.store.Entries()) == 0 {
		t.Errorf("/clone created session with 0 entries")
	}
	out.Reset()

	// Populate a multi-turn session for subsequent state checks.
	if _, err := r.store.AppendMessage(session.AgentMessage{
		Role:      "assistant",
		Assistant: &session.AssistantMessage{Role: "assistant", Content: []session.ContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: "assistant reply 1"}}}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.AppendMessage(session.AgentMessage{
		Role: "user",
		User: &session.UserMessage{Role: "user", Content: "clonable content 2"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.AppendMessage(session.AgentMessage{
		Role:      "assistant",
		Assistant: &session.AssistantMessage{Role: "assistant", Content: []session.ContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: "assistant reply 2"}}}},
	}); err != nil {
		t.Fatal(err)
	}

	// Add openai-codex provider to models file for provider switching test
	if r.models.Providers == nil {
		r.models.Providers = make(map[string]config.ProviderMeta)
	}
	r.models.Providers["openai-codex"] = config.ProviderMeta{
		Models: []config.ModelMeta{{ID: "gpt-5.6-luna", API: "openai-codex-responses", Reasoning: true, MaxTokens: 16384}},
	}

	// /model: empty argument shows current model
	quit, err = r.command(&terminal.Command{Name: "model"}, &out)
	if err != nil || quit || !strings.Contains(out.String(), "current ") {
		t.Errorf("/model empty failed: quit=%v, err=%v, out=%q", quit, err, out.String())
	}
	out.Reset()

	// /model: valid provider/model
	quit, err = r.command(&terminal.Command{Name: "model", Arg: "anthropic/m"}, &out)
	if err != nil || quit {
		t.Errorf("/model anthropic/m failed: quit=%v, err=%v", quit, err)
	}
	if r.ov.Provider != "anthropic" || r.ov.Model != "m" {
		t.Errorf("/model mismatch: provider=%q model=%q", r.ov.Provider, r.ov.Model)
	}

	// Set thinking level to low to verify /model leaves thinking level unchanged
	quit, err = r.command(&terminal.Command{Name: "thinking", Arg: "low"}, &out)
	if err != nil || quit {
		t.Fatalf("/thinking low failed: %v", err)
	}
	if r.ov.Thinking != "low" {
		t.Fatalf("expected thinking low, got %q", r.ov.Thinking)
	}
	entriesBeforeModel := len(r.store.Entries())

	// /model: exact model match switching provider to openai-codex leaves thinking level unchanged
	quit, err = r.command(&terminal.Command{Name: "model", Arg: "openai-codex/gpt-5.6-luna"}, &out)
	if err != nil || quit {
		t.Errorf("/model openai-codex/gpt-5.6-luna failed: quit=%v, err=%v", quit, err)
	}
	if r.ov.Provider != "openai-codex" || r.ov.Model != "gpt-5.6-luna" {
		t.Errorf("provider switch mismatch: provider=%q model=%q", r.ov.Provider, r.ov.Model)
	}
	if r.ov.Thinking != "low" {
		t.Errorf("/model exact match must leave thinking level unchanged: got %q, want %q", r.ov.Thinking, "low")
	}
	if len(r.store.Entries()) != entriesBeforeModel+1 {
		t.Errorf("/model appended unexpected number of entries: got %d, want %d", len(r.store.Entries()), entriesBeforeModel+1)
	}
	if lastEntry := r.store.Entries()[len(r.store.Entries())-1]; lastEntry.Kind != "model_change" {
		t.Errorf("/model should only append model_change, got %q", lastEntry.Kind)
	}

	// /model: model reference with suffix like claude-3-7-sonnet:high is not stripped
	_, err = r.command(&terminal.Command{Name: "model", Arg: "anthropic/claude-3-7-sonnet:high"}, &out)
	if err == nil || !strings.Contains(err.Error(), "claude-3-7-sonnet:high") {
		t.Errorf("/model with thinking suffix should not be stripped: got err %v", err)
	}
	if r.ov.Provider != "openai-codex" || r.ov.Model != "gpt-5.6-luna" || r.ov.Thinking != "low" {
		t.Errorf("failed model reference lookup mutated state: provider=%q model=%q thinking=%q", r.ov.Provider, r.ov.Model, r.ov.Thinking)
	}

	// /model: bare model reference with suffix like claude-3-7-sonnet:high is not stripped
	_, err = r.command(&terminal.Command{Name: "model", Arg: "claude-3-7-sonnet:high"}, &out)
	if err == nil || !strings.Contains(err.Error(), "claude-3-7-sonnet:high") {
		t.Errorf("/model bare model with thinking suffix should not be stripped: got err %v", err)
	}

	// /model: unknown provider error
	_, err = r.command(&terminal.Command{Name: "model", Arg: "nonexistent-provider/foo"}, &out)
	if err == nil || !strings.Contains(err.Error(), "unsupported provider") {
		t.Errorf("/model unknown provider should fail: %v", err)
	}

	// /model: invalid formats (3 parts)
	_, err = r.command(&terminal.Command{Name: "model", Arg: "part1 part2 part3"}, &out)
	if err == nil || !strings.Contains(err.Error(), "use /model") {
		t.Errorf("/model with 3 parts should fail: %v", err)
	}

	// /model: empty model after slash
	_, err = r.command(&terminal.Command{Name: "model", Arg: "anthropic/"}, &out)
	if err == nil || !strings.Contains(err.Error(), "use /model") {
		t.Errorf("/model with trailing slash should fail: %v", err)
	}

	// Switch back to anthropic/m with high MaxTokens for thinking level tests
	r.models.Providers["anthropic"] = config.ProviderMeta{
		Models: []config.ModelMeta{{ID: "m", Reasoning: true, MaxTokens: 64000}},
	}
	if _, err := r.command(&terminal.Command{Name: "model", Arg: "anthropic/m"}, &out); err != nil {
		t.Fatal(err)
	}

	// /thinking: empty arg shows description
	quit, err = r.command(&terminal.Command{Name: "thinking"}, &out)
	if err != nil || quit || !strings.Contains(out.String(), "thinking ") {
		t.Errorf("/thinking empty failed: quit=%v, err=%v, out=%q", quit, err, out.String())
	}
	out.Reset()

	// /thinking: all valid levels
	for _, lvl := range []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"} {
		quit, err = r.command(&terminal.Command{Name: "thinking", Arg: lvl}, &out)
		if err != nil || quit {
			t.Errorf("/thinking %q failed: quit=%v, err=%v", lvl, quit, err)
		}
		if r.ov.Thinking != lvl {
			t.Errorf("/thinking level mismatch: got %q, want %q", r.ov.Thinking, lvl)
		}
	}

	// /thinking: invalid level error carries Pi's message.
	_, err = r.command(&terminal.Command{Name: "thinking", Arg: "invalid-level"}, &out)
	if err == nil || !strings.Contains(err.Error(), `Unknown thinking level "invalid-level"`) {
		t.Errorf("/thinking invalid-level should fail: %v", err)
	}

	// /thinking: no-op when same as current level
	entriesBefore := len(r.store.Entries())
	quit, err = r.command(&terminal.Command{Name: "thinking", Arg: r.ov.Thinking}, &out)
	if err != nil || quit {
		t.Errorf("/thinking no-op failed: quit=%v, err=%v", quit, err)
	}
	if len(r.store.Entries()) != entriesBefore {
		t.Errorf("/thinking no-op added entries to store: before=%d, after=%d", entriesBefore, len(r.store.Entries()))
	}

	// /reload: arg error
	_, err = r.command(&terminal.Command{Name: "reload", Arg: "unexpected"}, &out)
	if err == nil || !strings.Contains(err.Error(), "use /reload") {
		t.Errorf("/reload with arg should fail: %v", err)
	}

	// /reload: valid settings reload
	settingsPath := filepath.Join(r.agentDir, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"theme":"dark"}`), 0600); err != nil {
		t.Fatal(err)
	}
	quit, err = r.command(&terminal.Command{Name: "reload"}, &out)
	if err != nil || quit || !strings.Contains(out.String(), "Reloaded themes, display settings") {
		t.Errorf("/reload valid settings failed: quit=%v, err=%v, out=%q", quit, err, out.String())
	}
	out.Reset()

	// /reload: error propagation on corrupted settings
	if err := os.WriteFile(settingsPath, []byte(`{not valid json`), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = r.command(&terminal.Command{Name: "reload"}, &out)
	if err == nil {
		t.Errorf("/reload with corrupt settings should return error")
	}

	// /quit
	quit, err = r.command(&terminal.Command{Name: "quit"}, &out)
	if err != nil || !quit {
		t.Errorf("/quit failed: quit=%v, err=%v", quit, err)
	}

	// Unknown command
	_, err = r.command(&terminal.Command{Name: "nonexistent-cmd"}, &out)
	if err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Errorf("unknown command should fail: %v", err)
	}
}

func TestCLIArgumentBoundaries(t *testing.T) {
	t.Run("lone dash is unknown", func(t *testing.T) {
		if _, _, err := Parse([]string{"-"}); err == nil {
			t.Fatal("Parse(-) succeeded")
		}
	})
	t.Run("print mode is rejected without echoing values", func(t *testing.T) {
		const want = "Pi print mode is not supported; psi requires an interactive terminal"
		for _, args := range [][]string{
			{"-p"},
			{"--print"},
			{"--print=fixture-private-value"},
			{"-p=fixture-private-value"},
		} {
			_, _, err := Parse(args)
			if err == nil || err.Error() != want {
				t.Errorf("Parse(%v) err = %v, want %q", args, err, want)
			}
		}
	})
	for _, args := range [][]string{
		{"--docs", "@fixture.txt"},
		{"--list-models", "@fixture.txt"},
		{"--", "@fixture.txt"},
	} {
		if _, _, err := Parse(args); err == nil || !strings.Contains(err.Error(), "Pi @file arguments are not supported") {
			t.Errorf("Parse(%v) err = %v, want @file rejection", args, err)
		}
	}
	t.Run("literal docs topic true", func(t *testing.T) {
		o, _, err := Parse([]string{"--docs=true"})
		if err != nil || !o.Docs || o.DocsTopic != "true" {
			t.Fatalf("Parse(--docs=true) docs=%v topic=%q err=%v", o.Docs, o.DocsTopic, err)
		}
	})
	t.Run("single-dash optional boundaries", func(t *testing.T) {
		for _, args := range [][]string{
			{"-docs"},
			{"-docs", "cli"},
			{"-list-models"},
			{"-list-models", "sonnet"},
		} {
			if _, _, err := Parse(args); err == nil {
				t.Errorf("Parse(%v) succeeded, want bare single-dash optional rejected", args)
			}
		}
		o, _, err := Parse([]string{"-docs=cli"})
		if err != nil || !o.Docs || o.DocsTopic != "cli" {
			t.Fatalf("Parse(-docs=cli) docs=%v topic=%q err=%v", o.Docs, o.DocsTopic, err)
		}
		o, _, err = Parse([]string{"-docs="})
		if err != nil || !o.Docs || o.DocsTopic != "" {
			t.Fatalf("Parse(-docs=) docs=%v topic=%q err=%v", o.Docs, o.DocsTopic, err)
		}
		o, _, err = Parse([]string{"-list-models=sonnet"})
		if err != nil || !o.ListModels || o.ListModelsFilter != "sonnet" {
			t.Fatalf("Parse(-list-models=sonnet) list=%v filter=%q err=%v", o.ListModels, o.ListModelsFilter, err)
		}
	})
}

func TestCLIValueBoundary(t *testing.T) {
	for _, next := range []string{"--no-mcp", "-na", "--docs=cli", "--"} {
		args := []string{"--name", next}
		_, _, err := Parse(args)
		if err == nil || !strings.Contains(err.Error(), "name") || !strings.Contains(err.Error(), "needs a value") {
			t.Errorf("Parse(%v) err = %v, want missing-value error naming name", args, err)
		}
	}
	o, _, err := Parse([]string{"--name", "-demo"})
	if err != nil || o.Name != "-demo" {
		t.Fatalf("Parse(--name -demo) name=%q err=%v", o.Name, err)
	}
	o, _, err = Parse([]string{"--name=--version", "--no-mcp", "--no-mcp=false", "--", "--no-approve"})
	if err != nil {
		t.Fatal(err)
	}
	if o.Name != "--version" || o.NoMCP || o.AllowProj || o.DenyProj || !reflect.DeepEqual(o.Messages, []string{"--no-approve"}) {
		t.Fatalf("explicit boundary options = %+v", o)
	}
}

func TestCLINormalizeModelOption(t *testing.T) {
	tests := []struct {
		name         string
		in           Options
		wantProvider string
		wantModel    string
		wantThinking string
		wantErr      bool
	}{
		{
			name:         "empty options",
			in:           Options{},
			wantProvider: "",
			wantModel:    "",
			wantThinking: "",
		},
		{
			name:         "provider only case normalization",
			in:           Options{Provider: "ANTHROPIC"},
			wantProvider: "anthropic",
			wantModel:    "",
		},
		{
			name:         "model alone without suffix",
			in:           Options{Model: "claude-3-5-sonnet"},
			wantProvider: "",
			wantModel:    "claude-3-5-sonnet",
			wantThinking: "",
		},
		{
			name:         "model with thinking level suffix",
			in:           Options{Model: "claude-3-5-sonnet:high"},
			wantProvider: "",
			wantModel:    "claude-3-5-sonnet",
			wantThinking: "high",
		},
		{
			name:         "model with provider prefix",
			in:           Options{Model: "anthropic/claude-3-5-sonnet"},
			wantProvider: "anthropic",
			wantModel:    "claude-3-5-sonnet",
		},
		{
			name:         "model with provider prefix and thinking suffix",
			in:           Options{Model: "anthropic/claude-3-5-sonnet:low"},
			wantProvider: "anthropic",
			wantModel:    "claude-3-5-sonnet",
			wantThinking: "low",
		},
		{
			name:         "matching provider option and model prefix",
			in:           Options{Provider: "anthropic", Model: "anthropic/claude-3-5-sonnet"},
			wantProvider: "anthropic",
			wantModel:    "claude-3-5-sonnet",
		},
		{
			name:    "conflicting provider option and model prefix",
			in:      Options{Provider: "openai", Model: "anthropic/claude-3-5-sonnet"},
			wantErr: true,
		},
		{
			name:    "empty model string after trim",
			in:      Options{Model: "   "},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			opts := tc.in
			err := normalizeModelOption(&opts)
			if (err != nil) != tc.wantErr {
				t.Fatalf("normalizeModelOption(%+v) err = %v, wantErr = %v", tc.in, err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			if opts.Provider != tc.wantProvider {
				t.Errorf("Provider = %q, want %q", opts.Provider, tc.wantProvider)
			}
			if opts.Model != tc.wantModel {
				t.Errorf("Model = %q, want %q", opts.Model, tc.wantModel)
			}
			if opts.Thinking != tc.wantThinking {
				t.Errorf("Thinking = %q, want %q", opts.Thinking, tc.wantThinking)
			}
		})
	}
}

func TestCLIParsingFlags(t *testing.T) {
	t.Run("list-models flag variations", func(t *testing.T) {
		opts, _, err := Parse([]string{"--list-models"})
		if err != nil || !opts.ListModels || opts.ListModelsFilter != "" {
			t.Fatalf("--list-models bare failed: %+v err=%v", opts, err)
		}

		opts, _, err = Parse([]string{"--list-models", "sonnet"})
		if err != nil || !opts.ListModels || opts.ListModelsFilter != "sonnet" {
			t.Fatalf("--list-models with value failed: %+v err=%v", opts, err)
		}

		opts, _, err = Parse([]string{"--list-models=haiku"})
		if err != nil || !opts.ListModels || opts.ListModelsFilter != "haiku" {
			t.Fatalf("--list-models with equals failed: %+v err=%v", opts, err)
		}
	})

	t.Run("append-system-prompt repeatable", func(t *testing.T) {
		opts, _, err := Parse([]string{
			"--append-system-prompt", "rule 1",
			"--append-system-prompt", "rule 2",
			"--append-system-prompt", "rule 3",
		})
		if err != nil {
			t.Fatalf("Parse error: %v", err)
		}
		want := []string{"rule 1", "rule 2", "rule 3"}
		if !reflect.DeepEqual(opts.AppendSystemPrompts, want) {
			t.Errorf("AppendSystemPrompts = %v, want %v", opts.AppendSystemPrompts, want)
		}
	})

	t.Run("offline flag", func(t *testing.T) {
		opts, _, err := Parse([]string{"--offline"})
		if err != nil || !opts.Offline {
			t.Fatalf("--offline failed: %+v err=%v", opts, err)
		}
	})

	t.Run("allow-project aliases", func(t *testing.T) {
		for _, flag := range []string{"--allow-project", "--approve", "-a"} {
			opts, _, err := Parse([]string{flag})
			if err != nil || !opts.AllowProj {
				t.Fatalf("%s failed: %+v err=%v", flag, opts, err)
			}
		}
	})

	t.Run("deny-project aliases", func(t *testing.T) {
		for _, flag := range []string{"--deny-project", "--no-approve", "-na"} {
			opts, _, err := Parse([]string{flag})
			if err != nil || !opts.DenyProj {
				t.Fatalf("%s failed: %+v err=%v", flag, opts, err)
			}
		}
	})

	t.Run("allow and deny conflict", func(t *testing.T) {
		conflicts := [][]string{
			{"--allow-project", "--deny-project"},
			{"--approve", "--no-approve"},
			{"-a", "-na"},
			{"--allow-project", "-na"},
		}
		for _, args := range conflicts {
			_, _, err := Parse(args)
			if err == nil || !strings.Contains(err.Error(), "conflict") {
				t.Errorf("Parse(%v) should return conflict error, got %v", args, err)
			}
		}
	})

	t.Run("unsupported @file message produces error", func(t *testing.T) {
		_, _, err := Parse([]string{"@my-file.txt"})
		if err == nil || !strings.Contains(err.Error(), "Pi @file arguments are not supported") {
			t.Errorf("Parse(@file) expected error, got %v", err)
		}
	})
}

func TestCloneCommandPreconditions(t *testing.T) {
	t.Cleanup(func() {
		leakcheck.Verify(t)
	})
	r := testRuntime(t)
	var out bytes.Buffer

	// Empty session produces "Nothing to clone yet" without accessing disk
	sessionDir := filepath.Dir(r.store.File())
	if err := os.Chmod(sessionDir, 0000); err != nil {
		t.Skipf("chmod 0000 not supported: %v", err)
	}
	quit, err := r.command(&terminal.Command{Name: "clone"}, &out)
	_ = os.Chmod(sessionDir, 0700)
	if err != nil || quit || !strings.Contains(out.String(), "Nothing to clone yet") {
		t.Fatalf("/clone on empty session should return 'Nothing to clone yet' without accessing disk: quit=%v, err=%v, out=%q", quit, err, out.String())
	}
	out.Reset()

	// Append a message to make session non-empty
	if _, err := r.store.AppendMessage(session.AgentMessage{
		Role: "user",
		User: &session.UserMessage{Role: "user", Content: "clonable content"},
	}); err != nil {
		t.Fatal(err)
	}

	// Non-empty session with inaccessible file propagates stat error.
	// POSIX-only: chmod 0000 does not make stat fail on Windows.
	if goruntime.GOOS == "windows" {
		return
	}
	if err := os.Chmod(sessionDir, 0000); err != nil {
		t.Fatal(err)
	}
	_, statErr := r.command(&terminal.Command{Name: "clone"}, &out)
	_ = os.Chmod(sessionDir, 0700)
	if statErr == nil {
		t.Fatalf("expected stat error on inaccessible file, got nil")
	}
}

func TestHotkeysDescribeThinkingSaveScope(t *testing.T) {
	text := terminal.HotkeysText()
	if !strings.Contains(text, "In /thinking: Ctrl+S saves the highlighted level as the global default") {
		t.Fatalf("/hotkeys is missing the thinking-only save key: %q", text)
	}
}

func TestHotkeysDescribeExpansionScope(t *testing.T) {
	text := terminal.HotkeysText()
	if !strings.Contains(text, "Ctrl+O expand/collapse shell output, skill blocks, and web cards (not saved)") {
		t.Fatalf("/hotkeys is missing the web and skill expansion key: %q", text)
	}
}

// TestHotkeysTextKeepsResumedTranscriptVisible pins the /hotkeys wrapped-row
// budget. A 40-row terminal shows a resumed session's last user row above two
// consecutive /hotkeys outputs only while the block stays within this budget;
// one extra wrapped row scrolls that row off-screen. The transcript writer
// hard-wraps at the terminal width, so a line costs ceil(len/width) rows, and
// counting bytes instead of cells only ever overcounts, which fails safe.
func TestHotkeysTextKeepsResumedTranscriptVisible(t *testing.T) {
	const width, budget = 80, 15
	rows := 0
	for _, line := range strings.Split(terminal.HotkeysText(), "\n") {
		rows += (len(line) + width - 1) / width
	}
	if rows > budget {
		t.Fatalf("/hotkeys renders %d rows at width %d, over the %d-row budget; shorten the text so a resumed transcript stays visible", rows, width, budget)
	}
}
