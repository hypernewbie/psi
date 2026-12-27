package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	goruntime "runtime"
	"time"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/mcp"
	"github.com/hypernewbie/psi/internal/secretmem"
	"github.com/hypernewbie/psi/internal/terminal"
	"golang.org/x/term"
)

var errMCPOAuthUnconfirmed = errors.New("MCP sign-in did not finish cleanup; the result is unconfirmed")

type mcpOAuthUnconfirmed struct{ language string }

func (e mcpOAuthUnconfirmed) Error() string { return mcpText(e.language, "oauth.unconfirmed") }
func (e mcpOAuthUnconfirmed) Unwrap() error { return errMCPOAuthUnconfirmed }

type mcpOAuthUI struct {
	console       *terminal.Console
	language      string
	name          string
	link          string
	browserFailed bool
	processing    bool
	inputError    string
}

func (u *mcpOAuthUI) rows() []string {
	width := u.console.StatusWidth()
	wrap := func(text string) []string {
		if text == "" {
			return nil
		}
		return terminal.LayoutDraft([]rune(terminal.SanitizeStatusRow(text)), 0, max(1, width-1)).Rows
	}
	rows := wrap(mcpText(u.language, "oauth.title", u.name))
	if u.link != "" {
		rows = append(rows, wrap(u.link)...)
	}
	switch {
	case u.processing:
		rows = append(rows, wrap(mcpText(u.language, "oauth.completing"))...)
	case u.link != "":
		if u.browserFailed {
			rows = append(rows, wrap(mcpText(u.language, "oauth.browser-failed"))...)
		}
		rows = append(rows, wrap(mcpText(u.language, "oauth.redirect-hint"))...)
	default:
		rows = append(rows, wrap(mcpText(u.language, "oauth.starting"))...)
	}
	if u.inputError != "" {
		rows = append(rows, wrap(u.inputError)...)
	}
	rows = append(rows, wrap(mcpText(u.language, "oauth.cancel-hint"))...)
	return rows
}

func (u *mcpOAuthUI) draw() {
	u.console.SetPicker(u.rows(), terminal.PickerSecret)
	u.console.Draw()
}

func (u *mcpOAuthUI) clear() {
	u.console.DiscardSecret()
	u.console.ClearPickerRows()
	u.console.Draw()
}

// runMCPOAuthLogin owns one blocking consent UI. The main REPL or the
// standalone CLI lends the terminal for the duration; the MCP worker talks
// through channels so a callback can settle while the masked paste field is
// active.
func runMCPOAuthLogin(language string, manager *mcp.Manager, name string, lifecycle *terminalLifecycle, out io.Writer, timeouts config.MCPOAuthTimeouts) error {
	if manager == nil || lifecycle == nil || lifecycle.console == nil || lifecycle.console.In == nil {
		return errors.New(mcpText(language, "panel.login-need-terminal"))
	}
	console := lifecycle.console
	output, ok := console.Out.(*os.File)
	if !ok || !term.IsTerminal(int(output.Fd())) || !term.IsTerminal(int(console.In.Fd())) {
		return errors.New(mcpText(language, "panel.login-need-terminal"))
	}
	return runMCPOAuthConsent(language, lifecycle, name, manager.Login, out, timeouts)
}

func runMCPOAuthConsent(language string, lifecycle *terminalLifecycle, name string, login func(context.Context, string, mcp.OAuthInteraction) error, out io.Writer, timeouts config.MCPOAuthTimeouts) (loginErr error) {
	console := lifecycle.console
	ctx, cancel := context.WithTimeout(context.Background(), timeouts.Consent)
	defer cancel()

	ui := &mcpOAuthUI{console: console, language: language, name: name}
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
		loginDone <- login(ctx, name, interaction)
	}()

	console.BeginSecret()
	ui.draw()
	// Keep the UI responsive even if the worker is still discovering the
	// server or a browser callback won the race with a manual paste.
	var submit chan<- []byte
	var pending []byte
	defer func() {
		secretmem.Wipe(pending[:cap(pending)])
		ui.clear()
		if loginErr == nil && out != nil {
			fmt.Fprintln(out, terminal.Sanitize(mcpText(language, "oauth.signed-in", name)))
		}
	}()
	// Cancellation requests a stop, not a rollback. A grant save may have
	// already won. Only a terminal failure or shutdown overrides the result.
	stop := func(terminalErr error) error {
		cancel()
		timer := time.NewTimer(timeouts.Cleanup)
		defer timer.Stop()
		var result error
		select {
		case result = <-loginDone:
		case <-timer.C:
			// Prefer a result already available at the deadline.
			select {
			case result = <-loginDone:
			default:
				result = mcpOAuthUnconfirmed{language: language}
			}
		}
		if terminalErr != nil {
			if errors.Is(result, errMCPOAuthUnconfirmed) {
				return errors.Join(terminalErr, result)
			}
			return terminalErr
		}
		return result
	}
	redraw := func() {
		console.RequestFullRedraw()
		ui.draw()
	}

	for {
		select {
		case submit <- pending:
			submit, pending = nil, nil // The worker owns the buffer now.
		case authorizationURL := <-link:
			ui.link = authorizationURL
			ui.draw()
		case <-browserFailed:
			ui.browserFailed = true
			ui.draw()
		case err := <-pasteErr:
			ui.inputError = terminal.Sanitize(err.Error())
			ui.processing = false
			console.BeginSecret()
			ui.draw()
		case err := <-loginDone:
			return err
		case <-ctx.Done():
			return stop(nil)
		case input, ok := <-console.Inputs:
			if !ok {
				return stop(errors.New(mcpText(language, "oauth.input-closed")))
			}
			if input.Err != nil {
				input.Release()
				return stop(input.Err)
			}
			if input.Resize {
				redraw()
				input.Release()
				continue
			}
			if len(input.Reply) > 0 {
				input.Release()
				continue
			}
			if !input.Paste && len(input.Key) == 1 && input.Key[0] == 26 { // Ctrl+Z
				input.Release()
				// Windows cannot suspend. Do not release its input reader.
				if goruntime.GOOS == "windows" {
					continue
				}
				if err := lifecycle.Suspend(); err != nil {
					return stop(err)
				}
				redraw()
				continue
			}
			if ui.processing {
				if !input.Paste && (string(input.Key) == "\x1b" || string(input.Key) == "\x03") {
					input.Release()
					return stop(nil)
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
				return stop(nil)
			}
			if !submitted {
				ui.draw()
				continue
			}
			pending = console.EndSecret()
			submit = paste
			ui.processing = true
			ui.inputError = ""
			ui.draw()
		case sig := <-lifecycle.signals:
			if done, err := handleBootstrapSignal(lifecycle, sig, redraw); done {
				return stop(err)
			}
		}
	}
}

