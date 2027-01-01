// Package app wires the interactive terminal to the real agent and session lifecycle.
package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/hypernewbie/psi/docs"
	"github.com/hypernewbie/psi/internal/ac"
	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/argv"
	"github.com/hypernewbie/psi/internal/buildinfo"
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/i18n"
	"github.com/hypernewbie/psi/internal/loop"
	"github.com/hypernewbie/psi/internal/mcp"
	"github.com/hypernewbie/psi/internal/pibridge"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/providerregistry"
	"github.com/hypernewbie/psi/internal/secretmem"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/skills"
	"github.com/hypernewbie/psi/internal/terminal"
	pitheme "github.com/hypernewbie/psi/internal/theme"
	"github.com/hypernewbie/psi/internal/tools"
	"github.com/hypernewbie/psi/internal/webaccess"
)

type Options struct {
	Help, Version, Continue, Resume                                      bool
	SessionPath, SessionID, Provider, Model, Thinking, SessionDir, Tools string
	Name, ExcludeTools, Mode, TUIMode, SystemPrompt, Language            string
	AppendSystemPrompts                                                  []string
	ListModels                                                           bool
	ListModelsFilter                                                     string
	Docs                                                                 bool
	DocsTopic                                                            string
	NoTools, NoSession, AllowProj, DenyProj                              bool
	NoMCP, NoThemes, NoSkills, NoContextFiles, Offline                   bool
	UseTheme                                                             string
	ThemePaths                                                           []string
	Messages                                                             []string
}

func normalizeModelOption(o *Options) error {
	if o.Model == "" {
		if o.Provider != "" {
			for _, providerID := range providerregistry.IDs() {
				if strings.EqualFold(o.Provider, providerID) {
					o.Provider = providerID
					break
				}
			}
		}
		return nil
	}
	if i := strings.LastIndexByte(o.Model, ':'); i >= 0 {
		level := o.Model[i+1:]
		for _, valid := range config.ValidThinkingLevels {
			if level == valid {
				o.Model = o.Model[:i]
				if o.Thinking == "" {
					o.Thinking = level
				}
				break
			}
		}
	}
	if i := strings.IndexByte(o.Model, '/'); i > 0 {
		prefix := o.Model[:i]
		for _, providerID := range providerregistry.IDs() {
			if strings.EqualFold(prefix, providerID) {
				if o.Provider != "" && !strings.EqualFold(o.Provider, providerID) {
					return badOption("model-conflict", providerID, o.Provider)
				}
				o.Provider, o.Model = providerID, o.Model[i+1:]
				break
			}
		}
	}
	if strings.TrimSpace(o.Model) == "" {
		return badOption("no-model")
	}
	if o.Provider != "" {
		for _, providerID := range providerregistry.IDs() {
			if strings.EqualFold(o.Provider, providerID) {
				o.Provider = providerID
				break
			}
		}
	}
	return nil
}

func Parse(args []string) (Options, *flag.FlagSet, error) {
	var o Options
	fs := flag.NewFlagSet("psi", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rules := argv.Rules{Optional: make(map[string]func(string) bool)}
	registerOptional := func(name, usage string, set func(string) error) {
		fs.Func(name, usage, set)
		rules.Optional[name] = func(next string) bool {
			return !strings.HasPrefix(next, "-") && !strings.HasPrefix(next, "@")
		}
	}
	fs.BoolVar(&o.Help, "help", false, "show help")
	fs.BoolVar(&o.Help, "h", false, "show help (Pi alias)")
	fs.BoolVar(&o.Version, "version", false, "show version")
	fs.BoolVar(&o.Version, "v", false, "show version (Pi alias)")
	fs.BoolVar(&o.Continue, "continue", false, "continue most recent session")
	fs.BoolVar(&o.Continue, "c", false, "continue most recent session (Pi alias)")
	fs.BoolVar(&o.Resume, "resume", false, "resume with selection")
	fs.BoolVar(&o.Resume, "r", false, "resume with selection (Pi alias)")
	fs.StringVar(&o.SessionPath, "session", "", "open session path or ID")
	fs.StringVar(&o.SessionID, "session-id", "", "use this session ID, creating it if missing")
	fs.StringVar(&o.Provider, "provider", "", "provider")
	fs.StringVar(&o.Model, "model", "", "model ID or provider/model")
	fs.StringVar(&o.Thinking, "thinking", "", "thinking level")
	fs.StringVar(&o.SessionDir, "session-dir", "", "session directory")
	fs.StringVar(&o.Tools, "tools", "", "comma-separated tool list")
	fs.StringVar(&o.Tools, "t", "", "tool list (Pi alias)")
	fs.StringVar(&o.ExcludeTools, "exclude-tools", "", "comma-separated tools to disable")
	fs.StringVar(&o.ExcludeTools, "xt", "", "comma-separated tools to disable (Pi alias)")
	fs.BoolVar(&o.NoTools, "no-tools", false, "disable all selectable tools")
	fs.BoolVar(&o.NoTools, "nt", false, "disable all selectable tools (Pi alias)")
	fs.BoolVar(&o.NoTools, "no-builtin-tools", false, "alias for --no-tools")
	fs.BoolVar(&o.NoTools, "nbt", false, "alias for --no-tools (Pi alias)")
	fs.BoolVar(&o.NoMCP, "no-mcp", false, "disable MCP config reads, processes, and network requests")
	fs.BoolVar(&o.NoSession, "no-session", false, "in-memory session")
	fs.BoolVar(&o.AllowProj, "allow-project", false, "allow protected project resources")
	fs.BoolVar(&o.AllowProj, "approve", false, "allow project resources (Pi alias)")
	fs.BoolVar(&o.AllowProj, "a", false, "allow project resources (Pi alias)")
	fs.BoolVar(&o.DenyProj, "deny-project", false, "deny protected project resources")
	fs.BoolVar(&o.DenyProj, "no-approve", false, "deny project resources (Pi alias)")
	fs.BoolVar(&o.DenyProj, "na", false, "deny project resources (Pi alias)")
	fs.BoolVar(&o.NoThemes, "no-themes", false, "disable configured and discovered themes")
	fs.BoolVar(&o.NoSkills, "no-skills", false, "disable skills")
	fs.BoolVar(&o.NoSkills, "ns", false, "disable skills (Pi alias)")
	fs.BoolVar(&o.NoContextFiles, "no-context-files", false, "disable AGENTS.md and CLAUDE.md")
	fs.BoolVar(&o.NoContextFiles, "nc", false, "disable context files (Pi alias)")
	fs.BoolVar(&o.Offline, "offline", false, "disable background catalog refresh (no-op in psi)")
	fs.StringVar(&o.Name, "name", "", "set session display name")
	fs.StringVar(&o.Name, "n", "", "set session display name (Pi alias)")
	fs.StringVar(&o.Mode, "mode", "text", "interactive text mode (Pi compatibility)")
	fs.StringVar(&o.TUIMode, "tui-mode", "regular", "regular inline terminal mode")
	fs.StringVar(&o.SystemPrompt, "system-prompt", "", "set the system prompt text or file path")
	fs.Func("append-system-prompt", "append system prompt text or file path (repeatable)", func(value string) error {
		o.AppendSystemPrompts = append(o.AppendSystemPrompts, value)
		return nil
	})
	var callbackError *cliOptionError
	rejectOption := func(key i18n.Key) error {
		callbackError = badOption(key)
		return callbackError
	}
	fs.Func("language", "language for built-in prompts and supported interface text: en or zh (Psi-only, this run only)", func(value string) error {
		if !config.ValidLanguage(value) {
			return rejectOption("language")
		}
		o.Language = value
		return nil
	})
	registerOptional("list-models", "list models from the local Pi catalog (optional search text)", func(value string) error {
		o.ListModels, o.ListModelsFilter = true, value
		return nil
	})
	registerOptional("docs", "print psi documentation (no topic lists topics)", func(value string) error {
		o.Docs, o.DocsTopic = true, value
		return nil
	})
	fs.StringVar(&o.UseTheme, "use-theme", "", "select a Pi theme for this invocation")
	fs.Func("theme", "load an additional local theme file or directory (repeatable)", func(value string) error {
		if strings.TrimSpace(value) == "" {
			return rejectOption("theme-path")
		}
		o.ThemePaths = append(o.ThemePaths, value)
		return nil
	})
	unsupportedPrint := func(string) error { return rejectOption("print") }
	fs.BoolFunc("print", "unsupported Pi print mode", unsupportedPrint)
	fs.BoolFunc("p", "unsupported Pi print mode (Pi alias)", unsupportedPrint)
	remainder, err := argv.Parse(fs, args, rules)
	if err != nil {
		if callbackError != nil {
			// Keep the historical standalone print-mode error. For the
			// other callbacks preserve flag.FlagSet's English diagnostic.
			option := *callbackError
			if option.key != "print" {
				option.cause = err
			}
			return o, fs, &option
		}
		return o, fs, err
	}
	o.Messages = append(remainder.Positionals, remainder.Tail...)
	for _, message := range o.Messages {
		if strings.HasPrefix(message, "@") {
			return o, fs, badOption("at-file")
		}
	}
	if o.Mode == "worker" {
		if len(o.Messages) > 0 {
			return o, fs, badOption("worker-positional")
		}
		var unrelated string
		fs.Visit(func(f *flag.Flag) {
			if unrelated == "" && f.Name != "mode" {
				unrelated = f.Name
			}
		})
		if unrelated != "" {
			return o, fs, badOption("worker-flag", unrelated)
		}
		return o, fs, nil
	}
	if o.AllowProj && o.DenyProj {
		return o, fs, badOption("trust-conflict")
	}
	count := 0
	for _, selected := range []bool{o.Continue, o.Resume, o.SessionPath != "", o.SessionID != ""} {
		if selected {
			count++
		}
	}
	if count > 1 {
		return o, fs, badOption("session-choice")
	}
	if o.SessionID != "" {
		if err := session.AssertValidSessionID(o.SessionID); err != nil {
			return o, fs, badOption("session-id", err)
		}
	}
	if o.Name != "" {
		o.Name = strings.TrimSpace(o.Name)
		if o.Name == "" {
			return o, fs, badOption("no-name")
		}
	}
	if o.Mode != "text" && o.Mode != "rpc" {
		return o, fs, badOption("mode")
	}
	if o.TUIMode != "regular" {
		return o, fs, badOption("tui-mode")
	}
	if err := normalizeModelOption(&o); err != nil {
		return o, fs, err
	}
	return o, fs, nil
}

func fuzzyMatch(text, query string) bool {
	textRunes, queryRunes := []rune(strings.ToLower(text)), []rune(strings.ToLower(query))
	if len(queryRunes) == 0 {
		return true
	}
	matched := 0
	for _, r := range textRunes {
		if r == queryRunes[matched] {
			matched++
			if matched == len(queryRunes) {
				return true
			}
		}
	}
	return false
}

func formatModelTokenCount(count int) string {
	if count >= 1_000_000 {
		millions := float64(count) / 1_000_000
		if millions == math.Trunc(millions) {
			return fmt.Sprintf("%.0fM", millions)
		}
		return fmt.Sprintf("%.1fM", millions)
	}
	if count >= 1_000 {
		thousands := float64(count) / 1_000
		if thousands == math.Trunc(thousands) {
			return fmt.Sprintf("%.0fK", thousands)
		}
		return fmt.Sprintf("%.1fK", thousands)
	}
	return strconv.Itoa(count)
}

// printDocs writes one docs topic, or the topic list when topic is empty or
// "list". It reads embedded bytes only: no terminal, settings, or network.
func printDocs(w io.Writer, topic string) error {
	if topic == "" || topic == "list" {
		_, err := io.WriteString(w, docs.List())
		return err
	}
	body, ok := docs.Get(topic)
	if !ok {
		return fmt.Errorf("unknown docs topic %q\n%s", topic, docs.List())
	}
	_, err := io.WriteString(w, body)
	return err
}

func listAvailableModels(output io.Writer, agentDir, filter, language string) error {
	models, err := config.LoadModels(filepath.Join(agentDir, "models.json"))
	if err != nil {
		return err
	}
	chinese := language == config.LanguageChinese
	yes, no := noticeText(chinese, "models.yes"), noticeText(chinese, "models.no")
	header := [6]string{
		noticeText(chinese, "models.provider"), noticeText(chinese, "models.model"),
		noticeText(chinese, "models.context"), noticeText(chinese, "models.max-output"),
		noticeText(chinese, "models.thinking"), noticeText(chinese, "models.images"),
	}
	var rows [][6]string
	for _, providerID := range models.ProviderIDs() {
		for _, option := range models.ModelOptions(providerID) {
			if !option.Available || !fuzzyMatch(providerID+" "+option.Model.ID, filter) {
				continue
			}
			thinking, images := no, no
			if option.Model.Reasoning {
				thinking = yes
			}
			if option.Model.InputImage {
				images = yes
			}
			rows = append(rows, [6]string{providerID, option.Model.ID, formatModelTokenCount(option.Model.ContextWindow), formatModelTokenCount(option.Model.MaxTokens), thinking, images})
		}
	}
	if len(rows) == 0 {
		text := noticeText(chinese, "models.empty")
		if filter != "" {
			text = noticeText(chinese, "models.no-match", filter)
		}
		_, err = fmt.Fprintln(output, text)
		return err
	}
	rows = append([][6]string{header}, rows...)
	var widths [6]int
	for _, row := range rows {
		for i, value := range row {
			widths[i] = max(widths[i], terminal.CellWidth(value))
		}
	}
	for _, row := range rows {
		var line strings.Builder
		for i, value := range row {
			if i > 0 {
				line.WriteString("  ")
			}
			line.WriteString(value)
			line.WriteString(strings.Repeat(" ", widths[i]-terminal.CellWidth(value)))
		}
		if _, err := fmt.Fprintln(output, line.String()); err != nil {
			return err
		}
	}
	return nil
}

func resolveCLIPrompt(input string) string {
	if input == "" {
		return ""
	}
	if data, err := os.ReadFile(input); err == nil {
		return strings.TrimPrefix(string(data), "\uFEFF")
	}
	return input
}

func helpText(version string) string {
	return fmt.Sprintf(`psi %s — minimal Go coding agent

Usage: psi [options] [messages...]

Pi-compatible options:
  --continue, -c             Continue the most recent session for this folder. If none exists, startup stops.
  --resume, -r               Select a session to resume. Enlarge the terminal if only the pointer or no row is visible.
  --resume and /resume refuse to open a selection if its session ID or stored directory changed.
  --session <path|id>        Open session file or ID prefix in session directory
  If the stored directory is missing, confirm the current directory in the terminal. Enlarge it if the choice is clipped.
  Startup stops if the directory check fails or the session ID, stored directory or target path changes during confirmation.
  --session-id <id>          Use the current directory's existing session with the ID, creating it otherwise
  --session-dir <dir>        Session directory
  --provider <name>          Select provider; use configured model if omitted
  --model <id|provider/id>   Select model; :thinking suffix is supported
  --thinking <level>         Override saved thinking defaults at startup
  --system-prompt <text|file> Set system prompt text or load it from a file
  --append-system-prompt <text|file> Append system prompt text or file (repeatable)
  --name, -n <name>          Set session display name
  --no-session               Keep this session in memory only
  --tools, -t <list>         Select tools (%s)
  --exclude-tools, -xt <list> Disable selected tools
  --no-tools, -nt            Disable all selectable tools
  --no-builtin-tools, -nbt   Alias for --no-tools
  --no-mcp                   Disable MCP config reads, processes, and network requests
  --approve, -a              Allow project resources, including project MCP servers
  --no-approve, -na          Deny project resources
  The startup trust prompt selects Trust. Enter saves a choice unless marked this session only. Esc denies without saving.
  Enlarge the terminal if the choice is clipped. A failed redraw or pending shutdown cancels the choice.
  /trust changes saved decisions for the next start.
  If psi cannot tell whether a protected resource exists, it applies the same trust policy as if the resource exists.
  If startup skips the trust prompt because no protected resources exist, /reload does not approve new ones.
  Trust prompts show the resolved folder. If psi cannot verify it or detects a folder change, it refuses the choice.
  Even --approve requires a verified folder. During this run, /reload does not transfer approval to a replacement folder.
  Saving a trust decision requires a UTF-8 folder path. If psi detects a change to trust.json while you choose or save, it cancels the save.
  If equivalent paths for the same folder have conflicting decisions, the denial wins.
  Duplicate JSON keys and invalid Unicode escapes are not allowed in trust.json.
  If trust.json cannot be read or parsed, startup stops unless you override trust for this run.
  With an inherited denial, /trust highlights Do not trust. Enter saves a denial for this folder.
  --theme <path>             Load a theme (repeatable)
  --use-theme <name>         Select a theme
  --no-themes                Disable theme loading
  --no-skills, -ns           Disable skill discovery and instruction loading
  --no-context-files, -nc    Disable AGENTS.md and CLAUDE.md
  --mode text|rpc            Select interactive text or headless JSONL RPC mode (worker is internal)
  --tui-mode regular         Select the inline terminal mode
  --offline                  No-op; psi does not refresh Pi's model cache
  --list-models [search]     List cached, bundled, and models.json models without network access (no credential filter)
  Model list labels follow --language or your user settings. Provider and model IDs stay unchanged.
  --docs [topic]             Print psi documentation (no topic prints the list)
  --help, -h                 Show this help
  --version, -v              Show version, commit, and build

Non-interactive usage: %s
Usage IDs: %s

Interactive credential setup: /login selects a provider; OpenAI opens ChatGPT sign-in, OpenAI Codex offers browser or device code sign-in in a dedicated panel, and other supported providers use a masked API-key prompt. Codex browser sign-in accepts a masked redirect URL or code; in device code mode, Enter opens the verification page. Esc cancels Codex sign-in, and Ctrl+D cancels and quits. /logout removes the selected stored API key or OAuth credential and attempts OAuth revocation. See docs/security.md for credential handling.
Session storage (Unix): new directories and missing parents use mode 0700. Existing directory modes are preserved.

Psi-only options:
  --language <en|zh>         Language for built-in prompts, tool descriptions, and supported interface text
  Without --language, /settings changes the interface immediately and the prompt and tool language on the next run.
  With --language, /settings changes only the saved language default.
  Option errors use the saved user language or English if parsing fails before a valid --language takes effect.

Prompts can include /skill:<name> at the start or within the text. Psi sends the original prompt, then each available skill's instructions. An unavailable skill produces a warning and does not block the prompt. See --docs skills.

Positional messages are sent in order after the terminal starts. A paused list holds them. If you switch sessions, psi discards unsent positional messages. Options can appear before or after messages. A required flag value cannot be -- or another registered option; use the inline form for those values, for example --name=--version.
Interactive Enter submits; an empty Enter retries an unfinished turn when idle, while /b and /bump request another response from the current context. A bump refused during a shell command returns to the draft. Other refused bumps stay silent, busy bumps are discarded, and started runs report failures normally.
A bare quit or exit asks for confirmation; submit either word again to leave. Any other submission cancels. Use /quit to exit immediately or when the confirmation cannot fit.
During a run, /session, /hotkeys, /name, /dequeue, /usage, and /context work without cancelling it. /dequeue restores whole messages up to the draft limit. Unknown slash text queues like ordinary input.
/loop [items] <prompt with {}> runs one task at a time in the current session. Quote items with commas. The tenth tool-free reply on one item stops the list unfinished. /loop-stop stops the list without retrying the item or starting another. Ctrl+X also aborts the active turn. See --docs quickstart.
Use /agents on for one background researcher or /agents on parallel for up to eight. Use /agents on files or /agents on parallel files to grant task-selected read, edit, or write tools; the parent needs read and edit or write. Grants are explicit per assignment, and file mode is not a workspace sandbox. Use /agents [<id>] to inspect, /agents [<id>] send <text> to correct, or repeat /agents [<id>] stop to confirm cancellation. Omit the ID for stop or send only when one assignment is active. Text read accepts absolute paths and is not sandboxed; edits can disclose content, paths can escape the workspace, and interrupted writes can leave partial files.
If researcher cleanup cannot be confirmed, you can quit after all work ends, but cannot reuse that slot. Session changes clear file mode and retained results. The parent can use agent_wait for any or all of one to eight known IDs; multiple IDs return only statuses. See --docs cli.
/reload interrupts a native run and waits for it to settle before reloading resources. It can retry the original prompt once as a new turn. After queued input or a list task is saved, it resumes from history instead. If /reload stops the run after psi saves a checkpoint but before it continues, psi does not replay the turn. Bridge reload requires an idle pane. See --docs keyboard.
Interactive /usage [provider] shows the active or named eligible Z.AI, DeepSeek, OpenAI Codex, MiniMax, or Kimi For Coding account. Up/Down highlights an account. Enter loads a fully visible choice. Page Up/Page Down scroll the detail. Esc closes the panel. The model and footer do not change.
For custom inference endpoints, Send once or --allow-custom-endpoint sends the credential directly to the official provider, not the gateway. Consent applies to one lookup.
Interactive /context opens a local read-only snapshot of the context: headline and basis, a table of estimated category costs with useful zero-cost records and narrow-terminal stacked values, composition by prompt, tool definitions (MCP server and per-tool costs), message categories and images, native auto-compaction reserve/threshold/room, edits, and hidden or not-sent counts. Up/Down select, Enter or Right opens a category, group, or entry, Left or Backspace goes back, Page Up/Page Down scrolls, and Esc, Ctrl+C, or Ctrl+D closes only the panel. It sends no provider or MCP request, writes no session entry, and does not interrupt a run or shell command. Close and reopen to refresh the snapshot. /context <text> stays ordinary prompt text.
Use -- before a message that starts with a hyphen; tokens after -- are prompts and are not parsed as options. Bare --docs and --list-models take a separate value only when it starts with neither - nor @; their bare single-dash forms are rejected, while inline values such as -docs=cli work.
Tool-selection flags affect only the tools listed under --tools.
The optional powershell tool is off by default and available on Windows only; enable it with --tools or defaultTools (for example ["-bash", "+powershell"]).
The read_many tool reads several files in one call into one text block that shares read's 2000-line / 50 KiB limit; image payloads are omitted. It needs read, and a selection without read drops it.
Model shell previews and web results have a 49,983-byte limit. Direct shell limits and read are unchanged.
For omitted output, use an advertised shell capture path or a retained web responseId while it is available.
Inline search content requires selected and enabled fetch_content.
Readable fetch_content may use a configured Crawl4AI fallback (crawl4aiBaseUrl) after a direct failure; raw mode is direct HTTP only.
read_session remains available independently of tool-selection flags. It reads the raw active branch.
Use list or search to find IDs, read for a range, or page with entryId for one entry.
Pass nextOffset as offset until nextOffset is null.
After overflow, use the header on the retry page. See psi --docs sessions for limits.
syncboard has separate availability checks.
Goal and count loops use loop_done and loop_approve. Count loops also allow loop_next. A runnable list item offers loop_next and loop_pause. Only a solitary successful loop_next advances a list. A paused list resumes on the next nonempty ordinary editor reply while idle.
After a saved compaction checkpoint, psi can replace older retained tool results with read_session references. Set compaction.evictToolResults=false to prevent new references. Overflow shortening is separate. See --docs compaction.
Footer context caption: contextUsageDisplay is "percent" (default) or "tokens". The context and quota tracks each use 4 to 10 cells between brackets. They shrink together and leave extra space between the footer groups. As the footer narrows, psi hides the tracks first, then the provider name, output speed, and finally the quota label.
Change it in /settings, or edit settings.json and run /reload. It is a settings key, not a CLI flag.
OpenAI uses /login openai (ChatGPT subscription sign-in in psi), a stored API key, or OPENAI_API_KEY. OpenAI Codex uses /login openai-codex and never falls back to an API key.
A custom provider using openai-completions, openai-responses, or anthropic-messages may omit the API key; built-in openai and anthropic may omit it only on an explicit non-default baseUrl override. An omitted key sends no generated auth header. authHeader: true still requires a key; explicit headers still apply.
For anthropic-messages, compaction summaries omit explicit cache markers.
For ordinary chat on this route, set providers.<provider>.compat.supportsCacheControlOnTools to false in models.json to omit only the tool cache marker. See --docs providers.
When space permits, the footer shows output speed after the input and output token counts, before cache and context details. ~87 tok/s is a live estimate. 92 tok/s uses the provider's final output token count. See --docs usage.
Eligible built-in openai-codex and zai models show remaining quota with a track the same width as the context bar; opencode-go shows rolling (R), weekly (W), and monthly (M) percentages as text. Codex shows primary ChatGPT quota; Z.AI shows the five-hour plan quota. If the minimum track does not fit, complete text labels remain without tracks. Reads are best effort and back off after failures.
MCP tools appear from <agentDir>/mcp.json (normally ~/.pi/agent/mcp.json) and trusted .pi/mcp.json; this layer supports stdio and streamable HTTP. --no-mcp disables MCP.
MCP list: psi mcp or psi mcp list starts permitted servers to check health and shows scope and transport.
Untrusted project servers are listed without starting them. Servers disabled for this project are not checked.
MCP management: psi mcp add --scope user|project --transport stdio <name> -- <command> [args...]
                psi mcp add --scope user|project --transport http <name> <url>
                psi mcp add --scope user --transport http --oauth <name> <url>
                psi mcp login <name>
                psi mcp logout <name>
                psi mcp remove --scope user|project <name>
Use --name=<name> in place of the positional name if it begins with a hyphen.
The server name, stdio command, and HTTP URL cannot be empty. Stdio arguments may be empty.
/mcp opens the server list; /mcp status prints text; /mcp add and /mcp remove manage entries. /mcp enable|disable <name> and /mcp reconnect <name|all> work without the panel.
If Enter only redraws the MCP panel after a resize, check the selection before pressing Enter again. Retry and reload can rerun !command values.
Project disable preferences are stored per canonical working directory in <agentDir>/mcp-disabled.json; config enabled:false wins as a hard off. Removing a server also attempts to clear its project preference. See --docs mcp for keys, safe detail, and trust behavior.
/mcp login <name> and /mcp logout <name> manage OAuth grants for user HTTP servers.
MCP login requires a terminal and honors project disables. A project override cannot enable a user-disabled MCP server. Esc or Ctrl+C requests cancellation but does not undo a saved grant.
MCP logout removes the local grant first, then attempts remote revocation when supported and credentials are available.
Set MCP OAuth deadlines in user settings.json under timeouts.mcpOAuth.
Interactive only and off by default: /agents on enables one researcher; /agents on parallel enables up to eight. Add files (/agents on files or /agents on parallel files) for explicit per-assignment read, edit, or write grants; the parent needs read and edit or write. Each assignment can incur model charges and has a five-minute deadline. File tools are not a workspace sandbox: paths can escape the workspace, edits can disclose content, and interrupted writes can leave partial files. Assign disjoint paths or serialize changes, and check files before retrying. /agents off [finish|cancel] blocks new assignments; cancel requests stops for all active assignments. Leaving file mode keeps accepted writers' grants until they finish or are stopped. Use /agents <id> to inspect a result; Psi retains the last eight cleanly settled results until you switch sessions or quit.
Chat Completions responses that call a worker's granted edit or write tool require finish_reason. Without it, the worker does not run any calls in that response.
Interactive editor: !command runs a local shell command with live output and shell recall; !!command also excludes its saved command and output from model context. Ctrl+O expands retained output. A running shell may overlap one ordinary model run; completed results append at the model boundary.
RPC reports write failures during checkpoint edits or their interruption as extension_error before agent_settled, even after abort.
RPC mode: bash streams bash_execution_update frames and returns one bounded result; abort_bash cancels active direct shells; abort stays model-only. Up to eight direct shells may be outstanding. Keep draining stdout; a stalled stream write stops RPC after 10 seconds.
A successful compaction_end confirms the checkpoint, not the later edits to tool results.
Not supported: --print/-p, Pi JSON event mode, fullscreen mode, @file, --api-key, --models, --fork, --export, extensions, and prompt templates.
`, version, config.DefaultToolsCSV(), usageCLICommand, usageCLIProviderIDs) + profileHelp
}

// offlineOutputLanguage does not load project settings or initialize the app.
func offlineOutputLanguage(override string) string {
	if override != "" {
		return override
	}
	path := filepath.Join(session.AgentDir(), "settings.json")
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return config.LanguageEnglish
	}
	loaded, err := config.LoadSettings(path, "", false)
	if err != nil {
		return config.LanguageEnglish
	}
	return loaded.Settings.Language
}

