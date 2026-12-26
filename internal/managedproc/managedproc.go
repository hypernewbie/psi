// Package managedproc launches subprocesses together with their platform
// ownership boundary: a Windows Job Object per launch or a Unix process group.
// Callers choose policy (commands, environment, streams, drain and timeout
// handling) and never create or attach the ownership object themselves.
package managedproc

import (
	"errors"
	"io"
	"os"
	"time"
)

// Launch classification sentinels. Native launch failures and job setup
// failures are distinct from lookup errors (exec.ErrDot, exec.ErrNotFound and
// empty command errors), which Start returns unchanged so callers can preserve
// Go executable-resolution behavior.
var (
	ErrLaunch   = errors.New("managed process launch failed")
	ErrJobSetup = errors.New("managed process job setup failed")
)

// Spec describes one managed subprocess launch.
//
// Env is nil to inherit the parent environment. A non-nil Env is explicit;
// on Windows cmd.Environ still adds SYSTEMROOT when the explicit set omits it,
// while an explicit empty SYSTEMROOT is preserved, matching exec.Cmd. Go's
// executable lookup still runs with the parent environment, matching
// exec.Command.
//
// Stdin, Stdout and Stderr use io.Reader and io.Writer so the common API does
// not expose a platform handle type. On Windows the native launcher requires
// child-side *os.File values: Stdout and Stderr must be non-nil valid files,
// Stdin may be nil (the null device) or a valid file. Other stream types and
// invalid or closed handles are rejected with ErrLaunch. Borrowed stream files
// stay owned by the caller and may be closed as soon as Start returns. On Unix
// Go's exec.Cmd stream copying handles arbitrary readers and writers.
//
// WaitDelay is the Unix exec.Cmd pipe-copy delay used by callers that rely on
// Go's WaitDelay behavior (configuration interpolation). Windows callers drive
// explicit managed pipe endpoints and their own bounded drain instead.
type Spec struct {
	Path       string
	Args       []string
	Dir        string
	Env        []string
	Stdin      io.Reader
	Stdout     io.Writer
	Stderr     io.Writer
	HideWindow bool
	WaitDelay  time.Duration

	// afterCreate is a test-only seam called after native process creation and
	// before Start checks cancellation and publishes the process.
	afterCreate func(process uintptr)
}

// Exit is the sole waiter's leader result. Err uses Go's process-state
// presentation: nil on a zero exit, a process-state error for a non-zero exit
// or Unix signal, or a wait failure error. Exited reports whether an exit
// status was observed. Code follows os.ProcessState.ExitCode; ShellCode maps
// Unix signal death to 128+signal. ProcessState is set by the Unix backend;
// the Windows backend reports Exited and Code directly. ProcessCloseErr
// reports releasing the launcher's wait handle without replacing the leader
// outcome.
type Exit struct {
	Err             error
	Code            int
	ShellCode       int
	Exited          bool
	ProcessState    *os.ProcessState
	ProcessCloseErr error
}
