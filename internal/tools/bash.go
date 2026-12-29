package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/hypernewbie/psi/internal/shellutil"
)

// BashTool executes shell commands with bounded memory and process-group cancellation.
type BashTool struct {
	Cwd         string
	ShellPath   string
	ShellPrefix string

	// now is the idle-drain clock. Nil means the wall clock; tests inject a
	// fake clock so the post-exit grace never races host scheduling.
	now func() time.Time
}

// BashRunResult is the raw outcome of one shell execution. It is shared by the
// model tool and the interactive editor; neither path infers outcomes from
// formatted text.
type BashRunResult struct {
	Output         string
	ExitCode       *int
	Cancelled      bool
	TimedOut       bool
	Truncated      bool
	FullOutputPath string
	InfraErr       error
	ExitText       string
	ShellExitCode  int
	TotalBytes     int64
	Timeout        time.Duration
	StartedAt      time.Time
	ExitedAt       time.Time
	Deadline       time.Time

	// The model rendering is prepared while the capture still owns its spool.
	modelResult *Result
}

// shellLeaderExit is the platform wait outcome translated into the shell's
// raw result fields. Text preserves Go's process-state text.
type shellLeaderExit struct {
	InfraErr      error
	At            time.Time
	Text          string
	ExitCode      *int
	ShellExitCode int
}

func (t *BashTool) customShell() string {
	if t.ShellPath != "" {
		return t.ShellPath
	}
	return strings.TrimSpace(os.Getenv("PSI_SHELL"))
}

func (t *BashTool) resolveShell() (shellutil.Config, error) {
	return shellutil.GetShellConfigForDir(t.customShell(), t.Cwd)
}

// idleDrainGrace is the Pi-compatible post-exit grace: every stdout/stderr
// chunk resets it (child-process.ts waitForChildProcess). A quiet inherited
// pipe releases at the deadline with the leader exit status preserved.
const idleDrainGrace = 100 * time.Millisecond

// shellTimeoutContext builds the command timeout context. Tests replace it to
// trigger a deadline with an explicit event instead of a wall-clock wait.
var shellTimeoutContext = context.WithTimeout

// shellOutput is the parent-side capture pipe endpoint for one shell launch.
// Its pump copies child output into the capture; Stop interrupts the pump and
// Wait joins it. Platform adapters normalize an intentional stop.
type shellOutput interface {
	StartPump(dst io.Writer) error
	CanStopForIdle() (bool, error)
	Stop()
	Done() <-chan struct{}
	Wait() error
}

// Run executes one verbatim command with the shared shell selection and
// returns raw accepted output. The output reader invokes onOutput serially
// after each accepted capture write and joins before Run returns. The
// callback borrows the accepted bytes only for the duration of the call.
func (t *BashTool) Run(ctx context.Context, command string, timeout time.Duration, onOutput func([]byte)) BashRunResult {
	return runShell(ctx, t.Cwd, "bash", "psi-bash-*", t.resolveShell, nil, t.commandWithPrefix(command), timeout, onOutput, t.now)
}

func (t *BashTool) commandWithPrefix(command string) string {
	if t.ShellPrefix != "" {
		return t.ShellPrefix + "\n" + command
	}
	return command
}

func (t *BashTool) ExecuteCtx(ctx context.Context, inv Invocation) Result {
	cmdStr, timeout, errRes := parseShellInvocation("bash", inv)
	if errRes != nil {
		return *errRes
	}
	return executeShellCommand(ctx, t.Cwd, "bash", "psi-bash-*", t.resolveShell, nil, t.commandWithPrefix(cmdStr), timeout, t.now, inv.Language)
}

func parseShellInvocation(toolName string, inv Invocation) (string, time.Duration, *Result) {
	cmdStr, _ := argString(inv.Arguments, "command")
	if cmdStr == "" {
		res := errResult(resultText(inv.Language, "shell.command-required", toolName))
		return "", 0, &res
	}
	var timeout time.Duration
	if _, present := inv.Arguments["timeout"]; present {
		f, ok := argFloat(inv.Arguments, "timeout")
		if !ok || f <= 0 || !isFinite(f) || f > 2147483.647 {
			res := errResult(resultText(inv.Language, "shell.timeout-range", toolName))
			return "", 0, &res
		}
		timeout = time.Duration(f * float64(time.Second))
	}
	return cmdStr, timeout, nil
}