func localizedHelpText(version, language string) string {
	if language != config.LanguageChinese {
		return helpText(version)
	}
	return fmt.Sprintf(`psi %s — 极简 Go 编程智能体

用法：psi [options] [messages...]

Pi 兼容选项：
  --continue, -c             继续当前文件夹中最近的会话。若找不到会话，psi 将报错并退出。
  --resume, -r               选择要继续的会话。若只显示指针或看不到选中行，请放大终端。
  若所选会话的 ID 或已保存的目录发生变化，--resume 和 /resume 将拒绝打开该会话。
  --session <path|id>        打开指定会话文件，或按 ID 前缀从会话目录查找
  若已保存的工作目录不存在，请在终端中确认是否使用当前目录。若选项显示不全，请放大终端后再确认。
  若无法检查已保存的工作目录，或确认期间会话 ID、已保存的目录或目标路径发生变化，psi 将停止启动。
  --session-id <id>          使用当前目录中具有该 ID 的会话；如果不存在，则创建它
  --session-dir <dir>        指定会话目录
  --provider <name>          选择提供商；省略时使用已配置的模型
  --model <id|provider/id>   选择模型；支持 :thinking 后缀
  --thinking <level>         启动时覆盖已保存的默认思考级别
  --system-prompt <text|file> 设置系统提示词，或从文件加载
  --append-system-prompt <text|file> 追加系统提示词文本或文件（可重复）
  --name, -n <name>          设置会话显示名称
  --no-session               只在内存中保留此会话
  --tools, -t <list>         选择工具（%s）
  --exclude-tools, -xt <list> 禁用指定工具
  --no-tools, -nt            禁用所有可选工具
  --no-builtin-tools, -nbt   --no-tools 的别名
  --no-mcp                   禁止 MCP 读取配置、启动进程和发出网络请求
  --approve, -a              允许使用项目资源，包括启动项目 MCP 服务器
  --no-approve, -na          拒绝使用项目资源
  启动时信任提示默认选中“信任”。Enter 保存选择，标有“仅本会话”的选项除外。Esc 拒绝且不保存。
  若选项显示不全，请放大终端后再确认。若重绘失败或收到关闭信号，psi 将取消选择。
  /trust 只更改保存的决定，重启后生效。
  若无法确定受保护的项目资源是否存在，psi 将按资源存在时的信任规则处理。
  若启动时因没有受保护的项目资源而跳过信任提示，/reload 不会加载后来添加的受保护资源。
  信任提示显示解析后的文件夹路径。若无法验证该文件夹或检测到文件夹已更改，psi 将拒绝本次选择。
  即使使用 --approve，psi 也必须验证文件夹。若文件夹被替换，/reload 不会将本次运行的信任决定应用于新文件夹。
  只有文件夹路径是有效的 UTF-8 文本时，才能保存信任决定。若选择或保存期间检测到 trust.json 已更改，psi 将取消保存，不覆盖更改。
  若同一文件夹的等价路径有相互冲突的信任决定，以“不信任”为准。
  trust.json 中不能有重复的键或无效的 Unicode 转义序列。
  若无法读取或解析 trust.json，psi 将停止启动，除非你在本次运行中显式指定信任或拒绝。
  若继承了上级文件夹的“不信任”决定，/trust 会选中“不信任”。按 Enter 可为当前文件夹保存该决定。
  --theme <path>             加载主题（可重复）
  --use-theme <name>         选择主题
  --no-themes                禁止加载主题
  --no-skills, -ns           禁用技能发现和指令加载
  --no-context-files, -nc    禁用 AGENTS.md 和 CLAUDE.md
  --mode text|rpc            选择交互文本模式或无界面的 JSONL RPC 模式（worker 为内部模式）
  --tui-mode regular         选择内联终端模式
  --offline                  不改变行为；psi 不刷新 Pi 的模型缓存
  --list-models [search]     离线列出缓存、内置和 models.json 中的模型（不按凭据筛选）
  模型列表的标签使用 --language 或用户设置指定的语言，提供方和模型 ID 保持不变。
  --docs [topic]             输出 psi 文档；省略主题时列出主题
  --help, -h                 显示此帮助
  --version, -v              显示版本、提交和构建信息

非交互式用量查询：%s
支持的提供商 ID：%s

交互式凭据设置：/login 选择提供商。OpenAI 打开 ChatGPT 登录；OpenAI Codex 在专用面板中提供浏览器登录和设备代码登录；其他受支持的提供商使用掩码 API 密钥输入框。Codex 浏览器登录接受掩码输入的重定向 URL 或代码；设备代码模式下按 Enter 打开验证页面。Esc 取消 Codex 登录；Ctrl+D 取消并退出。/logout 删除选定的已保存 API 密钥或 OAuth 凭据，并尝试撤销 OAuth 授权。凭据处理说明见 docs/security.md。
会话存储（Unix）：新建目录和缺失的父目录使用 0700 权限。已有目录权限保持不变。

Psi 专用选项：
  --language <en|zh>         设置内置提示词、工具描述和受支持界面文本的语言
  未指定 --language 时，/settings 立即更改界面语言，提示词和工具语言从下次运行起更改。
  指定 --language 时，/settings 仅更改保存的默认语言。
  若解析选项时出错且有效的 --language 尚未生效，则使用已保存的用户语言，没有有效设置时使用英文。

提示可在开头或正文中引用 /skill:<name>。Psi 先发送原始提示，再发送各项可用技能的指令。技能不可用时发出警告，不阻止提示提交。参见 --docs skills。

终端启动后按顺序发送位置参数中的消息。列表暂停时暂不发送。切换会话会丢弃尚未发送的位置参数消息。选项可出现在消息之前或之后。需要值的选项不能将 -- 或其他已注册选项作为独立的值；请使用 --name=--version 这样的内联形式。
交互模式下按 Enter 提交；空闲时直接按 Enter 可重试未完成的轮次。/b 和 /bump 请求根据当前上下文再次回复。运行 shell 命令时，拒绝的请求退回草稿。其他拒绝不显示通知；忙碌时丢弃这类请求；已经启动的运行照常报告失败。
只提交 quit 或 exit 会要求确认；再次提交其中任一命令即可退出。提交其他内容会取消确认。要立即退出，或终端无法显示确认提示时，请用 /quit。
运行期间，/session、/hotkeys、/name、/dequeue、/usage 和 /context 不会取消运行。/dequeue 将完整的排队消息退回编辑器，不超过草稿容量。未知的斜杠命令会作为普通输入排队。命令和队列行为见 --docs keyboard。
交互式 /usage [provider] 检查当前或指定的 Z.AI、DeepSeek、OpenAI Codex、MiniMax 或 Kimi For Coding 账户。账户列表位于详情下方。用上键或下键高亮账户，等选项完整显示后按 Enter 加载。Page Up 和 Page Down 滚动详情，Esc 关闭面板。当前模型和页脚不变。
使用自定义推理端点时，每次查询都需要选择 Send once 或指定 --allow-custom-endpoint。凭据会直接发送给官方提供商，而不是网关。
用 /agents on 启用一个后台研究子代理，或用 /agents on parallel 同时启用最多八个。用 /agents on files 或 /agents on parallel files 可按任务授予明确的 read、edit 或 write 工具；父代理需要 read 以及 edit 或 write。文件模式不是工作区沙箱，路径可指向工作区外，编辑可能披露文件内容，中断的写入可能留下不完整文件。请分配互不相交的路径或串行修改，并在重试前检查文件。用 /agents [<ID>] 查看，/agents [<ID>] send <文本> 更正，重复 /agents [<ID>] stop 确认取消。只有一个活动任务时，取消或更正才可省略 ID。文本读取接受绝对路径，不受沙箱限制。切换会话会清除文件模式和保留的结果。
若无法确认子代理已完成清理，所有任务结束后仍可退出，但该名额不能复用。父代理可用 agent_wait 等待一至八个已知 ID 中的任一个或全部；多个 ID 只返回状态。见 --docs cli。
交互式 /context 打开本地只读上下文快照。它显示概要和估算依据、各类开销（包括有用的零开销记录和窄终端的纵向布局）、提示词组成、工具定义（各 MCP 服务器和工具的开销）、消息类别和图像、原生自动压缩的预留量、阈值与余量、编辑内容以及隐藏或未发送的条数。上键和下键选择；Enter 或右键打开类别、组或条目；左键或 Backspace 返回；Page Up 和 Page Down 滚动；Esc、Ctrl+C 或 Ctrl+D 仅关闭面板。面板不会向提供商或 MCP 发出请求、写入会话条目或打断运行及 shell 命令。关闭后重新打开即可刷新。/context <text> 仍作为普通提示词处理。
消息以连字符开头时，请在它前面加 --。-- 之后的参数都是提示词，不按选项解析。若单独使用 --docs 或 --list-models，仅当下一个值不以 - 或 @ 开头时，才将其作为参数。单连字符形式不能单独使用，但支持 -docs=cli 等内联形式。
工具选择选项只影响 --tools 中列出的工具。
可选的 powershell 工具默认关闭，仅在 Windows 上可用。可使用 --tools 或 defaultTools 启用，例如 ["-bash", "+powershell"]。
read_many 工具在一次调用中读取多个文件，合并为一个文本块，共享 read 的 2000 行 / 50 KiB 限制；图片载荷会被省略。它需要 read，未选择 read 时会省略。
内联搜索内容要求选择并启用 fetch_content。
可读模式的 fetch_content 在直接抓取失败后可使用配置的 Crawl4AI 作为备用（crawl4aiBaseUrl）；原始模式仅使用直接 HTTP。
read_session 不受工具选择选项限制，读取当前分支的原始记录。用 list 或 search 查找 ID，用 read 读取范围，或用 page 和 entryId 读取单条记录。
将 nextOffset 作为下一页的 offset，直到 nextOffset 为 null。上下文超限后，以重试页的页头为准。限制见 psi --docs sessions。
保存压缩检查点后，psi 可以用引用替换较早的工具输出。用 read_session 和引用中的 entryId 可读取原文。
设置 compaction.evictToolResults=false 可阻止生成新引用。上下文超限时，psi 仍会先保存检查点，再缩短保留的工具输出。见 --docs compaction。
syncboard 单独检查是否可用。目标循环和定次循环使用 loop_done 声明完成，用 loop_approve 审核声明。定次循环还可使用 loop_next。
/loop [items] <含 {} 的提示> 在当前会话中逐项执行任务。含逗号的项需加引号。单独成功调用 loop_next 才会推进列表。单独调用 loop_pause 可请求澄清；编辑器空闲时发送非空普通回复即可继续。单项累计十次未调用工具的回复后，列表会停止，该项仍未完成。/loop-stop 停止列表，不重试当前项，也不开始下一项。Ctrl+X 还会中止当前轮次。见 --docs quickstart。
/reload 会中断终端中的当前任务，等待任务结束后重新加载资源。原提示词最多作为新一轮重试一次。若已保存排队输入或列表任务，则从历史记录继续。若 /reload 在检查点已保存、任务尚未继续时中断了任务，psi 不会重放本轮。桥接重新加载要求窗格空闲。详见 --docs keyboard。
模型收到的 shell 预览和网页结果上限为 49,983 字节。直接执行 shell 命令和 read 的限制不变。
如需查看省略的输出，请在有效期内使用提示中的 shell 输出文件路径或网页 responseId。

页脚上下文说明：contextUsageDisplay 可设为 "percent"（默认）或 "tokens"。上下文条和配额条的方括号内各占 4 到 10 格。两条轨道等宽，同步缩短，多余的空间留在左右两组信息之间。页脚变窄时，psi 依次隐藏轨道、提供商名称、输出速度，最后才隐藏配额文字。
在 /settings 中更改，或者编辑 settings.json 后运行 /reload。这是设置键，不是命令行选项。
空间足够时，页脚在输入和输出词元数之后、缓存和上下文信息之前显示输出速度。~87 tok/s 是实时估算。92 tok/s 使用提供商报告的最终输出词元数。见 --docs usage。
OpenAI 可使用 /login openai（在 psi 中登录 ChatGPT 订阅）、已保存的 API 密钥或 OPENAI_API_KEY。OpenAI Codex 使用 /login openai-codex，不会改用 API 密钥。
使用 openai-completions、openai-responses 或 anthropic-messages 的自定义提供商可以省略 API 密钥。内置的 openai 和 anthropic 只有在明确指定非默认 baseUrl 时才可省略。省略密钥时不生成身份验证请求头。authHeader: true 仍要求密钥；显式设置的请求头仍然生效。
使用 anthropic-messages 时，压缩总结请求不带显式缓存标记。普通对话中，若只想省略工具缓存标记，请在 models.json 中将 providers.<provider>.compat.supportsCacheControlOnTools 设为 false。见 --docs providers。
符合条件的内置 openai-codex 和 zai 模型用轨道显示剩余配额，轨道与上下文条等宽；opencode-go 以文本显示滚动（R）、每周（W）和每月（M）百分比。Codex 显示 ChatGPT 主配额；Z.AI 显示五小时计划配额。最小轨道放不下时，保留完整文本标签，不画轨道。读取不保证成功，失败后会延长重试间隔。
MCP 工具来自 <agentDir>/mcp.json（通常为 ~/.pi/agent/mcp.json）以及受信任的 .pi/mcp.json。MCP 支持 stdio 和可流式传输的 HTTP。--no-mcp 禁用 MCP。
MCP 列表：psi mcp 或 psi mcp list 启动获准的服务器以检查状态，并显示作用域和传输方式。
不启动不受信任的项目服务器，但会列出它们。不检查已在本项目中禁用的服务器。
MCP 管理：psi mcp add --scope user|project --transport stdio <name> -- <command> [args...]
          psi mcp add --scope user|project --transport http <name> <url>
          psi mcp add --scope user --transport http --oauth <name> <url>
          psi mcp login <name>
          psi mcp logout <name>
          psi mcp remove --scope user|project <name>
如果名称以连字符开头，请使用 --name=<name> 代替位置参数。
服务器名称、stdio 命令和 HTTP URL 不能为空。stdio 参数可以为空。
/mcp 打开服务器列表；/mcp status 输出文本；/mcp add 和 /mcp remove 管理条目。/mcp enable|disable <name> 和 /mcp reconnect <name|all> 无需打开面板。
调整终端大小后，若按 Enter 只重绘了 MCP 面板，请核对选项后再按 Enter。重试连接和重新加载配置都可能再次执行 !command。
项目禁用设置按规范化的工作目录存储在 <agentDir>/mcp-disabled.json 中。配置中的 enabled:false 始终禁用服务器。删除服务器时也会尝试删除其项目设置。配置键、安全显示的详情和信任规则见 --docs mcp。
/mcp login <name> 和 /mcp logout <name> 管理用户 HTTP 服务器的 OAuth 授权。
MCP 登录需要终端，并遵守项目禁用设置。项目配置不能启用用户已禁用的 MCP 服务器。Esc 或 Ctrl+C 请求取消，但不会撤销已保存的授权。
MCP 退出登录先删除本地授权。如果支持远程撤销且有可用凭据，再尝试撤销。
在用户 settings.json 的 timeouts.mcpOAuth 中设置 MCP OAuth 超时。
仅限交互模式，默认关闭：/agents on 启用一个研究任务，/agents on parallel 同时启用最多八个。加上 files（/agents on files 或 /agents on parallel files）可按任务授予明确的 read、edit 或 write 工具；父代理需要 read 以及 edit 或 write。每个任务最长五分钟，模型请求可能收费。文件工具不是工作区沙箱：路径可指向工作区外，编辑可能披露内容，中断的写入可能留下不完整文件。请分配互不相交的路径或串行修改，并在重试前检查文件。/agents off [finish|cancel] 禁止新任务；cancel 请求取消所有活动任务。离开文件模式后，已接受写入者的授权保留到任务结束或被停止。用 /agents <ID> 查看结果；Psi 保留最近八个已完成清理的结果，直到切换会话或退出。
对于 Chat Completions，调用子代理已获授权的 edit 或 write 的响应必须包含 finish_reason，否则子代理不会执行该响应中的任何工具调用。
交互式编辑器：!command 运行本地 shell 命令，实时显示输出并支持召回命令。!!command 还会将保存的命令和输出排除在模型上下文之外。Ctrl+O 展开保留的输出。shell 命令可与一次普通模型运行重叠；完成的结果在模型运行边界追加。
RPC 模式下，compaction_end 成功只表示已保存检查点，不表示工具输出已全部更新。若更新工具输出或记录中断时写入失败，RPC 会在 agent_settled 之前发送 extension_error，即使已收到 abort 也会报告。
RPC 模式：bash 流式发送 bash_execution_update 帧并返回一个大小受限的结果。abort_bash 取消活动的直接 shell 命令；abort 仍只取消模型运行。最多可同时有八个未完成的直接 shell 请求。请持续读取 stdout；流写入阻塞达 10 秒时，RPC 停止。
不支持：--print/-p、Pi 的 JSON 事件模式、全屏模式、@file、--api-key、--models、--fork、--export、扩展和提示词模板。
`, version, config.DefaultToolsCSV(), usageCLICommand, usageCLIProviderIDs) + profileHelpChinese
}

func Run(args []string, version string) error {
	if len(args) > 0 && args[0] == "usage" {
		// Let a closed stdout or stderr return a write error instead of
		// terminating the process before the command can report exit 1.
		brokenPipe := make(chan os.Signal, 1)
		signal.Notify(brokenPipe, syscall.SIGPIPE)
		defer signal.Stop(brokenPipe)
		return runUsageCLI(args[1:], os.Stdout, os.Stderr, session.AgentDir(), config.LoadModels, nil)
	}
	if handled, err := runMCPCLI(args, version, os.Stdout, os.Stderr); handled {
		return err
	}
	o, _, err := Parse(args)
	if err != nil {
		if o.Mode == "worker" {
			// An internal worker invocation must not load the user profile
			// for its CLI diagnostics. Worker language comes from start.
			return err
		}
		return displayCLIError(offlineOutputLanguage(o.Language), err)
	}
	if o.Version {
		// The release number alone cannot tell two builds apart, so the report adds
		// the VCS stamp Go embeds in the binary and the toolchain it was built with.
		for _, line := range buildinfo.Read(version).Lines() {
			fmt.Println(line)
		}
		return nil
	}
	if o.Help {
		_, err := io.WriteString(os.Stdout, localizedHelpText(version, offlineOutputLanguage(o.Language)))
		return err
	}
	if o.ListModels {
		return listAvailableModels(os.Stdout, session.AgentDir(), o.ListModelsFilter, offlineOutputLanguage(o.Language))
	}
	if o.Docs {
		return printDocs(os.Stdout, o.DocsTopic)
	}
	if o.Mode == "worker" {
		return runSubagentWorkerMode()
	}
	if o.Mode == "rpc" {
		return runRPC(o, version)
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return startupError(offlineOutputLanguage(o.Language), "startup.no-terminal")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	profile := startProfile(cwd, false)
	defer profile.stop()
	tty, _, err := terminal.Acquire()
	if err != nil {
		return err
	}
	var waitMCPRuntime *runtime
	defer func() {
		if waitMCPRuntime != nil {
			waitMCPRuntime.waitMCP(30 * time.Second)
		}
	}()
	defer tty.Restore()
	console := terminal.NewConsole(os.Stdin, os.Stdout)
	defer console.Close()
	signals := make(chan os.Signal, 8)
	signal.Notify(signals, handledSignals()...)
	defer signal.Stop(signals)
	lifecycle := &terminalLifecycle{tty: tty, console: console, signals: signals}
	agentDir := session.AgentDir()
	userPath := filepath.Join(agentDir, "settings.json")
	userSettings, err := config.LoadSettings(userPath, "", false)
	if err != nil {
		return err
	}
	bootstrap := console.GetPresentation()
	bootstrap.Language = effectivePromptLanguage(o, userSettings.Settings)
	console.SetPresentation(bootstrap)
	preparedStore, missingCwd, err := prepareSessionFile(o, bootstrap.Language)
	if err != nil {
		return err
	}
	if missingCwd {
		target, err := confirmationTarget(preparedStore)
		if err != nil {
			return err
		}
		confirmed, err := confirmMissingSessionCwd(console, lifecycle, preparedStore.Cwd(), cwd)
		if err != nil || !confirmed {
			return err
		}
		// Reopen through the original path so a symlink remains a symlink
		// for TryLock. Confirmation belongs only to the displayed workspace.
		reopened, err := session.OpenFile(o.SessionPath, cwd, !o.NoSession)
		if err != nil {
			return err
		}
		reopenedTarget, err := confirmationTarget(reopened)
		if err != nil {
			return err
		}
		if reopenedTarget != target ||
			reopened.Header().ID != preparedStore.Header().ID ||
			reopened.Header().Cwd != preparedStore.Header().Cwd {
			return startupError(bootstrap.Language, "cwd.session-changed")
		}
		preparedStore = reopened
	} else if preparedStore != nil {
		cwd = preparedStore.Cwd()
	}
	projectPath := filepath.Join(cwd, ".pi", "settings.json")
	themeMode := pitheme.DetectColorMode(userSettings.Settings.TerminalTrueColor, envMap(), goruntime.GOOS)
	colorAppearance := pitheme.DetectTerminalAppearance(pitheme.TerminalColors{}, "", os.Getenv("COLORFGBG"))
	userCatalog := pitheme.LoadCatalog(themeCatalogOptions(userSettings.Settings, o, agentDir, cwd, false, themeMode))
	userTheme, _, _ := resolveThemeSnapshot(userCatalog, selectedThemeSetting(userSettings.Settings, o), colorAppearance, pitheme.TerminalColors{}, 0, themeMode)
	_, noColor := os.LookupEnv("NO_COLOR")
	console.SetPresentation(terminal.PresentationSnapshot{Language: bootstrap.Language, WorkingDirectory: cwd, HomeDirectory: os.Getenv("HOME"), Theme: userTheme, NoColor: noColor, Display: presentationDisplay(userSettings.Settings)})
	trust, err := resolveProjectTrust(o, cwd, agentDir, userSettings.Settings, console, lifecycle)
	if err != nil {
		return err
	}
	consent := trust.allowsResources()
	loaded := userSettings
	if consent {
		if loaded, err = config.LoadProjectSettings(userSettings, projectPath); err != nil {
			return err
		}
	}
	st := loaded.Settings
	language := effectivePromptLanguage(o, st)
	themeMode = pitheme.DetectColorMode(st.TerminalTrueColor, envMap(), goruntime.GOOS)
	themeCatalog := pitheme.LoadCatalog(themeCatalogOptions(st, o, agentDir, cwd, consent, themeMode))
	themeSetting := selectedThemeSetting(st, o)
	activeTheme, activeThemeName, themeFallback := resolveThemeSnapshot(themeCatalog, themeSetting, colorAppearance, pitheme.TerminalColors{}, 0, themeMode)
	console.SetPresentation(terminal.PresentationSnapshot{Language: language, WorkingDirectory: cwd, HomeDirectory: os.Getenv("HOME"), Theme: activeTheme, NoColor: noColor, Display: presentationDisplay(st)})
	web, webDiagnostics := loadWebAccess()
	defer web.CloseIdle()
	o, models, resources, store, err := activateSessionWithStore(o, cwd, agentDir, &st, consent, console, lifecycle, preparedStore, web)
	if errors.Is(err, errStartupCancelled) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := store.TryLock(); err != nil {
		return err
	}
	r := &runtime{
		store: store, version: version, options: o, settings: st, models: models, agentDir: agentDir, web: web,
		skills: resources.skills, prompt: resources.prompt, sections: resources.sections, subagentContext: resources.instructions,
		live:         newLiveConfig(),
		themeCatalog: themeCatalog, theme: activeTheme, themeSetting: themeSetting, themeName: activeThemeName,
		themeMode: themeMode, themeColors: pitheme.TerminalColors{}, themeAppearance: colorAppearance,
		themeFallback: themeFallback, themeDiagnostics: themeCatalog.Diagnostics(), projectTrust: trust,
		loops: loop.NewController(store),
		ac:    ac.NewController(),
	}
	defer func() {
		r.closeBridge()
		r.store.Unlock()
		if r.prov != nil {
			r.prov.CloseIdle()
		}
	}()
	if err := r.restore(); err != nil {
		return err
	}
	r.publishLive()
	if err := r.loops.Reconstruct(); err != nil {
		return err
	}
	if o.Name != "" {
		if _, err := r.store.AppendSessionInfo(o.Name); err != nil {
			return startupError(language, "session.set-name", err)
		}
	}
	r.startMCP()
	waitMCPRuntime = r
	r.tty, r.lifecycle, r.signals = tty, lifecycle, signals
	r.queryTerminalColors(console, 100*time.Millisecond)
	console.SetDeferDraw(true)
	startupOut := terminal.RawOutput{W: console}
	writeThemeDiagnostics(startupOut, language, r.themeDiagnostics, r.themeFallback)
	for _, line := range webDiagnosticsLines(language, webDiagnostics) {
		fmt.Fprintln(startupOut, terminal.Sanitize(line))
	}
	if !st.QuietStartup {
		hint := startupText(language, "banner.hint")
		if language == config.LanguageChinese {
			hint = terminal.FitHint(console.StatusWidth(), hint, startupText(language, "banner.hint-short"), "/")
		}
		for _, line := range terminal.PsiBanner(version, hint, console.StatusWidth(), r.theme, noColorEnvironment()) {
			fmt.Fprintln(startupOut, line)
		}
		writeSkillDiagnostics(startupOut, language, resources.diagnostics)
	}
	if r.authErr != nil {
		text := r.authFailureText()
		if !st.QuietStartup {
			text = r.localized("notice.auth-offline-suffix", text)
		}
		for _, line := range r.noticeRows(terminal.NoticeWarning, text, 80) {
			fmt.Fprintln(startupOut, line)
		}
	}
	r.refreshPresentation(console)
	r.profile = profile
	return r.repl(console)
}

// newlineRun matches Pi's /name normalization: consecutive CR/LF runs collapse to one space.
var newlineRun = regexp.MustCompile(`[\r\n]+`)

// liveConfig is the mutable request configuration a running loop reads at
// each turn boundary. The TUI goroutine writes it and the run goroutine
// reads it. It is held by pointer because the runtime is copied by value.
type liveConfig struct {
	mu       sync.RWMutex
	live     agent.LiveSettings
	models   *config.ModelsFile // Immutable after load.
	subagent subagentProfile
}

func newLiveConfig() *liveConfig { return &liveConfig{} }

func (c *liveConfig) publish(live agent.LiveSettings, models *config.ModelsFile, subagent subagentProfile) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.live, c.models, c.subagent = live, models, subagent
}

func (c *liveConfig) publishModels(models *config.ModelsFile) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.models = models
}

func (c *liveConfig) snapshot() (agent.LiveSettings, *config.ModelsFile) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.live, c.models
}

type runtime struct {
	profile          *runProfile
	store            *session.Store
	version          string
	reg              *tools.Registry
	options          Options
	settings         config.Settings
	models           *config.ModelsFile
	skills           []skills.Skill
	prompt, agentDir string
	sections         []config.PromptSection
	subagentContext  []subagentContextFile
	researchers      *subagentController
	ov               config.StartupOverrides
	cfg              agent.Config
	prov             provider.Provider
	web              *webaccess.Client
	authErr          error
	// openAITransport, openAIBind, and openAIBrowser are test seams for the
	// interactive ChatGPT sign-in. All three stay nil in production: the
	// default HTTP client, the fixed loopback listener, and the platform
	// browser launcher. Tests supply fakes so the full sign-in path runs
	// without a browser or network access.
	openAITransport http.RoundTripper
	openAIBind      func() (net.Listener, error)
	openAIBrowser   func(context.Context, string) error
	// openAIRename pauses the credential commit in tests. Nil in production.
	openAIRename func(string, string) error
	// codexTransport, codexBind, codexBrowser, and codexRename are the same
	// seams for the interactive OpenAI Codex sign-in. They keep the two
	// OAuth grants separate.
	codexTransport http.RoundTripper
	codexBind      func(string) (net.Listener, error)
	codexBrowser   func(context.Context, string) error
	codexRename    func(string, string) error
	codexWait      func(context.Context, time.Duration) error
	codexLogin     *oauthLoginSession // non-nil while the Codex panel owns the editor
	// live holds the mutable request configuration a running loop reads at
	// each turn boundary. It is a pointer because the runtime is copied by
	// value.
	live *liveConfig
	// quotaAuthOverride marks a configured Authorization header or
	// authHeader. It hides quota UI without changing inference behavior.
	quotaAuthOverride bool
	// quotaCheck is the Codex test seam. Nil uses the read-only Codex
	// credential and private HTTP path.
	quotaCheck        quotaCheck
	planQuotaCheck    func(context.Context, string, string, time.Time) provider.QuotaUsageResult
	usageBalanceCheck quotaCheck
	// codexQuotaSuccessDelay and codexQuotaRendered are test seams for
	// deterministic scheduling and footer observations. Nil keeps production
	// behavior.
	codexQuotaSuccessDelay func(float64) time.Duration
	codexQuotaRendered     func(string)
	// usageDeadline and usageObserved are manual-report seams. Nil uses the
	// ten-second lookup timer; the observer sees every completed row and
	// whether the REPL printed it.
	usageDeadline func() <-chan time.Time
	usageObserved func(usageReport, bool)
	// usagePanel is the REPL-owned read-only view. It is drawn in the editor
	// region and never written to the transcript or model context.
	usagePanel           *usageView
	usagePlanCheck       func(context.Context, string, string, time.Time) provider.QuotaUsageResult
	usageDiscover        func(context.Context, []usageCapture) ([]string, usageReason)
	usageDetailTransport http.RoundTripper // nil in production: use the bounded usage transport
	// contextPanel is the read-only context breakdown drawn in the editor
	// region. It never writes to the transcript or model context.
	contextPanel *contextView
	// quota is REPL-owned quota state. It is nil outside an active REPL.
	quota *quotaOwner
	// quotaInstall records the inference client that configure installed so
	// usage requests can compare the current route and key fingerprint without
	// retaining the key itself.
	quotaInstall             quotaInstallation
	generation               int64
	state                    State
	bridge                   *pibridge.Client
	bridgeTried              bool
	selector                 *Selector
	settingsPicker           *terminal.SettingsPicker
	login                    *loginPrompt
	suppressPaste            bool // discard a masked login paste through PasteEnd, even after sign-in settles
	selectorDraft            string
	selectorCursor           int
	selectorRestoreOnSuccess bool
	modelThinkingTarget      string
	tty                      *terminal.Term
	lifecycle                *terminalLifecycle
	signals                  chan os.Signal
	footerKey                string
	footerSnapshot           terminal.PresentationSnapshot
	outputRate               *event.OutputRate // last completed request rate; stays until the model, tier or session changes
	liveRate                 *event.OutputRate // current streaming estimate; expires after the rate window
	gitBranchDir             string            // working directory the branch cache was built for
	gitHeadFile              string            // HEAD file of the enclosing work tree
	gitHeadFound             bool              // whether a HEAD file was found
	gitBranchKey             string            // cache key of the last read HEAD file
	gitBranchValue           string            // branch name of the last read HEAD file
	contextTokens            float64
	contextWindow            float64
	// Bridge compact readiness, mirrored from loop-owned state.
	compactActive  bool
	compactPending bool
	// Native reload fence state. contextRev counts every user message and
	// compaction boundary; reloadPending latches one admitted reload;
	// reloadHigh is the highest reload id observed.
	contextRev    uint64
	reloadPending bool
	reloadHigh    uint64
	queuedInputs  func() int
	bridgeWork    func() bool
	// Bridge recovery holds verified structured input that was admitted but
	// never became durable. It is never replayed automatically; inFlight is
	// the one admitted prompt waiting for RunStart to prove its append.
	recovery             []agent.UserInput
	initialMessages      []string // Positional prompts belong to the startup session.
	queuedTextRecovery   []string // Editor text retained until explicit /dequeue.
	reloadInputBytes     uint64   // Original image bytes retained after RunStart clears inFlight.
	inFlight             *agent.UserInput
	recoveryNotify       func(string)
	themeCatalog         *pitheme.Catalog
	theme                *pitheme.Theme
	themeSetting         string
	themeName            string
	themeMode            pitheme.ColorMode
	themeColors          pitheme.TerminalColors
	themeColorsReceived  bool
	themeColorCollector  *terminalColorCollector
	themeAppearance      string
	themeFallback        string
	themeDiagnostics     []pitheme.Diagnostic
	projectTrust         projectTrustDecision
	mcpAccount           *mcpAccount
	mcpEnabled           bool
	mcpEditResults       chan mcpManagementResult
	mcpEditPending       bool
	mcpPreferenceWarning string
	// mcpPanelEntered is a one-shot test seam run on the list's input
	// goroutine after entry. Nil in production.
	mcpPanelEntered     func()
	loops               *loop.Controller
	ac                  *ac.Controller
	cancelACEndTurn     func()
	reportedColorScheme string
	// activeTools holds the running calls of the current batch in start
	// order. Parallel batches keep several; the live row shows the newest.
	activeTools []activeTool
	timerFrames int
	eventFrames int
	// skillExpanded is the in-memory Ctrl+O state. A restart starts collapsed.
	skillExpanded bool
	// modelSyncHook is a test seam for gating the settlement boundary after
	// the final queue read. Nil in production.
	modelSyncHook func()
	// shellRunner is the per-runtime editor shell seam. Nil uses the shared
	// BashTool runner; tests replace it before the REPL starts.
	shellRunner shellRunFunc
	shellActive bool
}

// activeTool is one running tool call tracked by call ID.
type activeTool struct {
	name     string
	callID   string
	summary  event.ToolSummary
	progress *event.WebProgress
}

// busySkillRefused reports whether a busy native skill submission must restore
// the draft instead of queueing. The active loop is required but its Running()
// state is not: startup and settlement windows keep the loop and deliver late
// queues. A cancelled or exiting run has no queue consumer.
func (r *runtime) busySkillRefused(loop *agent.Loop, cancel context.CancelFunc, exiting bool) bool {
	return loop == nil || cancel == nil || exiting || r.state == StateCancelling || r.store == nil || r.store.WriteError() != nil
}

// liveToolRow renders the newest active call's running row. A parallel
// batch shows the latest start; settled rows still print in call order.
func (r *runtime) liveToolRow(console *terminal.Console) (string, bool) {
	if len(r.activeTools) == 0 {
		return "", false
	}
	active := r.activeTools[len(r.activeTools)-1]
	return terminal.FormatToolRowWithDisplay(active.summary, active.name, "running", console.StatusWidth(), noColorEnvironment(), presentationDisplay(r.settings), r.theme), true
}

