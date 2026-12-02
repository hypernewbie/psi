package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/hypernewbie/psi/internal/mcp"
	"github.com/hypernewbie/psi/internal/secretmem"
	"github.com/hypernewbie/psi/internal/terminal"
	"golang.org/x/term"
)

// mcpOAuthConsentTimeout bounds one human consent attempt. It is independent
// of the MCP server timeout and network-operation budgets.
const mcpOAuthConsentTimeout = 5 * time.Minute

type mcpOAuthUI struct {
	console       *terminal.Console
	lifecycle     *terminalLifecycle
	name          string
	link          string
	browserFailed bool
	processing    bool
	status        string
	inputError    string
}

func (u *mcpOAuthUI) rows() []string {
	width := 80
	if u.console != nil {
		width = u.console.StatusWidth()
	}
	wrap := func(text string) []string {
		if text == "" {
			return nil
		}
		return terminal.LayoutDraft([]rune(terminal.SanitizeStatusRow(text)), 0, max(1, width-1)).Rows
	}
	rows := wrap("MCP sign-in: " + u.name)
	if u.link != "" {
		rows = append(rows, wrap(u.link)...)
	}
	switch {
	case u.status != "":
		rows = append(rows, wrap(u.status)...)
	case u.processing:
		rows = append(rows, wrap("Completing sign-in…")...)
	case u.link != "":
		if u.browserFailed {
			rows = append(rows, wrap("The browser did not open. Open the link above manually.")...)
		}
		rows = append(rows, wrap("Or paste the full redirect URL below, then press Enter.")...)
	default:
		rows = append(rows, wrap("Starting sign-in…")...)
	}
	if u.inputError != "" {
		rows = append(rows, wrap(u.inputError)...)
	}
	rows = append(rows, wrap("Esc cancels. The authorization URL is not saved in the session.")...)
	return rows
}

func (u *mcpOAuthUI) draw() {
	if u.console == nil {
		return
	}
	u.console.SetPicker(u.rows(), terminal.PickerSecret)
	u.console.Draw()
}

func (u *mcpOAuthUI) clear() {
	if u.console == nil {
		return
	}
	u.console.DiscardSecret()
	u.console.ClearPickerRows()
	u.console.Draw()
}

