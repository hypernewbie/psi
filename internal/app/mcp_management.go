package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/hypernewbie/psi/internal/mcp"
	"github.com/hypernewbie/psi/internal/secretmem"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/terminal"
)

const mcpManagementUsage = `usage:
  psi mcp add --scope user|project --transport stdio <name> -- <command> [args...]
  psi mcp add --scope user --transport http [--oauth] <name> <url>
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
	err     error
}

func isMCPManagementCommand(args []string) bool {
	return len(args) >= 2 && args[0] == "mcp" && (args[1] == "add" || args[1] == "login" || args[1] == "logout" || args[1] == "remove")
}

// runMCPManagementCLI handles standalone management before session and provider
// startup. Values are written as configuration only; no server is started.
func runMCPManagementCLI(args []string, cwd, agentDir string) (bool, error) {
	if !isMCPManagementCommand(args) {
		return false, nil
	}
	subcommand := args[1]
	parsed, err := parseMCPManagementFlags(args[2:])
	if err != nil {
		return true, fmt.Errorf("%s\n%s", err, mcpManagementUsage)
	}
	if parsed.name != "" {
		parsed.position = append([]string{parsed.name}, parsed.position...)
	}
	if err := validateMCPManagementArgs(subcommand, parsed); err != nil {
		return true, err
	}
	switch subcommand {
	case "login":
		return true, runMCPLoginCLI(cwd, agentDir, parsed.position[0])
	case "logout":
		return true, runMCPLogoutCLI(cwd, agentDir, parsed.position[0])
	}
	if parsed.scope != "user" && parsed.scope != "project" {
		return true, fmt.Errorf("--scope must be user or project\n%s", mcpManagementUsage)
	}
	path, err := mcpManagementPath(parsed.scope, cwd, agentDir)
	if err != nil {
		return true, err
	}
	if subcommand == "add" {
		if err := ensureMCPManagementParent(parsed.scope, cwd, agentDir); err != nil {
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
		fmt.Printf("Saved MCP server %s in %s scope.\n", server.Name, parsed.scope)
	case "remove":
		name := parsed.position[0]
		if err := mcp.RemoveServer(context.Background(), path, name); err != nil {
			return true, err
		}
		fmt.Printf("Removed MCP server %s from %s scope.\n", name, parsed.scope)
	}
	return true, nil
}

func validateMCPManagementArgs(command string, parsed mcpManagementFlags) error {
	switch command {
	case "add":
		switch parsed.transport {
		case "stdio":
			if parsed.oauth {
				return fmt.Errorf("--oauth requires --transport http and user scope\n%s", mcpManagementUsage)
			}
			if len(parsed.position) != 1 || !parsed.hasDash || len(parsed.command) == 0 {
				return fmt.Errorf("stdio add requires a name and -- command [args...]\n%s", mcpManagementUsage)
			}
		case "http":
			if len(parsed.position) != 2 || parsed.hasDash {
				return fmt.Errorf("http add requires a name and URL\n%s", mcpManagementUsage)
			}
			if parsed.oauth && parsed.scope != "user" {
				return fmt.Errorf("--oauth requires user scope\n%s", mcpManagementUsage)
			}
		default:
			return fmt.Errorf("--transport must be stdio or http\n%s", mcpManagementUsage)
		}
	case "login", "logout":
		if parsed.scope != "" || parsed.transport != "" || parsed.oauth || parsed.hasDash || len(parsed.position) != 1 {
			return fmt.Errorf("%s requires one server name and no options\n%s", command, mcpManagementUsage)
		}
	case "remove":
		if parsed.transport != "" || parsed.oauth || parsed.hasDash || len(parsed.position) != 1 {
			return fmt.Errorf("remove requires one server name\n%s", mcpManagementUsage)
		}
	}
	return nil
}

func parseMCPManagementFlags(args []string) (mcpManagementFlags, error) {
	var parsed mcpManagementFlags
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			parsed.hasDash = true
			parsed.command = args[i+1:]
			return parsed, nil
		}
		if !strings.HasPrefix(arg, "-") {
			parsed.position = append(parsed.position, arg)
			continue
		}
		flag, value, inline := strings.Cut(arg, "=")
		if flag == "--oauth" {
			if inline || parsed.oauth {
				return parsed, fmt.Errorf("--oauth does not take a value")
			}
			parsed.oauth = true
			continue
		}
		var destination *string
		switch flag {
		case "--scope":
			destination = &parsed.scope
		case "--transport":
			destination = &parsed.transport
		case "--name":
			destination = &parsed.name
		default:
			// Do not print an unrecognized token: it may contain a value.
			return parsed, fmt.Errorf("unknown MCP management option")
		}
		if *destination != "" {
			return parsed, fmt.Errorf("%s specified more than once", flag)
		}
		if !inline {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") {
				return parsed, fmt.Errorf("%s needs a value", flag)
			}
			i++
			value = args[i]
		}
		if value == "" {
			return parsed, fmt.Errorf("%s needs a value", flag)
		}
		*destination = value
	}
	return parsed, nil
}

func mcpManagementPath(scope, cwd, agentDir string) (string, error) {
	var dir string
	switch scope {
	case "user":
		dir = agentDir
	case "project":
		dir = filepath.Join(cwd, ".pi")
	default:
		return "", fmt.Errorf("--scope must be user or project")
	}
	if info, err := os.Lstat(dir); err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
		return "", fmt.Errorf("MCP config directory is not a regular directory")
	} else if err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("cannot inspect MCP config directory")
	}
	return filepath.Join(dir, "mcp.json"), nil
}

func ensureMCPManagementParent(scope, cwd, agentDir string) error {
	dir := agentDir
	if scope == "project" {
		dir = filepath.Join(cwd, ".pi")
	}
	if scope == "user" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("cannot create user MCP config directory")
		}
	}
	return mcp.EnsureConfigDirectory(dir)
}

func cliMCPManagement(args []string) (bool, error) {
	if !isMCPManagementCommand(args) {
		return false, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return true, err
	}
	return runMCPManagementCLI(args, cwd, session.AgentDir())
}

func (r *runtime) runMCPPanel(arg string, out io.Writer) (bool, error) {
	if r.options.NoMCP {
		fmt.Fprintln(out, "mcp: disabled by --no-mcp")
		return false, nil
	}
	parts := strings.Fields(arg)
	if len(parts) == 0 {
		return false, nil
	}
	if len(parts) == 2 && parts[0] == "login" {
		if !r.state.CanSubmit() {
			fmt.Fprintln(out, "Finish the current run before signing in to MCP.")
			return false, nil
		}
		if r.lifecycle == nil || r.lifecycle.console == nil {
			return false, fmt.Errorf("MCP OAuth login requires the interactive terminal")
		}
		manager := r.mcpManager()
		if manager == nil {
			return false, fmt.Errorf("MCP is not available in this session")
		}
		err := runMCPOAuthLogin(context.Background(), manager, parts[1], r.lifecycle.console, r.lifecycle, out)
		switch {
		case errors.Is(err, context.Canceled):
			fmt.Fprintln(out, "MCP sign-in cancelled.")
		case errors.Is(err, context.DeadlineExceeded):
			fmt.Fprintln(out, "MCP sign-in timed out.")
		case err != nil:
			fmt.Fprintln(out, terminal.Sanitize(err.Error()))
		}
		r.draw(r.lifecycle.console)
		return false, nil
	}
	if len(parts) == 2 && parts[0] == "logout" {
		manager := r.mcpManager()
		if manager == nil {
			return false, fmt.Errorf("MCP is not available in this session")
		}
		status, err := manager.Logout(context.Background(), parts[1])
		if err != nil {
			fmt.Fprintln(out, terminal.Sanitize(err.Error()))
		} else if !status.Removed {
			fmt.Fprintln(out, "MCP server "+terminal.Sanitize(parts[1])+" is already signed out.")
		} else {
			message := "Removed MCP OAuth grant for " + parts[1] + "."
			switch status.Revocation {
			case mcp.LogoutRevocationAccepted:
				message += " The authorization server accepted the revocation request; this does not prove the remote session ended."
			case mcp.LogoutRevocationUnavailable:
				message += " The authorization server advertised no revocation endpoint. Remove the app's access at the provider if needed."
			case mcp.LogoutRevocationNoCredentials:
				message += " Revocation was skipped because client credentials are unavailable."
			case mcp.LogoutRevocationFailed:
				message += " The local grant was removed, but the revocation request failed."
			}
			fmt.Fprintln(out, terminal.Sanitize(message))
		}
		r.draw(r.lifecycle.console)
		return false, nil
	}
	if len(parts) != 1 || (parts[0] != "add" && parts[0] != "remove") {
		fmt.Fprintln(out, terminal.Sanitize("usage: /mcp [add|remove], /mcp login <name>, or /mcp logout <name>"))
		return false, nil
	}
	if r.lifecycle == nil || r.lifecycle.console == nil {
		return false, fmt.Errorf("MCP management requires the interactive terminal")
	}
	if r.mcpEditPending {
		fmt.Fprintln(out, "MCP management edit already in progress.")
		return false, nil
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
	return runChoicePickerWithViewport(r.lifecycle.console, r.lifecycle, picker, true)
}

func (r *runtime) chooseMCPScope() (string, bool, error) {
	picker := &terminal.ChoicePicker{Title: "MCP configuration scope", Options: []terminal.ChoiceOption{
		{Label: "user — available in all projects"},
		{Label: "project — saved in this project's .pi directory"},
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
	nameBytes, ok, err := readMCPSecretField(r.lifecycle.console, r.lifecycle, "MCP server name")
	if err != nil || !ok {
		return err
	}
	name := strings.TrimSpace(string(nameBytes)) // MCP config requires a string name; wipe the masked input below.
	secretmem.Wipe(nameBytes)
	if name == "" {
		fmt.Fprintln(out, "MCP server name cannot be empty.")
		return nil
	}
	transportPicker := &terminal.ChoicePicker{Title: "MCP transport", Options: []terminal.ChoiceOption{{Label: "stdio"}, {Label: "HTTP"}}}
	selected, cancelled, err := r.chooseMCPOption(transportPicker)
	if err != nil || cancelled {
		return err
	}
	var server mcp.Server
	server.Name = name
	if selected == 0 {
		command, submitted, err := readMCPSecretField(r.lifecycle.console, r.lifecycle, "Command (one executable path or name)")
		if err != nil || !submitted {
			return err
		}
		server.Transport = mcp.TransportStdio
		server.Command = string(command) // MCP config stores command strings; the masked editor buffer is wiped after conversion.
		secretmem.Wipe(command)
		if server.Command == "" {
			fmt.Fprintln(out, "Command cannot be empty.")
			return nil
		}
		for {
			picker := &terminal.ChoicePicker{Title: "Stdio arguments", Options: []terminal.ChoiceOption{{Label: "Add one argument"}, {Label: "Finish and save"}}, Selected: 1}
			choice, cancelled, err := r.chooseMCPOption(picker)
			if err != nil || cancelled {
				return err
			}
			if choice == 1 {
				break
			}
			argument, submitted, err := readMCPSecretField(r.lifecycle.console, r.lifecycle, "One literal argument")
			if err != nil || !submitted {
				return err
			}
			server.Args = append(server.Args, string(argument)) // Each argument remains one exec.Command argument; wipe the editor buffer.
			secretmem.Wipe(argument)
		}
	} else {
		url, submitted, err := readMCPSecretField(r.lifecycle.console, r.lifecycle, "Streamable HTTP URL")
		if err != nil || !submitted {
			return err
		}
		server.Transport = mcp.TransportHTTP
		server.URL = string(url) // MCP config stores URL strings; never echo this value.
		secretmem.Wipe(url)
		if scope == "user" {
			authPicker := &terminal.ChoicePicker{Title: "MCP authentication", Options: []terminal.ChoiceOption{{Label: "None"}, {Label: "OAuth (browser sign-in)"}}}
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

func (r *runtime) removeMCPFromPanel(out io.Writer) error {
	scope, ok, err := r.chooseMCPScope()
	if err != nil || !ok {
		return err
	}
	path, err := mcpManagementPath(scope, r.store.Cwd(), r.agentDir)
	if err != nil {
		return err
	}
	names, err := mcp.ConfigServerNames(path)
	if err != nil {
		return err
	}
	if len(names) == 0 {
		fmt.Fprintln(out, "No saved MCP servers in that scope.")
		return nil
	}
	options := make([]terminal.ChoiceOption, len(names))
	for i, name := range names {
		options[i] = terminal.ChoiceOption{Label: terminal.Sanitize(name)}
	}
	picker := &terminal.ChoicePicker{Title: "Remove MCP server from " + scope + " scope", Options: options}
	selected, cancelled, err := r.chooseMCPOption(picker)
	if err != nil || cancelled || selected < 0 || selected >= len(names) {
		return err
	}
	name := names[selected]
	confirm := &terminal.ChoicePicker{Title: "Remove " + terminal.Sanitize(name) + "?", Options: []terminal.ChoiceOption{{Label: "Remove"}, {Label: "Cancel", Current: true}}, Selected: 1}
	choice, cancelled, err := r.chooseMCPOption(confirm)
	if err != nil || cancelled || choice != 0 {
		return err
	}
	return r.startMCPManagementEdit(scope, name, mcp.Server{}, true)
}

func (r *runtime) startMCPManagementEdit(scope, name string, server mcp.Server, remove bool) error {
	if r.mcpEditResults == nil {
		return fmt.Errorf("MCP management is unavailable")
	}
	path, err := mcpManagementPath(scope, r.store.Cwd(), r.agentDir)
	if err != nil {
		return err
	}
	if !remove {
		if err := ensureMCPManagementParent(scope, r.store.Cwd(), r.agentDir); err != nil {
			return err
		}
	}
	manager := r.mcpManager()
	if manager == nil {
		return fmt.Errorf("MCP is not available in this session")
	}
	result := mcpManagementResult{manager: manager, session: r.store.Header().ID, cwd: r.store.Cwd(), scope: scope, name: name, remove: remove}
	results := r.mcpEditResults
	r.mcpEditPending = true
	go func() {
		if remove {
			result.err = mcp.RemoveServer(context.Background(), path, name)
		} else {
			result.err = mcp.AddServer(context.Background(), path, server)
		}
		results <- result
	}()
	return nil
}

func readMCPSecretField(console *terminal.Console, lifecycle *terminalLifecycle, title string) ([]byte, bool, error) {
	console.BeginSecret()
	console.SetPicker([]string{title, "Enter submits • Esc cancels • input is masked and not recalled"}, terminal.PickerSecret)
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
				return nil, false, fmt.Errorf("terminal input closed during MCP edit")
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
