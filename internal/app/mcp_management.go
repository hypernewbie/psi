package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/hypernewbie/psi/internal/argv"
	"github.com/hypernewbie/psi/internal/mcp"
	"github.com/hypernewbie/psi/internal/secretmem"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/terminal"
)

const mcpManagementUsage = `usage:
  psi mcp, psi mcp list                 Check saved servers and show their status
  psi mcp add --scope user|project --transport stdio <name> -- <command> [args...]
  psi mcp add --scope user|project --transport http <name> <url>
  psi mcp add --scope user --transport http --oauth <name> <url>
  psi mcp login <name>
  psi mcp logout <name>
  psi mcp remove --scope user|project <name>
Use --name=<name> in place of the positional name if it begins with a hyphen.`

type mcpManagementFlags struct {
	scope     string
	transport string
	name      string
	oauth     bool
	position  []string
	command   []string
	hasDash   bool
}

type mcpManagementResult struct {
	manager *mcp.Manager
	session string
	cwd     string
	scope   string
	name    string
	remove  bool
	// preferenceCleared reports that removal cleanup cleared this cwd/name.
	// It is independent of the config edit result.
	preferenceCleared bool
	err               error
}

// Handle only standalone MCP commands. Other input remains a prompt or flag.
func runMCPCLI(args []string, version string, out, stderr io.Writer) (bool, error) {
	if len(args) == 0 || args[0] != "mcp" {
		return false, nil
	}
	list := len(args) == 1 || (len(args) == 2 && args[1] == "list")
	if !list {
		switch args[1] {
		case "add", "remove", "login", "logout":
		default:
			return false, nil
		}
	}
	cwd, err := os.Getwd()
	if err != nil {
		return true, err
	}
	agentDir := session.AgentDir()
	if list {
		return true, runMCPListCLI(cwd, agentDir, version, out)
	}

	language := offlineOutputLanguage("")
	usage := mcpText(language, "cli.usage")
	subcommand := args[1]
	parsed, err := parseMCPManagementFlags(args[2:], language)
	if err != nil {
		return true, fmt.Errorf("%s\n%s", err, usage)
	}
	if parsed.name != "" {
		parsed.position = append([]string{parsed.name}, parsed.position...)
	}
	if err := validateMCPManagementArgs(subcommand, parsed, language); err != nil {
		return true, fmt.Errorf("%s\n%s", err, usage)
	}
	switch subcommand {
	case "login":
		return true, runMCPLoginCLI(language, cwd, agentDir, parsed.position[0])
	case "logout":
		return true, runMCPLogoutCLI(language, cwd, agentDir, parsed.position[0], out)
	}
	if parsed.scope != "user" && parsed.scope != "project" {
		return true, fmt.Errorf("%s\n%s", mcpText(language, "cli.scope"), usage)
	}
	path, err := mcpManagementPath(language, parsed.scope, cwd, agentDir)
	if err != nil {
		return true, err
	}
	if subcommand == "add" {
		if err := ensureMCPManagementParent(language, parsed.scope, cwd, agentDir); err != nil {
			return true, err
		}
	}
	switch subcommand {
	case "add":
		var server mcp.Server
		if parsed.transport == "stdio" {
			server = mcp.Server{Name: parsed.position[0], Transport: mcp.TransportStdio, Command: parsed.command[0], Args: parsed.command[1:]}
		} else {
			server = mcp.Server{Name: parsed.position[0], Transport: mcp.TransportHTTP, URL: parsed.position[1]}
			if parsed.oauth {
				server.OAuth = &mcp.OAuthConfig{}
			}
		}
		if err := mcp.AddServer(context.Background(), path, server); err != nil {
			return true, err
		}
		fmt.Fprint(out, mcpText(language, "cli.saved", server.Name, parsed.scope))
	case "remove":
		name := parsed.position[0]
		if err := mcp.RemoveServer(context.Background(), path, name); err != nil {
			return true, err
		}
		fmt.Fprint(out, mcpText(language, "cli.removed", name, parsed.scope))
		if err := newMCPDisabledStore(agentDir).set(cwd, name, false); err != nil {
			fmt.Fprintln(stderr, mcpText(language, "cli.cleanup-warning"))
		}
	}
	return true, nil
}