// executeShellCommand runs one model-tool command and formats it. Both model
// shell tools use this path; direct shell callers keep the raw outcome.
func executeShellCommand(
	ctx context.Context,
	cwd string,
	shellName string,
	tempFilePrefix string,
	resolveShell func() (shellutil.Config, error),
	wrapCommand func(shellutil.Config, string) string,
	cmdStr string,
	timeout time.Duration,
	now func() time.Time,
	language string,
) Result {
	run := runShellCommand(ctx, cwd, shellName, tempFilePrefix, resolveShell, wrapCommand, cmdStr, timeout, true, language, nil, now)
	if run.modelResult != nil {
		return *run.modelResult
	}
	rendered, _ := formatModelShellResult(run, "", "", language)
	return rendered
}

func runShell(
	ctx context.Context,
	cwd string,
	shellName string,
	tempFilePrefix string,
	resolveShell func() (shellutil.Config, error),
	wrapCommand func(shellutil.Config, string) string,
	cmdStr string,
	timeout time.Duration,
	onOutput func([]byte),
	now func() time.Time,
) BashRunResult {
	return runShellCommand(ctx, cwd, shellName, tempFilePrefix, resolveShell, wrapCommand, cmdStr, timeout, false, "", onOutput, now)
}

// runShellCommand owns one serial shell lifetime. It resolves the shell after
// the early cancellation check and keeps accepted partial output on failures.
func runShellCommand(
	ctx context.Context,
	cwd string,
	shellName string,
	tempFilePrefix string,
	resolveShell func() (shellutil.Config, error),
	wrapCommand func(shellutil.Config, string) string,
	cmdStr string,
	timeout time.Duration,
	modelMode bool,
	language string,
	onOutput func([]byte),
	now func() time.Time,
) BashRunResult {
	result := BashRunResult{Timeout: timeout}
	lowerName := strings.ToLower(shellName)
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	if timeout > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = shellTimeoutContext(runCtx, timeout)
		defer cancel()
	}
	result.Deadline, _ = runCtx.Deadline()
	startInterrupted := func() bool {
		err := runCtx.Err()
		if err == nil {
			return false
		}
		result.Cancelled = ctx.Err() != nil || errors.Is(err, context.Canceled)
		result.TimedOut = !result.Cancelled
		return true
	}
	if startInterrupted() {
		return result
	}
	shellCfg, err := resolveShell()
	if startInterrupted() {
		return result
	}
	if err != nil {
		result.InfraErr = fmt.Errorf("%s: %w", lowerName, err)
		return result
	}
	if cwd != "" {
		_, err := os.Stat(cwd)
		if startInterrupted() {
			return result
		}
		if err != nil {
			result.InfraErr = fmt.Errorf("Working directory does not exist: %s\nCannot execute %s commands.", cwd, shellName)
			return result
		}
	}
	f, err := os.CreateTemp("", tempFilePrefix) // 0600 from creation, not after the command
	if err != nil {
		if !startInterrupted() {
			result.InfraErr = fmt.Errorf("%s: cannot capture output: %w", lowerName, err)
		}
		return result
	}
	keepFile := false
	defer func() {
		f.Close()
		if !keepFile {
			os.Remove(f.Name())
		}
	}()
	resolvedCmd := cmdStr
	if wrapCommand != nil {
		resolvedCmd = wrapCommand(shellCfg, cmdStr)
	}
	// Own the stdio pipe endpoint so leader exit, pipe completion, and idle
	// drain stay distinct (F07). Go's WaitDelay uses one fixed deadline from
	// exit; Pi re-arms a 100ms idle timer on every chunk instead.
	output, childOutput, err := openShellOutput()
	if err != nil {
		if !startInterrupted() {
			result.InfraErr = fmt.Errorf("%s: cannot capture output: %w", lowerName, err)
		}
		return result
	}
	capture := &tailCapture{file: f, output: output, cancel: stop, onWrite: onOutput, now: now}
	capture.touch()
	result.StartedAt = time.Now()
	proc, err := startShellProcess(runCtx, shellCfg, resolvedCmd, cwd, shellCommandEnvironment(shellName, os.Environ()), childOutput)
	// Parent copy only; the launcher holds the child end through its duplicate.
	_ = childOutput.Close()
	if err != nil {
		output.Stop()
		cleanupErr := output.Wait()
		if !startInterrupted() {
			result.InfraErr = fmt.Errorf("%s: %w", lowerName, err)
			if cleanupErr != nil {
				result.InfraErr = errors.Join(result.InfraErr, fmt.Errorf("%s: output capture failed: %w", lowerName, cleanupErr))
			}
		}
		return result
	}
	defer proc.retire()
	if err := output.StartPump(capture); err != nil {
		killErr := proc.kill()
		exited := proc.wait()
		output.Stop()
		pumpErr := output.Wait()
		retireErr := proc.retire()
		result.ExitedAt = exited.At
		result.Output = capture.tailString()
		result.TotalBytes = capture.total
		result.Truncated = int64(len(result.Output)) < capture.total || strings.Count(result.Output, "\n") >= DefaultMaxLines
		result.ExitText = exited.Text
		result.ExitCode = exited.ExitCode
		result.ShellExitCode = exited.ShellExitCode
		result.InfraErr = fmt.Errorf("%s: output capture failed: %w", lowerName, err)
		if pumpErr != nil {
			result.InfraErr = errors.Join(result.InfraErr, fmt.Errorf("%s: output capture failed: %w", lowerName, pumpErr))
		}
		if killErr != nil {
			result.InfraErr = errors.Join(result.InfraErr, fmt.Errorf("%s: process termination failed: %w", lowerName, killErr))
		}
		if retireErr != nil {
			result.InfraErr = errors.Join(result.InfraErr, fmt.Errorf("%s: process cleanup failed: %w", lowerName, retireErr))
		}
		result.ExitCode = nil
		return result
	}
	copyDone := output.Done()
	// Leader exit never implies pipe completion: descendants may still hold
	// the inherited write ends. Wait for the leader, then drain.
	waitDone := make(chan shellLeaderExit, 1)
	go func() {
		waitDone <- proc.wait()
	}()
	var exited shellLeaderExit
	var timedOut bool
	var killErr error
	killGroup := func() {
		output.Stop()
		if err := proc.kill(); err != nil && killErr == nil {
			killErr = err
		}
	}
	var drainErr error
	drain := func() {
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-copyDone:
				return
			case <-runCtx.Done():
				killGroup()
				return
			default:
			}
			if idle, err := capture.idle(); idle || err != nil {
				// Only a quiet pipe preserves the leader status. A failed
				// check cannot establish progress and must not loop forever.
				drainErr = err
				killGroup()
				return
			}
			select {
			case <-copyDone:
				return
			case <-runCtx.Done():
				killGroup()
				return
			case <-tick.C:
			}
		}
	}
	select {
	case exited = <-waitDone:
		if exited.ExitCode == nil {
			// A failed wait does not prove the leader stopped. It could
			// keep writing forever, so do not wait for an idle pipe.
			killGroup()
			break
		}
		// Idle grace starts at exit, not at the last pre-exit chunk.
		capture.touch()
		drain()
	case <-runCtx.Done():
		killGroup()
		exited = <-waitDone
		drain()
	}
	timedOut = runCtx.Err() == context.DeadlineExceeded
	if runCtx.Err() != nil {
		killGroup()
	}
	// A descendant can escape the process group but retain the pipe. Stop
	// and join the output pump before retiring the job so cancellation/idle
	// never waits for an unrelated inherited writer to exit.
	output.Stop()
	pumpErr := errors.Join(drainErr, output.Wait())
	var prefix string
	if modelMode && pumpErr == nil && capture.err == nil && capture.total > int64(len(capture.tail)) {
		prefix = readShellPreviewPrefix(f)
	}
	closeErr := f.Close()
	retireErr := proc.retire()
	result.ExitedAt = exited.At
	result.Output = capture.tailString()
	result.TotalBytes = capture.total
	result.Truncated = int64(len(result.Output)) < capture.total || strings.Count(result.Output, "\n") >= DefaultMaxLines
	result.ExitText = exited.Text
	result.ExitCode = exited.ExitCode
	result.ShellExitCode = exited.ShellExitCode
	if timedOut {
		result.TimedOut = true
	}
	if capturedErr := capture.err; capturedErr != nil {
		result.InfraErr = fmt.Errorf("%s: output capture failed: %w", lowerName, capturedErr)
	} else if pumpErr != nil {
		result.InfraErr = fmt.Errorf("%s: output capture failed: %w", lowerName, pumpErr)
	} else if closeErr != nil {
		result.InfraErr = fmt.Errorf("%s: output capture failed: %w", lowerName, closeErr)
	} else if exited.InfraErr != nil {
		result.InfraErr = fmt.Errorf("%s: %w", lowerName, exited.InfraErr)
	} else if killErr != nil {
		result.InfraErr = fmt.Errorf("%s: process termination failed: %w", lowerName, killErr)
	} else if retireErr != nil {
		result.InfraErr = fmt.Errorf("%s: process cleanup failed: %w", lowerName, retireErr)
	}
	if ctx.Err() != nil {
		result.Cancelled = true
		result.ExitCode = nil
	}
	if result.InfraErr != nil {
		result.ExitCode = nil
	}
	if modelMode {
		// Render before relinquishing ownership of the capture file. Only the
		// format that actually advertises the spill may keep it.
		if capture.total == int64(len(capture.tail)) {
			result.Output = string(capture.tail)
		}
		rendered, spill := formatModelShellResult(result, prefix, f.Name(), language)
		keepFile = spill
		result.modelResult = &rendered
		return result
	}
	if result.Truncated && result.InfraErr == nil {
		keepFile = true
		result.FullOutputPath = f.Name()
	}
	return result
}

