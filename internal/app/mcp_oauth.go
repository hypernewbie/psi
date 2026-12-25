package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	goruntime "runtime"
	"time"

	"github.com/hypernewbie/psi/internal/mcp"
	"github.com/hypernewbie/psi/internal/terminal"
	"golang.org/x/term"
)

const (
	mcpOAuthConsentTimeout = 5 * time.Minute
	mcpOAuthCleanupTimeout = 5 * time.Second
)

var errMCPOAuthUnconfirmed = errors.New("MCP sign-in did not finish cleanup; the result is unconfirmed")

func runMCPOAuthConsent(lifecycle *terminalLifecycle, name string, login func(context.Context, string, mcp.OAuthInteraction) error, out io.Writer) (loginErr error) {
	console := lifecycle.console
	ctx, cancel := context.WithTimeout(context.Background(), mcpOAuthConsentTimeout)
	defer cancel()

	link := make(chan string, 1)
	browserFailed := make(chan struct{}, 1)
	interaction := func(workerCtx context.Context, authorizationURL string, callback <-chan mcp.OAuthResult) (*mcp.OAuthResult, error) {
		select {
		case link <- authorizationURL:
		case <-workerCtx.Done():
			return nil, workerCtx.Err()
		}
		go func() {
			if err := launchOAuthLoginBrowser(workerCtx, nil, authorizationURL); err != nil {
				browserFailed <- struct{}{}
			}
		}()
		select {
		case result := <-callback:
			return &result, nil
		case <-workerCtx.Done():
			return nil, workerCtx.Err()
		}
	}
	loginDone := make(chan error, 1)
	go func() { loginDone <- login(ctx, name, interaction) }()

	var authorizationURL string
	var launchFailed bool
	draw := func() {
		lifecycle.redrawPicker(func(width int) []string {
			rows := []string{"MCP sign-in: " + terminal.SanitizeStatusRow(name)}
			if authorizationURL == "" {
				rows = append(rows, "Starting sign-in…")
			} else {
				if launchFailed {
					rows = append(rows, "The browser did not open. Open this link manually:")
				}
				rows = append(rows, terminal.LayoutDraft([]rune(terminal.SanitizeStatusRow(authorizationURL)), 0, max(1, width-1)).Rows...)
			}
			return append(rows, "Esc or Ctrl+C requests cancellation.")
		})
	}
	draw()
	defer func() {
		console.ClearPickerRows()
		console.Draw()
		if loginErr == nil {
			fmt.Fprintln(out, terminal.Sanitize("Signed in to MCP server "+name+"."))
		}
	}()

	// A cancellation request does not roll back a committed grant. Give a
	// settling worker bounded time to report its actual result.
	stop := func(terminalErr error) error {
		cancel()
		timer := time.NewTimer(mcpOAuthCleanupTimeout)
		defer timer.Stop()
		var result error
		select {
		case result = <-loginDone:
		case <-timer.C:
			select {
			case result = <-loginDone:
			default:
				result = errMCPOAuthUnconfirmed
			}
		}
		if terminalErr == nil {
			return result
		}
		if errors.Is(result, errMCPOAuthUnconfirmed) {
			return errors.Join(terminalErr, result)
		}
		return terminalErr
	}
	redraw := func() {
		console.RequestFullRedraw()
		draw()
	}

	for {
		select {
		case authorizationURL = <-link:
			draw()
		case <-browserFailed:
			launchFailed = true
			draw()
		case err := <-loginDone:
			return err
		case <-ctx.Done():
			return stop(nil)
		case input, ok := <-console.Inputs:
			if !ok {
				return stop(errors.New("terminal input closed during MCP sign-in"))
			}
			if input.Err != nil {
				input.Release()
				return stop(input.Err)
			}
			if input.Resize {
				redraw()
			}
			key := byte(0)
			if !input.Paste && len(input.Key) == 1 {
				key = input.Key[0]
			}
			input.Release()
			switch key {
			case '\x1b', '\x03': // Esc, Ctrl+C
				return stop(nil)
			case '\x1a': // Ctrl+Z (Unix job control)
				if goruntime.GOOS != "windows" {
					if err := lifecycle.Suspend(); err != nil {
						return stop(err)
					}
					redraw()
				}
			}
		case sig := <-lifecycle.signals:
			if done, err := handleBootstrapSignal(lifecycle, sig, redraw); done {
				return stop(err)
			}
		}
	}
}

func runMCPLoginCLI(cwd, agentDir, name string) (loginErr error) {
	if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
		return errors.New("noninteractive input: MCP OAuth login needs a terminal")
	}
	input := newUserMCPInput(cwd, agentDir)
	input.ReadAvailable = true
	disabled, err := newMCPDisabledStore(agentDir).list(cwd)
	if err != nil {
		return errors.New("cannot check MCP project disable preferences")
	}
	manager := mcp.NewManager(mcp.Options{Input: input, ProjectDisabled: disabled})
	defer func() { loginErr = errors.Join(loginErr, stopMCPOAuthCLI(manager)) }()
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
	if err := runMCPOAuthConsent(lifecycle, name, manager.Login, out); err != nil {
		if errors.Is(err, context.Canceled) {
			fmt.Fprintln(out, "MCP sign-in cancelled.")
			return nil
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return errors.New("MCP sign-in timed out")
		}
		return err
	}
	return nil
}

func stopMCPOAuthCLI(manager *mcp.Manager) error {
	ctx, cancel := context.WithTimeout(context.Background(), mcpOAuthCleanupTimeout)
	defer cancel()
	if err := manager.StopAndWait(ctx); err != nil {
		return fmt.Errorf("MCP OAuth manager cleanup did not finish: %w", err)
	}
	return nil
}

func runMCPLogoutCLI(cwd, agentDir, name string, out io.Writer) (logoutErr error) {
	input := newUserMCPInput(cwd, agentDir)
	manager := mcp.NewManager(mcp.Options{Input: input})
	defer func() { logoutErr = errors.Join(logoutErr, stopMCPOAuthCLI(manager)) }()
	if err := manager.PrepareLogout(name); err != nil {
		return err
	}
	removed, err := manager.Logout(context.Background(), name)
	if err != nil {
		return err
	}
	name = terminal.Sanitize(name)
	if removed {
		fmt.Fprintln(out, "Removed MCP OAuth grant for "+name+". The authorization server was not contacted.")
	} else {
		fmt.Fprintln(out, "MCP server "+name+" is already signed out.")
	}
	return nil
}