func validateMCPManagementArgs(command string, parsed mcpManagementFlags, language string) error {
	if len(parsed.position) == 0 || parsed.position[0] == "" {
		return errors.New(mcpText(language, "cli.name-required"))
	}
	switch command {
	case "add":
		switch parsed.transport {
		case "stdio":
			if parsed.oauth {
				return errors.New(mcpText(language, "cli.oauth-transport"))
			}
			if len(parsed.position) != 1 || !parsed.hasDash || len(parsed.command) == 0 || parsed.command[0] == "" {
				return errors.New(mcpText(language, "cli.stdio-syntax"))
			}
		case "http":
			if len(parsed.position) != 2 || parsed.position[1] == "" || parsed.hasDash {
				return errors.New(mcpText(language, "cli.http-syntax"))
			}
			if parsed.oauth && parsed.scope != "user" {
				return errors.New(mcpText(language, "cli.oauth-scope"))
			}
		default:
			return errors.New(mcpText(language, "cli.transport"))
		}
	case "login", "logout":
		if parsed.scope != "" || parsed.transport != "" || parsed.oauth || parsed.hasDash || len(parsed.position) != 1 {
			return errors.New(mcpText(language, "cli.one-name-no-options", command))
		}
	case "remove":
		if parsed.transport != "" || parsed.oauth || parsed.hasDash || len(parsed.position) != 1 {
			return errors.New(mcpText(language, "cli.remove-syntax"))
		}
	}
	return nil
}

func parseMCPManagementFlags(args []string, language string) (mcpManagementFlags, error) {
	var parsed mcpManagementFlags
	var setErr error
	fs := flag.NewFlagSet("psi mcp", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	setOnce := func(destination *string, option string) func(string) error {
		return func(value string) error {
			// Only non-empty values are stored, so an empty destination is unset.
			if *destination != "" {
				setErr = errors.New(mcpText(language, "cli.duplicate-option", option))
				return setErr
			}
			if value == "" {
				setErr = errors.New(mcpText(language, "cli.required-option-value", option))
				return setErr
			}
			*destination = value
			return nil
		}
	}
	fs.Func("scope", "configuration scope", setOnce(&parsed.scope, "--scope"))
	fs.Func("transport", "server transport", setOnce(&parsed.transport, "--transport"))
	fs.Func("name", "server name", setOnce(&parsed.name, "--name"))
	fs.BoolFunc("oauth", "enable OAuth", func(value string) error {
		if value != "true" {
			setErr = errors.New(mcpText(language, "cli.oauth-enable-only"))
			return setErr
		}
		if parsed.oauth {
			setErr = errors.New(mcpText(language, "cli.duplicate-option", "--oauth"))
			return setErr
		}
		parsed.oauth = true
		return nil
	})
	remainder, err := argv.Parse(fs, args, argv.Rules{LongOnly: true})
	if err != nil {
		if setErr != nil {
			return parsed, setErr
		}
		// Do not forward parser diagnostics: they can include a supplied token
		// or value, which MCP management errors must never disclose.
		return parsed, errors.New(mcpText(language, "cli.bad-arguments"))
	}
	parsed.position = remainder.Positionals
	parsed.command = remainder.Tail
	parsed.hasDash = remainder.HasDash
	return parsed, nil
}

func mcpManagementPath(language, scope, cwd, agentDir string) (string, error) {
	var dir string
	switch scope {
	case "user":
		dir = agentDir
	case "project":
		dir = filepath.Join(cwd, ".pi")
	default:
		return "", errors.New(mcpText(language, "cli.scope"))
	}
	if info, err := os.Lstat(dir); err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
		return "", errors.New(mcpText(language, "config.not-directory"))
	} else if err != nil && !os.IsNotExist(err) {
		return "", errors.New(mcpText(language, "config.inspect-failed"))
	}
	return filepath.Join(dir, "mcp.json"), nil
}