// runMCPOAuthLogin owns one blocking consent UI. The main REPL or the
// standalone CLI lends the terminal for the duration; the MCP worker talks
// through channels so a callback can settle while the masked paste field is
// active.
func runMCPOAuthLogin(parent context.Context, manager *mcp.Manager, name string, console *terminal.Console, lifecycle *terminalLifecycle, out io.Writer) error {
	if manager == nil || console == nil || console.In == nil || lifecycle == nil {
		return fmt.Errorf("MCP OAuth login requires the interactive terminal")
	}
	output, ok := console.Out.(*os.File)
	if !ok || !term.IsTerminal(int(output.Fd())) || !term.IsTerminal(int(console.In.Fd())) {
		return fmt.Errorf("MCP OAuth login requires the interactive terminal")
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	ui := &mcpOAuthUI{console: console, lifecycle: lifecycle, name: name}
	link := make(chan string, 1)
	browserFailed := make(chan struct{}, 1)
	// Transfer ownership only to a waiting parser, never to an abandoned queue.
	paste := make(chan []byte)
	pasteErr := make(chan error, 1)

	interaction := func(workerCtx context.Context, authorizationURL string, callback <-chan mcp.OAuthResult, parse func([]byte) (*mcp.OAuthResult, error)) (*mcp.OAuthResult, error) {
		select {
		case link <- authorizationURL:
		case <-workerCtx.Done():
			return nil, workerCtx.Err()
		}
		go func() {
			if err := launchOAuthLoginBrowser(workerCtx, nil, authorizationURL); err != nil {
				select {
				case browserFailed <- struct{}{}:
				default:
				}
			}
		}()
		for {
			select {
			case result := <-callback:
				return &result, nil
			case raw := <-paste:
				result, err := parse(raw)
				secretmem.Wipe(raw[:cap(raw)])
				if err != nil {
					select {
					case pasteErr <- err:
					case <-workerCtx.Done():
					}
					continue
				}
				return result, nil
			case <-workerCtx.Done():
				return nil, workerCtx.Err()
			}
		}
	}

	loginDone := make(chan error, 1)
	go func() {
		loginDone <- manager.Login(ctx, name, interaction)
	}()

	console.BeginSecret()
	ui.draw()
	defer ui.clear()
	deadline := time.NewTimer(mcpOAuthConsentTimeout)
	defer deadline.Stop()

	for {
		select {
		case authorizationURL := <-link:
			ui.link = authorizationURL
			ui.status = ""
			ui.draw()
		case <-browserFailed:
			ui.browserFailed = true
			ui.draw()
		case err := <-pasteErr:
			ui.inputError = mcpOAuthInputError(err)
			ui.processing = false
			console.BeginSecret()
			ui.draw()
		case err := <-loginDone:
			if err == nil {
				if out != nil {
					fmt.Fprintln(out, terminal.Sanitize("Signed in to MCP server "+name+"."))
				}
			}
			return err
		case <-deadline.C:
			ui.status = "Sign-in timed out."
			cancel()
			select {
			case <-loginDone:
			case <-time.After(5 * time.Second):
			}
			return context.DeadlineExceeded
		case <-ctx.Done():
			return ctx.Err()
		case input, ok := <-console.Inputs:
			if !ok {
				cancel()
				<-loginDone
				return fmt.Errorf("terminal input closed during MCP sign-in")
			}
			if input.Err != nil {
				input.Release()
				cancel()
				<-loginDone
				return input.Err
			}
			if input.Resize {
				console.RequestFullRedraw()
				ui.draw()
				input.Release()
				continue
			}
			if len(input.Reply) > 0 {
				input.Release()
				continue
			}
			if ui.processing {
				if !input.Paste && (string(input.Key) == "\x1b" || string(input.Key) == "\x03") {
					cancel()
					input.Release()
					<-loginDone
					return context.Canceled
				}
				input.Release()
				continue
			}
			submitted, cancelled, err := console.HandleSecret(input)
			input.Release()
			if err != nil {
				ui.inputError = err.Error()
				ui.draw()
				continue
			}
			if cancelled {
				cancel()
				<-loginDone
				return context.Canceled
			}
			if !submitted {
				ui.draw()
				continue
			}
			secret := console.EndSecret()
			ui.processing = true
			ui.inputError = ""
			ui.status = ""
			ui.draw()
			select {
			case paste <- secret:
			case err := <-loginDone:
				secretmem.Wipe(secret[:cap(secret)])
				return err
			case <-ctx.Done():
				secretmem.Wipe(secret[:cap(secret)])
				return ctx.Err()
			}
		case sig := <-lifecycle.signals:
			if isResize(sig) {
				console.RequestFullRedraw()
				ui.draw()
				continue
			}
			cancel()
			<-loginDone
			return context.Canceled
		}
	}
}

func mcpOAuthInputError(err error) string {
	if err == nil {
		return ""
	}
	if class := mcp.ErrorClass(err); class != "" {
		return terminal.Sanitize(err.Error())
	}
	return "Invalid redirect URL. Paste the full OAuth redirect URL."
}

func runMCPLoginCLI(cwd, agentDir, name string) error {
	if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
		return fmt.Errorf("noninteractive input: MCP OAuth login needs a terminal")
	}
	tty, _, err := terminal.Acquire()
	if err != nil {
		return err
	}
	defer tty.Restore()
	console := terminal.NewConsole(os.Stdin, os.Stdout)
	defer console.Close()
	signals := make(chan os.Signal, 8)
	signal.Notify(signals, handledSignals()...)
	defer signal.Stop(signals)
	lifecycle := &terminalLifecycle{tty: tty, console: console, signals: signals}
	manager := mcp.NewManager(mcp.Options{Input: mcp.Input{
		UserPath:      filepath.Join(agentDir, "mcp.json"),
		AuthPath:      filepath.Join(agentDir, "mcp-auth.json"),
		Cwd:           cwd,
		ReadAvailable: true,
	}})
	defer func() {
		manager.Stop()
		manager.Wait()
	}()
	if err := manager.PrepareLogin(name); err != nil {
		return err
	}
	if err := runMCPOAuthLogin(context.Background(), manager, name, console, lifecycle, os.Stdout); err != nil {
		if errors.Is(err, context.Canceled) {
			fmt.Fprintln(os.Stdout, "MCP sign-in cancelled.")
			return nil
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("MCP sign-in timed out")
		}
		return err
	}
	return nil
}

func runMCPLogoutCLI(cwd, agentDir, name string) error {
	manager := mcp.NewManager(mcp.Options{Input: mcp.Input{
		UserPath: filepath.Join(agentDir, "mcp.json"),
		AuthPath: filepath.Join(agentDir, "mcp-auth.json"),
		Cwd:      cwd,
	}})
	defer func() {
		manager.Stop()
		manager.Wait()
	}()
	if err := manager.PrepareLogout(name); err != nil {
		return err
	}
	status, err := manager.Logout(context.Background(), name)
	if err != nil {
		return err
	}
	switch {
	case !status.Removed:
		fmt.Fprintln(os.Stdout, "MCP server "+name+" is already signed out.")
	case status.Revocation == mcp.LogoutRevocationAccepted:
		fmt.Fprintln(os.Stdout, "Removed MCP OAuth grant for "+name+". The authorization server accepted the revocation request; this does not prove the remote session ended.")
	case status.Revocation == mcp.LogoutRevocationUnavailable:
		fmt.Fprintln(os.Stdout, "Removed MCP OAuth grant for "+name+". The authorization server advertised no revocation endpoint; remove the app's access at the provider if needed.")
	case status.Revocation == mcp.LogoutRevocationNoCredentials:
		fmt.Fprintln(os.Stdout, "Removed MCP OAuth grant for "+name+". Revocation was skipped because client credentials are unavailable.")
	case status.Revocation == mcp.LogoutRevocationFailed:
		fmt.Fprintln(os.Stdout, "Removed MCP OAuth grant for "+name+". The revocation request failed.")
	default:
		fmt.Fprintln(os.Stdout, "Removed MCP OAuth grant for "+name+".")
	}
	return nil
}
