//go:build windows

package mcp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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

func stdioLaunchErr() error {
	return configErr("stdio-launch", "MCP stdio launch failed")
}

func stdioJobSetupErr() error {
	return configErr("job-setup", "MCP stdio job setup failed")
}

// openStdioPipe creates non-inheritable pipe handles. os.Pipe on Windows
// creates inheritable handles, so use CreatePipe with nil security attributes
// and duplicate only the three child ends for CreateProcess. The parent ends
// stay with the transport and are never duplicated or exposed.
func openStdioPipe() (*os.File, *os.File, error) {
	var read, write windows.Handle
	if err := windows.CreatePipe(&read, &write, nil, 0); err != nil {
		// Output slots are undefined on failure; ignore them.
		return nil, nil, err
	}
	// Wrap each valid handle exactly once; os.NewFile takes ownership.
	return os.NewFile(uintptr(read), "mcp-stdio-read"), os.NewFile(uintptr(write), "mcp-stdio-write"), nil
}

func startStdioProcess(ctx context.Context, cmd *exec.Cmd) (*stdioProcess, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cmd.Err != nil {
		return nil, cmd.Err
	}
	if cmd.Path == "" {
		return nil, errors.New("exec: no command")
	}
	resolved, err := lookStdioExtensions(cmd.Path, cmd.Dir)
	if err != nil {
		return nil, err
	}
	application := resolved
	if cmd.Dir != "" {
		application, err = joinStdioExeDirAndFName(cmd.Dir, resolved)
		if err != nil {
			return nil, err
		}
	}
	if application == "" {
		return nil, stdioLaunchErr()
	}

	commandLine, err := stdioCommandLine(cmd.Args)
	if err != nil {
		return nil, err
	}
	defer wipeOwnedUTF16(commandLine)
	envBlock, err := stdioEnvBlock(cmd)
	if err != nil {
		return nil, err
	}
	defer wipeOwnedUTF16(envBlock)
	appUTF16, err := stdioUTF16(application)
	if err != nil {
		return nil, stdioLaunchErr()
	}
	defer wipeOwnedUTF16(appUTF16)
	var cwdUTF16 []uint16
	if cmd.Dir != "" {
		cwdUTF16, err = stdioUTF16(cmd.Dir)
		if err != nil {
			return nil, stdioLaunchErr()
		}
		defer wipeOwnedUTF16(cwdUTF16)
	}

	stdinFile, ok := cmd.Stdin.(*os.File)
	if !ok || stdinFile == nil {
		return nil, stdioLaunchErr()
	}
	stdoutFile, ok := cmd.Stdout.(*os.File)
	if !ok || stdoutFile == nil {
		return nil, stdioLaunchErr()
	}
	stderrFile, ok := cmd.Stderr.(*os.File)
	if !ok || stderrFile == nil {
		return nil, stdioLaunchErr()
	}
	current := windows.CurrentProcess()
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
	files := [3]*os.File{stdinFile, stdoutFile, stderrFile}
	for i, file := range files {
		if err := windows.DuplicateHandle(current, windows.Handle(file.Fd()), current, &duplicates[i], 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
			return nil, stdioLaunchErr()
		}
		duplicateCount = i + 1
	}
	// The files are borrowed from the caller; keep them alive through duplication.
	runtime.KeepAlive(stdinFile)
	runtime.KeepAlive(stdoutFile)
	runtime.KeepAlive(stderrFile)

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, stdioJobSetupErr()
	}
	// Close the untransferred job on every failure path.
	defer func() {
		if job != 0 {
			_ = windows.CloseHandle(job)
		}
	}()
	if err := configureStdioJob(job); err != nil {
		return nil, err
	}

	// TODO: When psi's minimum Go version provides syscall.SysProcAttr.Jobs,
	// keep exec.Cmd for launch and wait and use x/sys/windows only for job
	// creation, limits, and cleanup.
	attributes, err := windows.NewProcThreadAttributeList(2)
	if err != nil {
		return nil, stdioJobSetupErr()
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
		return nil, stdioLaunchErr()
	}
	if err := attributes.Update(procThreadAttributeJobList, unsafe.Pointer(&jobList[0]), uintptr(unsafe.Sizeof(jobList))); err != nil {
		return nil, stdioJobSetupErr()
	}

	var startup windows.StartupInfoEx
	startup.StartupInfo.Cb = uint32(unsafe.Sizeof(startup))
	startup.StartupInfo.Flags = windows.STARTF_USESTDHANDLES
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
		return nil, stdioLaunchErr()
	}
	_ = windows.CloseHandle(info.Thread)
	if err := ctx.Err(); err != nil {
		// A successful creation after cancellation: stop the tree by closing
		// the job, then release the process handle without publishing or
		// starting I/O. The kernel releases the process once its handles close.
		if job != 0 {
			_ = windows.CloseHandle(job)
			job = 0
		}
		_ = windows.CloseHandle(info.Process)
		return nil, err
	}
	proc := &stdioProcess{process: info.Process, job: job}
	job = 0
	return proc, nil
}

// configureStdioJob sets only kill-on-close so closing the psi-owned job stops
// its members. The pinned limit structure stays at a stable address across the
// uintptr SetInformationJobObject call.
func configureStdioJob(job windows.Handle) error {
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
		return stdioJobSetupErr()
	}
	return nil
}

