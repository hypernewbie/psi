package app

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/terminal"
)

// terminalLifecycle is the one owner of raw mode, the input reader, and the
// application signal stream from bootstrap through the interactive loop.
var (
	errStartupCancelled = errors.New("session selection cancelled")
	errTerminalShutdown = errors.New("startup interrupted")
)

type terminalLifecycle struct {
	tty     *terminal.Term
	console *terminal.Console
	signals chan os.Signal
}

type resizeRedrawWait struct {
	console *terminal.Console
	timer   *time.Timer
	timeout <-chan time.Time
}

func newResizeRedrawWait(console *terminal.Console) *resizeRedrawWait {
	timer := time.NewTimer(time.Hour)
	if !timer.Stop() {
		<-timer.C
	}
	return &resizeRedrawWait{console: console, timer: timer}
}

func (r *resizeRedrawWait) Request() {
	r.console.RequestResizeDraw()
	if !r.timer.Stop() {
		select {
		case <-r.timer.C:
		default:
		}
	}
	r.timer.Reset(150 * time.Millisecond)
	r.timeout = r.timer.C
}

func (r *resizeRedrawWait) Fallback() bool {
	r.timeout = nil
	return true
}

func (r *resizeRedrawWait) stopTimer() {
	if !r.timer.Stop() {
		select {
		case <-r.timer.C:
		default:
		}
	}
	r.timeout = nil
}

func (r *resizeRedrawWait) Close() { r.stopTimer() }

func (l *terminalLifecycle) Suspend() error {
	if l == nil || l.tty == nil || l.console == nil {
		return fmt.Errorf("terminal lifecycle unavailable")
	}
	l.console.Pause()
	l.tty.Restore()
	continued := make(chan os.Signal, 1)
	signal.Notify(continued, resumeSignal())
	defer signal.Stop(continued)
	if err := stopSelf(); err != nil {
		return err
	}
	<-continued
	if err := l.tty.Reacquire(); err != nil {
		return err
	}
	l.console.Resume()
	return nil
}

func handleBootstrapSignal(lifecycle *terminalLifecycle, sig os.Signal, redraw func()) (done bool, err error) {
	switch {
	case isResize(sig), isResume(sig):
		redraw()
	case isSuspend(sig):
		if err := lifecycle.Suspend(); err != nil {
			return true, err
		}
		redraw()
	case sig == os.Interrupt:
		return true, nil
	case isShutdown(sig):
		return true, fmt.Errorf("%w by %s", errTerminalShutdown, sig)
	}
	return false, nil
}

func (l *terminalLifecycle) drainSignals(handle func(os.Signal) (bool, error)) (bool, error) {
	for {
		select {
		case sig := <-l.signals:
			if done, err := handle(sig); done || err != nil {
				return done, err
			}
		default:
			return false, nil
		}
	}
}

// A shutdown can arrive while the final editor frame is being written.
// Check it before the caller saves a decision or opens a session.
func dismissPicker(console *terminal.Console, lifecycle *terminalLifecycle, priorErr error) (bool, error) {
	console.ClearPickerRows()
	console.Editor.Clear()
	console.Draw()
	if priorErr != nil {
		return true, priorErr
	}
	if err := console.Err(); err != nil {
		return true, err
	}
	cancelled, err := lifecycle.drainSignals(func(sig os.Signal) (bool, error) {
		return handleBootstrapSignal(lifecycle, sig, console.Draw)
	})
	if err != nil {
		return true, err
	}
	return cancelled, console.Err()
}

// runChoicePicker displays a fixed decision in the picker region. Cancellation
// returns no selection; callers must apply their explicit deny/default policy.
func runChoicePicker(console *terminal.Console, lifecycle *terminalLifecycle, picker *terminal.ChoicePicker) (index int, cancelled bool, err error) {
	return runChoicePickerLive(console, lifecycle, picker, nil, nil)
}

