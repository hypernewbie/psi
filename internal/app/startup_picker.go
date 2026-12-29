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

func (l *terminalLifecycle) redrawPicker(rows func(width int) []string) {
	l.console.SetPickerChoiceRows(rows(l.console.StatusWidth()))
	l.console.Draw()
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

// runChoicePicker displays a fixed decision in the picker region. Cancellation
// returns no selection; callers must apply their explicit deny/default policy.
func runChoicePicker(console *terminal.Console, lifecycle *terminalLifecycle, picker *terminal.ChoicePicker) (index int, cancelled bool, err error) {
	return runChoicePickerWithViewport(console, lifecycle, picker, false)
}

func runChoicePickerWithViewport(console *terminal.Console, lifecycle *terminalLifecycle, picker *terminal.ChoicePicker, bounded bool) (index int, cancelled bool, err error) {
	return runChoicePickerLoop(console, lifecycle, picker, bounded, nil, nil)
}

// runChoicePickerLive adds an optional refresh tick to the shared picker loop.
// A nil tick disables refresh, so fixed menus use the same input and signal
// handling as the startup choices.
func runChoicePickerLive(console *terminal.Console, lifecycle *terminalLifecycle, picker *terminal.ChoicePicker, bounded bool, tick <-chan time.Time, refresh func() bool) (index int, cancelled bool, err error) {
	return runChoicePickerLoop(console, lifecycle, picker, bounded, tick, refresh)
}

func runChoicePickerLoop(console *terminal.Console, lifecycle *terminalLifecycle, picker *terminal.ChoicePicker, bounded bool, tick <-chan time.Time, refresh func() bool) (index int, cancelled bool, err error) {
	if picker.Language == "" {
		picker.Language = console.GetPresentation().Language
	}
	selectable := true
	draw := func() {
		snapshot := console.GetPresentation()
		lifecycle.redrawPicker(func(width int) []string {
			if !bounded {
				return picker.Rows(width, snapshot.NoColor, snapshot.Theme)
			}
			_, budget := console.PickerSize()
			var rows []string
			rows, selectable = picker.RowsWithin(width, budget, snapshot.NoColor, snapshot.Theme)
			return rows
		})
	}
	console.Editor.Clear()
	resizeWait := newResizeRedrawWait(console)
	defer resizeWait.Close()
	draw()
	if err := console.Err(); err != nil {
		return -1, true, err
	}
	defer func() {
		resizeWait.Fallback()
		console.ClearPickerRows()
		console.Editor.Clear()
		console.Draw()
	}()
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
	drainSignals := func() (bool, error) {
		for {
			select {
			case sig := <-lifecycle.signals:
				if done, err := handleSignal(sig); done || err != nil {
					return done, err
				}
			default:
				return false, nil
			}
		}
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
		case "\x1b", string([]byte{3}), string([]byte{4}):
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
			if done, err := drainSignals(); done || err != nil {
				return true, -1, true, err
			}
			if bounded {
				// A resize can arrive before its deferred redraw. Do not
				// accept a choice until it fits the current viewport.
				draw()
				if err := console.Err(); err != nil {
					return true, -1, true, err
				}
				if !selectable {
					return false, 0, false, nil
				}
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
		if done, err := drainSignals(); done || err != nil {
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
func runSessionPicker(console *terminal.Console, lifecycle *terminalLifecycle, selector *Selector) (*session.SessionInfo, bool, error) {
	draw := func() {
		width, rows := console.PickerSize()
		snapshot := console.GetPresentation()
		console.SetPickerRows(selector.RenderPickerRows(width, rows, snapshot.NoColor, snapshot.Theme))
		console.Draw()
	}
	console.Editor.Clear()
	resizeWait := newResizeRedrawWait(console)
	defer resizeWait.Close()
	draw()
	if err := console.Err(); err != nil {
		return nil, true, err
	}
	defer func() {
		resizeWait.Fallback()
		console.ClearPickerRows()
		console.Editor.Clear()
		console.Draw()
	}()
	var lastInput terminal.Input
	defer lastInput.Release()
	for {
		lastInput.Release()
		select {
		case <-resizeWait.timeout:
			if resizeWait.Fallback() {
				draw()
				if err := console.Err(); err != nil {
					return nil, true, err
				}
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
				case "\x1b", string([]byte{3}):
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
					if selected := selector.SelectedItem(); selected != nil {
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
			if err := console.Err(); err != nil {
				return nil, true, err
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