// ShellSpillNotice is the model-visible notice for a retained shell capture.
func ShellSpillNotice(path, language string) string {
	return resultText(language, "shell.truncated", path)
}

// Read only the portion that could appear in the preview, through the owned
// capture descriptor after the pump has joined. Failure leaves a tail preview.
func readShellPreviewPrefix(f *os.File) string {
	buf := make([]byte, ModelResultMaxBytes/2)
	if _, err := f.ReadAt(buf, 0); err != nil {
		return ""
	}
	// Don't treat a valid multibyte character bisected by this read as bad
	// output. At most UTFMax bytes need to be checked at the boundary.
	for i := len(buf) - 1; i >= len(buf)-utf8.UTFMax; i-- {
		if utf8.RuneStart(buf[i]) {
			if !utf8.FullRune(buf[i:]) {
				buf = buf[:i]
			}
			break
		}
	}
	return string(buf)
}

func formatModelShellResult(run BashRunResult, prefix, path, language string) (result Result, keepSpill bool) {
	if run.InfraErr != nil {
		// For example, failure to open a path includes that path in the error.
		// Keep the diagnostic unless it cannot fit in a model result.
		res := formatShellResult(run, language)
		text := shellPreviewUTF8(res.Content[0].Text)
		if len(text) > ModelResultMaxBytes {
			return errResult(resultText(language, "shell.error-budget")), false
		}
		res.Content[0].Text = text
		return res, false
	}
	partial := run.TotalBytes > int64(len(run.Output))
	output := shellPreviewUTF8(run.Output)
	status := shellStatusFor(run, language)
	if !partial && len(output)+status.overhead() <= ModelResultMaxBytes {
		lineLimited := lastShellLines(output, DefaultMaxLines)
		if len(lineLimited) == len(output) {
			return status.render(output, ""), false
		}
		notice := ShellSpillNotice(path, language)
		if utf8.ValidString(notice) && len(lineLimited)+len(notice)+status.overhead() <= ModelResultMaxBytes {
			return status.render(lineLimited+notice, path), true
		}
	}
	notice := ShellSpillNotice(path, language)
	shellPreviewGap := resultText(language, "shell.gap")
	available := ModelResultMaxBytes - len(notice) - status.overhead()
	if !partial || prefix != "" {
		available -= len(shellPreviewGap)
	}
	if available <= 0 || !utf8.ValidString(notice) {
		return errResult(resultText(language, "shell.preview-budget")), false
	}
	if partial && prefix == "" {
		tail := lastShellLines(shellPreviewSuffix(output, available), DefaultMaxLines/2)
		return status.render(tail+notice, path), true
	}
	if partial {
		prefix = shellPreviewUTF8(prefix)
	} else {
		prefix = output
	}
	// The available budget is smaller than a complete output, so its two
	// ends cannot overlap. A clipped capture may contain overlapping source
	// buffers, but only disjoint byte ranges fit in the total preview budget.
	front := min(available/2, len(prefix))
	for front < len(prefix) && !utf8.RuneStart(prefix[front]) {
		front--
	}
	head := firstShellLines(prefix[:front], DefaultMaxLines/2)
	tail := lastShellLines(shellPreviewSuffix(output, available-available/2), DefaultMaxLines/2)
	return status.render(head+shellPreviewGap+tail+notice, path), true
}

