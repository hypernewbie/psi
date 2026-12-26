//go:build windows

package managedproc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/hypernewbie/psi/internal/secretmem"
)

// procThreadAttributeJobList is PROC_THREAD_ATTRIBUTE_JOB_LIST from WinBase.h:
// ProcThreadAttributeValue(13, FALSE, TRUE, FALSE) = 0x0002000D. It names
// input attribute 13 (PROC_THREAD_ATTRIBUTE_INPUT) with no thread or additive
// flag. The pinned golang.org/x/sys/windows package does not define it.
const procThreadAttributeJobList = 0x0002000D

// Start launches one subprocess inside a fresh kill-on-close job at creation
// time. It borrows spec's stream files only until it returns.
func Start(ctx context.Context, spec Spec) (*Process, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd := exec.Command(spec.Path, spec.Args...)
	cmd.Dir = spec.Dir
	cmd.Env = spec.Env
	if cmd.Err != nil {
		return nil, cmd.Err
	}
	if cmd.Path == "" {
		return nil, errors.New("exec: no command")
	}
	resolved, err := lookExtensions(cmd.Path, cmd.Dir)
	if err != nil {
		return nil, err
	}
	application := resolved
	if cmd.Dir != "" {
		application, err = joinExeDirAndFName(cmd.Dir, resolved)
		if err != nil {
			return nil, err
		}
	}
	if application == "" {
		return nil, launchErrf("empty executable path")
	}

	commandLine, err := commandLine(cmd.Args)
	if err != nil {
		return nil, err
	}
	defer wipeOwnedUTF16(commandLine)
	envBlock, err := envBlock(cmd)
	if err != nil {
		return nil, err
	}
	defer wipeOwnedUTF16(envBlock)
	appUTF16, err := utf16String(application)
	if err != nil {
		return nil, err
	}
	defer wipeOwnedUTF16(appUTF16)
	var cwdUTF16 []uint16
	if cmd.Dir != "" {
		cwdUTF16, err = utf16String(cmd.Dir)
		if err != nil {
			return nil, err
		}
		defer wipeOwnedUTF16(cwdUTF16)
	}

	var duplicates [3]windows.Handle
	duplicateCount := 0
	closeDuplicates := func() {
		for i := 0; i < duplicateCount; i++ {
			if duplicates[i] != 0 {
				_ = windows.CloseHandle(duplicates[i])
				duplicates[i] = 0
			}
		}
		duplicateCount = 0
	}
	defer closeDuplicates()

	// stdin may be nil (the null device) or a borrowed child-side file.
	var (
		stdinFile  *os.File
		stdoutFile *os.File
		stderrFile *os.File
	)
	if spec.Stdin == nil {
		nullFile, err := openNullInput()
		if err != nil {
			return nil, launchErrf("open null stdin: %v", err)
		}
		defer windows.CloseHandle(nullFile)
		duplicate, err := duplicateInheritable(nullFile)
		if err != nil {
			return nil, launchErrf("duplicate null stdin: %v", err)
		}
		duplicates[0] = duplicate
		duplicateCount = 1
	} else {
		stdinFile, err = borrowedStreamFile(spec.Stdin, "stdin")
		if err != nil {
			return nil, err
		}
		duplicate, err := duplicateBorrowedStream(stdinFile, "stdin")
		if err != nil {
			return nil, err
		}
		duplicates[0] = duplicate
		duplicateCount = 1
	}
	stdoutFile, err = borrowedStreamFile(spec.Stdout, "stdout")
	if err != nil {
		return nil, err
	}
	duplicate, err := duplicateBorrowedStream(stdoutFile, "stdout")
	if err != nil {
		return nil, err
	}
	duplicates[1] = duplicate
	duplicateCount = 2
	stderrFile, err = borrowedStreamFile(spec.Stderr, "stderr")
	if err != nil {
		return nil, err
	}
	duplicate, err = duplicateBorrowedStream(stderrFile, "stderr")
	if err != nil {
		return nil, err
	}
	duplicates[2] = duplicate
	duplicateCount = 3
	// Borrowed files stay alive through duplication and launch.
	if stdinFile != nil {
		runtime.KeepAlive(stdinFile)
	}
	runtime.KeepAlive(stdoutFile)
	runtime.KeepAlive(stderrFile)

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, jobSetupErrf("create job: %v", err)
	}
	// Close the untransferred job on every failure path.
	defer func() {
		if job != 0 {
			_ = windows.CloseHandle(job)
		}
	}()
	if err := configureJob(job); err != nil {
		return nil, err
	}

	// TODO: When psi's minimum Go version provides syscall.SysProcAttr.Jobs,
	// keep exec.Cmd for launch and wait and use x/sys/windows only for job
	// creation, limits, and cleanup.
	attributes, err := windows.NewProcThreadAttributeList(2)
	if err != nil {
		return nil, jobSetupErrf("allocate attribute list: %v", err)
	}
	var pinner runtime.Pinner
	defer func() {
		attributes.Delete()
		pinner.Unpin()
	}()
	handleList := [3]windows.Handle{duplicates[0], duplicates[1], duplicates[2]}
	jobList := [1]windows.Handle{job}
	pinner.Pin(&handleList)
	pinner.Pin(&jobList)
	if err := attributes.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handleList[0]), uintptr(unsafe.Sizeof(handleList))); err != nil {
		return nil, launchErrf("set handle list: %v", err)
	}
	if err := attributes.Update(procThreadAttributeJobList, unsafe.Pointer(&jobList[0]), uintptr(unsafe.Sizeof(jobList))); err != nil {
		return nil, jobSetupErrf("set job list: %v", err)
	}

	var startup windows.StartupInfoEx
	startup.StartupInfo.Cb = uint32(unsafe.Sizeof(startup))
	startup.StartupInfo.Flags = windows.STARTF_USESTDHANDLES
	if spec.HideWindow {
		startup.StartupInfo.Flags |= windows.STARTF_USESHOWWINDOW
		startup.StartupInfo.ShowWindow = windows.SW_HIDE
	}
	startup.StartupInfo.StdInput = handleList[0]
	startup.StartupInfo.StdOutput = handleList[1]
	startup.StartupInfo.StdErr = handleList[2]
	startup.ProcThreadAttributeList = attributes.List()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var cwdPtr *uint16
	if len(cwdUTF16) > 0 {
		cwdPtr = &cwdUTF16[0]
	}
	var info windows.ProcessInformation
	err = windows.CreateProcess(
		&appUTF16[0],
		&commandLine[0],
		nil,
		nil,
		true,
		windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_UNICODE_ENVIRONMENT,
		&envBlock[0],
		cwdPtr,
		&startup.StartupInfo,
		&info,
	)
	if err != nil {
		return nil, launchErrf("create process: %v", err)
	}
	_ = windows.CloseHandle(info.Thread)
	if spec.afterCreate != nil {
		spec.afterCreate(uintptr(info.Process))
	}
	if err := ctx.Err(); err != nil {
		// A successful creation after cancellation: stop the tree by closing
		// the job, then release the process handle without publishing. The
		// kernel releases the process once its handles close.
		if job != 0 {
			_ = windows.CloseHandle(job)
			job = 0
		}
		_ = windows.CloseHandle(info.Process)
		return nil, err
	}
	proc := &Process{pid: int(info.ProcessId), process: info.Process, job: job}
	job = 0
	return proc, nil
}