func ensureMCPManagementParent(language, scope, cwd, agentDir string) error {
	dir := agentDir
	if scope == "project" {
		dir = filepath.Join(cwd, ".pi")
	}
	if scope == "user" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return errors.New(mcpText(language, "config.mkdir-failed"))
		}
	}
	return mcp.EnsureConfigDirectory(dir)
}

func (r *runtime) runMCPPanel(parts []string, out io.Writer) (bool, error) {
	named := parts[0] == "login" || parts[0] == "logout"
	if (named && len(parts) != 2) || (!named && len(parts) != 1) {
		fmt.Fprintln(out, r.mcpUI("panel.usage"))
		return false, nil
	}
	if named && mcpReservedTargetName(parts[1]) {
		fmt.Fprintln(out, r.mcpUI("panel.reserved-name"))
		return false, nil
	}
	if r.mcpEditPending {
		fmt.Fprintln(out, r.mcpUI("panel.edit-pending"))
		return false, nil
	}
	if parts[0] == "login" {
		if !r.state.CanSubmit() {
			fmt.Fprintln(out, r.mcpUI("panel.finish-run"))
			return false, nil
		}
		if r.lifecycle == nil || r.lifecycle.console == nil {
			return false, errors.New(r.mcpUI("panel.login-need-terminal"))
		}
		manager := r.mcpManager()
		if manager == nil {
			return false, errors.New(r.mcpUI("panel.unavailable"))
		}
		err := runMCPOAuthLogin(r.mcpLanguage(), manager, parts[1], r.lifecycle, out, r.settings.MCPOAuthTimeouts)
		// The callback can win even before the queued PasteStart is read.
		r.suppressPaste = true
		switch {
		case errors.Is(err, errTerminalShutdown):
			return true, nil
		case errors.Is(err, context.Canceled):
			fmt.Fprintln(out, r.mcpUI("panel.sign-in-cancelled"))
		case errors.Is(err, context.DeadlineExceeded):
			fmt.Fprintln(out, r.mcpUI("panel.sign-in-timed-out"))
		case err != nil:
			fmt.Fprintln(out, terminal.Sanitize(err.Error()))
		}
		r.draw(r.lifecycle.console)
		return false, nil
	}
	if parts[0] == "logout" {
		manager := r.mcpManager()
		if manager == nil {
			return false, errors.New(r.mcpUI("panel.unavailable"))
		}
		status, err := manager.Logout(context.Background(), parts[1])
		if err != nil {
			fmt.Fprintln(out, terminal.Sanitize(err.Error()))
		} else {
			printMCPLogoutStatus(r.mcpLanguage(), out, parts[1], status)
		}
		if r.lifecycle != nil && r.lifecycle.console != nil {
			r.draw(r.lifecycle.console)
		}
		return false, nil
	}
	if r.lifecycle == nil || r.lifecycle.console == nil {
		return false, errors.New(r.mcpUI("panel.manage-need-terminal"))
	}
	var err error
	if parts[0] == "add" {
		err = r.addMCPFromPanel(out)
	} else {
		err = r.removeMCPFromPanel(out)
	}
	if errors.Is(err, errTerminalShutdown) {
		return true, nil
	}
	return false, err
}

func (r *runtime) chooseMCPOption(picker *terminal.ChoicePicker) (int, bool, error) {
	picker.Language = r.mcpLanguage()
	return runChoicePickerWithViewport(r.lifecycle.console, r.lifecycle, picker, true)
}