func shellPreviewUTF8(output string) string {
	// JSON replaces each invalid UTF-8 byte with U+FFFD. Budget the result
	// after that replacement, without changing the capture on disk.
	if !utf8.ValidString(output) {
		return strings.Map(func(r rune) rune { return r }, output)
	}
	return output
}

func shellPreviewSuffix(output string, maxBytes int) string {
	start := max(0, len(output)-maxBytes)
	for start < len(output) && !utf8.RuneStart(output[start]) {
		start++
	}
	return output[start:]
}

func firstShellLines(output string, maxLines int) string {
	for i := range len(output) {
		if output[i] == '\n' {
			maxLines--
			if maxLines == 0 {
				return output[:i]
			}
		}
	}
	return output
}

func lastShellLines(output string, maxLines int) string {
	for i := len(output) - 1; i >= 0; i-- {
		if output[i] == '\n' {
			maxLines--
			if maxLines == 0 {
				return output[i+1:]
			}
		}
	}
	return output
}

// formatShellResult renders a typed run without changing the direct shell's
// accepted output or its existing spill policy.
func formatShellResult(run BashRunResult, language string) Result {
	if run.InfraErr != nil {
		return Result{Content: []Block{{Type: "text", Text: run.InfraErr.Error()}}, IsError: true, Details: map[string]any{}}
	}
	output := lastShellLines(run.Output, DefaultMaxLines)
	if run.FullOutputPath != "" {
		output += ShellSpillNotice(run.FullOutputPath, language)
	}
	return shellStatusFor(run, language).render(output, run.FullOutputPath)
}