// liveToolCard reports the newest active web call's structured card. Web
// calls use the card even without display data, so a restored or malformed
// call still gets its truthful title instead of the fallback summary.
func (r *runtime) liveToolCard() (terminal.ConsoleToolCard, bool) {
	if len(r.activeTools) == 0 {
		return terminal.ConsoleToolCard{}, false
	}
	active := r.activeTools[len(r.activeTools)-1]
	if active.summary.Web == nil && !event.IsWebTool(active.name) {
		return terminal.ConsoleToolCard{}, false
	}
	card := terminal.ConsoleToolCard{Name: active.name, State: "running", Progress: active.progress}
	if active.summary.Web != nil {
		card.Web = *active.summary.Web
	}
	return card, true
}

// syncLiveTool moves the newest active call into the composed tail. Web calls
// own a card; every other tool keeps the one-row status.
func (r *runtime) syncLiveTool(console *terminal.Console) {
	if card, ok := r.liveToolCard(); ok {
		console.SetToolCardNoDraw(card)
		return
	}
	if row, ok := r.liveToolRow(console); ok {
		console.SetToolRowNoDraw(row)
		return
	}
	console.ClearToolRow()
}

// applyWebProgress stores a transient snapshot on the matching active call.
// The generation check runs in applyEvent; this also requires the active
// session and a matching call. Older phases and regressing counts are
// discarded, and only the newest active call owns the live fragment.
func (r *runtime) applyWebProgress(console *terminal.Console, ev event.Event) {
	if ev.Progress == nil || r.state == StateCancelling || r.store == nil {
		return
	}
	if ev.SessionID != "" && ev.SessionID != r.store.Header().ID {
		return
	}
	index := -1
	for i := range r.activeTools {
		if r.activeTools[i].callID == ev.ToolCallID {
			index = i
			break
		}
	}
	if index < 0 {
		return
	}
	if previous := r.activeTools[index].progress; previous != nil {
		if webPhaseRank(ev.Progress.Phase) < webPhaseRank(previous.Phase) {
			return
		}
		if ev.Progress.Phase == previous.Phase && ev.Progress.Completed < previous.Completed {
			return
		}
	}
	update := *ev.Progress
	r.activeTools[index].progress = &update
	if index != len(r.activeTools)-1 {
		// A sibling still owns the live fragment; keep this snapshot for
		// when it becomes the newest call.
		return
	}
	r.syncLiveTool(console)
	console.Draw()
}

// webPhaseRank orders the web partial phases so a late worker cannot move the
// card back to an earlier operation.
func webPhaseRank(phase string) int {
	switch phase {
	case "fetching pages":
		return 2
	case "searching", "fetching page", "fetching URLs":
		return 1
	}
	return 0
}

// inputMode selects admission behavior for one run. Prompt and compaction keep
// the existing submission path; bump retries without a user message.
type inputMode int

const (
	inputPrompt inputMode = iota
	inputCompact
	inputCompactResume
	inputCompactEndTurn
	inputBump
	inputListClarification
)

// manualCompactReservation is one admitted manual compaction. The focus is
// captured at admission; started distinguishes the outgoing run that is being
// cancelled from the compaction worker that actually summarizes.
type manualCompactReservation struct {
	focus            string
	resumeUnfinished bool
	mini             bool
	started          bool
	cancelled        bool
}

func (r *runtime) listPaused() bool {
	if r.loops == nil {
		return false
	}
	_, reason := r.loops.Snapshot().ListPause()
	return reason != ""
}

func listPauseNotice(reason string) string {
	return "List loop paused: " + terminal.SanitizeStatusRow(reason) + ". Send an ordinary reply from the idle editor to resume, or use /loop-stop."
}

// Unlike a hidden iteration prompt, a list completion is a terminal notice.
// Only exclude that tip: later messages in the same session can need a retry.
func (r *runtime) unfinishedTurn(flat []session.AgentMessage) bool {
	if r.loops != nil && r.loops.Snapshot().ListComplete() {
		last := session.LastConversationalMessage(flat)
		if last != nil && last.Custom != nil && last.Custom.CustomType == loop.CompleteMessageType {
			return false
		}
	}
	return session.CanBump(flat)
}

// checkBump reports whether an interactive bump may start. Sticky storage and
// auth errors take precedence over a generic non-idle refusal. When
// requireUnfinished is true the unfinished-turn eligibility check applies;
// explicit commands bypass only that check and keep all safety checks. The
// durable file is checked only after eligibility when required, so an empty
// Enter on a completed session never reads the whole file.
func (r *runtime) checkBump(unavailable bool, requireUnfinished bool) error {
	if err := r.store.WriteError(); err != nil {
		r.state = StateStorageBlocked
		return fmt.Errorf("storage blocked: %w", err)
	}
	if r.authErr != nil {
		return r.authErr
	}
	if r.state == StateStorageBlocked {
		return errors.New("storage is blocked; open a checked copy or /new")
	}
	if unavailable || r.listPaused() || r.selector != nil || r.settingsPicker != nil || r.compactActive || r.compactPending || r.state != StateIdle {
		return agent.ErrNotBumpable
	}
	proj, err := r.store.Projection()
	if err != nil {
		return err
	}
	if requireUnfinished && !r.unfinishedTurn(proj.Flat) {
		return agent.ErrNotBumpable
	}
	if err := session.CheckContinuable(proj.Flat, proj.Entries); err != nil {
		return err
	}
	if err := r.store.CheckWritable(); err != nil {
		r.state = StateStorageBlocked
		return fmt.Errorf("storage blocked: %w", err)
	}
	return nil
}

// pickerCloseState computes the UI state after a picker closes. While a run
// is active the underlying run state (waiting, cancelling, compacting) is
// preserved; otherwise storage failures surface as blocked, offline stays
// offline, and idle is restored.
func (r *runtime) pickerCloseState(busy bool, runOutcome string, current State) State {
	if busy {
		return current
	}
	if runOutcome == event.OutcomeUnsaved || r.store.WriteError() != nil {
		return StateStorageBlocked
	}
	if r.authErr != nil {
		return StateOffline
	}
	return StateIdle
}

func (r *runtime) restore() error {
	state, err := r.store.ModelState()
	if err != nil {
		return err
	}
	thinking := ""
	if r.store.EntryCount() > 0 {
		thinking = state.ThinkingLevel
	}
	ov := config.ResolveStartup(r.options.Provider, r.options.Model, r.options.Thinking, r.options.SessionDir, r.options.NoSession,
		state.Provider, state.ModelID, thinking, r.settings, os.Getenv("PI_CODING_AGENT_SESSION_DIR"))
	if ov.Provider == "" {
		ov.Provider = "anthropic"
	}
	if err := r.configure(ov); err != nil {
		if r.options.Provider == "" && r.options.Model == "" && r.options.Thinking == "" && (containsUnsupported(err) || containsNoModel(err)) {
			if r.prov != nil {
				r.prov.CloseIdle()
			}
			r.ov, r.authErr, r.prov, r.reg = ov, err, nil, nil
			r.cfg = agent.Config{Model: provider.ModelMeta{ID: ov.Model, Provider: ov.Provider}, Thinking: ov.Thinking}
			return nil // unsupported imported selections still have readable history
		}
		return err
	}
	return nil
}

func providerModel(providerID string, meta config.ModelMeta) provider.ModelMeta {
	forceAdaptive, _, _ := meta.Compat.Bool("forceAdaptiveThinking")
	midConvoEffort, _, _ := meta.Compat.Bool("supportsMidConvoEffort")
	allowEmptySignature, _, _ := meta.Compat.Bool("allowEmptySignature")
	return provider.ModelMeta{ID: meta.ID, API: meta.API, Provider: providerID, BaseURL: meta.BaseURL, MaxTokens: meta.MaxTokens, ContextWindow: meta.ContextWindow, Reasoning: meta.Reasoning, InputImage: meta.InputImage, ThinkingLevelMap: meta.ThinkingLevelMap, AdaptiveThinking: forceAdaptive, MidConvoEffort: midConvoEffort, AllowEmptySignature: allowEmptySignature, Compat: meta.Compat, Custom: meta.Custom}
}

func (r *runtime) configure(ov config.StartupOverrides) error {
	meta, err := r.models.SelectModel(ov.Provider, ov.Model)
	if err != nil {
		return err
	}
	ov.Model = meta.ID
	ov.Thinking = config.ResolveThinkingLevel(r.settings, ov.Provider, meta.ID, ov.Thinking, ov.ThinkingExplicit)
	if ov.Thinking == "" {
		ov.Thinking = "off"
	}
	pm := providerModel(ov.Provider, meta)
	// Pi clamps the thinking level to the model capabilities whenever the
	// model or the level changes, so a model that does not advertise the
	// current level takes the nearest level it supports.
	ov.Thinking = provider.ClampThinkingLevel(pm, ov.Thinking)
	language := effectivePromptLanguage(r.options, r.settings)
	cfg := agent.Config{Model: pm, Thinking: ov.Thinking, Tools: r.selectedToolDefinitions(language), System: r.prompt, Sections: r.sections, Language: language,
		AutoCompact: r.settings.Compaction.Enabled, ReserveTokens: r.settings.Compaction.ReserveForModel(ov.Provider, ov.Model), KeepRecentTokens: r.settings.Compaction.KeepRecentTokens,
		EvictToolResults: r.settings.Compaction.EvictToolResults, KeepRecentToolResults: r.settings.Compaction.KeepRecentToolResults,
		RetryAttempts: r.settings.MaxRetries, RetryBaseDelayMs: r.settings.RetryBaseDelayMs,
		RetryMaxAgentDelayMs: r.settings.RetryMaxAgentDelayMs, ServiceTier: r.currentServiceTier()}
	// The display hook is interactive-only: RPC keeps its config and the
	// model-facing messages unchanged.
	if r.web != nil {
		cfg.WebDisplay = r.web.DisplayCall
	}
	if _, err := provider.BuildRequest(provider.Request{Model: pm, Thinking: ov.Thinking}); err != nil {
		return err
	}
	headers := map[string]string{}
	for name, value := range meta.Headers {
		resolved, err := config.ResolveCredential(value)
		if err != nil {
			return fmt.Errorf("provider header %s: %w", name, err)
		}
		headers[name] = resolved
	}
	// Quota eligibility treats any Authorization header entry, even an
	// empty one, and a configured authHeader as an override. This is a
	// quota-only flag; request headers keep their existing behavior.
	quotaAuthOverride := meta.AuthHeader
	if configured, ok := r.models.Providers[ov.Provider]; ok && configured.AuthHeader {
		quotaAuthOverride = true
	}
	for name := range meta.Headers {
		if strings.EqualFold(name, "Authorization") {
			quotaAuthOverride = true
			break
		}
	}
	authPath := filepath.Join(r.agentDir, "auth.json")
	idle := time.Duration(max(r.settings.HTTPIdleTimeoutMs, 0)) * time.Millisecond
	keyInput, allowMissing := apiKeyPolicy(ov.Provider, meta, r.models.Providers[ov.Provider])
	var installation quotaInstallation
	resolveAPIKey := func() (string, error) {
		key, _, err := provider.SelectProviderAPIKeyInput(envMap(), authPath, ov.Provider, keyInput)
		// Bind the manual lookup to the installed client without retaining another key copy.
		if err == nil && usageSupported(ov.Provider) && key != "" {
			installation = quotaInstallation{provider: ov.Provider, model: ov.Model, api: meta.API, base: strings.TrimRight(meta.BaseURL, "/"), keySHA: sha256.Sum256([]byte(key)), hasKey: true}
			if ov.Provider == "deepseek" {
				installation.configuredKeySHA = sha256.Sum256([]byte(keyInput.Value))
			}
		}
		if allowMissing && missingAPIKey(err) {
			return "", nil
		}
		return key, err
	}
	var client provider.Provider
	var authErr error
	// authHeader adds the resolved key as a bearer header, the way Pi composes
	// a provider that declares authHeader.
	applyAuthHeader := func(key string, credentialErr error) {
		if !meta.AuthHeader || credentialErr != nil {
			return
		}
		if strings.TrimSpace(key) == "" {
			authErr = fmt.Errorf("provider %q requests authHeader but has no resolved API key", ov.Provider)
			return
		}
		headers["Authorization"] = "Bearer " + key
	}
	switch meta.API {
	case "openai-codex-responses":
		if meta.APIKey != "" {
			return fmt.Errorf("openai-codex uses the OAuth login in auth.json, not models.json API keys")
		}
		codex := provider.NewCodexClient(meta.BaseURL, authPath, r.settings.MaxRetries, idle)
		codex.Headers, codex.SessionID = headers, r.store.Header().ID
		authErr = codex.Auth.Check()
		client = codex
	case "anthropic-messages":
		key, err := resolveAPIKey()
		authErr = err
		applyAuthHeader(key, err)
		anthropic := provider.NewClient(meta.BaseURL, key, r.settings.MaxRetries, idle)
		anthropic.Headers = headers
		anthropic.SessionID = r.store.Header().ID
		client = anthropic
	case "openai-completions":
		key, err := resolveAPIKey()
		authErr = err
		applyAuthHeader(key, err)
		completions := provider.NewCompletionsClient(meta.BaseURL, key, r.settings.MaxRetries, idle)
		completions.Headers = headers
		completions.SessionID = r.store.Header().ID
		client = completions
	case "google-generative-ai":
		key, err := resolveAPIKey()
		authErr = err
		applyAuthHeader(key, err)
		google := provider.NewGoogleClient(meta.BaseURL, key, r.settings.MaxRetries, idle)
		google.Headers = headers
		google.SessionID = r.store.Header().ID
		client = google
	case "openai-responses":
		if ov.Provider == "openai" && !meta.Custom {
			// Built-in OpenAI resolves its bearer per attempt so a
			// subscription login can refresh at submit. The dynamic
			// bearer is never frozen through applyAuthHeader. Redirects
			// are refused on a local client copy so a subscription token
			// can never follow a redirect off the official endpoint.
			responses := provider.NewResponsesClient(meta.BaseURL, "", r.settings.MaxRetries, idle)
			unredirected := *responses.HTTP
			unredirected.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			if r.openAITransport != nil {
				unredirected.Transport = r.openAITransport
			}
			responses.HTTP = &unredirected
			responses.Headers = headers
			responses.SessionID = r.store.Header().ID
			openAI := &provider.OpenAIAuth{Path: authPath, HTTP: responses.HTTP, Env: envMap(), ConfiguredKey: keyInput}
			authErr = openAI.CheckForEndpoint(responses.BaseURL)
			if allowMissing && missingAPIKey(authErr) {
				authErr = nil
			}
			// The endpoint is pinned at configuration: an earlier Check
			// is never authority to send after the entry changes.
			base := responses.BaseURL
			responses.ResolveAuth = func(ctx context.Context) (string, error) {
				return openAI.GetForEndpoint(ctx, base)
			}
			client = responses
			break
		}
		key, err := resolveAPIKey()
		authErr = err
		applyAuthHeader(key, err)
		responses := provider.NewResponsesClient(meta.BaseURL, key, r.settings.MaxRetries, idle)
		responses.Headers = headers
		responses.SessionID = r.store.Header().ID
		client = responses
	case "mistral-conversations":
		key, err := resolveAPIKey()
		authErr = err
		applyAuthHeader(key, err)
		mistral := provider.NewMistralClient(meta.BaseURL, key, r.settings.MaxRetries, idle)
		mistral.Headers = headers
		mistral.SessionID = r.store.Header().ID
		client = mistral
	default:
		return fmt.Errorf("unsupported provider API %q", meta.API)
	}
	cfg.Model.AllowMissingAPIKey = allowMissing
	if r.prov != nil {
		r.prov.CloseIdle()
	}
	r.ov, r.cfg, r.prov, r.authErr = ov, cfg, client, authErr
	r.quotaAuthOverride = quotaAuthOverride
	if installation.hasKey {
		installation.clientBase = installation.base
		// The Anthropic adapter removes a final /v1. Keep both identities.
		if anthropic, ok := client.(*provider.Client); ok {
			installation.clientBase = anthropic.BaseURL
		}
	}
	r.quotaInstall = installation
	r.reg = tools.NewRegistry(r.store.Cwd())
	r.reg.Bash.ShellPath = r.settings.ShellPath
	r.reg.Bash.ShellPrefix = r.settings.ShellPrefix
	r.reg.Read.BlockImages = !meta.InputImage
	return nil
}

func (r *runtime) compactionProvider(reference string, settings config.Settings) (provider.Provider, provider.ModelMeta, func(), error) {
	// Compaction runs on the agent goroutine. Read the live selection and
	// catalog together; a model picker refresh replaces the published catalog.
	live, models := r.live.snapshot()
	if live.AuthErr != nil {
		// Pi resolves the summarization request only when it summarizes: the
		// preparation runs first, so a session with nothing to compact never
		// needs credentials.
		return nil, provider.ModelMeta{}, nil, live.AuthErr
	}
	if reference == "" {
		return nil, provider.ModelMeta{}, nil, nil
	}
	parts := strings.SplitN(reference, "/", 2)
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		return nil, provider.ModelMeta{}, nil, fmt.Errorf("invalid compactor model %q; use provider/model", reference)
	}
	if parts[0] == live.Overrides.Provider && parts[1] == live.Overrides.Model {
		// Reuse the live client, but pin the explicit choice across both
		// requests of a split summary even if the active model changes.
		return live.Provider, live.Model, nil, nil
	}
	if models == nil {
		return nil, provider.ModelMeta{}, nil, fmt.Errorf("model catalog is unavailable")
	}
	next := live.Overrides
	next.Provider, next.Model, next.Thinking = parts[0], parts[1], "off"
	next.ThinkingExplicit = true
	// Only the client and model are needed. The REPL can replace its prompt
	// and sections while this run resolves a separate compactor.
	candidate := &runtime{store: r.store, models: models, settings: settings, agentDir: r.agentDir}
	if err := candidate.configure(next); err != nil {
		return nil, provider.ModelMeta{}, nil, fmt.Errorf("compactor model %s: %w", reference, err)
	}
	if candidate.authErr != nil {
		candidate.prov.CloseIdle()
		return nil, provider.ModelMeta{}, nil, fmt.Errorf("compactor model %s: %w", reference, candidate.authErr)
	}
	client, model := candidate.prov, candidate.cfg.Model
	return client, model, client.CloseIdle, nil
}

func envMap() map[string]string {
	m := map[string]string{}
	for _, kv := range os.Environ() {
		if i := strings.IndexByte(kv, '='); i >= 0 {
			m[kv[:i]] = kv[i+1:]
		}
	}
	return m
}

// prepareSessionFile resolves a file's workspace before project trust. An I/O
// failure on a network mount does not establish that the directory is missing.
func prepareSessionFile(o Options, language string) (store *session.Store, missingCwd bool, err error) {
	if o.SessionPath == "" {
		return nil, false, nil
	}
	if _, err := os.Stat(o.SessionPath); errors.Is(err, os.ErrNotExist) {
		// The argument may be an ID prefix. openSession resolves those later.
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	store, err = session.OpenFile(o.SessionPath, "", !o.NoSession)
	if err != nil {
		return nil, false, err
	}
	info, err := os.Stat(store.Cwd())
	if errors.Is(err, os.ErrNotExist) {
		return store, true, nil
	}
	if err != nil {
		return nil, false, startupError(language, "cwd.check", err)
	}
	return store, !info.IsDir(), nil
}

// Persistent stores already retain the resolved target. With --no-session,
// File returns the original spelling, which can still name a different file
// after confirmation if a symlink changed.
func confirmationTarget(store *session.Store) (string, error) {
	if store.Persistent() {
		return store.File(), nil
	}
	return filepath.EvalSymlinks(store.File())
}

func confirmMissingSessionCwd(console *terminal.Console, lifecycle *terminalLifecycle, sessionCwd, fallbackCwd string) (bool, error) {
	language := console.GetPresentation().Language
	picker := &terminal.ChoicePicker{
		RequireFullLabel: true,
		Language:         language,
		Title:            startupText(language, "cwd.missing"),
		Context:          startupText(language, "cwd.context", consentPath(sessionCwd), consentPath(fallbackCwd)),
		Hint:             startupText(language, "choice.confirm"),
		Options: []terminal.ChoiceOption{
			{Label: startupText(language, "cwd.continue")},
			{Label: startupText(language, "no"), Current: true},
		},
		Selected: 1,
	}
	selected, cancelled, err := runChoicePicker(console, lifecycle, picker)
	return !cancelled && selected == 0, err
}

// findSessionID resolves an exact session ID to its file: the canonical
// path first, then one legacy discovery pass. It returns an empty path
// when no existing session matches.
func findSessionID(dir, cwd, id string, discover func(string, string) ([]session.SessionInfo, error)) (string, error) {
	hit, err := session.FindExact(dir, cwd, id)
	if err != nil {
		return "", err
	}
	if hit != "" {
		return hit, nil
	}
	infos, err := discover(dir, cwd)
	if err != nil {
		return "", err
	}
	for _, info := range infos {
		if info.ID == id {
			return info.Path, nil
		}
	}
	return "", nil
}

func openSession(o Options, cwd, agentDir string, st config.Settings, ov config.StartupOverrides, console *terminal.Console, lifecycle *terminalLifecycle) (*session.Store, error) {
	dir := session.SessionDirOverride(ov.SessionDir, "", "", cwd, agentDir)
	persist := !ov.NoSession
	language := effectivePromptLanguage(o, st)
	// Pi --session-id semantics: use the current directory's existing
	// session with the ID, creating it otherwise.
	if o.SessionID != "" {
		path, err := findSessionID(dir, cwd, o.SessionID, workspaceSessions)
		if err != nil {
			return nil, err
		}
		if path != "" {
			store, err := session.OpenFile(path, cwd, persist)
			if err != nil {
				return nil, err
			}
			// The candidate may have been replaced between the header
			// probe and the full open. Recheck the opened identity.
			if store.Header().ID != o.SessionID || !session.SameDir(store.Header().Cwd, cwd) {
				return nil, startupError(language, "session.id-changed", consentPath(path), o.SessionID)
			}
			return store, nil
		}
		return session.New(session.OpenOptions{Cwd: cwd, SessionDir: dir, AgentDir: agentDir, Persist: persist, ID: o.SessionID})
	}
	if o.SessionPath != "" {
		path := o.SessionPath
		if _, err := os.Stat(path); os.IsNotExist(err) {
			if strings.ContainsAny(path, `/\\`) || strings.HasSuffix(path, ".jsonl") {
				return nil, err
			}
			infos, discoverErr := session.Discover(dir)
			if discoverErr != nil {
				return nil, discoverErr
			}
			var matches []session.SessionInfo
			for _, info := range infos {
				if strings.HasPrefix(info.ID, path) {
					matches = append(matches, info)
				}
			}
			switch len(matches) {
			case 0:
				return nil, startupError(language, "session.not-found", path, consentPath(dir))
			case 1:
				path = matches[0].Path
			default:
				return nil, startupError(language, "session.ambiguous", path)
			}
		} else if err != nil {
			return nil, err
		}
		return session.OpenFile(path, cwd, persist)
	}
	if o.Continue {
		store, err := session.Continue(cwd, dir, agentDir, persist)
		if errors.Is(err, session.ErrNoSessions) {
			return nil, cliDisplayError{text: startupText(language, "session.none-in", consentPath(dir)), cause: err}
		}
		return store, err
	}
	if o.Resume {
		infos, err := workspaceSessions(dir, cwd)
		if err != nil {
			return nil, err
		}
		if len(infos) == 0 {
			return nil, startupError(language, "session.none-in", consentPath(dir))
		}
		selector := NewSelector(infos, "")
		selector.Chinese = language == config.LanguageChinese
		selected, cancelled, err := runSessionPicker(console, lifecycle, selector)
		if err != nil {
			return nil, err
		}
		if cancelled || selected == nil {
			return nil, errStartupCancelled
		}
		return openSelectedSession(selected, cwd, persist, language)
	}
	return session.New(session.OpenOptions{Cwd: cwd, SessionDir: dir, AgentDir: agentDir, Persist: persist})
}

// Both resume pickers show metadata before opening the transcript. Do not
// activate a different session or workspace if the file changed in between.
func openSelectedSession(selected *session.SessionInfo, cwd string, persist bool, language string) (*session.Store, error) {
	store, err := session.OpenFile(selected.Path, cwd, persist)
	if err != nil {
		return nil, err
	}
	header := store.Header()
	if header.ID != selected.ID || header.Cwd != selected.Cwd || !session.SameDir(header.Cwd, cwd) {
		return nil, startupError(language, "session.selection-changed")
	}
	return store, nil
}

func workspaceSessions(dir, cwd string) ([]session.SessionInfo, error) {
	infos, err := session.Discover(dir)
	if err != nil {
		return nil, err
	}
	var mine []session.SessionInfo
	for _, info := range infos {
		if session.SameDir(info.Cwd, cwd) {
			mine = append(mine, info)
		}
	}
	return mine, nil
}

// discoverAll returns every matching workspace session with bounded metadata only.
// Transcript bodies are never loaded for listing (P2-039).
func discoverAll(dir, cwd string) ([]session.SessionInfo, error) { return workspaceSessions(dir, cwd) }

func agentMessageUser(text string) session.AgentMessage {
	return session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: text}}
}

func containsUnsupported(err error) bool {
	if err == nil {
		return false
	}
	message := err.Error()
	return containsStr(message, "unsupported") ||
		containsStr(message, "unavailable:") ||
		containsStr(message, "does not support thinking")
}

func containsNoModel(err error) bool {
	return err != nil && (containsStr(err.Error(), "needs explicit metadata") || containsStr(err.Error(), "needs an explicit model selection"))
}