func (r *runtime) chooseMCPScope() (string, bool, error) {
	picker := &terminal.ChoicePicker{Title: r.mcpUI("panel.scope"), Options: []terminal.ChoiceOption{
		{Label: r.mcpUI("panel.user-scope")},
		{Label: r.mcpUI("panel.project-scope")},
	}}
	selected, cancelled, err := r.chooseMCPOption(picker)
	if err != nil || cancelled {
		return "", false, err
	}
	if selected == 0 {
		return "user", true, nil
	}
	return "project", true, nil
}

func (r *runtime) addMCPFromPanel(out io.Writer) error {
	scope, ok, err := r.chooseMCPScope()
	if err != nil || !ok {
		return err
	}
	nameBytes, ok, err := r.readMCPSecretField(r.mcpUI("panel.server-name"))
	if err != nil || !ok {
		return err
	}
	name := strings.TrimSpace(string(nameBytes)) // MCP config requires a string name; wipe the masked input below.
	secretmem.Wipe(nameBytes)
	if name == "" {
		fmt.Fprintln(out, r.mcpUI("panel.empty-name"))
		return nil
	}
	transportPicker := &terminal.ChoicePicker{Title: r.mcpUI("panel.transport"), Options: []terminal.ChoiceOption{{Label: "stdio"}, {Label: "HTTP"}}}
	selected, cancelled, err := r.chooseMCPOption(transportPicker)
	if err != nil || cancelled {
		return err
	}
	var server mcp.Server
	server.Name = name
	if selected == 0 {
		command, submitted, err := r.readMCPSecretField(r.mcpUI("panel.command"))
		if err != nil || !submitted {
			return err
		}
		server.Transport = mcp.TransportStdio
		server.Command = string(command) // MCP config stores command strings; the masked editor buffer is wiped after conversion.
		secretmem.Wipe(command)
		if server.Command == "" {
			fmt.Fprintln(out, r.mcpUI("panel.empty-command"))
			return nil
		}
		for {
			picker := &terminal.ChoicePicker{Title: r.mcpUI("panel.stdio-args"), Options: []terminal.ChoiceOption{{Label: r.mcpUI("panel.arg-add")}, {Label: r.mcpUI("panel.arg-save")}}, Selected: 1}
			choice, cancelled, err := r.chooseMCPOption(picker)
			if err != nil || cancelled {
				return err
			}
			if choice == 1 {
				break
			}
			argument, submitted, err := r.readMCPSecretField(r.mcpUI("panel.arg-input"))
			if err != nil || !submitted {
				return err
			}
			server.Args = append(server.Args, string(argument)) // Each argument remains one exec.Command argument; wipe the editor buffer.
			secretmem.Wipe(argument)
		}
	} else {
		url, submitted, err := r.readMCPSecretField(r.mcpUI("panel.http-url"))
		if err != nil || !submitted {
			return err
		}
		server.Transport = mcp.TransportHTTP
		server.URL = string(url) // MCP config stores URL strings; never echo this value.
		secretmem.Wipe(url)
		if scope == "user" {
			authPicker := &terminal.ChoicePicker{Title: r.mcpUI("panel.auth"), Options: []terminal.ChoiceOption{{Label: r.mcpUI("panel.auth-none")}, {Label: r.mcpUI("panel.auth-oauth")}}}
			selected, cancelled, err := r.chooseMCPOption(authPicker)
			if err != nil || cancelled {
				return err
			}
			if selected == 1 {
				server.OAuth = &mcp.OAuthConfig{}
			}
		}
	}
	return r.startMCPManagementEdit(scope, server.Name, server, false)
}

func mcpRemovalScopeValid(scope string) bool {
	return scope == "user" || scope == "project"
}