// configureJob sets only kill-on-close so closing the psi-owned job stops its
// members. The pinned limit structure stays at a stable address across the
// uintptr SetInformationJobObject call.
func configureJob(job windows.Handle) error {
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	var pinner runtime.Pinner
	pinner.Pin(&limits)
	defer pinner.Unpin()
	_, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)),
		uint32(unsafe.Sizeof(limits)),
	)
	runtime.KeepAlive(&limits)
	if err != nil {
		return jobSetupErrf("set limits: %v", err)
	}
	return nil
}

func openNullInput() (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(os.DevNull)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(
		name,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
}

func borrowedStreamFile(stream any, name string) (*os.File, error) {
	file, ok := stream.(*os.File)
	if !ok || file == nil {
		return nil, launchErrf("%s must be a non-nil *os.File", name)
	}
	return file, nil
}

func duplicateBorrowedStream(file *os.File, name string) (windows.Handle, error) {
	handle := windows.Handle(file.Fd())
	if handle == 0 || handle == windows.InvalidHandle {
		return 0, launchErrf("%s handle is invalid", name)
	}
	duplicate, err := duplicateInheritable(handle)
	if err != nil {
		return 0, launchErrf("duplicate %s handle: %v", name, err)
	}
	return duplicate, nil
}

func duplicateInheritable(handle windows.Handle) (windows.Handle, error) {
	current := windows.CurrentProcess()
	var duplicate windows.Handle
	if err := windows.DuplicateHandle(current, handle, current, &duplicate, 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return 0, err
	}
	return duplicate, nil
}

// lookExtensions matches Go 1.25 os/exec lookExtensions. It resolves only the
// explicit candidate in cmd.Path; bare-name PATH lookup already happened in
// exec.Command, so this must never issue a second bare-name search.
func lookExtensions(path, dir string) (string, error) {
	if path == "" || path == "." || path == ".." {
		return "", &exec.Error{Name: path, Err: exec.ErrNotFound}
	}
	if filepath.Base(path) == path {
		path = "." + string(filepath.Separator) + path
	}
	exts := pathExt()
	if ext := filepath.Ext(path); ext != "" {
		for _, e := range exts {
			if strings.EqualFold(ext, e) {
				// A recognized extension bypasses probing.
				return path, nil
			}
		}
	}
	if dir == "" {
		return exec.LookPath(path)
	}
	if filepath.VolumeName(path) != "" {
		return exec.LookPath(path)
	}
	if len(path) > 1 && os.IsPathSeparator(path[0]) {
		return exec.LookPath(path)
	}
	dirandpath := filepath.Join(dir, path)
	lp, err := exec.LookPath(dirandpath)
	if err != nil {
		return "", err
	}
	ext := strings.TrimPrefix(lp, dirandpath)
	return path + ext, nil
}

// pathExt matches Go 1.25 pathExt: parent PATHEXT, or the platform defaults
// when empty.
func pathExt() []string {
	raw := os.Getenv("PATHEXT")
	if raw == "" {
		return []string{".com", ".exe", ".bat", ".cmd"}
	}
	var exts []string
	for _, ext := range strings.Split(strings.ToLower(raw), ";") {
		if ext == "" {
			continue
		}
		if ext[0] != '.' {
			ext = "." + ext
		}
		exts = append(exts, ext)
	}
	return exts
}

// joinExeDirAndFName matches Go 1.25 syscall.joinExeDirAndFName because
// CreateProcess resolves an application path relative to psi's current
// directory, not the child's cmd.Dir.
func joinExeDirAndFName(dir, p string) (string, error) {
	if len(p) == 0 {
		return "", errors.New("empty executable path")
	}
	if len(p) > 2 && os.IsPathSeparator(p[0]) && os.IsPathSeparator(p[1]) {
		// \\server\share\path form
		return p, nil
	}
	if len(p) > 1 && p[1] == ':' {
		if len(p) == 2 {
			return "", errors.New("drive-relative executable path has no name")
		}
		if os.IsPathSeparator(p[2]) {
			return p, nil
		}
		d, err := normalizeDir(dir)
		if err != nil {
			return "", err
		}
		if upperASCII(p[0]) == upperASCII(d[0]) {
			return windows.FullPath(d + "\\" + p[2:])
		}
		return windows.FullPath(p)
	}
	d, err := normalizeDir(dir)
	if err != nil {
		return "", err
	}
	if os.IsPathSeparator(p[0]) {
		return windows.FullPath(d[:2] + p)
	}
	return windows.FullPath(d + "\\" + p)
}

func normalizeDir(dir string) (string, error) {
	d, err := windows.FullPath(dir)
	if err != nil {
		return "", err
	}
	if len(d) > 2 && os.IsPathSeparator(d[0]) && os.IsPathSeparator(d[1]) {
		return "", errors.New("UNC directory cannot resolve a relative executable path")
	}
	return d, nil
}

func upperASCII(c byte) byte {
	if 'a' <= c && c <= 'z' {
		return c - ('a' - 'A')
	}
	return c
}

// commandLine builds the writable UTF-16 command line. windows.EscapeArg
// returns string copies of each argument that cannot be wiped without an
// unsafe string alias; those unavoidable copies are documented here. The owned
// mutable UTF-16 buffer is wiped after the launch call.
func commandLine(args []string) ([]uint16, error) {
	buf := make([]uint16, 0, len(args)*8)
	for i, arg := range args {
		if strings.IndexByte(arg, 0) >= 0 {
			wipeOwnedUTF16(buf)
			return nil, launchErrf("argument contains NUL")
		}
		if i > 0 {
			buf = appendOwnedUTF16(buf, ' ')
		}
		for _, r := range windows.EscapeArg(arg) {
			buf = appendOwnedUTF16(buf, r)
		}
	}
	buf = appendOwnedUTF16(buf, 0)
	return buf, nil
}

// envBlock encodes an explicit double-NUL-terminated UTF-16 environment.
// cmd.Env nil inherits the parent environment; a non-nil cmd.Env is explicit.
// cmd.Environ preserves Windows case folding and the SYSTEMROOT rule,
// including an explicitly empty value. NUL entries are rejected before
// cmd.Environ can silently drop them. The []string returned by cmd.Environ and
// the paths/arguments are unavoidable string copies; the owned UTF-16 buffer is
// wiped after the launch call.
func envBlock(cmd *exec.Cmd) ([]uint16, error) {
	if cmd.Env != nil {
		for _, entry := range cmd.Env {
			if strings.IndexByte(entry, 0) >= 0 {
				return nil, launchErrf("environment entry contains NUL")
			}
		}
	}
	return encodeEnvBlock(cmd.Environ())
}

// encodeEnvBlock builds the UTF-16 block from entries. An empty list becomes
// two NULs because CREATE_UNICODE_ENVIRONMENT requires both the empty block
// terminator and the final terminator.
func encodeEnvBlock(entries []string) ([]uint16, error) {
	block := make([]uint16, 0, 2)
	for _, entry := range entries {
		if strings.IndexByte(entry, 0) >= 0 {
			wipeOwnedUTF16(block)
			return nil, launchErrf("environment entry contains NUL")
		}
		for _, r := range entry {
			block = appendOwnedUTF16(block, r)
		}
		block = appendOwnedUTF16(block, 0)
	}
	if len(block) == 0 {
		block = appendOwnedUTF16(block, 0)
	}
	block = appendOwnedUTF16(block, 0)
	return block, nil
}

// utf16String returns a NUL-terminated UTF-16 buffer for a launch input.
func utf16String(s string) ([]uint16, error) {
	if strings.IndexByte(s, 0) >= 0 {
		return nil, launchErrf("launch input contains NUL")
	}
	buf := make([]uint16, 0, len(s)+1)
	for _, r := range s {
		buf = appendOwnedUTF16(buf, r)
	}
	buf = appendOwnedUTF16(buf, 0)
	return buf, nil
}

// appendOwnedUTF16 grows buf without leaving the old allocation for the
// garbage collector to retain. The caller keeps ownership of the returned
// allocation and must wipe it with wipeOwnedUTF16.
func appendOwnedUTF16(buf []uint16, r rune) []uint16 {
	units := utf16.RuneLen(r)
	if units < 1 {
		// utf16.AppendRune encodes an invalid rune as one replacement unit.
		units = 1
	}
	if len(buf)+units <= cap(buf) {
		return utf16.AppendRune(buf, r)
	}
	newCap := cap(buf) * 2
	if newCap < 8 {
		newCap = 8
	}
	if newCap < len(buf)+units {
		newCap = len(buf) + units
	}
	next := make([]uint16, len(buf), newCap)
	copy(next, buf)
	wipeOwnedUTF16(buf)
	return utf16.AppendRune(next, r)
}

// wipeOwnedUTF16 clears the whole retired UTF-16 allocation. The byte view is
// for secretmem.Wipe over an owned mutable buffer, not a string alias.
func wipeOwnedUTF16(buf []uint16) {
	whole := buf[:cap(buf)]
	if len(whole) == 0 {
		return
	}
	bytes := unsafe.Slice((*byte)(unsafe.Pointer(&whole[0])), len(whole)*2)
	secretmem.Wipe(bytes)
	runtime.KeepAlive(buf)
}

func launchErrf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrLaunch, fmt.Sprintf(format, args...))
}