func containsStr(hay, needle string) bool {
	if len(hay) < len(needle) {
		return false
	}
	for i := 0; i+len(needle) <= len(hay); i++ {
		if hay[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	r := []rune(s)
	if len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return s
}

func (r *runtime) adoptConfiguration(candidate *runtime) {
	if r.prov != nil {
		r.prov.CloseIdle()
	}
	r.ov, r.cfg, r.prov, r.authErr, r.reg = candidate.ov, candidate.cfg, candidate.prov, candidate.authErr, candidate.reg
	r.quotaAuthOverride = candidate.quotaAuthOverride
	r.quotaInstall = candidate.quotaInstall
}

// publishLive stores the mutable request configuration that a running loop
// reads at its next turn boundary.
func (r *runtime) publishLive() {
	if r.live == nil {
		return
	}
	r.live.publish(r.requestSettings(), r.models, r.subagentProfile())
}

func (r *runtime) requestSettings() agent.LiveSettings {
	return agent.LiveSettings{
		Provider:              r.prov,
		Overrides:             r.ov,
		Model:                 r.cfg.Model,
		Thinking:              r.cfg.Thinking,
		AutoCompact:           r.cfg.AutoCompact,
		ReserveTokens:         r.cfg.ReserveTokens,
		KeepRecentTokens:      r.cfg.KeepRecentTokens,
		EvictToolResults:      r.cfg.EvictToolResults,
		KeepRecentToolResults: r.cfg.KeepRecentToolResults,
		AuthErr:               r.authErr,
		ServiceTier:           r.currentServiceTier(),
	}
}

// commitSelection orders a durable selection change and its publication with
// the agent's metadata sync. Keep provider preparation and retirement outside
// this lock; the worker only needs the published request settings.
func (r *runtime) commitSelection(next agent.LiveSettings, persist func() error) error {
	if r.live == nil {
		return persist()
	}
	r.live.mu.Lock()
	defer r.live.mu.Unlock()
	if err := persist(); err != nil {
		return err
	}
	r.live.live = next
	return nil
}

func (r *runtime) selectModel(candidate *runtime) error {
	next := candidate.requestSettings()
	err := r.commitSelection(next, func() error {
		state, err := r.store.ModelState()
		if err != nil {
			return err
		}
		if _, err := r.store.AppendModelChange(next.Model.ProviderID(), next.Model.ID); err != nil {
			return err
		}
		// A model change can also resolve a different thinking level. Save
		// it now rather than relying on a later run to sync the session.
		if state.ThinkingLevel != next.Thinking {
			_, err := r.store.AppendThinkingLevelChange(next.Thinking)
			return err
		}
		return nil
	})
	if err == nil {
		r.adoptConfiguration(candidate)
	}
	return err
}

func (r *runtime) commitThinking(next agent.LiveSettings) error {
	return r.commitSelection(next, func() error {
		_, err := r.store.AppendThinkingLevelChange(next.Thinking)
		return err
	})
}

func (r *runtime) modelSelectionSync() func() error {
	if r.live == nil {
		return nil
	}
	live, store := r.live, r.store
	return func() error {
		if r.modelSyncHook != nil {
			r.modelSyncHook()
		}
		live.mu.Lock()
		defer live.mu.Unlock()
		state, err := store.ModelState()
		if err != nil {
			return err
		}
		selected := live.live
		if state.Provider != selected.Model.ProviderID() || state.ModelID != selected.Model.ID {
			if _, err := store.AppendModelChange(selected.Model.ProviderID(), selected.Model.ID); err != nil {
				return err
			}
		}
		if state.ThinkingLevel != selected.Thinking {
			_, err = store.AppendThinkingLevelChange(selected.Thinking)
		}
		return err
	}
}

// liveSettings returns the current mutable request configuration.
func (r *runtime) liveSettings() agent.LiveSettings {
	if r.live == nil {
		return agent.LiveSettings{}
	}
	live, _ := r.live.snapshot()
	return live
}

// footerThinkingLabel follows Pi's footer. The thinking level appears only for
// a model that supports reasoning, and the disabled state is spelled out so it
// cannot be mistaken for a model name.
func footerProviderCount(models *config.ModelsFile) int {
	if models == nil {
		return 0
	}
	count := 0
	for _, family := range models.ProviderIDs() {
		available := false
		for _, candidate := range config.BundledModels(family) {
			if _, err := models.SelectModel(family, candidate.ID); err == nil {
				available = true
				break
			}
		}
		if !available {
			for _, candidate := range models.Providers[family].Models {
				if _, err := models.SelectModel(family, candidate.ID); err == nil {
					available = true
					break
				}
			}
		}
		if available {
			count++
		}
	}
	return count
}

func footerThinkingLabel(model provider.ModelMeta, level string) string {
	if !model.Reasoning {
		return ""
	}
	if level == "" || level == "off" {
		return "thinking off"
	}
	return level
}

// A live model or Fast mode change can arrive before the previous request
// finishes. Never put that request's speed next to the new selection.
func (r *runtime) footerRate(now time.Time) string {
	if rate := r.liveRate; rate != nil && !now.Before(rate.LiveUntil) {
		r.liveRate = nil
	}
	rate := r.liveRate
	if rate == nil {
		rate = r.outputRate
	}
	if rate == nil {
		return ""
	}
	model := r.cfg.Model
	live := !rate.LiveUntil.IsZero()
	if rate.TokensPerSecond <= 0 ||
		rate.Model != model.ID || rate.Provider != model.ProviderID() ||
		(provider.SupportsServiceTier(model) && rate.ServiceTier != r.currentServiceTier()) {
		r.liveRate, r.outputRate = nil, nil
		return ""
	}
	prefix := ""
	if live {
		prefix = "~"
	}
	if rate.TokensPerSecond < 1 {
		return fmt.Sprintf("%s%.1f tok/s", prefix, rate.TokensPerSecond)
	}
	return fmt.Sprintf("%s%.0f tok/s", prefix, rate.TokensPerSecond)
}

func (r *runtime) refreshPresentation(console *terminal.Console) {
	if console == nil || r.store == nil {
		return
	}
	branch := r.gitBranchFor(r.store.Cwd())
	leaf, count, cached := r.store.ContextRevision()
	language := effectivePromptLanguage(r.options, r.settings)
	key := fmt.Sprintf("%s/%s/%d/%s/%s/%s/%s/%t/%d/%d/%d/%q/%t/%t/%t/%q/%s/%t/%s/%s", r.store.Header().ID, leaf, count, r.ov.Provider, r.ov.Model, r.ov.Thinking, r.store.Cwd(), r.cfg.AutoCompact, r.settings.OutputPad, r.settings.EditorPaddingX, r.settings.AutocompleteMaxVisible, r.settings.MarkdownCodeBlockIndent, r.settings.HideThinkingBlock, cached, r.skillExpanded, branch, r.settings.ContextUsageDisplay, r.settings.SoftWrap, r.currentServiceTier(), language)
	if key != r.footerKey {
		home := os.Getenv("HOME")
		if home == "" {
			home = os.Getenv("USERPROFILE")
		}
		sessionName := r.store.SessionName()
		display := presentationDisplay(r.settings)
		display.ExpandSkills = r.skillExpanded
		display.ExpandWeb = r.skillExpanded
		display.ExpandShell = r.skillExpanded
		snapshot := terminal.PresentationSnapshot{
			Language:         language,
			Display:          display,
			WorkingDirectory: r.store.Cwd(), HomeDirectory: home, SessionName: sessionName, GitBranch: branch,
			Provider: r.ov.Provider, ProviderCount: footerProviderCount(r.models), Model: r.displayModelName(),
			Thinking: footerThinkingLabel(r.cfg.Model, r.ov.Thinking), AutoCompact: r.cfg.AutoCompact, Theme: r.theme,
			NoColor: noColorEnvironment(),
		}
		if accounting, err := r.store.Accounting(); err == nil {
			parts := []string{}
			if accounting.Usage.Input > 0 {
				parts = append(parts, "↑"+formatFooterTokens(accounting.Usage.Input))
			}
			if accounting.Usage.Output > 0 {
				parts = append(parts, "↓"+formatFooterTokens(accounting.Usage.Output))
			}
			// The live rate goes between token counts and cache statistics.
			snapshot.Usage = strings.Join(parts, " ")
			parts = parts[:0]
			if accounting.Usage.CacheRead > 0 {
				parts = append(parts, "R"+formatFooterTokens(accounting.Usage.CacheRead))
			}
			if accounting.Usage.CacheWrite > 0 {
				parts = append(parts, "W"+formatFooterTokens(accounting.Usage.CacheWrite))
			}
			if (accounting.Usage.CacheRead > 0 || accounting.Usage.CacheWrite > 0) && accounting.CacheHitRate != nil {
				parts = append(parts, "CH"+formatFooterFixedOneDecimal(*accounting.CacheHitRate, "%"))
			}
			snapshot.CacheUsage = strings.Join(parts, " ")
		}
		// Bridge telemetry is sampled here, next to the footer estimate, so
		// both report the same point in time. Neither forces a projection.
		r.contextTokens, r.contextWindow = 0, 0
		if r.cfg.Model.ContextWindow > 0 {
			estimated, hasEstimate := 0, false
			// Pi's footer anchors on the newest provider-reported usage and
			// estimates only the messages after it. A cached projection alone
			// must not switch the source to a character estimate, or the value
			// jumps between the two whenever the cache is built or dropped.
			// Sample after the cache key. A concurrent append must not cache
			// an older projection under the new leaf with a newer usage anchor.
			projection, usage, usageID, hasUsage := r.store.CachedContextUsage()
			if hasUsage || projection != nil {
				estimated, hasEstimate = agent.FooterContext(projection, r.cfg, usage, usageID, hasUsage), true
			} else if r.store.EntryCount() == 0 {
				// Fresh session: retain the system/tool baseline without decoding.
				estimated, hasEstimate = agent.EstimatedContext(&session.Projection{}, r.cfg), true
			}
			if hasEstimate {
				r.contextTokens = float64(estimated)
				r.contextWindow = float64(r.cfg.Model.ContextWindow)
				percent := 100 * float64(estimated) / float64(r.cfg.Model.ContextWindow)
				percentLabel := formatFooterFixedOneDecimal(percent, "%")
				// The bar's fill and color thresholds stay on the same rounded
				// percentage even when the caption shows a token count.
				displayPercent := percent
				if rounded, err := strconv.ParseFloat(strings.TrimSuffix(percentLabel, "%"), 64); err == nil {
					displayPercent = rounded
				}
				usageLabel := percentLabel
				if r.settings.ContextUsageDisplay == "tokens" {
					usageLabel = formatFooterTokens(float64(estimated))
				}
				windowLabel := formatFooterTokens(float64(r.cfg.Model.ContextWindow))
				snapshot.ContextPercent = displayPercent
				snapshot.ContextUsageLabel = usageLabel
				snapshot.ContextWindowLabel = windowLabel
				snapshot.ContextEstimate = usageLabel + "/" + windowLabel
			}
		}
		r.footerKey, r.footerSnapshot = key, snapshot
	}
	r.footerSnapshot.Theme = r.theme
	presentation := r.footerSnapshot
	presentation.Throughput = r.footerRate(time.Now())
	if r.quota != nil {
		presentation.Quota = r.quota.presentation(r)
	}
	if r.codexQuotaRendered != nil {
		r.codexQuotaRendered(presentation.Quota.Label)
	}
	console.SetPresentation(presentation)
	r.syncBridge()
}

func formatFooterTokens(n float64) string {
	if n < 1000 {
		return strconv.FormatFloat(n, 'f', -1, 64)
	}
	if n < 10000 {
		return formatFooterFixedOneDecimal(n/1000, "k")
	}
	if n < 1000000 {
		return fmt.Sprintf("%dk", int64(math.Floor(n/1000+0.5)))
	}
	if n < 10000000 {
		return formatFooterFixedOneDecimal(n/1000000, "M")
	}
	return fmt.Sprintf("%dM", int64(math.Floor(n/1000000+0.5)))
}

// Pi's number.toFixed rounds exact halfway values away from zero. fmt's
// decimal formatter rounds ties to even, so use the float's exact rational
// value for the two one-decimal footer ranges.
func formatFooterFixedOneDecimal(value float64, suffix string) string {
	sign := ""
	if value < 0 {
		sign, value = "-", -value
	}
	scaled := new(big.Rat).SetFloat64(value)
	if scaled == nil {
		return fmt.Sprintf("%.1f%s", value, suffix)
	}
	scaled.Mul(scaled, big.NewRat(10, 1))
	quotient, remainder := new(big.Int).QuoRem(scaled.Num(), scaled.Denom(), new(big.Int))
	if new(big.Int).Lsh(remainder, 1).Cmp(scaled.Denom()) >= 0 {
		quotient.Add(quotient, big.NewInt(1))
	}
	whole, fraction := new(big.Int), new(big.Int)
	whole.QuoRem(quotient, big.NewInt(10), fraction)
	return sign + whole.String() + "." + fraction.String() + suffix
}

func (r *runtime) replace(next *session.Store) error {
	if next.Persistent() && r.store.Persistent() && next.File() != "" && next.File() == r.store.File() {
		return nil
	}
	finishChange, err := r.researchers.beginSessionChange()
	if err != nil {
		return err
	}
	changed := false
	defer func() { finishChange(changed) }()
	if err := next.TryLock(); err != nil {
		return err
	}
	candidate := *r
	candidate.store, candidate.prov = next, nil
	if _, err := PrepareActivation(next); err != nil {
		next.Unlock()
		return err
	}
	if err := candidate.restore(); err != nil {
		next.Unlock()
		return err
	}
	old := r.store
	if r.loops != nil {
		if err := r.loops.SetStore(next); err != nil {
			_ = r.loops.SetStore(old)
			next.Unlock()
			return err
		}
	}
	r.adoptConfiguration(&candidate)
	r.store = next
	r.outputRate, r.liveRate = nil, nil
	r.publishLive()
	r.restartMCP()
	// Undelivered prompts belonged to the replaced session; keeping them
	// would let a later attachment send content the user has moved away from.
	r.clearRecovery()
	r.clearInFlight()
	if count := len(r.initialMessages) + len(r.queuedTextRecovery); count > 0 {
		r.initialMessages = nil
		r.queuedTextRecovery = nil
		if r.recoveryNotify != nil {
			r.recoveryNotify(fmt.Sprintf("Left %d undelivered messages behind when switching sessions.", count))
		}
	}
	if r.cancelACEndTurn != nil {
		r.cancelACEndTurn()
	}
	if r.ac != nil {
		r.ac.ResetSession()
	}
	// The replaced session owns neither a pending progress snapshot nor a live
	// tool card.
	r.activeTools = nil
	if r.lifecycle != nil && r.lifecycle.console != nil {
		r.lifecycle.console.ClearToolRow()
	}
	if r.loops != nil {
		if r.lifecycle != nil && r.lifecycle.console != nil {
			r.lifecycle.console.SetLoopStatus(r.loops.StatusLine())
		}
		if r.recoveryNotify != nil {
			if r.loops.InvalidListReplay() {
				r.recoveryNotify("Ignored invalid saved list loop state.")
			}
			if _, reason := r.loops.Snapshot().ListPause(); reason != "" {
				r.recoveryNotify(listPauseNotice(reason))
			}
		}
	}
	old.Unlock()
	changed = true
	return nil
}

// cloneSession duplicates the durable session file into a new session with a
// new ID, preserving every entry on the active branch byte-for-byte (Pi's
// /clone fork-at-leaf), then switches the runtime to the copy.
func (r *runtime) cloneSession(print func(string)) error {
	if r.researchers != nil && r.researchers.occupied() {
		return errors.New("Stop the researcher or wait for it to finish before cloning this session.")
	}
	data, err := os.ReadFile(r.store.File())
	if err != nil {
		return err
	}
	// First line is the session header; the clone gets a fresh one.
	headerEnd := bytes.IndexByte(data, '\n')
	if headerEnd < 0 {
		return fmt.Errorf("session file has no header to replace")
	}
	next, err := session.New(session.OpenOptions{Cwd: r.store.Cwd(), SessionDir: r.store.Dir(), AgentDir: r.agentDir, Persist: r.store.Persistent()})
	if err != nil {
		return err
	}
	path, err := r.store.ActivePath()
	if err != nil {
		return err
	}
	if len(path) == 0 {
		return fmt.Errorf("nothing to clone yet")
	}
	var header map[string]json.RawMessage
	if err := json.Unmarshal(data[:headerEnd], &header); err != nil {
		return fmt.Errorf("read session header: %w", err)
	}
	newID, _ := json.Marshal(next.Header().ID)
	newTimestamp, _ := json.Marshal(next.Header().Timestamp)
	header["id"], header["timestamp"] = newID, newTimestamp
	hdr, err := json.Marshal(header)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	buf.Write(hdr)
	buf.WriteByte('\n')
	for _, entry := range path {
		if len(entry.Raw) == 0 {
			return fmt.Errorf("session entry %q has no raw record", entry.ID())
		}
		buf.Write(entry.Raw)
		buf.WriteByte('\n')
	}
	f, err := os.OpenFile(next.File(), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		f.Close()
		os.Remove(next.File())
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(next.File())
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(next.File())
		return err
	}
	opened, err := session.OpenFile(next.File(), r.store.Cwd(), r.store.Persistent())
	if err != nil {
		os.Remove(next.File())
		return err
	}
	if err := r.replace(opened); err != nil {
		os.Remove(next.File())
		return err
	}
	r.generation++
	print(r.localized("session.cloned"))
	return nil
}

func (r *runtime) draw(console *terminal.Console) {
	r.refreshPresentation(console)
	r.syncLiveTool(console)
	r.refreshPickerRows(console)
	console.Draw()
}

func (r *runtime) refreshPickerRows(console *terminal.Console) {
	if login := r.codexLogin; login != nil {
		width, budget := console.PickerSize()
		mode := terminal.PickerChoice
		if login.secretActive {
			mode = terminal.PickerSecret
		}
		console.SetPicker(login.panel.rows(width, budget, r.footerSnapshot.NoColor, r.footerSnapshot.Theme), mode)
	} else if r.usagePanel != nil {
		width, rows := console.PickerSize()
		console.SetPickerChoiceRows(r.usagePanel.view(width, max(1, rows), r.footerSnapshot.NoColor, r.footerSnapshot.Theme))
	} else if r.contextPanel != nil {
		width, rows := console.PickerSize()
		console.SetPickerChoiceRows(r.contextPanel.view(width, max(1, rows), r.footerSnapshot.NoColor, r.footerSnapshot.Theme))
	} else if r.settingsPicker != nil {
		width, rows := console.PickerSize()
		console.SetPickerRows(r.settingsPicker.Rows(width, rows, r.footerSnapshot.NoColor, r.footerSnapshot.Theme))
	} else if r.selector != nil {
		width, rows := console.PickerSize()
		if r.selector.AuthMode == AuthCodexMethods {
			console.SetPickerChoiceRows(r.selector.RenderPickerRows(width, max(1, rows), r.footerSnapshot.NoColor, r.footerSnapshot.Theme))
		} else {
			console.SetPickerRows(r.selector.RenderPickerRows(width, rows, r.footerSnapshot.NoColor, r.footerSnapshot.Theme))
		}
	} else {
		console.ClearPickerRows()
	}
}

// newLoop builds the agent loop with the configured queue modes, so every
// caller delivers queued input the way settings.json asks.
func (r *runtime) newLoop(sink func(event.Event)) *agent.Loop {
	loop := agent.New(r.store, r.reg, r.prov, sink)
	loop.SetQueueModes(r.settings.SteeringMode, r.settings.FollowUpMode)
	return loop
}

// restoreQueuedText transfers undelivered text to the editor or retains its
// whole-message suffix. Only explicit dequeue may consume previously retained text.
func (r *runtime) restoreQueuedText(editor *terminal.Editor, messages []string, dequeue bool) int {
	hadOverflow := len(r.queuedTextRecovery) != 0
	r.queuedTextRecovery = append(r.queuedTextRecovery, messages...)
	if hadOverflow && !dequeue {
		return 0
	}
	count := editor.RestoreWholeMessages(r.queuedTextRecovery)
	clear(r.queuedTextRecovery[:count])
	r.queuedTextRecovery = r.queuedTextRecovery[count:]
	if len(r.queuedTextRecovery) == 0 {
		r.queuedTextRecovery = nil
	}
	return count
}

// replFrameDelay preserves the slower activity-only cadence. Pending output
// of either kind needs the normal frame cadence, even on a clean console.
func replFrameDelay(pending, dirty, shell, active, hasActivity bool) time.Duration {
	if !pending && !dirty {
		if !shell && !(active && hasActivity) {
			return 0
		}
		if active {
			return 80 * time.Millisecond
		}
	}
	return time.Second / 30
}

func (r *runtime) repl(console *terminal.Console) error {
	defer func() {
		r.queuedTextRecovery = nil
		r.reloadInputBytes = 0
	}()
	defer r.stopMCP()
	researchers := newSubagentController(r.live)
	r.researchers = researchers
	defer func() {
		researchers.close()
		r.researchers = nil
	}()
	var stopResearcherID, stopResearcherArg string
	shownResearchers := make(map[string]subagentView)
	// Some embedded callers construct runtime directly instead of going through
	// Run. Keep the loop feature safe for those callers as well.
	if r.ac == nil {
		r.ac = ac.NewController()
	}
	if r.loops == nil && r.store != nil {
		r.loops = loop.NewController(r.store)
		if err := r.loops.Reconstruct(); err != nil {
			return err
		}
	}
	out := terminal.RawOutput{W: console}
	print := func(s string) { fmt.Fprintln(out, terminal.Sanitize(s)) }
	notice := func(kind terminal.NoticeKind, text string) {
		_ = out.AppendDocumentBlock(terminal.DocumentBlock{Kind: terminal.DocumentNotice, Text: text, NoticeKind: kind})
	}
	var themeChanges <-chan struct{}
	var watch *themeWatch
	var lastThemeWatchError string
	if created, err := newThemeWatch(r.agentDir, r.selectedUserThemePath()); err == nil {
		watch = created
		themeChanges = watch.changes
		defer watch.Close()
	} else {
		notice(terminal.NoticeWarning, r.localized("notice.theme-watch-unavailable"))
	}
	stream := terminal.NewStreamer(terminal.StreamOutput{Console: console}, true)
	thinkingStream := terminal.NewStreamer(terminal.ThinkingOutput{Console: console}, true)
	status := terminal.NewStatusWriter(out)
	events := make(chan event.Event, 64)
	mcpEditResults := make(chan mcpManagementResult, 1)
	r.mcpEditResults = mcpEditResults
	defer func() {
		if r.mcpEditResults == mcpEditResults {
			r.mcpEditResults = nil
		}
	}()
	done := make(chan error, 1)
	shellRun := r.shellRunner
	if shellRun == nil {
		shellRun = defaultShellRun
	}
	// Capability requests are served on this loop so mutation stays
	// single-owner; the bridge client only carries them.
	bridge := newBridgeHandler(r, console)
	bridge.warn = func(text string) { notice(terminal.NoticeWarning, text) }
	signals := r.signals
	if signals == nil {
		signals = make(chan os.Signal, 8)
		signal.Notify(signals, handledSignals()...)
		defer signal.Stop(signals)
	}
	if r.lifecycle == nil {
		r.lifecycle = &terminalLifecycle{tty: r.tty, console: console, signals: signals}
	}
	defer func() {
		if r.login != nil {
			console.DiscardSecret()
			console.Status("")
			r.login.releaseAccount()
			r.login = nil
			r.restoreAuthState()
		}
	}()
	busy, exiting, compacting, released := false, false, false, false
	var exitPending bool
	var cancel context.CancelFunc
	var manualCompact *manualCompactReservation
	var activeLoop *agent.Loop
	// login owns one interactive OAuth sign-in. The done and updates
	// channels are nil while no attempt owns the REPL, which disables
	// their select cases.
	var login *oauthLoginSession
	var loginDone <-chan oauthLoginResult
	var loginUpdates <-chan oauthLoginUpdate
	quota := newQuotaOwner(r.quotaCheck)
	if r.planQuotaCheck != nil {
		quota.checkPlan = r.planQuotaCheck
	}
	if r.codexQuotaSuccessDelay != nil {
		quota.successDelay = r.codexQuotaSuccessDelay
	}
	r.quota = quota
	defer func() {
		quota.close()
		if r.quota == quota {
			r.quota = nil
		}
	}()
	var shell *shellLifetime
	var shellResults <-chan shellResult
	var pendingShells []pendingShell
	var lastShellRevision uint64
	var shellPreviewDirty bool
	var runOutcome string
	var visibleRunText bool
	// retryFailure is Pi's "Retry failed after N attempts" report. It is set
	// when the retries of this run end in failure and replaces the bare run
	// error in the end-of-run notice.
	var retryFailure string
	var bumpAwaitingStart bool
	// Only the REPL owns these descriptors. A late continuation is a new
	// worker even when it reuses the preceding agent loop.
	type runLaunch struct {
		input              agent.UserInput
		mode               inputMode
		sessionID          string
		store              *session.Store
		generation         int64
		started            bool
		cancelledSummary   bool
		retry              bool
		stranded           []string
		listID             string // Identity, not cursor: progress can commit during the run.
		pendingAnswer      bool   // Cleared on an append attempt; read only after done.
		researcherDispatch bool   // Written by the agent; read only after done.
	}
	var launch, reloadLaunch *runLaunch
	var reloadAborted bool
	var toolSpacing toolBatchSpacing
	finishTools := func() {
		if toolSpacing.pending {
			toolSpacing.pending = false
			_ = console.FinishTranscriptGroup()
		}
	}
	var submittedDraft string
	var submittedCursor int
	var suspendPending bool
	inputs := console.Inputs
	pendingInputs := console.TakeHeldInputs()
	var pendingInputBytes int
	for _, input := range pendingInputs {
		pendingInputBytes += len(input.Key) + len(input.Reply)
	}
	var lastInput terminal.Input
	defer func() {
		lastInput.Release()
		for i := range pendingInputs {
			pendingInputs[i].Release()
		}
	}()
	r.initialMessages = r.options.Messages
	// Readiness must see queued input the moment it appears, not the next
	// draw: Phi decides from the published snapshot alone.
	r.queuedInputs = func() int {
		queued := len(r.initialMessages)
		if activeLoop != nil {
			queued += len(activeLoop.PendingSteering()) + len(activeLoop.PendingFollowUp())
		}
		return queued
	}
	// Bridge readiness must reflect preparation work that can still install a
	// configuration, not only runs the loop owns.
	r.bridgeWork = bridge.busy
	r.recoveryNotify = func(text string) { notice(terminal.NoticeWarning, text) }
	frameTimer := time.NewTimer(time.Hour)
	frameTimer.Stop()
	defer frameTimer.Stop()
	var frameTick <-chan time.Time
	spinnerFrames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	spinnerIndex := 0
	activityText := ""
	lastSpinner := time.Time{}
	operationActive := func() bool { return busy || shell != nil || len(pendingShells) > 0 }
	activityFrame := func() string {
		if activityText == "" {
			return ""
		}
		return spinnerFrames[spinnerIndex] + " " + activityText
	}
	setActivity := func(text string) {
		activityText = text
		spinnerIndex = 0
		lastSpinner = time.Now()
		console.Status(activityFrame())
	}
	setWorking := func() {
		setActivity(startupText(effectivePromptLanguage(r.options, r.settings), "activity.working"))
	}
	// retryCountdown is the retry indicator while a backoff wait runs. Pi's
	// RetryStatusIndicator counts the wait down until the retried response
	// replaces it with the working indicator.
	var retryCountdown *retryIndicator
	showRetry := func(attempt, maximum int, delay time.Duration) {
		retryCountdown = &retryIndicator{attempt: attempt, maximum: maximum, delay: delay, started: time.Now()}
		setActivity(formatRetryActivity(attempt, maximum, delay))
	}
	cancelRun := func() {
		if !busy || cancel == nil {
			return
		}
		r.state = StateCancelling
		bridge.runCancelling = true
		console.SetThinking(false)
		cancel()
	}
	cancelActive := func() {
		if reloadLaunch != nil {
			reloadAborted = true
		}
		// A pending manual compaction is cancelled before an older run settles,
		// otherwise the reservation would start a summary the user cancelled.
		if manualCompact != nil && !manualCompact.started {
			manualCompact.cancelled = true
			if busy {
				cancelRun()
			}
			return
		}
		// Escape targets the model while it owns the run; a shell that
		// overlaps the run keeps executing. In the shell-only case it targets
		// the running shell, preserving M1's cancellation behavior.
		if busy {
			cancelRun()
			return
		}
		if shell != nil {
			r.state = StateCancelling
			console.SetThinking(false)
			shell.cancelRun()
			return
		}
		cancelRun()
	}
	cancelAll := func() {
		cancelRun()
		if shell != nil {
			shell.cancelRun()
		}
	}
	buildShellPreview := func() {
		rows := []string{}
		for i, pending := range pendingShells {
			if i > 0 {
				rows = append(rows, "")
			}
			rows = append(rows, terminal.FormatShellBlock(terminal.ShellDisplay{
				Command: pending.lifetime.command, Output: pending.result.output,
				State: shellOutcome(pending.result), ExitCode: pending.result.exitCode,
				Excluded: pending.lifetime.exclude, Truncated: pending.result.truncated,
				FullOutputPath: pending.result.fullOutputPath, Expanded: r.skillExpanded,
			}, console.StatusWidth(), noColorEnvironment(), r.theme)...)
		}
		if shell != nil {
			text, revision := shell.collector.Snapshot()
			lastShellRevision = revision
			if len(rows) > 0 {
				rows = append(rows, "")
			}
			rows = append(rows, terminal.FormatShellBlock(terminal.ShellDisplay{
				Command: shell.command, Output: text, State: "running",
				Excluded: shell.exclude, Expanded: r.skillExpanded,
			}, console.StatusWidth(), noColorEnvironment(), r.theme)...)
		}
		shellPreviewDirty = false
		if len(rows) == 0 {
			console.ClearShellPreview()
			return
		}
		console.SetShellPreview(rows)
	}
	settleCompletedShell := func(pending pendingShell) bool {
		lifetime, result := pending.lifetime, pending.result
		appendErr := error(nil)
		if lifetime == nil || lifetime.generation != r.generation || lifetime.store != r.store {
			appendErr = fmt.Errorf("the session changed before the shell result could be saved")
		} else if _, err := lifetime.store.AppendMessage(bashExecutionMessage(lifetime.command, result, lifetime.exclude)); err != nil {
			appendErr = err
		}
		state := shellOutcome(result)
		if appendErr != nil {
			state = "failed"
			if lifetime != nil && lifetime.store == r.store {
				r.state = StateStorageBlocked
			}
		}
		if !busy && shell == nil {
			console.ClearToolRow()
			if appendErr == nil && len(pendingShells) == 0 && !compacting && manualCompact == nil && !exiting {
				r.state = StateIdle
				if r.authErr != nil {
					r.state = StateOffline
				}
				if lifetime != nil && lifetime.store.WriteError() != nil {
					r.state = StateStorageBlocked
				}
				setActivity("")
			}
		}
		if lifetime != nil {
			summary := tools.SummarizeArguments("bash", map[string]any{"command": lifetime.command}, lifetime.store.Cwd(), "")
			status.UpdateSummary("bash", lifetime.callID, summary, state, presentationDisplay(r.settings), r.theme, noColorEnvironment())
		}
		_ = out.AppendDocumentBlock(shellDocumentBlock(lifetime.command, result, lifetime.exclude, r.skillExpanded))
		if appendErr != nil {
			notice(terminal.NoticeError, "UNSAVED shell output. Storage is blocked; do not continue this session. "+appendErr.Error())
		} else if !lifetime.exclude {
			r.bumpContextRev()
		}
		r.syncBridge()
		return appendErr == nil
	}
	flushPendingShells := func() bool {
		if busy || compacting || manualCompact != nil || len(pendingShells) == 0 {
			return true
		}
		console.ClearShellPreview()
		for len(pendingShells) > 0 {
			pending := pendingShells[0]
			pendingShells = pendingShells[1:]
			if !settleCompletedShell(pending) {
				if len(pendingShells) > 0 {
					notice(terminal.NoticeError, "The remaining shell results are UNSAVED and will not be retried.")
					for _, unsaved := range pendingShells {
						_ = out.AppendDocumentBlock(shellDocumentBlock(unsaved.lifetime.command, unsaved.result, unsaved.lifetime.exclude, r.skillExpanded))
					}
					pendingShells = nil
				}
				r.shellActive = shell != nil
				buildShellPreview()
				return false
			}
		}
		r.shellActive = shell != nil
		buildShellPreview()
		return true
	}
	finishManualCompact := func(err error) {
		bridge.resolveCompactRun(err)
		manualCompact = nil
		r.compactPending = false
		r.syncBridge()
	}
	showLoginStatus := func(text string) {
		if login.panel != nil {
			*login.panel = codexLoginPanel{status: text, chinese: login.panel.chinese}
		} else {
			console.Status(text)
		}
	}
	// cancelLogin asks the owned sign-in to stop. It remains active until
	// the worker returns and the REPL settles the result.
	cancelLogin := func() {
		if login == nil || login.cancelled {
			return
		}
		login.cancelled = true
		wasSecret := login.secretActive
		if login.secretActive {
			console.DiscardSecret()
			login.secretActive = false
		}
		if wasSecret || login.pasteOpen {
			// A paste event may already be queued even if the REPL has not
			// processed PasteStart. Discard it through PasteEnd.
			r.suppressPaste = true
			login.pasteOpen = false
		}
		login.cancel()
	}
	// settleLogin consumes one terminal sign-in result on the REPL
	// goroutine. A save that settled after cancellation is reported
	// accurately but never activates a model; late results cannot reach
	// a later attempt because each attempt owns fresh channels.
	settleLogin := func(result oauthLoginResult) {
		owned := login
		login, loginDone, loginUpdates = nil, nil, nil
		if owned == nil {
			return
		}
		defer owned.releaseAccount()
		if owned.panel != nil {
			r.codexLogin = nil
			console.ClearPickerRows()
		}
		cancelledText := r.localized("notice.signin-cancelled", owned.label)
		if owned.closeBrowser {
			cancelledText += " " + r.localized("notice.close-browser-tab")
		}
		wasSecret := owned.secretActive
		if owned.secretActive {
			console.DiscardSecret()
			owned.secretActive = false
		}
		if wasSecret || owned.pasteOpen {
			// A paste event may already be queued even if the REPL has not
			// processed PasteStart. Discard it through PasteEnd.
			r.suppressPaste = true
			owned.pasteOpen = false
		}
		switch {
		case owned.cancelled && result.err == nil:
			notice(terminal.NoticeWarning, r.localized("notice.signin-saved-activation-skipped", owned.label))
		case owned.cancelled && errors.Is(result.err, context.Canceled):
			notice(terminal.NoticeInfo, cancelledText)
		case owned.cancelled:
			// A real failure raced the cancel; report it accurately.
			notice(terminal.NoticeError, result.err.Error())
		case result.err == nil:
			if r.store != owned.store {
				notice(terminal.NoticeWarning, r.localized("notice.signin-saved-session-changed", owned.label))
			} else {
				kind, text := owned.activate()
				notice(kind, text)
			}
		case errors.Is(result.err, context.Canceled):
			notice(terminal.NoticeInfo, cancelledText)
		default:
			notice(terminal.NoticeError, result.err.Error())
		}
		r.restoreAuthState()
		r.footerKey = ""
		console.Status("")
		r.syncBridge()
		r.draw(console)
	}
	// Recovered input belongs to the editor, not to a picker query or its
	// cancel-only draft. Hold it until the final picker closes.
	var pickerRecovery []string
	noticeQueuedRecovery := func(restored int) {
		if remaining := len(r.queuedTextRecovery); remaining > 0 {
			notice(terminal.NoticeInfo, r.localized("notice.queue-partial", restored, remaining))
		}
	}
	restoreQueuedDraft := func(messages []string) {
		if len(messages) == 0 {
			return
		}
		count := r.restoreQueuedText(console.Editor, messages, false)
		console.RefreshCompletion()
		noticeQueuedRecovery(count)
	}
	recoverDraft := func(messages []string) {
		if r.selector != nil || r.settingsPicker != nil {
			pickerRecovery = append(pickerRecovery, messages...)
		} else {
			restoreQueuedDraft(messages)
		}
	}
	recoverOriginal := func(input agent.UserInput, messages []string) []string {
		if input.Structured() {
			if r.noteRecovery(input) > 0 {
				notice(terminal.NoticeWarning, r.localized("notice.attachment-interrupted"))
			}
			return messages
		}
		if text := input.RecoveryText(); text != "" {
			return append([]string{text}, messages...)
		}
		return messages
	}
	openSelector := func(selector *Selector, draft string, cursor int, query string, restoreOnSuccess bool) {
		selector.Chinese = r.chineseUI()
		r.selector = selector
		r.selectorDraft, r.selectorCursor = draft, cursor
		r.selectorRestoreOnSuccess = restoreOnSuccess
		selector.SetFilter(query)
		console.Editor.RestoreDraft(query, len([]rune(query)))
		// Picker visibility is separate from the run state. When a run is
		// active, keep Waiting/Cancelling/Compacting so stream events and
		// close logic stay accurate.
		if !busy {
			r.state = StateSelecting
		}
		r.draw(console)
	}
	restorePickerState := func() {
		r.state = r.pickerCloseState(busy, runOutcome, r.state)
	}
	closeSelector := func(restoreDraft bool) {
		returnToSettings := r.selector.ModelThinking || r.selector.ModelThinkingLevel
		r.selector = nil
		console.ClearPickerRows()
		r.selectorRestoreOnSuccess = false
		restorePickerState()
		if restoreDraft {
			console.Editor.RestoreDraft(r.selectorDraft, r.selectorCursor)
			console.RefreshCompletion()
		} else {
			console.Editor.Clear()
		}
		r.selectorDraft, r.selectorCursor = "", 0
		if !returnToSettings {
			restoreQueuedDraft(pickerRecovery)
			pickerRecovery = nil
		}
		r.draw(console)
	}
	openSettings := func() {
		r.settingsPicker = r.newSettingsPicker()
		if !busy {
			r.state = StateSelecting
		}
		r.draw(console)
	}
	closeSettings := func(restoreDraft bool) {
		r.settingsPicker = nil
		console.ClearPickerRows()
		restorePickerState()
		if restoreDraft {
			restoreQueuedDraft(pickerRecovery)
			pickerRecovery = nil
		}
		r.draw(console)
	}
	openTrust := func() {
		cwd := r.store.Cwd()
		language := effectivePromptLanguage(r.options, r.settings)
		before, err := newProjectTrustStore(r.agentDir).read()
		if err != nil {
			notice(terminal.NoticeError, startupText(language, "trust.read-error"))
			r.draw(console)
			return
		}
		folder, err := snapshotTrustFolder(cwd, language)
		if err != nil {
			notice(terminal.NoticeError, err.Error())
			r.draw(console)
			return
		}
		trustPath := folder.path
		savedDecision, savedPath, hasSavedDecision := findNearestTrustEntry(before.decisions, trustPath)
		savedText := startupText(language, "trust.none")
		if hasSavedDecision {
			label := trustDecisionLabel(language, savedDecision)
			if trustPathsEqual(savedPath, trustPath) {
				savedText = startupText(language, "trust.saved-local", label, consentPath(savedPath))
			} else {
				savedText = startupText(language, "trust.inherited", label, consentPath(savedPath))
			}
		}
		currentText := trustDecisionLabel(language, r.projectTrust.allowsResources())
		trustOptions := projectTrustOptions(trustPath, language, false)
		choices := make([]terminal.ChoiceOption, len(trustOptions))
		selected := 0
		for i, option := range trustOptions {
			matchesDecision := hasSavedDecision && option.trusted == savedDecision
			current := matchesDecision && trustPathsEqual(option.savedPath, savedPath)
			// An ancestor's denial has no matching row. Highlight the folder
			// denial without marking it as an existing local override.
			if current || (matchesDecision && !option.trusted) {
				selected = i
			}
			choices[i] = terminal.ChoiceOption{Label: option.label, Current: current}
		}
		picker := &terminal.ChoicePicker{
			RequireFullLabel: true,
			Language:         language,
			Title:            startupText(language, "trust.panel"),
			Hint:             startupText(language, "trust.save-hint"),
			Context:          startupText(language, "trust.panel-context", consentPath(trustPath), savedText, currentText),
			Options:          choices, Selected: selected,
		}
		index, cancelled, err := folder.pick(console, r.lifecycle, picker)
		// Suspension replaces the input reader while the picker owns the console.
		inputs = console.Inputs
		if errors.Is(err, errTerminalShutdown) {
			exiting = true
			cancelAll()
			return
		}
		if err != nil {
			notice(terminal.NoticeError, err.Error())
			r.draw(console)
			return
		}
		if !cancelled && index >= 0 && index < len(trustOptions) {
			option := trustOptions[index]
			if err := before.saveChoice(option, language); err != nil {
				notice(terminal.NoticeError, err.Error())
			} else {
				printStatusText(out, startupText(language, "trust.saved", trustDecisionLabel(language, option.trusted)))
			}
		}
		r.draw(console)
	}
	cycleThinking := func() {
		levels := provider.SupportedThinking(r.cfg.Model)
		if len(levels) <= 1 {
			return
		}
		current := 0
		for i, level := range levels {
			if level == r.ov.Thinking {
				current = i
				break
			}
		}
		next := levels[(current+1)%len(levels)]
		if _, err := r.command(&terminal.Command{Name: "thinking", Arg: next}, out); err != nil {
			notice(terminal.NoticeError, err.Error())
		}
		r.draw(console)
	}
	console.Commands = terminal.CommandNames()
	r.refreshCompletion(console)
	emitReplayBlock := func(block terminal.DocumentBlock) bool {
		for checked := 0; checked < 64; checked++ {
			select {
			case input, ok := <-inputs:
				if !ok || input.Err != nil {
					input.Release()
					exiting = true
					return false
				}
				if len(input.Reply) > 0 {
					r.handleTerminalReply(console, input.Reply)
					input.Release()
					continue
				}
				if input.Resize {
					console.RequestResizeDraw()
					input.Release()
					continue
				}
				if !input.Paste && len(input.Key) == 1 && input.Key[0] == 3 {
					input.Release()
					return false
				}
				if len(pendingInputs) >= 8192 || pendingInputBytes+len(input.Key) > 256*1024 {
					pendingInputs = append(pendingInputs, input)
					pendingInputBytes += len(input.Key)
					return false
				}
				pendingInputs = append(pendingInputs, input)
				pendingInputBytes += len(input.Key)
			case sig := <-signals:
				if isResize(sig) {
					console.RequestResizeDraw()
					continue
				}
				switch {
				case sig == syscall.SIGINT:
					return false
				case isShutdown(sig):
					exiting = true
					return false
				case isSuspend(sig):
					suspendPending = true
					return false
				}
			default:
				if err := console.AppendTranscriptBlock(block); err != nil {
					return false
				}
				return true
			}
		}
		return console.AppendTranscriptBlock(block) == nil
	}
	r.generation++
	r.syncBridge()
	r.state = StateReplaying
	// Startup activation: display current view before the next editable prompt (P2-035).
	// Same projector + replay engine as /resume (P2-036).
	if act, err := PrepareActivation(r.store); err == nil {
		replayActivationDocument(emitReplayBlock, act, true, "")
		r.renderProjectTrustWarningIfNeeded(console)
		if count := r.store.CompactionCount(); count > 0 {
			times := "1 time"
			if count != 1 {
				times = fmt.Sprintf("%d times", count)
			}
			printStatusText(out, "Session compacted "+times)
		}
		if act.Offline {
			r.state = StateOffline
		} else {
			r.state = StateIdle
		}
	} else {
		print(r.localized("notice.error-prefix") + err.Error())
		r.state = StateIdle
	}
	recordEventFrames := func(update func()) {
		_, before, _, _ := console.FrameStats()
		update()
		_, after, _, _ := console.FrameStats()
		r.eventFrames += after - before
	}
	// showQueuedMessages refreshes the pending rows above the editor.
	showQueuedMessages := func() {
		var steering, followUp []string
		if activeLoop != nil {
			steering = activeLoop.PendingSteering()
			followUp = activeLoop.PendingFollowUp()
		}
		console.SetSteeringRows(steering)
		console.SetFollowUpRows(followUp)
	}
	// dequeueCommand returns undelivered messages to the editor.
	dequeueCommand := func() {
		var texts []string
		if activeLoop != nil {
			texts = append(texts, r.takeSteering(activeLoop)...)
			texts = append(texts, activeLoop.ClearFollowUp()...)
		}
		if len(texts) == 0 && len(r.queuedTextRecovery) == 0 {
			console.Status(r.localized("notice.queue-empty"))
			return
		}
		count := r.restoreQueuedText(console.Editor, texts, true)
		console.RefreshCompletion()
		showQueuedMessages()
		if len(r.queuedTextRecovery) != 0 {
			noticeQueuedRecovery(count)
			return
		}
		if count == 1 {
			console.Status(r.localized("notice.queue-restored-one"))
		} else {
			console.Status(r.localized("notice.queue-restored", count))
		}
	}
	closeStreams := func() {
		thinkingStream.Close()
		stream.Close()
	}
	appendUserGroup := func(text string, blocks []string) {
		console.EnsureTranscriptGap()
		_ = out.AppendDocumentBlock(terminal.DocumentBlock{Kind: terminal.DocumentUser, Text: text})
		for _, block := range blocks {
			_ = out.AppendDocumentBlock(terminal.DocumentBlock{Kind: terminal.DocumentUser, Text: block})
		}
	}
	applyEvent := func(ev event.Event) {
		if ev.Generation != 0 && ev.Generation != r.generation {
			return
		}
		switch ev.Type {
		case event.ThroughputUpdate:
			// A speed update needs neither session accounting nor a bridge sync.
			// A completed rate replaces the live estimate and stays visible until
			// the next request settles or the selection changes.
			if ev.Rate.LiveUntil.IsZero() {
				r.outputRate, r.liveRate = ev.Rate, nil
			} else {
				r.liveRate = ev.Rate
			}
			console.SetThroughput(r.footerRate(time.Now()))
			return
		case event.AssistantStart, event.RunEnd, event.AutoRetryStart, event.CompactionStart, event.Retry:
			// A failed or interrupted attempt has no final reading; the last
			// completed rate stays until a new one settles.
			r.liveRate = nil
		}
		if ev.Type == event.WebProgressUpdate {
			// Partial web progress is display-only: no footer or session
			// refresh, and only the call that owns the live fragment redraws.
			r.applyWebProgress(console, ev)
			return
		}
		// A run can span many tool calls and a mid-run compaction. Each of
		// these events follows a session append, so rebuild the footer before
		// the event's own redraw; otherwise the context estimate stays frozen
		// at its value from the last idle redraw. Deltas append nothing.
		if ev.Type != event.TextDelta && ev.Type != event.ThinkingDelta {
			r.refreshPresentation(console)
		}
		switch ev.Type {
		case event.AssistantStart:
			closeStreams()
			if r.loops != nil {
				console.SetLoopStatus(r.loops.StatusLine())
			}
			if r.state != StateCancelling {
				if retryCountdown != nil {
					// The retried response is streaming: the working indicator
					// replaces the retry indicator.
					retryCountdown = nil
					setWorking()
				}
				console.SetThinking(true)
			}
		case event.ThinkingDelta:
			// Reasoning is visible output: it ends the tool group and replaces
			// the transient activity row.
			if strings.TrimSpace(ev.Text) != "" {
				finishTools()
				console.SetThinking(false)
				r.state = StateStreaming
				visibleRunText = true
			}
			// Keep arrival order: text that arrived first renders first.
			if stream.Pending() {
				stream.Flush()
			}
			thinkingStream.Delta(ev.Text)
		case event.TextDelta:
			// Tool-only responses are one compact chain, even across requests.
			// A blank delta is not a visible assistant block.
			if strings.TrimSpace(ev.Text) != "" {
				finishTools()
				console.SetThinking(false)
				r.state = StateStreaming
				visibleRunText = true
			}
			// Keep arrival order: reasoning that arrived first renders first.
			if thinkingStream.Pending() {
				thinkingStream.Flush()
			}
			stream.Delta(ev.Text)
		case event.RunStart:
			if launch != nil {
				launch.started = true
				r.reloadInputBytes = launch.input.ImageBytes
				if launch.listID != "" && launch.mode == inputPrompt {
					launch.mode = inputBump
					launch.input = agent.UserInput{}
					r.reloadInputBytes = 0
				}
				recoverDraft(launch.stranded)
				launch.stranded = nil
			}
			runOutcome, visibleRunText, retryFailure = "", false, ""
			bumpAwaitingStart = false
			bridge.runStarting = false
			r.clearInFlight()
			r.bridgeRunStarted()
		case event.SteeringDelivered, event.FollowUpDelivered:
			// A queued turn is now durable. Resume it from history on reload
			// instead of resubmitting the prompt that started the worker.
			if launch != nil && launch.mode == inputPrompt {
				launch.mode = inputBump
				launch.input = agent.UserInput{}
				r.reloadInputBytes = 0
			}
			closeStreams()
			showQueuedMessages()
			appendUserGroup(ev.Text, ev.SkillBlocks)
		case event.RunEnd:
			console.SetThinking(false)
			runOutcome = ev.Outcome
			r.bridgeRunSettled(runOutcomeOf(ev))
		case event.Retry:
			if r.state != StateCancelling {
				r.state = StateWaiting
				showRetry(ev.RetryAttempt, ev.RetryMaximum, time.Duration(ev.RetryDelayMs)*time.Millisecond)
			}
		case event.AutoRetryStart:
			// The failed attempt is over. Close its stream block so the cause,
			// the retry indicator, and the retried response follow its partial
			// text. Pi shows the cause with the failed response; the run-end
			// notice comes much later, so state it here as well.
			closeStreams()
			console.SetThinking(false)
			notice(terminal.NoticeError, ev.Text)
			if r.state != StateCancelling {
				r.state = StateWaiting
				showRetry(ev.RetryAttempt, ev.RetryMaximum, time.Duration(ev.RetryDelayMs)*time.Millisecond)
			}
		case event.ServiceTierDowngraded:
			notice(terminal.NoticeWarning, ev.Text)
			r.bridgeFastModeDowngraded()
		case event.AutoRetryEnd:
			// A failed end is reported once the run settles; a success needs no
			// notice, because the retried response is already on screen.
			retryCountdown = nil
			if ev.Err != nil {
				retryFailure = fmt.Sprintf("Retry failed after %d attempts: %s", ev.RetryAttempt, ev.Err.Error())
			}
		case event.SummarizationRetryScheduled:
			notice(terminal.NoticeError, ev.Text)
			if r.state != StateCancelling {
				r.state = StateWaiting
				showRetry(ev.RetryAttempt, ev.RetryMaximum, time.Duration(ev.RetryDelayMs)*time.Millisecond)
			}
		case event.SummarizationRetryAttemptStart:
			if r.state != StateCancelling {
				retryCountdown = nil
				r.state = StateCompacting
				setActivity(compactionActivity(ev.State))
			}
		case event.SummarizationRetryFinished:
			// CompactionEnd clears the active status after the summary settles.
		case event.ToolStart:
			console.SetThinking(false)
			closeStreams()
			r.state = StateRunningTool
			r.activeTools = append(r.activeTools, activeTool{name: ev.ToolName, callID: ev.ToolCallID, summary: ev.Summary})
			display := presentationDisplay(r.settings)
			r.syncLiveTool(console)
			console.Draw()
			setWorking()
			status.UpdateSummary(ev.ToolName, ev.ToolCallID, ev.Summary, "running", display, r.theme, noColorEnvironment())
		case event.ToolEnd:
			for i, active := range r.activeTools {
				if active.callID == ev.ToolCallID {
					r.activeTools = append(r.activeTools[:i], r.activeTools[i+1:]...)
					break
				}
			}
			if len(r.activeTools) > 0 {
				// Sibling calls still run: keep the live row on the newest one
				// instead of clearing it mid-batch.
				r.syncLiveTool(console)
				console.Draw()
			} else {
				console.ClearToolRow()
			}
			status.UpdateSummary(ev.ToolName, ev.ToolCallID, ev.Summary, ev.State, presentationDisplay(r.settings), r.theme, noColorEnvironment())
			if loop.IsTool(ev.ToolName) && r.loops != nil {
				console.SetLoopStatus(r.loops.StatusLine())
			}
			toolSpacing.pending = true
			if r.state != StateCancelling {
				r.state = StateWaiting
				setWorking()
			}
		case event.CompactionStart:
			if launch != nil {
				launch.cancelledSummary = false
			}
			console.SetThinking(false)
			closeStreams()
			r.state = StateCompacting
			r.compactActive = true
			setActivity(compactionActivity(ev.State))
			r.syncBridge()
		case event.CompactionEnd:
			if launch != nil {
				launch.cancelledSummary = errors.Is(ev.Err, context.Canceled)
			}
			r.compactActive = false
			if ev.Err != nil && r.state != StateCancelling && ev.State != event.CompactionManual && ev.State != event.CompactionOverflow {
				// Pi reports a failed auto-compaction and keeps the session alive;
				// manual and overflow failures surface through the run error path.
				notice(terminal.NoticeWarning, "Auto-compaction failed: "+ev.Err.Error())
			}
			if r.state != StateCancelling {
				r.state = StateWaiting
				setWorking()
			}
			r.syncBridge()
		}
	}
	acEndTurnTimer := time.NewTimer(time.Hour)
	if !acEndTurnTimer.Stop() {
		<-acEndTurnTimer.C
	}
	var acEndTurnTimeout <-chan time.Time
	cancelACEndTurn := func() {
		if !acEndTurnTimer.Stop() {
			select {
			case <-acEndTurnTimer.C:
			default:
			}
		}
		acEndTurnTimeout = nil
	}
	r.cancelACEndTurn = cancelACEndTurn
	defer func() {
		cancelACEndTurn()
		r.cancelACEndTurn = nil
	}()
	// Safety net for unexpected returns: ordinary exits settle the login
	// through its result channel first, so this only joins a stray worker.
	// The worker always sends exactly one terminal result, and every send
	// selects on cancellation, so the join cannot wedge on an abandoned
	// receiver.
	defer func() {
		if login != nil {
			login.cancel()
			<-login.done
		}
	}()
	var compactionCountAtStart uint64
	var activeConfig agent.Config
	startInputMode := func(input agent.UserInput, focus string, mode inputMode, silent bool) (bool, string) {
		// A running shell may overlap an ordinary model run. A completed shell
		// still awaiting the model boundary must be saved first. Clarifications,
		// bumps, and compaction require an idle shell.
		if r.shellActive && mode != inputPrompt {
			if mode == inputListClarification {
				notice(terminal.NoticeInfo, "Finish or cancel the shell command before resuming the list.")
			}
			return false, "shell"
		}
		var clarification loop.ListTurn
		if mode == inputListClarification {
			clarification, _ = r.loops.Snapshot().ListPause()
			mode = inputPrompt
		}
		if mode == inputPrompt && !flushPendingShells() {
			return false, "shell"
		}
		if login != nil {
			if !silent {
				notice(terminal.NoticeError, r.localized("notice.finish-signin-first", login.label))
			}
			return false, "login"
		}
		compact := mode == inputCompact || mode == inputCompactResume || mode == inputCompactEndTurn
		bump := mode == inputBump
		cancelACEndTurn()
		if err := r.store.WriteError(); err != nil {
			r.state = StateStorageBlocked
			if !silent {
				notice(terminal.NoticeError, r.localized("notice.storage-blocked-new", err.Error()))
			}
			return false, "storage"
		}
		if r.authErr != nil && !compact {
			// A compaction resolves its provider after the preparation, like
			// Pi: the session is checked before credentials are needed.
			if !silent {
				notice(terminal.NoticeError, r.authFailureText())
			}
			return false, "unavailable"
		}
		// A bump that never reaches RunStart is a silent admission refusal.
		// Track it here, in the REPL goroutine; RunStart clears it.
		bumpAwaitingStart = bump
		if !bump && strings.TrimSpace(input.Display) != "" {
			display := input.Display
			if input.Source == "skill" {
				if _, ok := skills.ParseBlock(input.Text()); ok {
					display = input.Text()
				}
			}
			appendUserGroup(display, input.SkillBlocks)
		}
		runOutcome, visibleRunText, retryFailure = "", false, ""
		ctx, stop := context.WithCancel(context.Background())
		cancel, busy, compacting = stop, true, compact
		compactionCountAtStart = r.ac.Snapshot().CompactionCount
		// Sync the live snapshot with the starting configuration so turn
		// boundaries see the provider this run actually uses. Tests replace
		// r.prov directly; production always publishes via install.
		r.publishLive()
		r.state = StateWaiting
		setWorking()
		if compact {
			r.state = StateCompacting
		}
		// Publish the new revision only after marking the pane busy. Otherwise
		// the bridge can see an idle pane between reload and retry. A bump
		// adds no user message and must not move the reload fence.
		if compact || (!bump && !input.Empty()) {
			r.bumpContextRev()
		}
		gen, seq := r.generation, int64(0)
		cfg := r.cfg
		cfg.ACPolicy = r.ac
		cfg.MeasureThroughput = true
		cfg.SyncModelSelection = r.modelSelectionSync()
		// Capture the settings, tool list, and selected web tools once so the
		// run goroutine never reads r.settings while the settings picker
		// writes it.
		compactionSettings := r.settings
		language := effectivePromptLanguage(r.options, compactionSettings)
		cfg.Language = language
		selectedDefinitions := r.selectedToolDefinitions(language)
		baseSections := r.sections
		setRetryObserver := func(prov provider.Provider) {
			if observable, ok := prov.(interface {
				SetRetryObserver(func(provider.RetryInfo))
			}); ok {
				observable.SetRetryObserver(func(info provider.RetryInfo) {
					seq++
					events <- event.Event{Type: event.Retry, Generation: gen, Seq: seq, SessionID: r.store.Header().ID,
						RetryAttempt: info.Attempt, RetryMaximum: info.Maximum, RetryDelayMs: int64(info.Delay / time.Millisecond), RetryClass: info.Class}
				})
			}
		}
		cfg.LiveSettings = func() agent.LiveSettings {
			live := r.liveSettings()
			if live.Provider != nil {
				setRetryObserver(live.Provider)
			}
			return live
		}
		if compact && manualCompact != nil && manualCompact.mini &&
			(mode == inputCompact || mode == inputCompactResume) {
			// /minicompact targets a tail of half the projected context
			// before tool-result edits. The budget overrides the retained-token setting for
			// this operation only, through the same live-settings path the
			// compactor reads, and is never persisted.
			miniKeep := r.cfg.KeepRecentTokens
			if proj, err := r.store.Projection(); err == nil {
				usage, usageID, hasUsage := r.store.LastContextUsage()
				estimated := agent.ProjectedContextTokens(proj, r.cfg, usage, usageID, hasUsage)
				miniKeep = agent.MiniKeepBudget(estimated, r.cfg.Model.ContextWindow, r.cfg.ReserveTokens, miniKeep)
			}
			base := cfg.LiveSettings
			cfg.LiveSettings = func() agent.LiveSettings {
				live := base()
				live.KeepRecentTokens = miniKeep
				return live
			}
		}
		cfg.CompactionProvider = func() (provider.Provider, provider.ModelMeta, func(), error) {
			return r.compactionProvider(r.ac.Snapshot().CompactorModel, compactionSettings)
		}
		mcpManager := r.mcpManager()
		var mcpToolsAtRequest []mcp.Tool
		var listTurn loop.ListTurn
		var response loop.ListResponse
		cfg.DynamicConfig = func() (string, []config.PromptSection, []provider.ToolDef) {
			state := r.loops.Snapshot()
			listTurn = state.ListTurn()
			response = loop.ListResponse{}
			definitions := append([]provider.ToolDef(nil), selectedDefinitions...)
			definitions = append(definitions, loop.ToolDefinitions(state)...)
			if r.syncboardAvailable() {
				definitions = append(definitions, syncboardToolDefinition(language))
			}
			definitions = append(definitions, readSessionToolDefinition(language))
			var mcpDefinitions []provider.ToolDef
			mcpToolsAtRequest, mcpDefinitions = requestMCPSnapshot(mcpManager)
			definitions = append(definitions, mcpDefinitions...)
			sections := mcpSections(baseSections, mcpToolsAtRequest, language)
			if addition := strings.TrimSpace(loop.SystemPromptAddition(state)); addition != "" {
				sections = append(append([]config.PromptSection(nil), sections...), config.PromptSection{Name: "loop", Body: "<loop>\n" + addition + "\n</loop>"})
			}
			if researchers.available() {
				views, _, files := researchers.snapshot()
				parentTools := make([]string, 0, len(definitions))
				for _, definition := range definitions {
					parentTools = append(parentTools, definition.Name)
				}
				section, tools := subagentParentTools(language, views, files, parentTools)
				sections = append(append([]config.PromptSection(nil), sections...), section)
				definitions = append(definitions, tools...)
			}
			return config.RenderSections(sections), sections, definitions
		}
		var turnLoop *agent.Loop
		cfg.ConcurrentTools = func(name string) (agent.InternalToolHandler, bool) {
			if name == subagentWaitTool {
				return func(ctx context.Context, invocation tools.Invocation) tools.Result {
					return researchers.wait(ctx, invocation, turnLoop.SteeringSignal)
				}, true
			}
			return concurrentMCPTool(mcpManager, mcpToolsAtRequest, name)
		}
		cfg.SessionPagingAvailable = true
		cfg.InternalTools = map[string]agent.InternalToolHandler{
			loop.DoneToolName: func(_ context.Context, invocation tools.Invocation) tools.Result {
				result := r.loops.HandleDone(invocation.Arguments)
				return tools.Result{Content: []tools.Block{{Type: "text", Text: result.Text}}, Details: result.State, IsError: result.Error}
			},
			loop.ApproveToolName: func(_ context.Context, invocation tools.Invocation) tools.Result {
				result := r.loops.HandleApprove(invocation.Arguments)
				return tools.Result{Content: []tools.Block{{Type: "text", Text: result.Text}}, Details: result.State, IsError: result.Error}
			},
			loop.NextToolName: func(_ context.Context, invocation tools.Invocation) tools.Result {
				if listTurn.ID != "" {
					if summary, present := invocation.Arguments["summary"]; present {
						if _, valid := summary.(string); !valid {
							return tools.Result{Content: []tools.Block{{Type: "text", Text: "loop_next summary must be a string when supplied."}}, IsError: true}
						}
					}
					return tools.Result{Content: []tools.Block{{Type: "text", Text: "Received loop_next for the current item."}}}
				}
				result := r.loops.HandleNext(invocation.Arguments)
				return tools.Result{Content: []tools.Block{{Type: "text", Text: result.Text}}, Details: result.State, IsError: result.Error}
			},
			loop.PauseToolName: func(_ context.Context, invocation tools.Invocation) tools.Result {
				reason, _ := invocation.Arguments["reason"].(string)
				if strings.TrimSpace(reason) == "" {
					return tools.Result{Content: []tools.Block{{Type: "text", Text: "loop_pause needs a nonblank reason."}}, IsError: true}
				}
				return tools.Result{Content: []tools.Block{{Type: "text", Text: "Received loop_pause for the current item."}}}
			},
			syncboardToolName:   r.syncboardInternalHandler,
			readSessionToolName: r.readSessionHandler,
			subagentInspectTool: researchers.inspect,
		}
		for name, handler := range r.webHandlers() {
			cfg.InternalTools[name] = handler
		}
		cfg.AfterToolCall = func(_ context.Context, invocation tools.Invocation, result tools.Result) error {
			if listTurn.ID != "" && loop.IsTool(invocation.Name) {
				response.Control, response.Failed = invocation.Name, result.IsError
				response.Reason, _ = invocation.Arguments["reason"].(string)
				return nil
			}
			if result.IsError {
				return nil
			}
			switch invocation.Name {
			case loop.NextToolName:
				// A completed count loop announces itself once; otherwise the
				// same run starts working on the iteration it advanced to.
				if state := r.loops.Snapshot(); state.Done {
					_, err := r.store.AppendCustomMessage(loop.CompleteMessageType, loop.CompletionText(state), true, nil)
					return err
				}
				if content, ok := r.loops.IterationPrompt(); ok {
					_, err := r.store.AppendCustomMessage(loop.IterationMessageType, content, false, nil)
					return err
				}
			case loop.DoneToolName:
				// A recorded claim is checked in the same run: the next request
				// must carry the confirmation prompt.
				if content, ok := r.loops.EvaluationPrompt(); ok {
					_, err := r.store.AppendCustomMessage(loop.EvaluationMessageType, content, false, nil)
					return err
				}
			case loop.ApproveToolName:
				// A rejected claim resumes the work in the same run.
				reason, _ := invocation.Arguments["reason"].(string)
				if content, ok := r.loops.ResumePrompt(reason); ok {
					_, err := r.store.AppendCustomMessage(loop.ResumeMessageType, content, false, nil)
					return err
				}
			}
			return nil
		}
		cfg.AfterResponse = func(ctx context.Context, calls int) (bool, error) {
			if listTurn.ID == "" {
				return false, nil
			}
			response.Calls = calls
			stop, err := r.loops.SettleList(ctx, listTurn, response)
			if err != nil {
				return true, fmt.Errorf("list loop settlement: %w", err)
			}
			return stop, nil
		}
		cfg.ContinueOnEnd = r.loops.ContinuePrompt
		state := r.loops.Snapshot()
		listID := state.ListTurn().ID
		if compact {
			// A stop during the summary must not release queued input or
			// inject a continuation, even if the list started out paused.
			if paused, _ := state.ListPause(); paused.ID != "" {
				listID = paused.ID
			}
		}
		run := &runLaunch{
			input: input, mode: mode, sessionID: r.store.Header().ID, store: r.store,
			generation: r.generation, listID: listID,
		}
		// Reload must not replay the prompt after a researcher control was
		// dispatched, even if cancellation hides its tool result from history.
		trackResearcherDispatch := func(handler agent.InternalToolHandler) agent.InternalToolHandler {
			return func(ctx context.Context, invocation tools.Invocation) tools.Result {
				run.researcherDispatch = true
				return handler(ctx, invocation)
			}
		}
		cfg.InternalTools[subagentSpawnTool] = trackResearcherDispatch(researchers.spawn)
		cfg.InternalTools[subagentSendTool] = trackResearcherDispatch(researchers.sendTool)
		cfg.InternalTools[subagentStopTool] = trackResearcherDispatch(researchers.stopTool)
		if clarification.ID != "" {
			run.listID, run.pendingAnswer = clarification.ID, true
			cfg.AfterUserAppend = func(saved bool) error {
				run.pendingAnswer = false
				if !saved {
					return nil
				}
				if err := r.loops.ResumeList(clarification); err != nil {
					return fmt.Errorf("resume list loop: %w", err)
				}
				return nil
			}
		}
		// Advancing an item keeps the same owner. Stopping the list revokes
		// continuation, even during a summary or a retry of a failed request.
		if owner := run.listID; owner != "" {
			cfg.StopBeforeContinue = func() bool {
				return r.loops.Snapshot().ListTurn().ID != owner
			}
		}
		setRetryObserver(r.prov)
		activeConfig = cfg
		loop := r.newLoop(func(e event.Event) {
			seq++
			e.Generation, e.Seq, e.SessionID = gen, seq, r.store.Header().ID
			events <- e
		})
		turnLoop = loop
		activeLoop = loop
		launch = run
		bridge.runStarting = !compact
		// RunStart proves the initial append completed. Until then the input is
		// retained so a run that dies early can be recovered without re-asking
		// Phi or flattening verified content into the editor. Only a new
		// structured prompt touches the marker: a compaction start between
		// admission and RunStart must not lose it. A native editor submission
		// while a bridge prompt is in flight is refused, so a non-structured
		// replacement cannot steal the marker either. Bump adds no prompt and
		// must not retain one.
		if !bump {
			r.retainInFlight(input)
		}
		go func() {
			switch {
			case mode == inputCompactEndTurn:
				done <- loop.CompactEndTurn(ctx, cfg, focus)
			case mode == inputCompactResume:
				done <- loop.CompactAndResume(ctx, cfg, focus)
			case compact:
				done <- loop.Compact(ctx, cfg, focus)
			case bump:
				done <- loop.Bump(ctx, cfg)
			default:
				done <- loop.SubmitContent(ctx, input, cfg)
			}
		}()
		return true, ""
	}
	// startInput keeps the original editor and bridge contract.
	startInput := func(input agent.UserInput, focus string, compact bool) (bool, string) {
		mode := inputPrompt
		if compact {
			mode = inputCompact
		}
		return startInputMode(input, focus, mode, false)
	}
	// start is the editor and command entry point: a refused submission is
	// handed back to the user as a restored draft.
	start := func(text, display, focus, invocation, source string, compact bool) {
		input := agent.UserInput{Content: text, Display: display, Invocation: invocation, Source: source}
		if admitted, _ := startInput(input, focus, compact); admitted {
			return
		}
		console.Editor.RestoreDraft(submittedDraft, submittedCursor)
		console.RefreshCompletion()
		r.draw(console)
	}
	startAuthored := func(text string, mode inputMode) {
		input, warnings := prepareSkillAnnotations(context.Background(), r.skills, text, agent.UserInput{Content: text, Display: text})
		if admitted, _ := startInputMode(input, "", mode, false); !admitted {
			console.Editor.RestoreDraft(submittedDraft, submittedCursor)
			console.RefreshCompletion()
			r.draw(console)
			return
		}
		for _, warning := range warnings {
			notice(terminal.NoticeWarning, warning)
		}
	}
	// A shell can settle after the model. It must not release a startup
	// prompt after a list pause or an interrupted checkpoint edit.
	stopAutoDispatch := r.listPaused()
	startInitialMessage := func() {
		if len(r.initialMessages) == 0 || stopAutoDispatch {
			return
		}
		message := r.initialMessages[0]
		r.initialMessages = r.initialMessages[1:]
		startAuthored(message, inputPrompt)
	}
	// startOAuthLogin admits one interactive OAuth sign-in from the idle
	// dispatch. No active loop, run, queued input, compaction, bridge
	// preparation, or queued post-run compaction may own the runtime. The
	// worker reports through channels; only the REPL goroutine mutates
	// runtime state. The two grants share ownership and launch behavior but
	// keep separate worker constructors and credential entries.
	startOAuthLogin := func(account, label string, closeBrowser bool, panel *codexLoginPanel, activate func() (terminal.NoticeKind, string), run func(context.Context, chan<- oauthLoginUpdate) oauthLoginResult) error {
		if err := r.authCommandAvailable(console, "login"); err != nil {
			return err
		}
		if r.loops != nil && r.loops.Snapshot().Active {
			return r.localizedError("login.stop-loop")
		}
		if r.queuedInputs != nil && r.queuedInputs() > 0 {
			return r.localizedError("login.finish-queued")
		}
		releaseAccount, err := researchers.beginAccountChange(account, r.chineseUI())
		if err != nil {
			return err
		}
		cancelACEndTurn()
		ctx, stop := context.WithCancel(context.Background())
		updates := make(chan oauthLoginUpdate)
		done := make(chan oauthLoginResult, 1)
		login = &oauthLoginSession{cancel: stop, done: done, store: r.store, label: label, activate: activate, closeBrowser: closeBrowser, panel: panel, releaseAccount: releaseAccount}
		if panel != nil {
			r.codexLogin = login
		}
		loginDone, loginUpdates = done, updates
		r.state = StateAuthenticating
		r.syncBridge()
		go func() { done <- run(ctx, updates) }()
		r.draw(console)
		return nil
	}
	startOpenAILogin := func() error {
		req := oauthLoginRequest{agentDir: r.agentDir, transport: r.openAITransport, bind: r.openAIBind, browser: r.openAIBrowser, rename: r.openAIRename}
		return startOAuthLogin("openai", "ChatGPT", true, nil, r.activateOpenAILogin, func(ctx context.Context, updates chan<- oauthLoginUpdate) oauthLoginResult {
			return runOpenAILogin(ctx, req, updates)
		})
	}
	startCodexBrowserLogin := func() error {
		req := oauthLoginRequest{agentDir: r.agentDir, transport: r.codexTransport, codexBind: r.codexBind, browser: r.codexBrowser, rename: r.codexRename}
		return startOAuthLogin("openai-codex", "OpenAI Codex", true, &codexLoginPanel{chinese: r.chineseUI()}, r.activateCodexLogin, func(ctx context.Context, updates chan<- oauthLoginUpdate) oauthLoginResult {
			return runCodexLogin(ctx, req, updates)
		})
	}
	startCodexDeviceLogin := func() error {
		req := oauthLoginRequest{agentDir: r.agentDir, transport: r.codexTransport, browser: r.codexBrowser, rename: r.codexRename, wait: r.codexWait}
		return startOAuthLogin("openai-codex", "OpenAI Codex", false, &codexLoginPanel{chinese: r.chineseUI()}, r.activateCodexLogin, func(ctx context.Context, updates chan<- oauthLoginUpdate) oauthLoginResult {
			return runCodexDeviceLogin(ctx, req, updates)
		})
	}
	compactionInProgress := errors.New("compaction is already running")
	startManualCompactWorker := func() error {
		res := manualCompact
		if res == nil {
			return errors.New("no compaction reservation")
		}
		if res.started {
			return compactionInProgress
		}
		if exiting {
			return errors.New("cannot compact while exiting")
		}
		if writeErr := r.store.WriteError(); writeErr != nil {
			return writeErr
		}
		if r.selector != nil || r.settingsPicker != nil {
			return errors.New("close the open picker before compacting")
		}
		mode := inputCompact
		if res.resumeUnfinished && !r.listPaused() {
			// Decide after the outgoing run has settled, before the checkpoint
			// changes the projection. A cleanly finished answer is not restarted.
			proj, err := r.store.Projection()
			if err != nil {
				return err
			}
			if r.unfinishedTurn(proj.Flat) {
				mode = inputCompactResume
			}
		}
		admitted, reason := startInputMode(agent.UserInput{}, res.focus, mode, false)
		if !admitted {
			return fmt.Errorf("compaction could not start (%s)", reason)
		}
		res.started = true
		return nil
	}
	// /compact, /ac compact, and Bridge share one reservation. Only the AC
	// variant may resume an unfinished task after the checkpoint.
	startManualCompact := func(focus string, resumeUnfinished, mini bool) error {
		if r.store == nil {
			return errors.New("no session")
		}
		if manualCompact != nil || compacting || r.compactActive || r.compactPending || r.ac.Snapshot().Compacting {
			return compactionInProgress
		}
		if exiting {
			return errors.New("cannot compact while exiting")
		}
		if login != nil {
			return r.localizedError("login.before-compacting", login.label)
		}
		if r.reloadPending {
			return r.localizedError("error.wait-reload")
		}
		if writeErr := r.store.WriteError(); writeErr != nil {
			return writeErr
		}
		if r.selector != nil || r.settingsPicker != nil {
			return errors.New("close the open picker before compacting")
		}
		manualCompact = &manualCompactReservation{focus: focus, resumeUnfinished: resumeUnfinished, mini: mini}
		r.compactPending = true
		r.syncBridge()
		if !busy {
			if err := startManualCompactWorker(); err != nil {
				finishManualCompact(err)
				return err
			}
			return nil
		}
		notice(terminal.NoticeInfo, "Cancelling the run for compaction.")
		cancelRun()
		return nil
	}
	bridge.compactRun = func(focus string) error { return startManualCompact(focus, false, false) }
	restartPromptOrBump := func(finished *runLaunch) bool {
		if finished.mode != inputBump {
			admitted, _ := startInput(finished.input, "", false)
			return admitted
		}
		if err := r.checkBump(false, false); err != nil {
			notice(terminal.NoticeError, r.localized("notice.bump-reload", err.Error()))
			return false
		}
		admitted, _ := startInputMode(agent.UserInput{}, "", inputBump, false)
		return admitted
	}
	bridge.reloadRun = func() error {
		_, err := r.handleReloadCommand("", io.Discard)
		if err != nil {
			notice(terminal.NoticeWarning, r.localized("notice.resource-reload-failed", err.Error()))
		}
		r.draw(console)
		return err
	}
	checkAndStartEndTurnCompact := func() {
		if writeErr := r.store.WriteError(); writeErr != nil {
			notice(terminal.NoticeError, r.localized("notice.storage-blocked-new", writeErr.Error()))
			return
		}
		checker := agent.New(r.store, r.reg, r.prov, nil)
		_, checkErr := checker.CheckCompaction(r.cfg)
		var noWork *agent.CompactionNoWorkError
		if errors.As(checkErr, &noWork) {
			return
		}
		if checkErr != nil {
			notice(terminal.NoticeError, checkErr.Error())
			return
		}
		startInputMode(agent.UserInput{}, "", inputCompactEndTurn, false)
	}
	endTurnReady := func() bool {
		if busy || r.shellActive || exiting || r.state != StateIdle || r.selector != nil {
			return false
		}
		proj, err := r.store.Projection()
		if err != nil {
			return false
		}
		usage, usageID, hasUsage := r.store.LastContextUsage()
		tokens := agent.ProjectedContextTokens(proj, r.cfg, usage, usageID, hasUsage)
		return r.ac.ShouldCompactAtEndOfTurn(tokens, r.cfg.Model.ContextWindow, r.settings.Compaction.Enabled, true, false)
	}
	scheduleEndTurn := func() {
		cancelACEndTurn()
		if !endTurnReady() {
			return
		}
		delay := r.ac.Snapshot().EndOfTurnDelay
		if delay <= 0 {
			checkAndStartEndTurnCompact()
			return
		}
		acEndTurnTimer.Reset(delay)
		acEndTurnTimeout = acEndTurnTimer.C
	}
	acCommand := func(args string) {
		r.handleACCommand(args, out, func(focus string) {
			if err := startManualCompact(focus, true, false); err != nil {
				if errors.Is(err, compactionInProgress) {
					notice(terminal.NoticeInfo, "Compaction is already running.")
				} else {
					notice(terminal.NoticeError, err.Error())
				}
			}
		}, cancelACEndTurn,
			func() bool { return acEndTurnTimeout != nil }, scheduleEndTurn)
	}
	fastCommand := func(args string) {
		r.handleFastCommand(args, out)
		r.syncBridge()
	}
	stopLoopCommand := func() {
		if r.loops == nil {
			return
		}
		state, stopped, err := r.loops.Stop("Stopped by user")
		if err != nil {
			notice(terminal.NoticeError, "Could not stop loop: "+err.Error())
		} else if !stopped {
			notice(terminal.NoticeInfo, "No active loop")
		} else {
			// A pending summary or its reload retry must not reselect resume.
			if manualCompact != nil && launch != nil && launch.listID != "" {
				manualCompact.resumeUnfinished = false
			}
			notice(terminal.NoticeWarning, fmt.Sprintf("Loop stopped after %d iteration(s)", state.CurrentStep+1))
		}
		console.SetLoopStatus(r.loops.StatusLine())
		r.draw(console)
	}
	quotaTimer := time.NewTimer(time.Hour)
	if !quotaTimer.Stop() {
		<-quotaTimer.C
	}
	defer quotaTimer.Stop()
	var quotaTick <-chan time.Time
	stopQuotaTimer := func() {
		if !quotaTimer.Stop() {
			select {
			case <-quotaTimer.C:
			default:
			}
		}
		quotaTick = nil
	}
	armQuotaTimer := func() {
		if quotaTick != nil {
			return
		}
		due, ok := quota.due()
		if !ok {
			return
		}
		delay := time.Until(due)
		if delay < 0 {
			delay = 0
		}
		quotaTimer.Reset(delay)
		quotaTick = quotaTimer.C
	}
	// The manual /usage report has its own slot, context, and deadline. It
	// never shares the background quota worker or alters the active run.
	var usage *usageRequest
	var usageDone <-chan usageJobResult
	var usageDeadline <-chan time.Time
	var usageAccounts <-chan usageAccountsResult
	syncUsage := func() {
		if usage == nil {
			usageDone, usageDeadline, usageAccounts = nil, nil, nil
			return
		}
		usageDone, usageDeadline = usage.done, usage.deadline
		usageAccounts = nil
		if !usage.retired && !usage.expired {
			usageAccounts = usage.accounts
		}
	}
	retireUsage := func() {
		// A panel never outlives its request. The next draw clears the region.
		r.usagePanel = nil
		if usage != nil {
			usage.retire()
			syncUsage()
		}
	}
	defer retireUsage()
	retireContext := func() {
		r.contextPanel = nil
	}
	defer retireContext()
	// openContext consumes a bare /context locally. The configuration is
	// captured once on the REPL thread; the snapshot is measured after the
	// store lock is released and never calls DynamicConfig.
	openContext := func() {
		if suspendPending || exiting {
			return
		}
		cfg := r.cfg
		snapshot, err := r.store.ContextSnapshot()
		if err != nil {
			retireContext()
			notice(terminal.NoticeError, "Context unavailable: cannot read the active session path.")
			r.draw(console)
			return
		}
		breakdown := agent.ContextBreakdown(snapshot, cfg)
		r.contextPanel = newContextView(breakdown)
		r.draw(console)
	}
	startUsage := func(arg string, fromPicker bool) {
		// The settling run can still take input after a suspend or shutdown
		// request, but the usage worker has already been retired.
		if suspendPending || exiting {
			return
		}
		view := r.usagePanel
		if view == nil {
			view = &usageView{}
			r.usagePanel = view
		}
		if usage != nil {
			if !fromPicker {
				view.setDetail("", []usageRow{{text: "Usage request already in progress.", token: terminal.TokenWarning}})
				r.draw(console)
			}
			return
		}
		if fromPicker {
			view.oneRowDetail = true
		}
		capture, refusal := r.usageCapture(arg)
		if pending := view.confirmation; pending != nil {
			view.confirmation = nil
			if refusal != "" || !pending.matches(capture) {
				view.setDetail("", []usageRow{{text: "Usage canceled. Account configuration changed.", token: terminal.TokenWarning}})
				r.draw(console)
				return
			}
			capture.consent = true
		} else if refusal == "" && capture.routes.custom {
			view.confirmation = newUsageConfirmation(capture, fromPicker)
			r.draw(console)
			return
		}
		if refusal != "" {
			view.setDetail("", []usageRow{{text: refusal, token: terminal.TokenError}})
			if fromPicker {
				view.removeAccount(arg)
			}
		} else {
			view.setDetail(capture.providerID, usageLoadingRows(capture.providerID))
		}
		var accounts chan usageAccountsResult
		var candidates []usageCapture
		discover := r.usageDiscover
		if !fromPicker && r.models != nil {
			accounts = make(chan usageAccountsResult, 1)
			candidates = r.usageAccountCandidates(view.providerID)
			if discover == nil {
				discover = discoverUsageAccounts
			}
			view.showAccountStatus("checking local credentials…", terminal.TokenMuted)
		}
		r.draw(console)
		if accounts == nil && refusal != "" {
			return
		}
		usage = r.startUsageJob(capture, func(ctx context.Context) usageReport {
			if accounts != nil {
				ids, reason := discover(ctx, candidates)
				accounts <- usageAccountsResult{ids: ids, reason: reason, completedAt: time.Now()}
			}
			if refusal != "" {
				return usageReport{}
			}
			return fetchUsageReport(ctx, capture)
		})
		usage.accounts, usage.models = accounts, r.models
		syncUsage()
	}
	publishUsageAccounts := func(result usageAccountsResult) {
		usage.accounts = nil
		syncUsage()
		view := r.usagePanel
		switch {
		case result.completedAt.After(usage.cutoff):
			view.showAccountStatus("request timed out.", terminal.TokenError)
		case r.models != usage.models:
			view.showAccountStatus("model configuration changed.", terminal.TokenError)
		case result.reason != "":
			view.showAccountStatus(string(result.reason)+".", terminal.TokenError)
		default:
			view.showAccounts(result.ids)
		}
	}
	showUsageTimeout := func(request *usageRequest) {
		if request.accounts != nil {
			r.usagePanel.showAccountStatus("request timed out.", terminal.TokenError)
		}
		if id := request.capture.providerID; id != "" {
			r.usagePanel.showReport(usageReport{providerID: id, reason: usageReasonTimeout})
		}
		r.draw(console)
	}
	settleUsage := func(result usageJobResult) {
		request := usage
		request.stopDeadline()
		printable := !request.retired && !request.expired
		timedOut := printable && !request.completedInTime(result)
		stale := printable && !timedOut && (result.report.usable() || request.capture.models != nil) && !r.usageStillCurrent(request.capture)
		if printable && !timedOut {
			// The worker sends the list before completion. Preserve it even
			// when select observes the final report first.
			select {
			case accounts := <-request.accounts:
				publishUsageAccounts(accounts)
			default:
			}
		}
		usage = nil
		syncUsage()
		if r.usageObserved != nil {
			r.usageObserved(result.report, printable && !timedOut && !stale)
		}
		if !printable {
			return
		}
		if timedOut {
			showUsageTimeout(request)
			return
		}
		if stale {
			id := request.capture.providerID
			r.usagePanel.showReport(usageReport{providerID: id, reason: usageReasonChangedConfig})
			r.usagePanel.removeAccount(id)
		} else if result.report.providerID != "" {
			r.usagePanel.showReport(result.report)
			if result.report.reason == usageReasonNoCredential || result.report.reason == usageReasonChangedKey {
				r.usagePanel.removeAccount(result.report.providerID)
			}
		}
		r.draw(console)
	}
	suspend := func() error {
		quota.pauseAccount()
		stopQuotaTimer()
		retireUsage()
		retireContext()
		if err := r.lifecycle.Suspend(); err != nil {
			return err
		}
		inputs = console.Inputs
		r.beginTerminalColorQuery(console)
		r.draw(console)
		return console.Err()
	}
	console.SetDeferDraw(false)
	if r.loops != nil {
		console.SetLoopStatus(r.loops.StatusLine())
		if r.loops.InvalidListReplay() {
			notice(terminal.NoticeWarning, "Ignored invalid saved list loop state.")
		}
		if _, reason := r.loops.Snapshot().ListPause(); reason != "" {
			notice(terminal.NoticeWarning, listPauseNotice(reason))
		}
	}
	if quota.observe(r) {
		stopQuotaTimer()
	}
	r.draw(console)
	startInitialMessage()
	resizeTimer := time.NewTimer(time.Hour)
	if !resizeTimer.Stop() {
		<-resizeTimer.C
	}
	defer resizeTimer.Stop()
	var resizeTimeout <-chan time.Time
	requestResizeDraw := func() {
		// A scheduled frame may draw before the resize timer fires. Prepare
		// picker rows now so that frame uses the new width and row budget.
		r.refreshPickerRows(console)
		if shell != nil || len(pendingShells) > 0 {
			buildShellPreview()
		}
		console.RequestResizeDraw()
		if !resizeTimer.Stop() {
			select {
			case <-resizeTimer.C:
			default:
			}
		}
		resizeTimer.Reset(150 * time.Millisecond)
		resizeTimeout = resizeTimer.C
	}
	// Stop terminal work before cancelling the run. Keep the REPL alive
	// only to settle the worker and handle its events and bridge receipts.
	releaseTerminal := func() {
		quota.pauseAccount()
		stopQuotaTimer()
		released = true
		suspendPending = false
		retireUsage()
		retireContext()
		frameTimer.Stop()
		resizeTimer.Stop()
		frameTick, resizeTimeout, themeChanges = nil, nil, nil
		cancelACEndTurn()
		console.Release()
		r.tty.Restore()
		inputs = nil
		for i := range pendingInputs {
			pendingInputs[i].Release()
		}
		pendingInputs = nil
	}
	for {
		lastInput.Release()
		if !busy && !compacting && manualCompact == nil && len(pendingShells) > 0 {
			flushPendingShells()
		}
		accountVisible := quota.active.kind == "deepseek" && quota.displayValid
		if (exiting || released || suspendPending) && (quota.active.kind == "deepseek" || r.ov.Provider == "deepseek") {
			quota.pauseAccount()
			stopQuotaTimer()
			if accountVisible && !released && !exiting {
				r.draw(console)
			}
		} else if quota.observe(r) {
			stopQuotaTimer()
			if accountVisible {
				r.draw(console)
			}
		}
		if exiting && !operationActive() && login == nil {
			if count := len(r.recovery); count > 0 {
				fmt.Fprintln(out, terminal.Sanitize(r.localized("notice.exit-undelivered", count)))
			}
			return console.Err()
		}
		if suspendPending && !operationActive() && login == nil {
			suspendPending = false
			if err := suspend(); err != nil {
				return err
			}
		}
		if err := console.Err(); err != nil {
			if !operationActive() && login == nil {
				return err
			}
			exiting = true
			cancelAll()
			cancelLogin()
		}
		if exiting {
			stopQuotaTimer()
			retireUsage()
			retireContext()
		} else {
			quota.pump(r)
			armQuotaTimer()
		}
		inputSource := inputs
		fromPendingInput := len(pendingInputs) > 0
		if fromPendingInput {
			queued := make(chan terminal.Input, 1)
			queued <- pendingInputs[0]
			close(queued)
			inputSource = queued
		}
		pendingStream := stream.Pending() || thinkingStream.Pending()
		if !released && frameTick == nil {
			if delay := replFrameDelay(pendingStream, console.NeedsDraw(), shell != nil, operationActive(), activityText != ""); delay != 0 {
				frameTimer.Reset(delay)
				frameTick = frameTimer.C
			}
		}
		select {
		case <-quotaTick:
			quotaTick = nil
			if quota.expireAccount() {
				r.draw(console)
			}
		case <-resizeTimeout:
			resizeTimeout = nil
			r.draw(console)
		case <-acEndTurnTimeout:
			acEndTurnTimeout = nil
			if endTurnReady() {
				checkAndStartEndTurnCompact()
			}
		case <-researchers.updates:
			views, _, _ := researchers.snapshot()
			for id := range shownResearchers {
				if !slices.ContainsFunc(views, func(view subagentView) bool { return view.ID == id }) {
					delete(shownResearchers, id)
				}
			}
			for _, view := range views {
				shown := shownResearchers[view.ID]
				if view.Status != shown.Status && subagentTerminal(view.Status) {
					notice(terminal.NoticeInfo, subagentStatusLine(view)+". Use /agents to inspect.")
				}
				if view.Status == subagentRunning && view.Report != "" && view.Report != shown.Report {
					notice(terminal.NoticeInfo, "Researcher report ("+view.ID+", untrusted): "+terminal.Sanitize(view.Report))
				}
				if view.Correction != nil && view.Correction != shown.Correction {
					notice(terminal.NoticeInfo, fmt.Sprintf("Correction %d: %s (%s)", view.Correction.Command, view.Correction.State, view.ID))
				}
				shownResearchers[view.ID] = view
			}
		case <-themeChanges:
			if err := r.reloadTheme(); err != nil {
				if err.Error() != lastThemeWatchError {
					notice(terminal.NoticeWarning, r.localized("notice.theme-reload-failed", err.Error()))
					lastThemeWatchError = err.Error()
				}
				continue
			}
			lastThemeWatchError = ""
			if watch != nil {
				watch.SetSelected(r.selectedUserThemePath())
			}
			r.draw(console)
		case <-frameTick:
			frameTick = nil
			_, beforeFrames, _, _ := console.FrameStats()
			console.BeginFrame()
			if shell != nil || len(pendingShells) > 0 {
				needsPreview := shellPreviewDirty
				if !needsPreview && shell != nil {
					_, revision := shell.collector.Snapshot()
					needsPreview = revision != lastShellRevision
				}
				if needsPreview {
					buildShellPreview()
				}
			}
			// Expire stalled estimates on the existing activity clock.
			// The last completed rate, if any, takes over again.
			if rate := r.liveRate; rate != nil && !time.Now().Before(rate.LiveUntil) {
				r.liveRate = nil
				console.SetThroughput(r.footerRate(time.Now()))
			}
			thinkingStream.Flush()
			stream.Flush()
			if retryCountdown != nil {
				if text := retryCountdown.text(time.Now()); text != activityText {
					activityText = text
					console.Status(activityFrame())
				}
			}
			if operationActive() && activityText != "" && time.Since(lastSpinner) >= 80*time.Millisecond {
				spinnerIndex = (spinnerIndex + 1) % len(spinnerFrames)
				lastSpinner = time.Now()
				console.Status(activityFrame())
			}
			console.Flush()
			_ = console.EndFrame()
			_, afterFrames, _, _ := console.FrameStats()
			r.timerFrames += afterFrames - beforeFrames
		case sig := <-signals:
			if released && (isResize(sig) || isSuspend(sig) || isResume(sig)) {
				continue
			}
			if isResize(sig) {
				requestResizeDraw()
				continue
			}
			if isSuspend(sig) {
				if operationActive() {
					suspendPending = true
					retireUsage()
					retireContext()
					cancelAll()
				} else if login != nil {
					suspendPending = true
					retireUsage()
					retireContext()
					cancelLogin()
				} else if err := suspend(); err != nil {
					return err
				}
				continue
			}
			if isResume(sig) {
				// Reacquire tail only, no full replay (3.3, P2-032).
				if !operationActive() {
					r.draw(console)
				}
				continue
			}
			if isShutdown(sig) {
				exiting = true
			}
			if operationActive() {
				cancelAll()
			} else if login != nil {
				cancelLogin()
			} else {
				return nil
			}
		case req := <-bridge.requests():
			bridge.start, bridge.startInput, bridge.activeLoop = start, startInput, activeLoop
			bridge.handle(req, busy || login != nil)
		case <-bridge.completed():
			bridge.start, bridge.startInput, bridge.activeLoop = start, startInput, activeLoop
			bridge.finishPreparation(busy || login != nil)
			r.draw(console)
		case <-bridge.timeout():
			bridge.expireAttachment()
			r.draw(console)
		case job := <-bridge.searchResults():
			bridge.finishSearch(job)
		case update := <-loginUpdates:
			// A worker send can win its select even after cancellation.
			if login.cancelled {
				continue
			}
			if panel := login.panel; panel != nil {
				if update.link != "" {
					panel.link = update.link
					panel.temporaryPort = update.osPort
				}
				panel.manualOpen = panel.manualOpen || update.manualOpen
				if update.submit != nil {
					login.submit = update.submit
					login.secretActive = true
					console.BeginSecret()
				}
				if update.deviceCode != "" {
					panel.code, panel.link, panel.openDevice = update.deviceCode, update.deviceURL, update.openDevice
				}
			} else {
				if update.link != "" {
					notice(terminal.NoticeInfo, r.localized("notice.signin-browser", login.label, update.link))
				}
				if update.manualOpen {
					notice(terminal.NoticeInfo, r.localized("notice.signin-browser-manual"))
				}
			}
			r.draw(console)
			if update.shown != nil {
				close(update.shown)
			}
		case result := <-loginDone:
			settleLogin(result)
		case result := <-quota.done:
			if result.kind == "deepseek" {
				stopQuotaTimer()
			}
			if quota.handleResult(result) {
				r.draw(console)
			}
		case res := <-shellResults:
			settled := shell
			shell, shellResults = nil, nil
			if settled == nil {
				continue
			}
			pending := pendingShell{lifetime: settled, result: res}
			if busy || compacting || manualCompact != nil {
				// A completed command waits for the model boundary. It is never
				// appended inside an unsettled tool exchange or compaction.
				pendingShells = append(pendingShells, pending)
				r.shellActive = true
				shellPreviewDirty = true
				buildShellPreview()
				r.syncBridge()
				if !exiting {
					r.draw(console)
				}
				continue
			}
			console.ClearShellPreview()
			settleCompletedShell(pending)
			r.shellActive = shell != nil || len(pendingShells) > 0
			shellPreviewDirty = true
			buildShellPreview()
			if !busy {
				console.Status("")
				r.refreshPresentation(console)
			}
			r.draw(console)
			if !exiting && r.state == StateIdle && shell == nil && len(pendingShells) == 0 {
				startInitialMessage()
			}
		case result := <-usageAccounts:
			publishUsageAccounts(result)
			r.draw(console)
		case result := <-usageDone:
			settleUsage(result)
		case cutoff := <-usageDeadline:
			// A buffered result wins only if it actually finished in time.
			// A test can inject an earlier cutoff through the timer seam.
			if !cutoff.IsZero() && cutoff.Before(usage.cutoff) {
				usage.cutoff = cutoff
			}
			select {
			case result := <-usage.done:
				settleUsage(result)
			default:
				usage.expire()
				syncUsage()
				showUsageTimeout(usage)
			}
		case result := <-mcpEditResults:
			kind, text := r.settleMCPEdit(result)
			notice(kind, text)
			r.draw(console)
		case ev := <-events:
			recordEventFrames(func() { applyEvent(ev) })
		case err := <-done:
			if observable, ok := r.prov.(interface {
				SetRetryObserver(func(provider.RetryInfo))
			}); ok {
				observable.SetRetryObserver(nil)
			}
			_, doneFramesBefore, _, _ := console.FrameStats()
			// Drain events before drawing the next prompt. A completed run can
			// otherwise race its final text delta through this select.
			for len(events) > 0 {
				ev := <-events
				recordEventFrames(func() { applyEvent(ev) })
			}
			console.SetLoopStatus(r.loops.StatusLine())
			finished := launch
			launch = nil
			r.reloadInputBytes = 0
			reloadRequested := reloadLaunch != nil
			listRun := finished != nil && finished.listID != ""
			listState := r.loops.Snapshot()
			_, pauseReason := listState.ListPause()
			checkpointEditStopped := errors.Is(err, agent.ErrCheckpointEdit)
			stopAutoDispatch = checkpointEditStopped || pauseReason != "" ||
				(listRun && (err != nil || listState.ListTurn().ID != finished.listID))
			// A bump that never reached RunStart failed admission asynchronously.
			// Suppress only its refusal notice; the original error still drives
			// queue, bridge, and scheduling decisions below.
			bumpBeforeStart := bumpAwaitingStart && (finished == nil || !finished.retry)
			bumpAwaitingStart = false
			cancel()
			busy = false
			bridge.runStarting = false
			bridge.runCancelling = false
			pendingFlushOK := flushPendingShells()
			compactionCommitted := r.ac.Snapshot().CompactionCount > compactionCountAtStart
			outgoingManual := manualCompact != nil && !manualCompact.started
			acManual := manualCompact != nil && manualCompact.started && manualCompact.resumeUnfinished
			settledCompact := manualCompact
			manualCompleted := settledCompact != nil && settledCompact.started && compactionCommitted
			if manualCompact != nil && manualCompact.started {
				// A failure in input delivered after the checkpoint cannot undo
				// the compaction. The normal run error path still reports it.
				compactErr := err
				if manualCompleted {
					compactErr = nil
				}
				finishManualCompact(compactErr)
			}
			// Queued input can arrive after the run's last queue poll but before
			// its settled event reaches this loop. Continue it after a clean run;
			// on cancellation or failure, restore it to the editor instead.
			var undelivered []string
			var lateQueueLoop *agent.Loop
			recoveredInFlight := r.recoverInFlight()
			if recoveredInFlight > 0 {
				notice(terminal.NoticeWarning, r.localized("notice.attachment-undelivered"))
			}
			if activeLoop != nil {
				pendingSteering := activeLoop.PendingSteering()
				pendingFollowUp := activeLoop.PendingFollowUp()
				if err == nil && !stopAutoDispatch && !reloadRequested && !exiting && !outgoingManual && pendingFlushOK && (len(pendingSteering) > 0 || len(pendingFollowUp) > 0) {
					lateQueueLoop = activeLoop
				} else {
					undelivered = append(r.takeSteering(activeLoop), activeLoop.ClearFollowUp()...)
				}
			}
			if lateQueueLoop != nil {
				activeLoop = lateQueueLoop
				showQueuedMessages()
			} else {
				activeLoop = nil
				showQueuedMessages()
			}
			retryFailedToStart := finished != nil && finished.retry && !finished.started
			if retryFailedToStart {
				undelivered = append(finished.stranded, undelivered...)
				if recoveredInFlight == 0 {
					undelivered = recoverOriginal(finished.input, undelivered)
				}
			}
			// A configuration write can fail before the answer is attempted.
			// Only that unsent input is safe to restore ahead of queued text.
			if finished != nil && finished.pendingAnswer {
				undelivered = recoverOriginal(finished.input, undelivered)
			}
			if !reloadRequested {
				recoverDraft(undelivered)
			}
			closeStreams()
			console.SetThinking(false)
			console.ClearToolRow()
			for _, active := range r.activeTools {
				// A result append can fail after execution. Keep its identity,
				// but never claim success or leave a queued start running.
				status.UpdateSummary(active.name, active.callID, active.summary, "interrupted", presentationDisplay(r.settings), r.theme, noColorEnvironment())
			}
			if len(r.activeTools) > 0 {
				toolSpacing.pending = true
			}
			finishTools()
			// /loop-stop can clear a saved pause before the worker returns.
			if listRun && finished.started && err == nil && r.store.WriteError() == nil {
				switch {
				case pauseReason != "":
					notice(terminal.NoticeWarning, listPauseNotice(pauseReason))
				case listState.ListSafetyStopped():
					notice(terminal.NoticeWarning, listState.ReasonDone)
				case listState.ListComplete():
					notice(terminal.NoticeSuccess, loop.CompletionText(listState))
				}
			}
			r.activeTools = nil
			retryCountdown = nil
			if !exiting {
				setActivity("")
			} else {
				activityText = ""
			}
			if checkpointEditStopped {
				if r.store.WriteError() != nil || runOutcome == event.OutcomeUnsaved {
					r.state = StateStorageBlocked
					notice(terminal.NoticeError, "Storage is blocked. Open a checked copy or use /new. "+err.Error())
				} else {
					notice(terminal.NoticeWarning, err.Error())
				}
			} else if bumpBeforeStart {
				// Silent admission refusal before RunStart. Preserve the
				// storage block without a notice; normal runs keep their
				// failure, cancellation, and unsaved-output reports.
				if runOutcome == event.OutcomeUnsaved {
					r.state = StateStorageBlocked
				}
			} else if errors.Is(err, context.Canceled) {
				if runOutcome == event.OutcomeUnsaved {
					r.state = StateStorageBlocked
					notice(terminal.NoticeError, "UNSAVED output. Storage is blocked; do not continue this session. Open a checked copy or use /new.")
				} else if retryFailure != "" {
					// Pi reports an aborted retry as a failed one.
					notice(terminal.NoticeError, retryFailure)
				} else if visibleRunText && runOutcome == event.OutcomeInterrupted {
					notice(terminal.NoticeWarning, "The run was interrupted. Any streamed partial response was saved with an interrupted outcome; review it before continuing.")
				} else if visibleRunText {
					notice(terminal.NoticeWarning, "Visible output was saved, but the operation was cancelled.")
				} else {
					notice(terminal.NoticeWarning, "Request cancelled.")
				}
			} else if err != nil {
				var noWork *agent.CompactionNoWorkError
				// Retries that ended in failure report their own outcome, like
				// Pi's auto_retry_end message.
				failureText := err.Error()
				if retryFailure != "" {
					failureText = retryFailure
				}
				switch {
				case errors.As(err, &noWork):
					message := "Nothing to compact yet. Recent conversation is already within the retained budget."
					switch noWork.Disposition {
					case agent.CompactionEmpty:
						message = "Nothing to compact yet. The session has no conversation history."
					case agent.CompactionAlreadyDone:
						message = "Nothing to compact yet. This session is already compacted."
					}
					if acManual && !r.listPaused() {
						if proj, projErr := r.store.Projection(); projErr == nil && r.unfinishedTurn(proj.Flat) {
							message += " Use /bump to continue the unfinished task."
						}
					}
					notice(terminal.NoticeInfo, message)
				case runOutcome == event.OutcomeUnsaved:
					r.state = StateStorageBlocked
					notice(terminal.NoticeError, "UNSAVED output. Storage is blocked; do not continue this session. Open a checked copy or use /new. "+err.Error())
				case runOutcome == event.OutcomeInterrupted && visibleRunText:
					notice(terminal.NoticeError, failureText)
				case visibleRunText && runOutcome == event.OutcomeDurable:
					notice(terminal.NoticeWarning, "The visible response was saved, but the operation did not complete. "+err.Error())
				default:
					notice(terminal.NoticeError, failureText)
				}
			}
			if manualCompleted || (err == nil && !bumpBeforeStart && (compacting || compactionCommitted)) {
				// Pi renders the committed compaction entry as a collapsed
				// summary box with the token count; the summary stays hidden.
				tokens := 0.0
				if path, pathErr := r.store.ActivePath(); pathErr == nil {
					for i := len(path) - 1; i >= 0; i-- {
						if path[i].Compaction != nil {
							tokens = path[i].Compaction.TokensBefore
							break
						}
					}
				}
				for _, line := range terminal.FormatMetadataMessage("[compaction] ", session.CompactionCollapsedText(tokens), console.StatusWidth(), noColorEnvironment(), presentationDisplay(r.settings), r.theme) {
					fmt.Fprintln(out, line)
				}
			}
			if compacting {
				// A finished compaction rewrote history: move the fence even
				// when the run itself was refused or failed.
				r.bumpContextRev()
			}
			compacting = false
			ownsReload := reloadRequested && reloadLaunch == finished &&
				finished.store == r.store && finished.sessionID == r.store.Header().ID && finished.generation == r.generation
			if exiting {
				r.reloadPending = false
				if manualCompact != nil {
					// Quit wins over a reservation that has not started. Report the
					// pre-start failure exactly once and never dispatch.
					finishManualCompact(context.Canceled)
				}
				// A running shell still owns a worker. Only the combined loop gate
				// may return; it also restores the terminal before exit.
				_, doneFramesAfter, _, _ := console.FrameStats()
				r.eventFrames += doneFramesAfter - doneFramesBefore
				continue
			}
			settledState := r.pickerCloseState(false, runOutcome, r.state)
			r.state = settledState
			if settledState == StateIdle && (r.selector != nil || r.settingsPicker != nil) {
				// Block fresh admissions while the picker owns the editor, but
				// do not strand work already accepted by this run.
				r.state = StateSelecting
			}
			skipDispatch := retryFailedToStart
			if reloadRequested {
				skipDispatch = !ownsReload || reloadAborted || suspendPending || !pendingFlushOK || settledState == StateStorageBlocked
				reloadLaunch = nil
				// Resource loading publishes bridge snapshots. Keep the pane
				// unavailable until reload finishes, before admitting a retry.
				if !skipDispatch {
					if _, reloadErr := r.handleReloadCommand("", out); reloadErr != nil {
						notice(terminal.NoticeError, r.localized("notice.resource-reload-failed", reloadErr.Error()))
						skipDispatch = true
					} else if watch != nil {
						watch.SetSelected(r.selectedUserThemePath())
					}
				}
				r.reloadPending = false
				if ownsReload {
					// A complete answer may be persisted before the agent returns
					// context.Canceled at its next turn boundary.
					replayable := (finished.mode == inputPrompt && !finished.input.Empty()) || finished.mode == inputBump
					cancelled := reloadCanReplayCancellation(err)
					retry := replayable && !finished.researcherDispatch && !retryFailedToStart && recoveredInFlight == 0 && cancelled &&
						(!finished.started || runOutcome == event.OutcomeInterrupted || finished.cancelledSummary)
					if listRun {
						sameList := r.loops.Snapshot().ListTurn().ID == finished.listID
						retry = retry && sameList && !finished.pendingAnswer
					}
					retryCompact := settledCompact != nil && settledCompact.started && !manualCompleted && cancelled
					if !skipDispatch {
						switch {
						case retryCompact:
							if compactErr := startManualCompact(settledCompact.focus, settledCompact.resumeUnfinished, settledCompact.mini); compactErr != nil {
								notice(terminal.NoticeError, r.localized("notice.compact-reload", compactErr.Error()))
								skipDispatch = true
							}
						case manualCompleted:
							notice(terminal.NoticeInfo, r.localized("notice.checkpoint-kept"))
						case retry:
							if restartPromptOrBump(finished) {
								// If admission fails before RunStart, the original must
								// return to the editor ahead of this stranded batch.
								launch.retry = true
								launch.stranded, undelivered = undelivered, nil
							} else {
								skipDispatch = true
							}
						}
					}
					if retry && !busy {
						undelivered = recoverOriginal(finished.input, undelivered)
					}
					recoverDraft(undelivered)
				}
				r.syncBridge()
			}
			if !suspendPending {
				if !busy {
					console.Status("")
				}
				r.refreshPresentation(console)
				r.draw(console)
			}
			manualStarted := false
			if manualCompact != nil && !manualCompact.started {
				if manualCompact.cancelled {
					notice(terminal.NoticeInfo, "Compaction cancelled.")
					finishManualCompact(context.Canceled)
				} else if startErr := startManualCompactWorker(); startErr != nil {
					notice(terminal.NoticeError, "Compaction could not start. "+startErr.Error())
					if writeErr := r.store.WriteError(); writeErr != nil {
						r.state = StateStorageBlocked
						notice(terminal.NoticeError, "Storage is blocked: "+writeErr.Error()+" (open a checked copy or /new)")
					}
					finishManualCompact(startErr)
				} else {
					manualStarted = true
					r.draw(console)
				}
			}
			if !manualStarted && !busy && !skipDispatch && !stopAutoDispatch {
				// Finish the current run's accepted input before a startup prompt
				// replaces the loop that owns it.
				if lateQueueLoop != nil && settledState == StateIdle {
					ctx, stop := context.WithCancel(context.Background())
					cancel = stop
					busy = true
					compacting = false
					r.state = StateWaiting
					setWorking()
					activeLoop = lateQueueLoop
					bridge.runStarting = true
					compactionCountAtStart = r.ac.Snapshot().CompactionCount
					launch = &runLaunch{mode: inputPrompt, sessionID: r.store.Header().ID, store: r.store, generation: r.generation, listID: r.loops.Snapshot().ListTurn().ID}
					lateLoop, cfg := lateQueueLoop, activeConfig
					go func() { done <- lateLoop.ContinuePending(ctx, cfg) }()
					r.draw(console)
				} else if settledState == StateIdle {
					startInitialMessage()
				}
				// A new reply after an earlier checkpoint may independently
				// exceed the end-turn target, even when usage was not reported.
				checkEndTurn := !compactionCommitted
				if compactionCommitted {
					if path, pathErr := r.store.ActivePath(); pathErr == nil {
						checkEndTurn = hasAssistantAfterCompaction(path)
					}
				}
				if err == nil && lateQueueLoop == nil && r.state == StateIdle && len(r.initialMessages) == 0 && len(undelivered) == 0 && !exiting && checkEndTurn {
					scheduleEndTurn()
				}
			}
			_, doneFramesAfter, _, _ := console.FrameStats()
			r.eventFrames += doneFramesAfter - doneFramesBefore
		case input, ok := <-inputSource:
			if fromPendingInput {
				pendingInputs[0] = terminal.Input{}
				pendingInputs = pendingInputs[1:]
				pendingInputBytes -= len(input.Key) + len(input.Reply)
			}
			lastInput = input
			if !ok {
				inputs = nil
				if r.login != nil {
					r.cancelLogin(console)
				}
				if operationActive() {
					exiting = true
					cancelAll()
					continue
				}
				if login != nil {
					exiting = true
					cancelLogin()
					continue
				}
				return nil
			}
			if r.login == nil && !input.Paste && r.loops != nil && r.loops.Snapshot().Active {
				key := string(input.Key)
				if key == "\x18" || key == "\x1b[88;6u" {
					stopLoopCommand()
					input.Release()
					lastInput = terminal.Input{}
					if busy {
						cancelActive()
					}
					continue
				}
			}
			if input.Err != nil && login != nil {
				cancelLogin()
				settleLogin(<-login.done)
				if errors.Is(input.Err, io.EOF) {
					return console.Err()
				}
				return input.Err
			}
			if input.Err != nil && r.login != nil {
				r.cancelLogin(console)
				return input.Err
			}
			if len(input.Reply) > 0 {
				if r.handleTerminalReply(console, input.Reply) {
					if watch != nil {
						watch.SetSelected(r.selectedUserThemePath())
					}
					r.draw(console)
				}
				input.Release()
				lastInput = terminal.Input{}
				continue
			}
			if input.Resize {
				requestResizeDraw()
				input.Release()
				lastInput = terminal.Input{}
				continue
			}
			if login != nil && login.secretActive {
				if !input.Paste {
					switch key := string(input.Key); {
					case key == "\x04":
						cancelLogin()
						exiting = true
						input.Release()
						lastInput = terminal.Input{}
						continue
					case len(input.Key) == 1 && input.Key[0] == 26:
						cancelLogin()
						result := <-login.done
						settleLogin(result)
						input.Release()
						lastInput = terminal.Input{}
						if err := suspend(); err != nil {
							return err
						}
						continue
					}
				}
				if input.PasteStart {
					login.pasteOpen = true
				}
				submitted, cancelled, err := console.HandleSecret(input)
				if input.PasteEnd {
					login.pasteOpen = false
				}
				input.Release()
				lastInput = terminal.Input{}
				if err != nil {
					login.panel.inputError = err.Error()
					r.draw(console)
					continue
				}
				if cancelled {
					cancelLogin()
					showLoginStatus(r.localized("login.codex-cancelling", login.label))
					r.draw(console)
					continue
				}
				if submitted {
					secret := console.EndSecret()
					login.secretActive = false
					submit := login.submit
					var submitErr error
					if submit == nil {
						submitErr = r.localizedError("login.codex-input-unavailable")
					} else {
						submitErr = submit(secret)
					}
					secretmem.Wipe(secret[:cap(secret)])
					switch {
					case submitErr == nil:
						showLoginStatus(r.localized("login.codex-accepted"))
					case errors.Is(submitErr, provider.ErrCodexLoginClaimed):
						showLoginStatus(r.localized("login.codex-completing"))
					default:
						// Invalid input does not cancel the listener. Reopen the
						// masked field so another paste can still finish.
						console.BeginSecret()
						login.secretActive = true
						login.panel.inputError = submitErr.Error()
					}
					r.draw(console)
					continue
				}
				r.draw(console)
				continue
			}
			if r.login != nil {
				submitted, cancelled, err := console.HandleSecret(input)
				input.Release()
				lastInput = terminal.Input{}
				if err != nil {
					notice(terminal.NoticeError, err.Error())
					r.draw(console)
					continue
				}
				if cancelled {
					r.cancelLogin(console)
					continue
				}
				if submitted {
					r.finishLogin(console, out)
					continue
				}
				r.draw(console)
				continue
			}
			if login != nil && input.PasteStart {
				r.suppressPaste = true
			}
			if r.suppressPaste {
				if input.PasteStart || input.Paste || input.PasteEnd {
					if input.PasteEnd {
						r.suppressPaste = false
					}
					continue
				}
				// A normal key means no interrupted paste remains queued.
				r.suppressPaste = false
			}
			if login != nil {
				// Login mode never reaches the editor: Esc and Ctrl+C
				// cancel, Ctrl+D cancels and exits, Ctrl+Z cancels,
				// settles, then suspends. In device mode Enter requests the
				// verification page. Other keys are ignored without echo.
				if !input.Paste {
					switch key := string(input.Key); {
					case key == "\r" && !login.cancelled && login.panel != nil && login.panel.openDevice != nil:
						open := login.panel.openDevice
						login.panel.openDevice = nil
						open()
						login.closeBrowser = true
						r.draw(console)
					case key == "\x1b" || key == "\x03":
						if !login.cancelled {
							cancelLogin()
							showLoginStatus(r.localized("login.codex-cancelling", login.label))
							r.draw(console)
						}
					case key == "\x04":
						cancelLogin()
						exiting = true
					case len(input.Key) == 1 && input.Key[0] == 26:
						cancelLogin()
						result := <-login.done
						settleLogin(result)
						if err := suspend(); err != nil {
							return err
						}
					}
				}
				continue
			}
			if r.contextPanel != nil {
				// The panel owns its keys and never submits, queues, or steers.
				// Ctrl+Z falls through to the shared suspend path.
				if input.Paste || input.PasteStart || input.PasteEnd {
					continue
				}
				switch string(input.Key) {
				case "\x1b", "\x03", "\x04":
					retireContext()
					console.RefreshCompletion()
					r.draw(console)
					continue
				case "\x1b[A", "\x1bOA":
					r.contextPanel.moveSelection(-1)
					r.draw(console)
					continue
				case "\x1b[B", "\x1bOB":
					r.contextPanel.moveSelection(1)
					r.draw(console)
					continue
				case "\x1b[5~":
					r.contextPanel.page(-1)
					r.draw(console)
					continue
				case "\x1b[6~":
					r.contextPanel.page(1)
					r.draw(console)
					continue
				case "\r", "\n", "\x1b[C", "\x1bOC":
					if r.contextPanel.open() {
						r.draw(console)
					}
					continue
				case "\x1b[D", "\x1bOD", "\x7f", "\b":
					if r.contextPanel.back() {
						r.draw(console)
					}
					continue
				}
				if len(input.Key) != 1 || input.Key[0] != 26 {
					continue
				}
				retireContext()
				console.RefreshCompletion()
				r.draw(console)
			}
			if r.usagePanel != nil {
				// The panel owns navigation and never submits, queues, or
				// steers. Ctrl+Z falls through to the shared suspend path.
				if input.Paste || input.PasteStart || input.PasteEnd {
					continue
				}
				switch string(input.Key) {
				case "\x1b", "\x03", "\x04":
					retireUsage()
					console.RefreshCompletion()
					r.draw(console)
					continue
				case "\r", "\n":
					if pending := r.usagePanel.confirmation; pending != nil {
						// Check the frame the user saw, not a redraw triggered by Enter.
						if r.usagePanel.confirmedSend(console) {
							startUsage(pending.id, pending.fromPicker)
						} else {
							retireUsage()
							console.RefreshCompletion()
							r.draw(console)
						}
					} else if id := r.usagePanel.confirmedAccount(console); id != "" {
						startUsage(id, true)
					}
					continue
				case "\x1b[A", "\x1bOA":
					r.usagePanel.moveAccount(-1)
					r.draw(console)
					continue
				case "\x1b[B", "\x1bOB":
					r.usagePanel.moveAccount(1)
					r.draw(console)
					continue
				case "\x1b[5~":
					r.usagePanel.pageDetail(-1)
					r.draw(console)
					continue
				case "\x1b[6~":
					r.usagePanel.pageDetail(1)
					r.draw(console)
					continue
				}
				if len(input.Key) != 1 || input.Key[0] != 26 {
					continue
				}
				retireUsage()
				console.RefreshCompletion()
				r.draw(console)
			}
			if !input.Paste && len(input.Key) == 1 && input.Key[0] == 26 {
				if operationActive() {
					suspendPending = true
					retireUsage()
					retireContext()
					cancelAll()
				} else if err := suspend(); err != nil {
					return err
				}
				continue
			}
			if r.settingsPicker != nil {
				if input.Paste {
					continue
				}
				switch string(input.Key) {
				case "\x1b", "\x03":
					closeSettings(true)
				case "\x1b[A", "\x1bOA":
					r.settingsPicker.Move(-1)
					r.draw(console)
				case "\x1b[B", "\x1bOB":
					r.settingsPicker.Move(1)
					r.draw(console)
				case "\x1b[5~":
					r.settingsPicker.Page(-1)
					r.draw(console)
				case "\x1b[6~":
					r.settingsPicker.Page(1)
					r.draw(console)
				case "\r", " ":
					item, selected := r.settingsPicker.SelectedItem()
					if !selected {
						r.draw(console)
						continue
					}
					if item.ID == "model-thinking" && string(input.Key) == "\r" {
						closeSettings(false)
						r.refreshModelsForPicker(notice)
						selector := NewSelector(modelSelectorItems(r), r.ov.Provider+"/"+r.ov.Model)
						selector.Models = true
						selector.ModelThinking = true
						openSelector(selector, "", 0, "", false)
						continue
					}
					_, value, ok := r.settingsPicker.Cycle()
					if !ok {
						r.draw(console)
						continue
					}
					path, err := r.applySetting(item.ID, value, console)
					if err != nil {
						notice(terminal.NoticeError, err.Error())
						r.refreshSettingsPicker()
					} else if path != nil {
						if err := r.persistSettingsValue(path, value.Value); err != nil {
							notice(terminal.NoticeError, r.localized("notice.saved-session-only", err.Error()))
						} else if item.ID == "language" && r.options.Language != "" {
							notice(terminal.NoticeInfo, r.localized("notice.language-default-stored"))
						}
					}
					if err == nil {
						if item.ID == "language" && r.options.Language == "" {
							r.refreshCompletion(console)
							r.refreshSettingsPicker()
						}
						if item.ID == "theme" || item.ID == "color-mode" {
							if watch != nil {
								watch.SetSelected(r.selectedUserThemePath())
							}
						}
						if item.ID == "theme" && r.options.UseTheme != "" {
							notice(terminal.NoticeInfo, r.localized("notice.theme-default-stored"))
						}
					}
					console.RequestFullRedraw()
					r.footerKey = ""
					r.draw(console)
				}
				continue
			}
			if r.selector != nil {
				key := string(input.Key)
				if !input.Paste {
					switch key {
					case "\x1b", string([]byte{3}):
						if r.selector.ModelThinking || r.selector.ModelThinkingLevel {
							r.modelThinkingTarget = ""
							closeSelector(false)
							openSettings()
							continue
						}
						closeSelector(true)
						continue
					case "\x1b[A", "\x1bOA":
						r.selector.Move(-1)
						r.draw(console)
						continue
					case "\x1b[B", "\x1bOB":
						r.selector.Move(1)
						r.draw(console)
						continue
					case "\x1b[5~":
						r.selector.MovePage(-1)
						r.draw(console)
						continue
					case "\x1b[6~":
						r.selector.MovePage(1)
						r.draw(console)
						continue
					case "\x13":
						if !r.selector.Thinking || r.selector.ModelThinkingLevel {
							continue
						}
						selected := r.selector.SelectedItem()
						if selected == nil {
							continue
						}
						if err := r.saveThinkingDefault(selected.ID, out); err != nil {
							notice(terminal.NoticeError, err.Error())
							closeSelector(false)
							continue
						}
						notice(terminal.NoticeInfo, r.localized("notice.thinking-default-saved", selected.ID))
						closeSelector(false)
						continue
					case "\r":
						selected := r.selector.SelectedItem()
						if selected == nil {
							continue
						}
						if r.selector.ModelThinking {
							target := selected.ID
							providerID, modelID, found := strings.Cut(target, "/")
							providerID, modelID = strings.TrimSpace(providerID), strings.TrimSpace(modelID)
							if !found || providerID == "" || modelID == "" {
								notice(terminal.NoticeError, r.localized("notice.invalid-model", target))
								r.modelThinkingTarget = ""
								closeSelector(false)
								openSettings()
								continue
							}
							meta, err := r.models.SelectModel(providerID, modelID)
							if err != nil {
								notice(terminal.NoticeError, err.Error())
								r.modelThinkingTarget = ""
								closeSelector(false)
								openSettings()
								continue
							}
							r.modelThinkingTarget = target
							levelSelector := NewSelector(modelThinkingLevelItems(r, providerID, meta.ID, meta), r.settings.ModelThinkingLevels[target])
							levelSelector.Thinking = true
							levelSelector.ModelThinkingLevel = true
							openSelector(levelSelector, "", 0, "", false)
							continue
						}
						if r.selector.ModelThinkingLevel {
							if err := r.applyModelThinkingLevel(r.modelThinkingTarget, selected.ID, out); err != nil {
								notice(terminal.NoticeError, err.Error())
							}
							r.modelThinkingTarget = ""
							closeSelector(false)
							openSettings()
							continue
						}
						if r.selector.Thinking {
							if _, err := r.command(&terminal.Command{Name: "thinking", Arg: selected.ID}, out); err != nil {
								notice(terminal.NoticeError, err.Error())
								closeSelector(true)
								continue
							}
							closeSelector(false)
							continue
						}
						if r.selector.Models {
							if _, err := r.command(&terminal.Command{Name: "model", Arg: selected.ID}, out); err != nil {
								notice(terminal.NoticeError, err.Error())
								closeSelector(true)
								continue
							}
							closeSelector(r.selectorRestoreOnSuccess)
							continue
						}
						// Only model and thinking pickers can apply changes during a run.
						if busy {
							notice(terminal.NoticeInfo, r.localized("notice.finish-run-first"))
							continue
						}
						if r.selector.AuthMode == AuthCodexMethods {
							method := selected.ID
							closeSelector(false)
							var err error
							switch method {
							case "browser":
								err = startCodexBrowserLogin()
							case "device":
								err = startCodexDeviceLogin()
							default:
								err = r.localizedError("login.unsupported-codex-method", method)
							}
							if err != nil {
								notice(terminal.NoticeError, err.Error())
								r.draw(console)
							}
							continue
						}
						if r.selector.AuthMode == AuthLogin {
							if selected.ID == "openai" {
								closeSelector(false)
								if err := startOpenAILogin(); err != nil {
									notice(terminal.NoticeError, err.Error())
									r.draw(console)
								}
								continue
							}
							if selected.ID == "openai-codex" {
								closeSelector(false)
								if err := r.openCodexLoginMethodSelector(console); err != nil {
									notice(terminal.NoticeError, err.Error())
									r.draw(console)
								}
								continue
							}
							spec, ok := providerregistry.Lookup(selected.ID)
							if !ok || spec.Auth != providerregistry.AuthAPIKey {
								notice(terminal.NoticeError, r.localized("notice.unsupported-login-provider", selected.ID))
								closeSelector(true)
								continue
							}
							if err := r.startLogin(selected.ID, spec.Name, console); err != nil {
								notice(terminal.NoticeWarning, err.Error())
							}
							continue
						}
						if r.selector.AuthMode == AuthLogout {
							selectedCredential := provider.StoredCredential{ProviderID: selected.ID, Kind: r.selector.CredentialKinds[selected.ID]}
							r.finishLogout(selectedCredential, console, out)
							continue
						}
						if !console.PickerFrameCurrent(r.selector.sessionWidth, r.selector.sessionBudget) {
							r.draw(console)
							continue
						}
						if selected.ID == r.store.Header().ID {
							print(r.localized("session.already-current", selected.ID))
							closeSelector(false)
							continue
						}
						next, err := openSelectedSession(selected, r.store.Cwd(), r.store.Persistent(), effectivePromptLanguage(r.options, r.settings))
						if err != nil {
							notice(terminal.NoticeError, err.Error())
							closeSelector(true)
							continue
						}
						act, err := PrepareActivation(next)
						if err != nil {
							notice(terminal.NoticeError, err.Error())
							closeSelector(true)
							continue
						}
						oldID := r.store.Header().ID
						if err := r.replace(next); err != nil {
							notice(terminal.NoticeError, err.Error())
							closeSelector(true)
							continue
						}
						print("resumed " + r.store.Header().ID)
						r.generation++
						replayActivationDocument(emitReplayBlock, act, false, oldID)
						closeSelector(false)
						continue
					}
				}
				if r.selector.AuthMode == AuthCodexMethods {
					continue // The two-choice picker has no editable query.
				}
				before := console.Editor.Text()
				if key == "\x04" {
					// Ctrl+D stays with the focused picker. It deletes forward in
					// the query and never exits the session.
					console.Editor.Delete()
				} else {
					_, _, quit, _ := console.Handle(input, false)
					if quit {
						return console.Err()
					}
				}
				if query := console.Editor.Text(); query != before {
					r.selector.SetFilter(query)
					r.draw(console)
				}
				continue
			}
			if !operationActive() && !input.Paste && len(input.Key) == 1 && input.Key[0] == 16 {
				status, err := r.cycleModel(1)
				if err != nil {
					notice(terminal.NoticeError, err.Error())
				} else {
					console.Status(status)
				}
				r.draw(console)
				continue
			}
			if !operationActive() && !input.Paste && len(input.Key) == 1 && input.Key[0] == 12 {
				r.refreshModelsForPicker(notice)
				openSelector(modelSelector(r), console.Editor.Text(), console.Editor.Pos(), "", true)
				continue
			}
			if !input.Paste && len(input.Key) == 1 && input.Key[0] == 20 {
				// Ctrl+T toggles Pi's reasoning visibility, also during a run.
				r.settings.HideThinkingBlock = !r.settings.HideThinkingBlock
				if err := r.persistSettingsValue([]string{"hideThinkingBlock"}, r.settings.HideThinkingBlock); err != nil {
					notice(terminal.NoticeError, r.localized("notice.saved-session-only", err.Error()))
				}
				r.footerKey = ""
				console.RequestFullRedraw()
				r.draw(console)
				if r.settings.HideThinkingBlock {
					console.Status(r.localized("notice.thinking-hidden"))
				} else {
					console.Status(r.localized("notice.thinking-visible"))
				}
				continue
			}
			if !input.Paste && len(input.Key) == 1 && input.Key[0] == 15 {
				// Ctrl+O expands or collapses shell output, skill blocks, and web
				// cards, like Pi's app.tools.expand. The flag stays in memory and
				// is never saved.
				r.skillExpanded = !r.skillExpanded
				r.footerKey = ""
				shellPreviewDirty = true
				console.RequestFullRedraw()
				r.draw(console)
				if r.skillExpanded {
					console.Status(r.localized("notice.output-expanded"))
				} else {
					console.Status(r.localized("notice.output-collapsed"))
				}
				continue
			}
			if !operationActive() && !input.Paste && string(input.Key) == "\x1b[Z" {
				cycleThinking()
				continue
			}
			draftBefore, cursorBefore := console.Editor.Text(), console.Editor.Pos()
			text, submitted, quit, abort := console.Handle(input, operationActive())
			if submitted {
				submittedDraft, submittedCursor = draftBefore, cursorBefore
			}
			if abort && operationActive() {
				cancelActive()
			}
			if !submitted && !quit {
				continue
			}
			// Only the next submission can confirm a stop, and only for the
			// same command and run. Consume the hint even on early returns.
			previousStopID, previousStopArg := stopResearcherID, stopResearcherArg
			if previousStopID != "" {
				stopResearcherID, stopResearcherArg = "", ""
				console.SetExitHint("")
			}
			if quit {
				if researchers.quitBlocked() {
					notice(terminal.NoticeWarning, "Stop the researcher or wait for it to finish before quitting.")
					continue
				}
				if operationActive() {
					exiting = true
					cancelAll()
					continue
				}
				return nil
			}
			if terminal.IsExitKeyword(text) {
				if !exitPending {
					// The first keyword only arms the confirmation. It never
					// interrupts a run or reaches the provider.
					exitPending = console.SetExitHint(r.localized("notice.exit-confirm"))
					continue
				}
				// The second keyword uses the ordinary /quit path: idle exits the
				// REPL, busy releases the terminal and cancels the run.
				text = "/quit"
			} else if exitPending {
				exitPending = false
				console.SetExitHint("")
			}
			if strings.TrimSpace(text) == "" {
				// An empty Enter is silent unless it starts a real bump. Admission
				// refusals (busy, picker, auth, storage, ineligible) stay invisible.
				if err := r.checkBump(operationActive() || compacting || exiting, true); err == nil {
					startInputMode(agent.UserInput{}, "", inputBump, true)
				}
				r.draw(console)
				continue
			}
			cmd, known := terminal.ParseCommand(text)
			if known && cmd.Name == "quit" && researchers.quitBlocked() {
				notice(terminal.NoticeWarning, "Stop the researcher or wait for it to finish before quitting.")
				continue
			}
			trimmed := strings.TrimSpace(text)
			if known && cmd.Name == "agents" {
				const readWarning = "Researcher assignments can incur model charges.\nText read is not a workspace sandbox. Absolute paths are allowed."
				const fileWarning = "Each assignment can incur model charges and has a five-minute deadline.\nFile tools are not a workspace sandbox: absolute paths and files outside the workspace can be read, edited, or written. An edit can disclose file content without a separate read.\nAn interrupted write can leave a directory, an empty file, or a partial file. Check the files before retrying. Assign disjoint paths or serialize changes across workers."
				switch cmd.Arg {
				case "on", "on parallel":
					limit, enabled := 1, "Researcher enabled"
					if cmd.Arg == "on parallel" {
						limit, enabled = subagentParallelLimit, "Parallel researchers enabled"
					}
					change := researchers.enable(limit)
					notice(terminal.NoticeInfo, fmt.Sprintf("%s for this session. Limit: %d.\n%s%s", enabled, limit, readWarning, change.writerWarning()))
				case "on files", "on parallel files":
					enabled, limit := "File researchers enabled", 1
					if cmd.Arg == "on parallel files" {
						enabled, limit = "Parallel file researchers enabled", subagentParallelLimit
					}
					change, ok := researchers.enableFiles(limit)
					if !ok {
						notice(terminal.NoticeWarning, "File researchers require parent tools read and at least one of edit or write.")
						break
					}
					notice(terminal.NoticeInfo, fmt.Sprintf("%s for this session. Limit: %d. Allowed tools: %s.\n%s%s", enabled, limit, strings.Join(change.allowed, ", "), fileWarning, change.writerWarning()))
				case "off", "off finish", "off cancel":
					active, change := researchers.disable(cmd.Arg == "off cancel")
					message := "Researcher disabled; existing results remain available in /agents."
					switch {
					case cmd.Arg == "off cancel" && active:
						message = "Researchers disabled; active assignment stops requested."
					case cmd.Arg == "off" && active:
						message = "New assignments disabled. Use /agents off cancel to stop or /agents off finish to let assignments finish."
					}
					notice(terminal.NoticeInfo, message+change.writerWarning())
				case "":
					views, limit, _ := researchers.snapshot()
					if len(views) == 0 {
						notice(terminal.NoticeInfo, "No researcher assignment. Use /agents on [parallel] [files] to enable.")
						continue
					}
					// In single mode keep showing the current assignment or,
					// when idle, the newest result alongside the other IDs.
					live, count := subagentLive(views)
					for i, view := range views {
						current := count == 1 && view.ID == live.ID || count == 0 && i == 0
						if len(views) == 1 || limit == 1 && current {
							printSubagentView(print, view)
						} else {
							print(subagentStatusLine(view))
						}
					}
				default:
					id, action := "", cmd.Arg
					if cmd.Arg != "stop" && !strings.HasPrefix(cmd.Arg, "send ") {
						id, action, _ = strings.Cut(cmd.Arg, " ")
						if !validSubagentID(id) {
							notice(terminal.NoticeWarning, "Invalid researcher run ID.")
							continue
						}
					}
					correction, send := strings.CutPrefix(action, "send ")
					if id != "" && action == "" {
						view := researchers.view(id)
						if view.ID == "" {
							notice(terminal.NoticeWarning, "Unknown researcher run ID.")
						} else {
							printSubagentView(print, view)
						}
						continue
					}
					if action != "stop" && !send {
						notice(terminal.NoticeWarning, "Use /agents [<id>], /agents on [parallel] [files], /agents off [finish|cancel], /agents [<id>] stop, or /agents [<id>] send <text>.")
						continue
					}
					if id == "" {
						views, _, _ := researchers.snapshot()
						live, count := subagentLive(views)
						switch count {
						case 0:
							notice(terminal.NoticeWarning, "No running researcher.")
							continue
						case 1:
							id = live.ID
						default:
							verb := "stop"
							if send {
								verb = "send"
							}
							notice(terminal.NoticeWarning, "Multiple researchers are running; use /agents <id> "+verb+".")
							continue
						}
					}
					if send {
						result := researchers.send(context.Background(), id, correction)
						kind := terminal.NoticeInfo
						if result.IsError {
							kind = terminal.NoticeWarning
						}
						notice(kind, result.Content[0].Text)
					} else if previousStopID != "" && cmd.Arg == previousStopArg {
						if id != previousStopID || !researchers.stop(id) {
							notice(terminal.NoticeWarning, "No running researcher with that ID.")
						}
					} else if view := researchers.view(id); view.ID == "" || subagentTerminal(view.Status) {
						notice(terminal.NoticeWarning, "No running researcher with that ID.")
					} else if console.SetExitHint("Stop researcher? Repeat to confirm.") {
						stopResearcherID, stopResearcherArg = id, cmd.Arg
					} else {
						notice(terminal.NoticeWarning, "Cannot show confirmation. Enlarge the terminal and try again.")
					}
				}
				continue
			}
			if known && cmd.Name == "context" {
				openContext()
				continue
			}
			if r.shellActive && strings.HasPrefix(trimmed, "/") {
				if known {
					switch cmd.Name {
					case "quit":
						releaseTerminal()
						exiting = true
						cancelAll()
						continue
					case "dequeue":
						dequeueCommand()
						r.draw(console)
						continue
					case "session", "hotkeys":
						if _, err := r.command(cmd, out); err != nil {
							notice(terminal.NoticeError, err.Error())
						}
						r.draw(console)
						continue
					}
				}
				// Unknown slash text follows the normal prompt path. Native
				// skills and queue editing do not mutate the session settings.
				if trimmed == "/" || (known && !strings.HasPrefix(cmd.Name, "skill:")) {
					notice(terminal.NoticeInfo, "Finish or cancel the shell command before changing the session.")
					console.Editor.RestoreDraft(submittedDraft, submittedCursor)
					console.RefreshCompletion()
					r.draw(console)
					continue
				}
			}
			if cmd, ok := terminal.ParseCommand(text); ok && (cmd.Name == "b" || cmd.Name == "bump") {
				// Outside a shell operation, explicit bumps are silent on
				// admission refusal. Started runs keep normal failure reports.
				if err := r.checkBump(busy || compacting || exiting, false); err == nil {
					startInputMode(agent.UserInput{}, "", inputBump, true)
				}
				r.draw(console)
				continue
			}
			if parsedShell, ok := terminal.ParseShellCommand(text); ok {
				refuseShell := func(message string) {
					notice(terminal.NoticeInfo, message)
					console.Editor.RestoreDraft(submittedDraft, submittedCursor)
					console.RefreshCompletion()
					r.draw(console)
				}
				if shell != nil {
					refuseShell("Finish or cancel the running shell command before starting another.")
					continue
				}
				if len(pendingShells) >= maxShellSlots {
					refuseShell("Wait for the pending shell results to settle before running another shell command.")
					continue
				}
				if compacting || manualCompact != nil || login != nil || exiting || r.state == StateCancelling ||
					bridge.busy() || r.reloadPending || r.store.WriteError() != nil || r.selector != nil || r.settingsPicker != nil ||
					(!busy && r.state != StateIdle && r.state != StateOffline) {
					refuseShell("Finish or cancel the current operation before running a shell command.")
					continue
				}
				cancelACEndTurn()
				callID := fmt.Sprintf("shell-%d", time.Now().UnixNano())
				cwd := r.store.Cwd()
				tool := &tools.BashTool{Cwd: cwd, ShellPath: r.settings.ShellPath, ShellPrefix: r.settings.ShellPrefix}
				shell = startShellLifetime(context.Background(), shellRun, tool, parsedShell.Command, parsedShell.Exclude, callID, r.generation, r.store)
				shellResults = shell.results
				r.shellActive = true
				if !busy {
					r.state = StateRunningTool
					console.ClearToolRow()
					setActivity(startupText(effectivePromptLanguage(r.options, r.settings), "activity.shell"))
				}
				lastShellRevision = 0
				shellPreviewDirty = true
				buildShellPreview()
				r.syncBridge()
				r.draw(console)
				continue
			}
			// /usage is read-only and asynchronous: it never steers, stops, or
			// consumes the active run, so it dispatches before the busy guard.
			if cmd, ok := terminal.ParseCommand(text); ok && cmd.Name == "usage" {
				startUsage(cmd.Arg, false)
				continue
			}
			if busy {
				// Treat /skill: text as a prompt, not as a slash command. Keep
				// the existing refusal guard for a leading skill reference.
				skillText := strings.HasPrefix(trimmed, "/skill:")
				if skillText && skills.LeadingAnnotation(text) && r.busySkillRefused(activeLoop, cancel, exiting) {
					console.Editor.RestoreDraft(submittedDraft, submittedCursor)
					console.RefreshCompletion()
					r.draw(console)
					continue
				}
				// /dequeue takes the queued messages back to the editor, like
				// Pi's dequeue key.
				if cmd, ok := terminal.ParseCommand(text); ok && cmd.Name == "dequeue" {
					dequeueCommand()
					r.draw(console)
					continue
				}
				// AC policy commands update session-local policy; /ac compact
				// reserves a compaction and cancels this run before summarizing.
				if !skillText && strings.HasPrefix(trimmed, "/") {
					// /quit releases the terminal first and settles behind it.
					// The remaining unsafe operations stay refused (restored).
					if cmd, ok := terminal.ParseCommand(text); ok && cmd.Name == "quit" {
						releaseTerminal()
						exiting = true
						cancelAll()
						continue
					}
					if cmd, ok := terminal.ParseCommand(text); ok && cmd.Name == "settings" {
						if strings.TrimSpace(cmd.Arg) != "" {
							notice(terminal.NoticeError, r.localized("error.use-settings"))
						} else {
							openSettings()
						}
						r.draw(console)
						continue
					}
					if cmd, ok := terminal.ParseCommand(text); ok && (cmd.Name == "ac" || cmd.Name == "autocompact") {
						acCommand(cmd.Arg)
						r.draw(console)
						continue
					}
					// Fast mode changes the next request's tier, so it needs no
					// turn boundary of its own and applies while a run streams.
					if cmd, ok := terminal.ParseCommand(text); ok && cmd.Name == "fast" {
						fastCommand(cmd.Arg)
						r.draw(console)
						continue
					}
					if cmd, ok := terminal.ParseCommand(text); ok && cmd.Name == "loop-stop" {
						if strings.TrimSpace(cmd.Arg) != "" {
							notice(terminal.NoticeError, "use /loop-stop")
							r.draw(console)
						} else {
							stopLoopCommand()
						}
						continue
					}
					if cmd, ok := terminal.ParseCommand(text); ok && (cmd.Name == "compact" || cmd.Name == "minicompact") {
						if err := startManualCompact(cmd.Arg, false, cmd.Name == "minicompact"); err != nil {
							notice(terminal.NoticeError, err.Error())
							console.Editor.RestoreDraft(submittedDraft, submittedCursor)
							console.RefreshCompletion()
						}
						r.draw(console)
						continue
					}
					// Live configuration: explicit model and thinking changes apply
					// to the run's next request. Empty or unknown model args open
					// the picker; empty thinking args open the level picker.
					if cmd, ok := terminal.ParseCommand(text); ok && cmd.Name == "model" {
						arg := strings.TrimSpace(cmd.Arg)
						if arg != "" && r.modelArgumentKnown(arg) {
							if _, err := r.command(cmd, out); err != nil {
								print(r.localized("notice.error-prefix") + err.Error())
							}
							r.draw(console)
							continue
						}
						r.refreshModelsForPicker(notice)
						openSelector(modelSelector(r), text, len([]rune(text)), arg, false)
						continue
					}
					if cmd, ok := terminal.ParseCommand(text); ok && cmd.Name == "thinking" {
						arg := strings.TrimSpace(cmd.Arg)
						if arg == "" {
							openSelector(thinkingSelector(r), text, len([]rune(text)), "", false)
							continue
						}
						if _, err := r.command(cmd, out); err != nil {
							print(r.localized("notice.error-prefix") + err.Error())
						}
						r.draw(console)
						continue
					}
					cmd, known := terminal.ParseCommand(text)
					// The parser treats arguments to no-argument commands as
					// ordinary text. Refuse reload arguments here rather than
					// submitting what looks like a reload as steering.
					if !known {
						if name, arg, _ := strings.Cut(strings.TrimSpace(text), " "); name == "/reload" {
							cmd, known = &terminal.Command{Name: "reload", Arg: arg}, true
						}
					}
					if known {
						switch cmd.Name {
						case "reload":
							switch {
							case strings.TrimSpace(cmd.Arg) != "":
								notice(terminal.NoticeError, r.localized("error.use-reload"))
							case r.reloadPending || bridge.runCancelling || bridge.busy() || (manualCompact != nil && !manualCompact.started) || r.store.WriteError() != nil:
								notice(terminal.NoticeWarning, r.localized("notice.reload-pending"))
							case launch != nil:
								if !launch.input.Structured() && !terminal.DraftMessageFits(launch.input.RecoveryText()) {
									notice(terminal.NoticeWarning, r.localized("notice.reload-too-large"))
									break
								}
								reloadLaunch = launch
								reloadAborted = false
								r.reloadPending = true
								r.syncBridge()
								notice(terminal.NoticeInfo, r.localized("notice.reload-cancelling"))
								cancelRun()
								r.draw(console)
								continue
							}
						case "session", "hotkeys", "name":
							if _, err := r.command(cmd, out); err != nil {
								print(r.localized("notice.error-prefix") + err.Error())
							}
							r.draw(console)
							continue
						}
					}
					// Never send a recognized command with no busy handler to the
					// provider. A bare slash stays in the draft for completion;
					// unknown slash text uses the ordinary prompt queues below.
					if known || strings.TrimSpace(text) == "/" {
						console.Editor.RestoreDraft(submittedDraft, submittedCursor)
						console.RefreshCompletion()
						r.draw(console)
						continue
					}
				}
				if activeLoop != nil {
					prepared, warnings := prepareSkillAnnotations(context.Background(), r.skills, text, agent.UserInput{Content: text, Display: text})
					if input.FollowUp {
						activeLoop.FollowUpContent(prepared)
					} else {
						activeLoop.SteerContent(prepared)
					}
					for _, warning := range warnings {
						notice(terminal.NoticeWarning, warning)
					}
					if activeLoop.Compacting() {
						console.Status(r.localized("notice.queue-compaction"))
					}
					showQueuedMessages()
					r.bumpContextRev()
				}
				r.draw(console)
				continue
			}
			if cmd, ok := terminal.ParseCommand(text); ok {
				if cmd.Name == "login" {
					var err error
					switch {
					case strings.EqualFold(strings.TrimSpace(cmd.Arg), "openai"):
						err = startOpenAILogin()
					case strings.EqualFold(strings.TrimSpace(cmd.Arg), "openai-codex"):
						err = r.openCodexLoginMethodSelector(console)
					default:
						err = r.loginCommand(cmd.Arg, console)
					}
					if err != nil {
						notice(terminal.NoticeError, err.Error())
						r.draw(console)
					}
					continue
				}
				if cmd.Name == "logout" {
					if err := r.logoutCommand(cmd.Arg, console, out); err != nil {
						notice(terminal.NoticeError, err.Error())
						r.draw(console)
					}
					continue
				}
				if cmd.Name == "loop" {
					if err := r.store.WriteError(); err != nil {
						notice(terminal.NoticeError, "Storage is blocked: "+err.Error())
						console.Editor.RestoreDraft(text, len([]rune(text)))
						console.RefreshCompletion()
						r.draw(console)
						continue
					}
					if r.authErr != nil {
						notice(terminal.NoticeError, r.authFailureText())
						console.Editor.RestoreDraft(text, len([]rune(text)))
						console.RefreshCompletion()
						r.draw(console)
						continue
					}
					state, err := r.loops.Start(cmd.Arg)
					if err != nil {
						notice(terminal.NoticeError, err.Error())
						console.Editor.RestoreDraft(text, len([]rune(text)))
						console.RefreshCompletion()
						r.draw(console)
					} else {
						prompt := loop.BuildPrompt(state)
						console.SetLoopStatus(r.loops.StatusLine())
						start(prompt, prompt, "", "", "", false)
					}
					continue
				}
				if cmd.Name == "loop-stop" {
					if strings.TrimSpace(cmd.Arg) != "" {
						notice(terminal.NoticeError, "use /loop-stop")
						r.draw(console)
					} else {
						stopLoopCommand()
					}
					continue
				}
				if strings.HasPrefix(cmd.Name, "skill:") {
					mode := inputPrompt
					if !skills.LeadingAnnotation(text) && r.listPaused() {
						mode = inputListClarification
					}
					startAuthored(text, mode)
					continue
				}
				if cmd.Name == "ac" || cmd.Name == "autocompact" {
					acCommand(cmd.Arg)
					r.draw(console)
					continue
				}
				if cmd.Name == "fast" {
					fastCommand(cmd.Arg)
					r.draw(console)
					continue
				}
				if cmd.Name == "compact" || cmd.Name == "minicompact" {
					if err := startManualCompact(cmd.Arg, false, cmd.Name == "minicompact"); err != nil {
						notice(terminal.NoticeError, err.Error())
						console.Editor.RestoreDraft(submittedDraft, submittedCursor)
						console.RefreshCompletion()
					}
					r.draw(console)
					continue
				}
				if cmd.Name == "model" {
					query := strings.TrimSpace(cmd.Arg)
					if query == "" || !r.modelArgumentKnown(query) {
						r.refreshModelsForPicker(notice)
						selector := modelSelector(r)
						if len(selector.Items) == 0 {
							notice(terminal.NoticeInfo, r.localized("notice.no-credentialed-models"))
							r.draw(console)
							continue
						}
						openSelector(selector, submittedDraft, submittedCursor, query, false)
						continue
					}
				}
				if cmd.Name == "thinking" && strings.TrimSpace(cmd.Arg) == "" {
					openSelector(thinkingSelector(r), submittedDraft, submittedCursor, "", false)
					continue
				}
				if cmd.Name == "resume" {
					infos, err := discoverAll(r.store.Dir(), r.store.Cwd())
					if err != nil {
						notice(terminal.NoticeError, err.Error())
						console.Editor.RestoreDraft(submittedDraft, submittedCursor)
						console.RefreshCompletion()
					} else if len(infos) == 0 {
						print(r.localized("session.none"))
						console.Editor.RestoreDraft(submittedDraft, submittedCursor)
						console.RefreshCompletion()
					} else {
						openSelector(NewSelector(infos, r.store.Header().ID), submittedDraft, submittedCursor, cmd.Arg, false)
					}
					r.draw(console)
					continue
				}
				if cmd.Name == "trust" {
					openTrust()
					continue
				}
				if cmd.Name == "dequeue" {
					dequeueCommand()
					r.draw(console)
					continue
				}
				if cmd.Name == "settings" {
					if strings.TrimSpace(cmd.Arg) != "" {
						notice(terminal.NoticeError, r.localized("error.use-settings"))
						r.draw(console)
						continue
					}
					openSettings()
					continue
				}
				quit, err := r.command(cmd, out)
				// A blocking picker can suspend and resume with a new input reader.
				inputs = console.Inputs
				if cmd.Name == "reload" && err == nil && watch != nil {
					watch.SetSelected(r.selectedUserThemePath())
				}
				if err != nil {
					if cmd.Name == "reload" && r.chineseUI() {
						notice(terminal.NoticeError, r.localized("notice.resource-reload-failed", err.Error()))
					} else {
						print(r.localized("notice.error-prefix") + err.Error())
					}
				}
				if quit {
					return nil
				}
				r.draw(console)
				continue
			}
			mode := inputPrompt
			if r.listPaused() {
				mode = inputListClarification
			}
			startAuthored(text, mode)
		}
	}
}

func (r *runtime) modelArgumentKnown(arg string) bool {
	if r.models == nil {
		return false
	}
	parts := strings.Fields(arg)
	providerName, modelID := r.ov.Provider, ""
	switch len(parts) {
	case 1:
		if strings.Contains(parts[0], "/") {
			qualified := strings.SplitN(parts[0], "/", 2)
			providerName, modelID = qualified[0], qualified[1]
		} else {
			modelID = parts[0]
		}
	case 2:
		providerName, modelID = parts[0], parts[1]
	default:
		return false
	}
	if providerName == "" || modelID == "" {
		return false
	}
	_, err := r.models.SelectModel(providerName, modelID)
	return err == nil
}

func (r *runtime) command(cmd *terminal.Command, out io.Writer) (bool, error) {
	switch cmd.Name {
	case "quit":
		return r.handleQuitCommand(cmd.Arg, out)
	case "hotkeys":
		return r.handleHotkeysCommand(cmd.Arg, out)
	case "session":
		return r.handleSessionCommand(cmd.Arg, out)
	case "heap":
		r.profile.heap(out)
		return false, nil
	case "settings":
		return r.handleSettingsCommand(cmd.Arg, out)
	case "login":
		var console *terminal.Console
		if r.lifecycle != nil {
			console = r.lifecycle.console
		}
		return false, r.loginCommand(cmd.Arg, console)
	case "logout":
		var console *terminal.Console
		if r.lifecycle != nil {
			console = r.lifecycle.console
		}
		return false, r.logoutCommand(cmd.Arg, console, out)
	case "reload":
		return r.handleReloadCommand(cmd.Arg, out)
	case "mcp":
		return r.handleMCPCommand(cmd.Arg, out)
	case "new":
		return r.handleNewCommand(cmd.Arg, out)
	case "name":
		return r.handleNameCommand(cmd.Arg, out)
	case "clone":
		return r.handleCloneCommand(cmd.Arg, out)
	case "model":
		return r.handleModelCommand(cmd.Arg, out)
	case "thinking":
		return r.handleThinkingCommand(cmd.Arg, out)
	default:
		return false, r.localizedError("error.unknown-command")
	}
}

// printStatusText renders Pi's showStatus line: a dim status message that a
// following status replaces. Plain writers keep one plain line.
func printStatusText(out io.Writer, text string) {
	if structured, ok := out.(interface {
		AppendDocumentBlock(terminal.DocumentBlock) error
	}); ok {
		_ = structured.AppendDocumentBlock(terminal.DocumentBlock{Kind: terminal.DocumentStatus, Text: text})
		return
	}
	fmt.Fprintln(out, terminal.Sanitize(text))
}

// printWarningText renders one warning line, the way Pi reports a models.json
// error after a reload.
func printWarningText(out io.Writer, text string) {
	if structured, ok := out.(interface {
		AppendDocumentBlock(terminal.DocumentBlock) error
	}); ok {
		_ = structured.AppendDocumentBlock(terminal.DocumentBlock{Kind: terminal.DocumentWarning, Text: text})
		return
	}
	fmt.Fprintln(out, terminal.Sanitize(text))
}

func (r *runtime) handleQuitCommand(arg string, out io.Writer) (bool, error) {
	return true, nil
}

func (r *runtime) handleHotkeysCommand(arg string, out io.Writer) (bool, error) {
	fmt.Fprintln(out, terminal.Sanitize(terminal.HotkeysTextForLanguage(effectivePromptLanguage(r.options, r.settings))))
	return false, nil
}

func (r *runtime) handleSessionCommand(arg string, out io.Writer) (bool, error) {
	print := func(s string) { fmt.Fprintln(out, terminal.Sanitize(s)) }
	proj, err := r.store.Projection()
	if err != nil {
		return false, err
	}
	accounting, err := r.store.Accounting()
	if err != nil {
		return false, err
	}
	returned := accounting.ReturnedModel
	if returned == "" {
		returned = "unknown (no stored response)"
	}
	nameLine := ""
	if name := r.store.SessionName(); name != "" {
		nameLine = "name " + name + "\n"
	}
	usage, usageID, hasUsage := r.store.LastContextUsage()
	print(fmt.Sprintf("session %s\n%sfile %s\ncwd %s\nprovider %s api %s\nrequested model %s\nlast returned model %s\nthinking %s\ncontext messages %d, estimated context tokens %d\nstored usage: input %g, output %g, cache read %g, cache write %g, total %g (%d attempts)\nprice unknown (no cost calculation)\ncontinuation: %s", r.store.Header().ID, nameLine, r.store.File(), r.store.Cwd(), r.ov.Provider, r.cfg.Model.API, r.ov.Model, returned, provider.ThinkingDescription(r.cfg.Model, r.ov.Thinking), len(proj.Flat), agent.ProjectedContextTokens(proj, r.cfg, usage, usageID, hasUsage), accounting.Usage.Input, accounting.Usage.Output, accounting.Usage.CacheRead, accounting.Usage.CacheWrite, accounting.Usage.TotalTokens, accounting.Attempts, continuable(proj)))
	themeSource := "built-in"
	if r.theme != nil && r.theme.SourcePath != "" {
		themeSource = r.theme.SourcePath
	}
	print(fmt.Sprintf("theme %s (%s, %s, %s; %s)", r.themeName, r.themeAppearance, r.themeMode, themeSource, r.themeSetting))
	if r.themeFallback != "" {
		print("theme fallback: " + r.themeFallback)
	}
	return false, nil
}

func reloadCanReplayCancellation(err error) bool {
	return errors.Is(err, context.Canceled) && !errors.Is(err, agent.ErrCheckpointEdit)
}

func (r *runtime) handleReloadCommand(arg string, out io.Writer) (bool, error) {
	if strings.TrimSpace(arg) != "" {
		return false, r.localizedError("error.use-reload")
	}
	if err := r.reloadTheme(); err != nil {
		return false, err
	}
	// Pi reloads the model configuration with the other resources and reports
	// a models.json error next to the reload status.
	modelsErr := r.reloadModels()
	if err := r.reloadResources(); err != nil {
		return false, err
	}
	r.refreshSettingsPicker()
	if r.lifecycle != nil && r.lifecycle.console != nil {
		r.refreshCompletion(r.lifecycle.console)
		r.lifecycle.console.SetTerminalColorSchemeNotifications(r.themeFollowsAppearance() && !noColorEnvironment())
	}
	status := r.localized("notice.reloaded-resources")
	if modelsErr != nil {
		printWarningText(out, r.localized("notice.models-json-error", modelsErr.Error()))
	} else {
		status += r.localized("notice.reloaded-model-catalog")
	}
	printStatusText(out, status)
	return false, nil
}

func (r *runtime) handleNewCommand(arg string, out io.Writer) (bool, error) {
	next, err := session.New(session.OpenOptions{Cwd: r.store.Cwd(), SessionDir: r.store.Dir(), AgentDir: r.agentDir, Persist: r.store.Persistent()})
	if err != nil {
		return false, err
	}
	if err := r.replace(next); err != nil {
		return false, err
	}
	r.generation++
	// Reset recall and session-local state; keep prior scrollback (P2-048).
	// New sessions start with empty recall.
	message := r.localized("session.new")
	if structured, ok := out.(interface {
		AppendDocumentBlock(terminal.DocumentBlock) error
	}); ok {
		_ = structured.AppendDocumentBlock(terminal.DocumentBlock{Kind: terminal.DocumentAccent, Text: message})
	} else {
		fmt.Fprintln(out, terminal.Sanitize(message))
	}
	return false, nil
}

func (r *runtime) handleNameCommand(arg string, out io.Writer) (bool, error) {
	// Pi's /name: no argument shows the current name, an argument appends a
	// session_info entry. Newlines collapse to spaces; the latest entry wins.
	arg = strings.TrimSpace(arg)
	if arg == "" {
		if current := r.store.SessionName(); current != "" {
			printStatusText(out, r.localized("session.name", current))
		} else {
			for _, line := range r.noticeRows(terminal.NoticeWarning, r.localized("notice.usage-name"), 80) {
				fmt.Fprintln(out, line)
			}
		}
		return false, nil
	}
	sanitized := strings.TrimSpace(newlineRun.ReplaceAllString(arg, " "))
	if _, err := r.store.AppendSessionInfo(sanitized); err != nil {
		return false, err
	}
	if sanitized != arg {
		for _, line := range r.noticeRows(terminal.NoticeWarning, r.localized("notice.session-name-normalized", arg, sanitized), 80) {
			fmt.Fprintln(out, line)
		}
	}
	printStatusText(out, r.localized("session.name-set", r.store.SessionName()))
	return false, nil
}

func (r *runtime) handleCloneCommand(arg string, out io.Writer) (bool, error) {
	if strings.TrimSpace(arg) != "" {
		return false, r.localizedError("error.use-clone")
	}
	// Pi's /clone forks at the current leaf into a new session file and
	// reports the outcome as a status message.
	if r.store.File() == "" || (len(r.store.Entries()) == 0 && r.store.EntryCount() == 0) {
		printStatusText(out, r.localized("session.clone-empty"))
		return false, nil
	}
	if _, err := os.Stat(r.store.File()); os.IsNotExist(err) {
		printStatusText(out, r.localized("session.clone-empty"))
		return false, nil
	} else if err != nil {
		return false, err
	}
	if err := r.cloneSession(func(string) {}); err != nil {
		return false, err
	}
	printStatusText(out, r.localized("session.cloned"))
	return false, nil
}

// renderProjectTrustWarningIfNeeded shows Pi's warning when the project is
// not trusted and holds trust-requiring resources.
func (r *runtime) renderProjectTrustWarningIfNeeded(console *terminal.Console) {
	if r.projectTrust.allowsResources() || !hasTrustRequiringProjectResources(r.store.Cwd()) {
		return
	}
	// Pi renders warning-colored chat text without the showWarning prefix.
	_ = console.AppendTranscriptBlock(terminal.DocumentBlock{
		Kind: terminal.DocumentWarning,
		Text: startupText(effectivePromptLanguage(r.options, r.settings), "trust.warning", terminal.AppName),
	})
}

func (r *runtime) handleModelCommand(arg string, out io.Writer) (bool, error) {
	print := func(s string) { fmt.Fprintln(out, terminal.Sanitize(s)) }
	if strings.TrimSpace(arg) == "" {
		// The interactive loop opens the searchable picker for an empty
		// argument, so this fallback never prints another result page.
		print(r.localized("model.current", r.ov.Provider, r.displayModelName(), provider.ThinkingDescription(r.cfg.Model, r.ov.Thinking)))
		return false, nil
	}
	next := r.ov
	parts := strings.Fields(arg)
	if len(parts) == 1 {
		if strings.Contains(parts[0], "/") {
			pp := strings.SplitN(parts[0], "/", 2)
			next.Provider, next.Model = pp[0], pp[1]
		} else {
			next.Model = parts[0]
		}
	} else if len(parts) == 2 {
		next.Provider, next.Model = parts[0], parts[1]
	} else {
		return false, r.localizedError("error.use-model")
	}
	if strings.TrimSpace(next.Model) == "" {
		return false, r.localizedError("error.use-model")
	}
	next.ThinkingExplicit = false
	candidate := *r
	candidate.prov = nil
	if err := candidate.configure(next); err != nil {
		return false, err
	}
	if err := r.selectModel(&candidate); err != nil {
		if candidate.prov != nil {
			candidate.prov.CloseIdle()
		}
		return false, err
	}
	if r.ac != nil {
		r.ac.ResetGrowth()
	}
	// Pi names the selected model as a status message.
	printStatusText(out, r.localized("model.selected", candidate.displayModelName()))
	return false, nil
}

func (r *runtime) handleThinkingCommand(arg string, out io.Writer) (bool, error) {
	print := func(s string) { fmt.Fprintln(out, terminal.Sanitize(s)) }
	if strings.TrimSpace(arg) == "" {
		print(r.localized("thinking.current", provider.ThinkingDescription(r.cfg.Model, r.ov.Thinking), provider.ThinkingChoices(r.cfg.Model)))
		return false, nil
	}
	// Pi matches the level case-insensitively against the levels the current
	// model supports and reports the exact list in the error.
	levels := provider.SupportedThinking(r.cfg.Model)
	normalized := strings.ToLower(strings.TrimSpace(arg))
	level := ""
	for _, candidate := range levels {
		if strings.ToLower(candidate) == normalized {
			level = candidate
			break
		}
	}
	if level == "" {
		return false, r.localizedError("error.unknown-thinking-level", strings.TrimSpace(arg), strings.Join(levels, ", "))
	}
	if level == r.ov.Thinking {
		print(r.localized("thinking.selected", level))
		return false, nil
	}
	next := r.ov
	next.Thinking = level
	next.ThinkingExplicit = true
	candidate := *r
	candidate.prov = nil
	if err := candidate.configure(next); err != nil {
		return false, err
	}
	if err := r.commitThinking(candidate.requestSettings()); err != nil {
		if candidate.prov != nil {
			candidate.prov.CloseIdle()
		}
		return false, err
	}
	r.adoptConfiguration(&candidate)
	printStatusText(out, r.localized("thinking.selected", level))
	return false, nil
}