func (r *runtime) mcpRemovalConfirmation(scope, name string) (*terminal.ChoicePicker, string, []string) {
	display := terminal.SanitizeStatusRow(name)
	title := r.mcpUI("panel.remove-title", display)
	contextLines := []string{
		r.mcpUI("panel.remove-scope", scope),
		r.mcpUI("panel.remove-preference", display),
		r.mcpUI("panel.remove-shadow"),
	}
	picker := &terminal.ChoicePicker{
		Language: r.mcpLanguage(),
		Title:    title,
		Context:  strings.Join(contextLines, "\n"),
		Options:  []terminal.ChoiceOption{{Label: r.mcpUI("panel.remove")}, {Label: r.mcpUI("panel.cancel"), Current: true}},
		Selected: 1,
	}
	return picker, title, contextLines
}

// mcpRemoveConfirmationFits requires the full title and context at one row
// each plus at least one visible choice in the current picker budget.
func mcpRemoveConfirmationFits(console *terminal.Console, picker *terminal.ChoicePicker, title string, contextLines []string) bool {
	if console == nil || picker == nil {
		return false
	}
	width, budget := console.PickerSize()
	if width < 2 || budget < 1+len(contextLines)+1 {
		return false
	}
	limit := width - 1
	if limit <= terminal.CellWidth("→   ") {
		return false
	}
	if terminal.CellWidth(title) > limit {
		return false
	}
	for _, line := range contextLines {
		if terminal.CellWidth(line) > limit {
			return false
		}
	}
	_, selectable := picker.RowsWithin(width, budget, false)
	return selectable
}

func (r *runtime) confirmMCPRemoval(scope, name string) (confirmed bool, notice string, err error) {
	if !mcpRemovalScopeValid(scope) {
		return false, r.mcpUI("panel.remove-stale"), nil
	}
	if r.lifecycle == nil || r.lifecycle.console == nil {
		return false, "", errors.New(r.mcpUI("panel.manage-need-terminal"))
	}
	picker, title, contextLines := r.mcpRemovalConfirmation(scope, name)
	if !mcpRemoveConfirmationFits(r.lifecycle.console, picker, title, contextLines) {
		return false, r.mcpUI("panel.remove-small"), nil
	}
	selected, cancelled, err := r.chooseMCPOption(picker)
	if err != nil || cancelled {
		return false, "", err
	}
	if selected != 0 {
		return false, "", nil
	}
	if !mcpRemoveConfirmationFits(r.lifecycle.console, picker, title, contextLines) {
		return false, r.mcpUI("panel.remove-small"), nil
	}
	return true, "", nil
}

func (r *runtime) removeMCPFromPanel(out io.Writer) error {
	scope, ok, err := r.chooseMCPScope()
	if err != nil || !ok {
		return err
	}
	path, err := mcpManagementPath(r.mcpLanguage(), scope, r.store.Cwd(), r.agentDir)
	if err != nil {
		return err
	}
	names, err := mcp.ConfigServerNames(path)
	if err != nil {
		return err
	}
	if len(names) == 0 {
		fmt.Fprintln(out, r.mcpUI("panel.no-saved-servers"))
		return nil
	}
	options := make([]terminal.ChoiceOption, len(names))
	for i, name := range names {
		options[i] = terminal.ChoiceOption{Label: terminal.Sanitize(name)}
	}
	picker := &terminal.ChoicePicker{Title: r.mcpUI("panel.remove-from", scope), Options: options}
	selected, cancelled, err := r.chooseMCPOption(picker)
	if err != nil || cancelled || selected < 0 || selected >= len(names) {
		return err
	}
	name := names[selected]
	confirmed, notice, err := r.confirmMCPRemoval(scope, name)
	if err != nil {
		return err
	}
	if notice != "" {
		fmt.Fprintln(out, terminal.Sanitize(notice))
		return nil
	}
	if !confirmed {
		return nil
	}
	return r.startMCPManagementEdit(scope, name, mcp.Server{}, true)
}