func jobSetupErrf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrJobSetup, fmt.Sprintf(format, args...))
}

// Process owns one launched process and its kill-on-close job.
type Process struct {
	pid int

	// process is the original launcher handle and is used and closed only by
	// the sole waiter.
	process windows.Handle

	// jobMu serializes job stop and retirement. It is never held across a
	// wait. The job handle is never used after retirement.
	jobMu        sync.Mutex
	job          windows.Handle
	terminated   bool
	terminateErr error
	retireErr    error
}

// Pid returns the leader process identifier.
func (p *Process) Pid() int {
	if p == nil {
		return 0
	}
	return p.pid
}

// Signal retires the job for either signal stage; closing the job always
// stops its members through kill-on-close.
func (p *Process) Signal(force bool) error {
	_ = force
	return p.Retire()
}

// Terminate stops every remaining job member with the explicit shell
// termination status 1. It is idempotent. On failure it closes the job to
// stop members through kill-on-close before the caller waits. Callers must
// still call Retire.
func (p *Process) Terminate() error {
	if p == nil {
		return nil
	}
	p.jobMu.Lock()
	defer p.jobMu.Unlock()
	if p.terminated {
		return p.terminateErr
	}
	if p.job == 0 {
		return nil
	}
	p.terminated = true
	if err := windows.TerminateJobObject(p.job, 1); err != nil {
		// The caller may wait before calling Retire. Use kill-on-close
		// now so a failed explicit termination cannot strand that wait.
		p.terminateErr = errors.Join(fmt.Errorf("terminate job: %w", err), p.retireLocked())
	}
	return p.terminateErr
}