func runMCPLoginCLI(language, cwd, agentDir, name string) (loginErr error) {
	if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
		return errors.New(mcpText(language, "oauth.not-tty"))
	}
	input, err := loadMCPOAuthInput(cwd, agentDir)
	if err != nil {
		return err
	}
	input.ReadAvailable = true
	disabled, err := newMCPDisabledStore(agentDir).list(cwd)
	if err != nil {
		return errors.New(mcpText(language, "oauth.preference-check-failed"))
	}
	manager := mcp.NewManager(mcp.Options{Input: input, ProjectDisabled: disabled})
	defer func() {
		loginErr = errors.Join(loginErr, stopMCPOAuthCLI(language, manager, input.OAuthTimeouts.Cleanup))
	}()
	if err := manager.PrepareLogin(name); err != nil {
		return err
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
	// The console owns the transient picker and the transcript. Writing to
	// stdout directly lets the final picker teardown erase the result.
	out := terminal.RawOutput{W: console}
	if err := runMCPOAuthLogin(language, manager, name, lifecycle, out, input.OAuthTimeouts); err != nil {
		if errors.Is(err, context.Canceled) {
			fmt.Fprintln(out, mcpText(language, "panel.sign-in-cancelled"))
			return nil
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return errors.New(mcpText(language, "oauth.timeout"))
		}
		return err
	}
	return nil
}

func loadMCPOAuthInput(cwd, agentDir string) (mcp.Input, error) {
	loaded, err := config.LoadSettings(filepath.Join(agentDir, "settings.json"), "", false)
	if err != nil {
		return mcp.Input{}, err
	}
	return newUserMCPInput(cwd, agentDir, loaded.Settings), nil
}

func stopMCPOAuthCLI(language string, manager *mcp.Manager, budget time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	if err := manager.StopAndWait(ctx); err != nil {
		return fmt.Errorf("%s: %w", mcpText(language, "oauth.cleanup-failed"), err)
	}
	return nil
}

func runMCPLogoutCLI(language, cwd, agentDir, name string, out io.Writer) (logoutErr error) {
	input, err := loadMCPOAuthInput(cwd, agentDir)
	if err != nil {
		return err
	}
	manager := mcp.NewManager(mcp.Options{Input: input})
	defer func() {
		logoutErr = errors.Join(logoutErr, stopMCPOAuthCLI(language, manager, input.OAuthTimeouts.Cleanup))
	}()
	if err := manager.PrepareLogout(name); err != nil {
		return err
	}
	status, err := manager.Logout(context.Background(), name)
	if err != nil {
		return err
	}
	printMCPLogoutStatus(language, out, name, status)
	return nil
}

func printMCPLogoutStatus(language string, out io.Writer, name string, status mcp.LogoutStatus) {
	name = terminal.Sanitize(name)
	if !status.Removed {
		fmt.Fprintln(out, mcpText(language, "oauth.already-signed-out", name))
		return
	}
	message := mcpText(language, "oauth.removed", name)
	switch status.Revocation {
	case mcp.LogoutRevocationAccepted:
		message += mcpText(language, "oauth.revocation-accepted")
	case mcp.LogoutRevocationUnavailable:
		message += mcpText(language, "oauth.revocation-unavailable")
	case mcp.LogoutRevocationNoCredentials:
		message += mcpText(language, "oauth.revocation-no-credentials")
	case mcp.LogoutRevocationFailed:
		message += mcpText(language, "oauth.revocation-failed")
	}
	fmt.Fprintln(out, message)
}