type shellStatus struct {
	before, after, separator string
	language                 string
	failed                   bool
	exitCode                 *int
}

func shellStatusFor(run BashRunResult, language string) shellStatus {
	if run.Cancelled {
		return shellStatus{before: resultText(language, "shell.cancelled"), failed: true}
	}
	if run.TimedOut {
		return shellStatus{after: bashTimeoutStatus(language, run.Timeout, run.StartedAt, run.Deadline, run.ExitedAt, run.ShellExitCode), separator: "\n\n", failed: true}
	}
	if run.ExitCode != nil && *run.ExitCode != 0 {
		exitText := run.ExitText
		if exitText == "" {
			exitText = fmt.Sprintf("exit status %d", *run.ExitCode)
		}
		return shellStatus{after: resultText(language, "shell.failed", *run.ExitCode, exitText), failed: true, exitCode: run.ExitCode}
	}
	return shellStatus{language: language}
}

func (s shellStatus) overhead() int {
	return len(s.before) + len(s.separator) + len(s.after)
}

func (s shellStatus) render(output, path string) Result {
	details := map[string]any{}
	if path != "" {
		details["fullOutputPath"] = path
	}
	if s.exitCode != nil {
		details["exitCode"] = *s.exitCode
	}
	if output != "" {
		output += s.separator
	}
	text := s.before + output + s.after
	if text == "" {
		text = resultText(s.language, "shell.empty")
	}
	return Result{Content: []Block{{Type: "text", Text: text}}, IsError: s.failed, Details: details}
}