// Retire closes the psi-owned job handle. It is idempotent, reports the
// stored close error on later calls.
func (p *Process) Retire() error {
	if p == nil {
		return nil
	}
	p.jobMu.Lock()
	defer p.jobMu.Unlock()
	return p.retireLocked()
}

// retireLocked closes the job exactly once with jobMu held.
func (p *Process) retireLocked() error {
	if p.job != 0 {
		p.retireErr = windows.CloseHandle(p.job)
		p.job = 0
	}
	return p.retireErr
}

// Wait waits for the leader process exactly once, releases the launcher
// process handle, and does not retire the job.
func (p *Process) Wait() Exit {
	if p == nil || p.process == 0 {
		return Exit{}
	}
	handle := p.process
	var exit Exit
	event, err := windows.WaitForSingleObject(handle, windows.INFINITE)
	switch {
	case err != nil:
		exit = waitFailure(fmt.Errorf("wait process: %w", err))
	case event != windows.WAIT_OBJECT_0:
		exit = waitFailure(fmt.Errorf("wait process: unexpected wait result %#x", event))
	default:
		var code uint32
		if err := windows.GetExitCodeProcess(handle, &code); err != nil {
			exit = waitFailure(fmt.Errorf("query process exit: %w", err))
		} else {
			exit.Exited = true
			exit.Code = int(code)
			exit.ShellCode = int(code)
			if code != 0 {
				exit.Err = exitStatusError{code: code}
			}
		}
	}
	if err := windows.CloseHandle(handle); err != nil {
		exit.ProcessCloseErr = err
	}
	p.process = 0
	return exit
}

type exitStatusError struct{ code uint32 }

// Error matches os.ProcessState.String on Windows, including hexadecimal
// formatting for status codes at least 0x10000.
func (e exitStatusError) Error() string {
	if e.code >= 1<<16 {
		return "exit status 0x" + strconv.FormatUint(uint64(e.code), 16)
	}
	return "exit status " + strconv.Itoa(int(e.code))
}

func waitFailure(err error) Exit {
	return Exit{Err: err, Code: 1, ShellCode: 1}
}