// runChoicePickerLive adds an optional refresh tick to the shared picker loop.
// A nil tick disables refresh, so fixed menus use the same input and signal
// handling as the startup choices.
func runChoicePickerLive(console *terminal.Console, lifecycle *terminalLifecycle, picker *terminal.ChoicePicker, tick <-chan time.Time, refresh func() bool) (index int, cancelled bool, err error) {
	if picker.Language == "" {
		picker.Language = console.GetPresentation().Language
	}
	var width, budget int
	var selectable bool
	draw := func() {
		snapshot := console.GetPresentation()
		width, budget = console.PickerSize()
		var rows []string
		rows, selectable = picker.RowsWithin(width, budget, snapshot.NoColor, snapshot.Theme)
		console.SetPickerChoiceRows(rows)
		console.Draw()
	}
	console.Editor.Clear()
	resizeWait := newResizeRedrawWait(console)
	defer resizeWait.Close()
	defer func() {
		if stop, exitErr := dismissPicker(console, lifecycle, err); stop || exitErr != nil {
			index, cancelled, err = -1, true, exitErr
		}
	}()
	draw()
	if err := console.Err(); err != nil {
		return -1, true, err
	}
	var lastInput terminal.Input
	defer lastInput.Release()
	handleSignal := func(sig os.Signal) (bool, error) {
		if isResize(sig) {
			resizeWait.Request()
			return false, nil
		}
		done, err := handleBootstrapSignal(lifecycle, sig, draw)
		if err != nil {
			return done, err
		}
		return done, console.Err()
	}
	handleInput := func(input terminal.Input, ok bool) (done bool, selected int, cancelled bool, err error) {
		if !ok {
			return true, -1, true, errors.New("terminal input closed during startup choice")
		}
		lastInput = input
		if input.Err != nil {
			return true, -1, true, input.Err
		}
		if len(input.Reply) > 0 {
			return false, 0, false, nil
		}
		if input.Resize {
			resizeWait.Request()
			return false, 0, false, nil
		}
		if input.Paste || input.PasteStart || input.PasteEnd {
			return false, 0, false, nil
		}
		switch string(input.Key) {
		case "\x1b", string([]byte{terminal.KeyCtrlC}), string([]byte{terminal.KeyCtrlD}):
			return true, -1, true, nil
		case "\x1b[A", "\x1bOA":
			picker.Move(-1)
			draw()
		case "\x1b[B", "\x1bOB":
			picker.Move(1)
			draw()
		case "\x1b[5~":
			picker.Move(-5)
			draw()
		case "\x1b[6~":
			picker.Move(5)
			draw()
		case "\r":
			// The blocking select can receive Enter while shutdown is also
			// ready. Cancel the picker before accepting the confirmation.
			if done, err := lifecycle.drainSignals(handleSignal); done || err != nil {
				return true, -1, true, err
			}
			// Enter can arrive before the resize redraw. Show the new frame
			// without acting on it: even an MCP retry can rerun a command.
			if !console.PickerFrameCurrent(width, budget) {
				draw()
				break
			}
			if !selectable {
				return false, 0, false, nil
			}
			return true, picker.Selected, false, nil
		}
		if err := console.Err(); err != nil {
			return true, -1, true, err
		}
		return false, 0, false, nil
	}
	for {
		// Release the previous owned input before waiting or refreshing.
		lastInput.Release()
		// Buffered typing must not starve terminal signals. It still wins
		// over a refresh so it stays with the displayed choice.
		if done, err := lifecycle.drainSignals(handleSignal); done || err != nil {
			return -1, true, err
		}
		select {
		case input, ok := <-console.Inputs:
			done, selected, cancelled, err := handleInput(input, ok)
			if done || err != nil {
				return selected, cancelled, err
			}
			continue
		default:
		}
		select {
		case <-resizeWait.timeout:
			if resizeWait.Fallback() {
				draw()
				if err := console.Err(); err != nil {
					return -1, true, err
				}
			}
		case input, ok := <-console.Inputs:
			done, selected, cancelled, err := handleInput(input, ok)
			if done || err != nil {
				return selected, cancelled, err
			}
		case <-tick:
			if refresh != nil && refresh() {
				draw()
				if err := console.Err(); err != nil {
					return -1, true, err
				}
			}
		case sig := <-lifecycle.signals:
			if done, err := handleSignal(sig); done || err != nil {
				return -1, true, err
			}
		}
	}
}

// runSessionPicker gives startup --resume the same searchable rows and key
// behavior as /resume. Search text remains editor state and never enters recall.
func runSessionPicker(console *terminal.Console, lifecycle *terminalLifecycle, selector *Selector) (selection *session.SessionInfo, cancelled bool, err error) {
	draw := func() {
		width, rows := console.PickerSize()
		snapshot := console.GetPresentation()
		console.SetPickerRows(selector.RenderPickerRows(width, rows, snapshot.NoColor, snapshot.Theme))
		console.Draw()
	}
	console.Editor.Clear()
	resizeWait := newResizeRedrawWait(console)
	defer resizeWait.Close()
	defer func() {
		if stop, exitErr := dismissPicker(console, lifecycle, err); stop || exitErr != nil {
			selection, cancelled, err = nil, true, exitErr
		}
	}()
	draw()
	var lastInput terminal.Input
	defer lastInput.Release()
	for {
		lastInput.Release()
		// Never process a queued confirmation after a failed redraw.
		if err := console.Err(); err != nil {
			return nil, true, err
		}
		select {
		case <-resizeWait.timeout:
			if resizeWait.Fallback() {
				draw()
			}
		case input, ok := <-console.Inputs:
			if !ok {
				return nil, true, errors.New("terminal input closed during session selection")
			}
			lastInput = input
			if input.Err != nil {
				return nil, true, input.Err
			}
			if len(input.Reply) > 0 {
				continue
			}
			if input.Resize {
				resizeWait.Request()
				continue
			}
			if !input.Paste && !input.PasteStart && !input.PasteEnd {
				switch string(input.Key) {
				case "\x1b", string([]byte{terminal.KeyCtrlC}):
					return nil, true, nil
				case "\x1b[A", "\x1bOA":
					selector.Move(-1)
					draw()
					continue
				case "\x1b[B", "\x1bOB":
					selector.Move(1)
					draw()
					continue
				case "\x1b[5~":
					selector.MovePage(-1)
					draw()
					continue
				case "\x1b[6~":
					selector.MovePage(1)
					draw()
					continue
				case "\r":
					if selected := selector.SelectedItem(); selected != nil && console.PickerFrameCurrent(selector.sessionWidth, selector.sessionBudget) {
						return selected, false, nil
					}
					draw()
					continue
				}
			}
			before := console.Editor.Text()
			if string(input.Key) == "\x04" {
				// Ctrl+D stays with the focused picker. It deletes forward in the
				// query and never ends the startup selection.
				console.Editor.Delete()
			} else {
				_, _, quit, _ := console.Handle(input, false)
				if quit {
					return nil, true, nil
				}
			}
			if query := console.Editor.Text(); query != before {
				selector.SetFilter(query)
				draw()
			}
		case sig := <-lifecycle.signals:
			if isResize(sig) {
				resizeWait.Request()
				continue
			}
			done, signalErr := handleBootstrapSignal(lifecycle, sig, draw)
			if signalErr != nil {
				return nil, true, signalErr
			}
			if err := console.Err(); err != nil {
				return nil, true, err
			}
			if done {
				return nil, true, nil
			}
		}
	}
}