// lookStdioExtensions matches Go 1.25 os/exec lookExtensions. It resolves only
// the explicit candidate in cmd.Path; bare-name PATH lookup already happened
// in exec.Command, so this must never issue a second bare-name search.
func lookStdioExtensions(path, dir string) (string, error) {
	if path == "" || path == "." || path == ".." {
		return "", &exec.Error{Name: path, Err: exec.ErrNotFound}
	}
	if filepath.Base(path) == path {
		path = "." + string(filepath.Separator) + path
	}
	exts := stdioPathExt()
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

// stdioPathExt matches Go 1.25 pathExt: parent PATHEXT, or the platform
// defaults when empty.
func stdioPathExt() []string {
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

// joinStdioExeDirAndFName matches Go 1.25 syscall.joinExeDirAndFName because
// CreateProcess resolves an application path relative to psi's current
// directory, not the child's cmd.Dir.
func joinStdioExeDirAndFName(dir, p string) (string, error) {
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
		d, err := normalizeStdioDir(dir)
		if err != nil {
			return "", err
		}
		if upperASCII(p[0]) == upperASCII(d[0]) {
			return windows.FullPath(d + "\\" + p[2:])
		}
		return windows.FullPath(p)
	}
	d, err := normalizeStdioDir(dir)
	if err != nil {
		return "", err
	}
	if os.IsPathSeparator(p[0]) {
		return windows.FullPath(d[:2] + p)
	}
	return windows.FullPath(d + "\\" + p)
}

func normalizeStdioDir(dir string) (string, error) {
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

// stdioCommandLine builds the writable UTF-16 command line. windows.EscapeArg
// returns string copies of each argument that cannot be wiped without an
// unsafe string alias; those unavoidable copies are documented here. The owned
// mutable UTF-16 buffer is wiped after the launch call.
func stdioCommandLine(args []string) ([]uint16, error) {
	buf := make([]uint16, 0, len(args)*8)
	for i, arg := range args {
		if strings.IndexByte(arg, 0) >= 0 {
			wipeOwnedUTF16(buf)
			return nil, stdioLaunchErr()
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

// stdioEnvBlock encodes an explicit double-NUL-terminated UTF-16 environment.
// cmd.Environ preserves Windows case folding and the SYSTEMROOT rule,
// including an explicitly empty value. NUL entries are rejected before
// cmd.Environ can silently drop them. The []string returned by cmd.Environ and
// the paths/arguments are unavoidable string copies; the owned UTF-16 buffer is
// wiped after the launch call.
func stdioEnvBlock(cmd *exec.Cmd) ([]uint16, error) {
	if cmd.Env == nil {
		// Never let exec.Cmd fall back to the ambient environment.
		cmd.Env = []string{}
	}
	for _, entry := range cmd.Env {
		if strings.IndexByte(entry, 0) >= 0 {
			return nil, stdioLaunchErr()
		}
	}
	block := make([]uint16, 0, 2)
	for _, entry := range cmd.Environ() {
		if strings.IndexByte(entry, 0) >= 0 {
			wipeOwnedUTF16(block)
			return nil, stdioLaunchErr()
		}
		for _, r := range entry {
			block = appendOwnedUTF16(block, r)
		}
		block = appendOwnedUTF16(block, 0)
	}
	// The final NUL terminates the block, including the empty environment.
	block = appendOwnedUTF16(block, 0)
	return block, nil
}

// stdioUTF16 returns a NUL-terminated UTF-16 buffer for a launch input.
func stdioUTF16(s string) ([]uint16, error) {
	if strings.IndexByte(s, 0) >= 0 {
		return nil, stdioLaunchErr()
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

type stdioProcess struct {
	// process is the original launcher handle and is used and closed only by
	// the sole waiter after handoff.
	process windows.Handle

	// jobMu serializes job handle retirement. Both signal stages and abort use
	// the same close; the handle is never used again after retirement.
	jobMu  sync.Mutex
	job    windows.Handle
	jobErr error
}

// signal retires the job handle for both signal stages; force is kept for the
// shared platform boundary, and closing the job always stops its members.
func (p *stdioProcess) signal(force bool) {
	_ = p.closeJob()
}

func (p *stdioProcess) closeJob() error {
	if p == nil {
		return nil
	}
	p.jobMu.Lock()
	defer p.jobMu.Unlock()
	if p.job != 0 {
		err := windows.CloseHandle(p.job)
		p.job = 0
		if err != nil {
			p.jobErr = fmt.Errorf("close stdio job: %w", err)
		}
	}
	return p.jobErr
}

func (p *stdioProcess) closeErr() error {
	if p == nil {
		return nil
	}
	p.jobMu.Lock()
	defer p.jobMu.Unlock()
	return p.jobErr
}

func (p *stdioProcess) wait() error {
	if p == nil || p.process == 0 {
		return nil
	}
	var waitErr error
	event, err := windows.WaitForSingleObject(p.process, windows.INFINITE)
	switch {
	case err != nil:
		waitErr = fmt.Errorf("wait stdio process: %w", err)
	case event != windows.WAIT_OBJECT_0:
		waitErr = fmt.Errorf("wait stdio process: unexpected wait result %#x", event)
	default:
		var exitCode uint32
		if err := windows.GetExitCodeProcess(p.process, &exitCode); err != nil {
			waitErr = fmt.Errorf("query stdio process exit: %w", err)
		} else if exitCode != 0 {
			waitErr = fmt.Errorf("stdio process exited with status %d", exitCode)
		}
	}
	// Stop remaining job members before publishing done.
	jobErr := p.closeJob()
	processCloseErr := windows.CloseHandle(p.process)
	p.process = 0
	if waitErr != nil {
		return waitErr
	}
	if jobErr != nil {
		return jobErr
	}
	if processCloseErr != nil {
		return fmt.Errorf("close stdio process: %w", processCloseErr)
	}
	return nil
}
