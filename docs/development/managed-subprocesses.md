# Managed subprocesses

Use `internal/managedproc.Start` for every product subprocess launch. Do not
call `exec.Command`, `exec.CommandContext`, `os.StartProcess`,
`syscall.StartProcess`, `windows.CreateProcess`, `AssignProcessToJobObject`, or
a `taskkill` fallback from product code.

`managedproc` creates the platform ownership boundary automatically:

- On Windows, each launch gets a private, non-inheritable Job Object with
  kill-on-close, assigned at process creation through the creation-time job
  list. Only the three child stdio handles are inherited. Closing the job stops
  its remaining members.
- On Unix, each launch gets its own process group. Callers keep the platform's
  existing signal, termination, and drain behavior.

Callers keep policy: executable and shell routing, environment, arguments,
capture, limits, timeouts, drain and idle rules, error classes, and user-facing
diagnostics. Callers must not create or attach ownership themselves or provide
a leader-only fallback. `Start` returns a `Process` with `Pid`, `Signal`,
`Terminate`, `Retire`, and `Wait`. `Wait` is the single leader waiter and does
not close the job. Retire ownership where the caller's output policy settles
and on every failure, cancellation, or timeout path.

## Exemptions

Only these launches bypass the helper:

- OAuth browser handoff (`internal/app/oauth_login.go`): the browser
  intentionally outlives psi.
- `cmd/dev` and `cmd/psionic`: separate executables outside the product
  runtime.
- Test fixtures and helpers under `internal/testutil` and `*_test.go`: they
  create synthetic process trees and must control and observe their own
  boundaries. A test that exercises a product launch path must call that product
  path, not a fixture replacement.

If a new launch cannot use the helper, document why here before adding an
exemption. Do not add a second general process-launching abstraction.

## Extending the helper

- Change `Spec` and `Exit` in `internal/managedproc/managedproc.go` when a
  caller needs a new launch input or wait result. Keep platform handles out of
  the shared API.
- Put platform behavior in build-tagged files (`start_windows.go`,
  `start_unix.go`, `pipe_windows.go`). Preserve native executable lookup
  (`PATH`, `PATHEXT`, `ErrDot`, batch behavior), explicit environment and cwd
  (on Windows Go still adds `SYSTEMROOT` when an explicit environment omits
  it, while an explicit empty value is preserved), quoting, owned UTF-16
  wiping, hidden-window choice, and job setup classification.
- On Windows, stream inputs are borrowed child-side `*os.File` values; callers
  close them after `Start` returns. `Stdout` and `Stderr` are required; a nil
  `Stdin` means the null device. The helper duplicates only those handles into
  the child and releases partial setup on every error path. Use a bounded
  managed pipe endpoint when a caller needs interruptible I/O instead of
  closing a synchronous pipe while another goroutine uses it.
- On Unix, keep `Setpgid` and `exec.Cmd` stream copying; forward `WaitDelay`
  only where a caller relies on it. Do not sweep the process group on normal
  completion unless the caller's policy says so.
- On Windows, classify native launch and setup failures with `ErrLaunch` and
  `ErrJobSetup`; on Unix return native launch errors unchanged. Leave lookup
  errors unchanged on every platform for callers to map. Callers own their
  error classes and safe diagnostics. Never disclose command text, arguments,
  environment values, or secrets in launch errors.
- Retire ownership on normal completion, cancellation, timeout, and every
  partial-setup failure. Keep wait and retirement separate for callers that
  need distinct output settlement. If explicit Windows job termination fails,
  `Terminate` closes the job before returning the error so a caller can still
  wait for the leader.
- Shell lookup and process creation can block, for example on an unavailable
  filesystem. Do not detach those calls. Once they return, distinguish an
  expired or cancelled request from a launch failure.

## Verification and review

- Exercise native Windows behavior on a Windows host; cross-compilation is not
  runtime verification. Add deterministic tests with explicit events, handles,
  or fake timers. Do not use sleep-based synchronization or pass/fail timing
  budgets.
- For managed launches, verify job membership and kill-on-close, owner-exit
  cleanup, cancellation and timeout, output settlement, and launch rejection
  without an unmanaged fallback. Keep host-dependent checks behind the
  appropriate build or test tag.
- Before review, search
  `rg -n 'exec\.Command|StartProcess|CreateProcess|AssignProcessToJobObject|taskkill' -g '*.go'`
  and trace every match to `internal/managedproc`, an exemption, or test code.
