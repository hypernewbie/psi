package terminal

import (
	"strings"
)

// AppName is the product name psi shows in place of Pi's APP_NAME.
const AppName = "psi"

// Command is one parsed slash command.
type Command struct {
	Name string
	Arg  string
}

// CommandSpec mirrors one of Pi's builtin slash commands. The name, the
// description, and the argument hint come from Pi's BUILTIN_SLASH_COMMANDS.
type CommandSpec struct {
	Name        string
	Description string
	// ArgumentHint is Pi's argumentHint. It stays empty for the commands Pi
	// lists without one.
	ArgumentHint string
}

// commandSpecs mirrors Pi's BUILTIN_SLASH_COMMANDS for the commands psi
// implements, in Pi's order, plus the requested embedded extensions
// (adaptive compaction and the loop). Pi's commands that psi does not
// implement yet stay absent.
var commandSpecs = append([]CommandSpec{
	{Name: "settings", Description: "Open settings menu"},
	{Name: "model", Description: "Select model (opens selector UI)", ArgumentHint: "<provider/model>"},
	{Name: "thinking", Description: "Set thinking level", ArgumentHint: "<level>"},
	{Name: "name", Description: "Set session display name"},
	{Name: "session", Description: "Show session info and stats"},
	{Name: "usage", Description: "Show provider usage with account choices", ArgumentHint: "[provider]"},
	{Name: "context", Description: "Show what is using the context window"},
	{Name: "agents", Description: "Manage session researchers", ArgumentHint: "[on [parallel]|off [finish|cancel]|[<id>] [stop|send <text>]]"},
	{Name: "hotkeys", Description: "Show all keyboard shortcuts"},
	{Name: "clone", Description: "Duplicate the current session at the current position"},
	{Name: "trust", Description: "Save project trust decision for future sessions"},
	{Name: "login", Description: "Configure provider authentication", ArgumentHint: "[provider]"},
	{Name: "logout", Description: "Remove a stored API key or OAuth credential"},
	{Name: "new", Description: "Start a new session"},
	{Name: "compact", Description: "Manually compact the session context"},
	{Name: "minicompact", Description: "Compact with a retained tail of about half the context"},
	{Name: "b", Description: "Request another response without a new prompt"},
	{Name: "bump", Description: "Request another response without a new prompt"},
	{Name: "dequeue", Description: "Restore whole queued messages to the editor"},
	{Name: "resume", Description: "Resume another session"},
	{Name: "reload", Description: "Reload local resources, interrupting an active run first"},
	{Name: "mcp", Description: "Show status or manage MCP servers", ArgumentHint: "[status|add|remove|enable|disable|reconnect|login|logout]"},
	{Name: "quit", Description: "Quit " + AppName},
	// Embedded extensions requested for psi: adaptive compaction and the loop.
	{Name: "ac", Description: "adaptive automatic compaction controls"},
	{Name: "autocompact", Description: "alias for /ac"},
	{Name: "loop", Description: "run a list of tasks, work toward a goal, repeat N passes, or run until stopped"},
	{Name: "loop-stop", Description: "stop the active loop"},
	// psi's own: OpenAI Fast mode has no Pi command.
	{Name: "fast", Description: "toggle OpenAI Fast mode (faster replies, about twice the token price)", ArgumentHint: "[on|off|status]"},
}, profileCommands...)

// CommandMetadata returns a copy of the command table.
func CommandMetadata() []CommandSpec { return append([]CommandSpec(nil), commandSpecs...) }

// CommandNames returns the command names in Pi's order.
func CommandNames() []string {
	names := make([]string, 0, len(commandSpecs))
	for _, spec := range commandSpecs {
		names = append(names, spec.Name)
	}
	return names
}

// CommandDescription renders the description Pi's autocomplete shows for a
// command: the argument hint and the description joined by an em dash.
func CommandDescription(spec CommandSpec) string {
	if spec.ArgumentHint == "" {
		return spec.Description
	}
	if spec.Description == "" {
		return spec.ArgumentHint
	}
	return spec.ArgumentHint + " — " + spec.Description
}

// CommandDescriptions maps every command name to the completion description
// Pi's autocomplete shows.
func CommandDescriptions() map[string]string {
	descriptions := make(map[string]string, len(commandSpecs))
	for _, spec := range commandSpecs {
		descriptions["/"+spec.Name] = CommandDescription(spec)
	}
	return descriptions
}