func (c *tailCapture) tailString() string {
	output := string(c.tail)
	for len(output) > 0 && !utf8.RuneStart(output[0]) {
		output = output[1:]
	}
	return output
}

// bashTimeoutStatus follows Pi's ShellTimeoutError reporting when the shell
// exited before its deadline but descendants kept the output pipe open.
func bashTimeoutStatus(language string, timeout time.Duration, started, deadline, exited time.Time, code int) string {
	status := resultText(language, "shell.timeout", timeout.Seconds())
	if !exited.IsZero() && exited.Before(deadline) {
		seconds := float64((exited.Sub(started)+50*time.Millisecond)/(100*time.Millisecond)) / 10
		status += resultText(language, "shell.pipe-timeout", code, seconds)
	}
	return status
}

// Keep only the last 50 KiB in memory. Spool at most 256 MiB to disk, then
// cancel the process group instead of exhausting storage.
type tailCapture struct {
	output  shellOutput
	mu      sync.Mutex
	file    *os.File
	write   func([]byte) (int, error) // test seam; nil delegates to file
	tail    []byte
	total   int64
	err     error
	cancel  context.CancelFunc
	onWrite func([]byte)
	// Sample progress and observer ownership together. The drain must not
	// mix an old timestamp with the state of a different accepted chunk.
	progressMu sync.Mutex
	last       time.Time
	observing  bool
	now        func() time.Time
}

// nowTime reports the drain clock instant. A nil clock means the wall clock.
func (c *tailCapture) nowTime() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *tailCapture) touch() {
	c.progressMu.Lock()
	c.last = c.nowTime()
	c.progressMu.Unlock()
}

func (c *tailCapture) idle() (bool, error) {
	c.progressMu.Lock()
	defer c.progressMu.Unlock()
	if c.observing || c.nowTime().Sub(c.last) <= idleDrainGrace {
		return false, nil
	}
	if c.output == nil {
		return true, nil
	}
	// A delayed pump can leave data queued long after the last write.
	// Check its state while the capture timestamp is still current.
	return c.output.CanStopForIdle()
}

func (c *tailCapture) observe(p []byte) {
	c.progressMu.Lock()
	c.observing = true
	c.progressMu.Unlock()
	c.onWrite(p)
	c.progressMu.Lock()
	// Observer backpressure does not consume the post-exit grace.
	c.last = c.nowTime()
	c.observing = false
	c.progressMu.Unlock()
}

func (c *tailCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.touch()
	if c.total+int64(len(p)) > 256*1024*1024 {
		c.err = fmt.Errorf("command output exceeds 256 MiB")
		c.cancel()
		return 0, c.err
	}
	write := c.file.Write
	if c.write != nil {
		write = c.write
	}
	n, err := write(p)
	if n > 0 {
		c.total += int64(n)
		if n >= DefaultMaxBytes {
			c.tail = append(c.tail[:0], p[n-DefaultMaxBytes:n]...)
		} else {
			if excess := len(c.tail) + n - DefaultMaxBytes; excess > 0 {
				copy(c.tail, c.tail[excess:])
				c.tail = c.tail[:len(c.tail)-excess]
			}
			c.tail = append(c.tail, p[:n]...)
		}
		if c.onWrite != nil {
			c.observe(p[:n])
		}
	}
	if err != nil {
		c.err = err
		c.cancel()
	}
	return n, err
}

func isFinite(f float64) bool { return f < 1e308 && f > -1e308 && f == f }