func (r *runtime) startMCPManagementEdit(scope, name string, server mcp.Server, remove bool) error {
	if r.mcpEditResults == nil {
		return errors.New(r.mcpUI("panel.manage-unavailable"))
	}
	cwd := r.store.Cwd()
	agentDir := r.agentDir
	path, err := mcpManagementPath(r.mcpLanguage(), scope, cwd, agentDir)
	if err != nil {
		return err
	}
	if !remove {
		if err := ensureMCPManagementParent(r.mcpLanguage(), scope, cwd, agentDir); err != nil {
			return err
		}
	}
	manager := r.mcpManager()
	if manager == nil {
		return errors.New(r.mcpUI("panel.unavailable"))
	}
	result := mcpManagementResult{manager: manager, session: r.store.Header().ID, cwd: cwd, scope: scope, name: name, remove: remove}
	results := r.mcpEditResults
	r.mcpEditPending = true
	go func() {
		if remove {
			result.err = mcp.RemoveServer(context.Background(), path, name)
			if result.err == nil {
				// The config removal and preference cleanup are two writes,
				// not a transaction. Cleanup only follows a successful remove.
				if err := newMCPDisabledStore(agentDir).set(cwd, name, false); err == nil {
					result.preferenceCleared = true
				}
			}
		} else {
			result.err = mcp.AddServer(context.Background(), path, server)
		}
		results <- result
	}()
	return nil
}

// settleMCPEdit clears the pending edit exactly once and applies the result to
// the current runtime when the session, cwd and manager still match.
func (r *runtime) settleMCPEdit(result mcpManagementResult) (terminal.NoticeKind, string) {
	r.mcpEditPending = false
	warning := ""
	if result.remove && result.err == nil && !result.preferenceCleared {
		warning = r.mcpUI("cli.cleanup-warning")
	}
	var kind terminal.NoticeKind
	var text string
	switch {
	case result.err != nil:
		kind = terminal.NoticeError
		text = r.mcpUI("panel.edit-failed", mcp.ErrorClass(result.err))
	case r.store == nil || result.session != r.store.Header().ID || result.cwd != r.store.Cwd() || result.manager != r.mcpManager():
		kind = terminal.NoticeInfo
		text = r.mcpUI("panel.edit-session-changed")
	case result.scope == "project" && !r.projectTrust.allowsMCP():
		kind = terminal.NoticeInfo
		text = r.mcpUI("panel.edit-project-untrusted")
	default:
		kind = terminal.NoticeInfo
		if result.remove {
			result.manager.ReloadAfterRemoval(r.mcpInput(), result.scope, result.name, result.preferenceCleared)
		} else {
			result.manager.ReloadManagement(r.mcpInput())
		}
		text = r.mcpUI("panel.edit-saved")
	}
	if warning != "" {
		return kind, warning + "\n" + text
	}
	return kind, text
}

func (r *runtime) readMCPSecretField(title string) ([]byte, bool, error) {
	lifecycle := r.lifecycle
	console := lifecycle.console
	console.BeginSecret()
	console.SetPicker([]string{title, r.mcpUI("panel.secret-hint")}, terminal.PickerSecret)
	console.Draw()
	defer func() {
		console.DiscardSecret()
		console.ClearPickerRows()
		console.Draw()
	}()
	for {
		if err := console.Err(); err != nil {
			return nil, false, err
		}
		select {
		case input, ok := <-console.Inputs:
			if !ok {
				return nil, false, errors.New(r.mcpUI("panel.secret-input-closed"))
			}
			submitted, cancelled, err := console.HandleSecret(input)
			input.Release()
			if err != nil {
				return nil, false, err
			}
			if cancelled {
				return nil, false, nil
			}
			if submitted {
				return console.EndSecret(), true, nil
			}
			console.Draw()
		case signal := <-lifecycle.signals:
			if isResize(signal) {
				console.RequestFullRedraw()
				console.Draw()
				continue
			}
			done, err := handleBootstrapSignal(lifecycle, signal, console.Draw)
			if err != nil {
				return nil, false, err
			}
			if done {
				return nil, false, nil
			}
		}
	}
}