// IsExitKeyword reports whether line is exactly the bare word quit or exit,
// ignoring surrounding whitespace and case. Any other text, including a word
// with extra arguments, stays an ordinary prompt.
func IsExitKeyword(line string) bool {
	t := strings.TrimSpace(line)
	return strings.EqualFold(t, "quit") || strings.EqualFold(t, "exit")
}

// ShellCommand is one interactive bang-prefixed shell submission. Exclude
// means !!: the result is saved locally but excluded from model context.
type ShellCommand struct {
	Command string
	Exclude bool
}

// ParseShellCommand recognizes only interactive editor "!command" and
// "!!command" submissions. Empty prefixes are ordinary prompt text; triple
// bang means an excluded command whose text starts with one bang.
func ParseShellCommand(line string) (ShellCommand, bool) {
	t := strings.TrimSpace(line)
	if strings.HasPrefix(t, "!!") {
		command := strings.TrimSpace(t[2:])
		if command == "" {
			return ShellCommand{}, false
		}
		return ShellCommand{Command: command, Exclude: true}, true
	}
	if strings.HasPrefix(t, "!") {
		command := strings.TrimSpace(t[1:])
		if command == "" {
			return ShellCommand{}, false
		}
		return ShellCommand{Command: command}, true
	}
	return ShellCommand{}, false
}

// ParseCommand splits "/name arg". An unknown /command is ordinary user
// text, like Pi: it is sent to the model as a prompt.
func ParseCommand(line string) (*Command, bool) {
	t := strings.TrimSpace(line)
	if !strings.HasPrefix(t, "/") {
		return nil, false
	}
	// /skill:name family.
	if strings.HasPrefix(t, "/skill:") {
		name := strings.TrimPrefix(t, "/skill:")
		parts := strings.SplitN(name, " ", 2)
		arg := ""
		if len(parts) == 2 {
			arg = parts[1]
		}
		return &Command{Name: "skill:" + parts[0], Arg: arg}, true
	}
	parts := strings.SplitN(t[1:], " ", 2)
	name := parts[0]
	arg := ""
	if len(parts) == 2 {
		arg = strings.TrimSpace(parts[1])
	}
	for _, spec := range commandSpecs {
		if name == spec.Name {
			if arg != "" && !CommandTakesArgument(name) {
				return nil, false
			}
			return &Command{Name: name, Arg: arg}, true
		}
	}
	return nil, false
}

// CommandTakesArgument reports whether Pi accepts an argument for the
// command. Pi matches "/name" and "/name <arg>" only for the commands whose
// handler reads an argument; every other spelling is ordinary user text.
func CommandTakesArgument(name string) bool {
	switch name {
	case "model", "thinking", "name", "compact", "minicompact", "ac", "autocompact", "fast", "loop", "login", "mcp", "usage", "agents":
		return true
	}
	return false
}

// HotkeysText renders the keyboard shortcuts, like Pi's /hotkeys command.
// The joined lines must stay within the wrapped-row budget asserted by
// TestHotkeysTextKeepsResumedTranscriptVisible: a 40-row terminal shows the
// resumed transcript above two /hotkeys outputs only while the block keeps
// its current footprint.
func HotkeysText() string {
	return strings.Join([]string{
		"Keys (fixed, no Kitty required):",
		"  Enter submit (empty retries an unfinished turn) · /b, /bump request another response · Ctrl+J newline · Left/Right grapheme · Up/Down visual rows",
		"  quit or exit alone asks for confirmation; submit either again to exit; any other submission cancels; /quit exits immediately",
		"  Ctrl+P cycle model · Ctrl+L select model · Home/End line · Ctrl+A/E line · Ctrl+Home/End doc · Backspace/Delete grapheme",
		"  Ctrl+W word · Ctrl+U/K line · Tab complete /command /skill:name · Esc cancels picker/completion and a running shell",
		"  Ctrl+X stops the loop and aborts its turn · Shift+Tab cycle thinking · Ctrl+T hide/show reasoning · Ctrl+O expand/collapse shell output, skill blocks, and web cards (not saved) · Ctrl+C cancels run (idle: clear draft, empty exits)",
		"  In /thinking: Ctrl+S saves the highlighted level as the global default · Ctrl+D delete/exit · paste literal, no submit",
		"  !command runs locally with live output · !!command excludes it from the model",
	}, "\n")
}
