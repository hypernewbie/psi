//go:build windows

package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sys/windows"

	"github.com/hypernewbie/psi/internal/testutil"
	"github.com/hypernewbie/psi/internal/tools"
)

const (
	winTreeHelperEnv       = testutil.MCPTreeHelperEnv
	winTreeRunEnv          = testutil.MCPTreeRunEnv
	winTreeRoleEnv         = testutil.MCPTreeRoleEnv
	winTreeControlEnv      = testutil.MCPTreeControlEnv
	winTreeProbeEnv        = "PSI_MCP_TREE_PROBE"
	winTreeExitEnv         = "PSI_MCP_TREE_EXIT"
	winTreeEOFExitEnv      = "PSI_MCP_TREE_EOF_EXIT"
	winTreeServeEnv        = "PSI_MCP_TREE_SERVE"
	winTreeHangEnv         = "PSI_MCP_TREE_HANG_INIT"
	winReplyHelperEnv      = "PSI_MCP_REPLY_HELPER"
	winReplyControlEnv     = "PSI_MCP_REPLY_CONTROL"
	winTreeInheritHandle   = "PSI_MCP_TREE_INHERIT_HANDLE"
	winTreeInheritSentinel = "psi-mcp-inherit-sentinel.bin"

	// winTreeWatchdog is the worker helper's self-exit bound if its controller dies.
	winTreeWatchdog = 30 * time.Second
	// winTreeWait bounds each deadlock watchdog wait.
	winTreeWait = 10 * time.Second
	// winTreeCleanupWait bounds fallback termination of a verified survivor.
	winTreeCleanupWait = 5 * time.Second
)

var winTreeRoles = []string{"leader", "child", "grandchild", "control"}

type winTreeFileIdentity struct {
	Volume    uint32 `json:"volume"`
	IndexHigh uint32 `json:"index_high"`
	IndexLow  uint32 `json:"index_low"`
}

type winTreeProbeReport struct {
	Executable       string               `json:"executable"`
	CWD              string               `json:"cwd"`
	Args             []string             `json:"args"`
	Env              []string             `json:"env"`
	ExpectedIdentity *winTreeFileIdentity `json:"expected_identity,omitempty"`
	InheritIdentity  *winTreeFileIdentity `json:"inherit_identity,omitempty"`
	InheritMatches   int                  `json:"inherit_matches"`
}

// TestWinMCPTreeHelper is the self-executing fixture process. It is inert
// unless both the fixture marker and the exact test selector are present.
func TestWinMCPTreeHelper(t *testing.T) {
	if !testutil.MCPTreeHelperActive("TestWinMCPTreeHelper") {
		return
	}
	if os.Getenv(winTreeProbeEnv) == "1" {
		runWinTreeProbe()
		return
	}
	role := os.Getenv(winTreeRoleEnv)
	if role == "worker" {
		watchdog := time.AfterFunc(winTreeWatchdog, func() { os.Exit(3) })
		defer watchdog.Stop()
		run := os.Getenv(winTreeRunEnv)
		control := os.Getenv(winTreeControlEnv)
		exe, err := os.Executable()
		if err != nil || run == "" || control == "" {
			os.Exit(2)
		}
		runWinTreeWorker(exe, run, control)
		return
	}
	var leader func(net.Conn, testutil.MCPTreeEvent) error
	switch {
	case role == "leader" && os.Getenv(winTreeServeEnv) == "1":
		leader = func(net.Conn, testutil.MCPTreeEvent) error {
			server := sdk.NewServer(&sdk.Implementation{Name: "tree-fixture", Version: "1"}, nil)
			server.AddTool(sdkTool("echo", "Echo text", map[string]any{
				"type": "object",
				"properties": map[string]any{
					"text": map[string]any{"type": "string"},
				},
			}), func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				var args struct {
					Text string `json:"text"`
				}
				if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
					return nil, err
				}
				return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: args.Text}}}, nil
			})
			return server.Run(context.Background(), &sdk.StdioTransport{})
		}
	case role == "leader" && os.Getenv(winTreeHangEnv) == "1":
		leader = func(conn net.Conn, event testutil.MCPTreeEvent) error {
			scanner := bufio.NewScanner(os.Stdin)
			signaled := false
			for scanner.Scan() {
				if !signaled && strings.Contains(scanner.Text(), `"method":"initialize"`) {
					event.Event = "initialize"
					if err := json.NewEncoder(conn).Encode(event); err != nil {
						return err
					}
					signaled = true
				}
			}
			// Keep the leader and its descendants alive after stdin drain so only
			// manager cancellation or the job close ends the fixture.
			select {}
		}
	case role == "leader" && os.Getenv(winTreeEOFExitEnv) == "1":
		leader = func(net.Conn, testutil.MCPTreeEvent) error {
			_, _ = io.Copy(io.Discard, os.Stdin)
			return nil
		}
	}
	testutil.RunMCPTreeHelper(t, "TestWinMCPTreeHelper", leader)
}

func runWinTreeProbe() {
	cwd, err := os.Getwd()
	if err != nil {
		os.Exit(2)
	}
	exe, err := os.Executable()
	if err != nil {
		os.Exit(2)
	}
	env := os.Environ()
	slices.Sort(env)
	report := winTreeProbeReport{
		Executable: exe,
		CWD:        cwd,
		Args:       append([]string(nil), os.Args...),
		Env:        env,
	}
	if raw := os.Getenv(winTreeInheritHandle); raw != "" {
		handleValue, parseErr := strconv.ParseUint(raw, 10, 64)
		if parseErr != nil {
			os.Exit(2)
		}
		expected, expectedErr := winTreeOpenFileIdentity(winTreeInheritSentinel)
		if expectedErr != nil {
			os.Exit(2)
		}
		report.ExpectedIdentity = &expected
		var info windows.ByHandleFileInformation
		if handleErr := windows.GetFileInformationByHandle(windows.Handle(handleValue), &info); handleErr == nil {
			identity := winTreeFileIdentityFromInfo(info)
			report.InheritIdentity = &identity
		}
		matches, matchErr := winTreeCountProcessFileMatches(expected)
		if matchErr != nil {
			os.Exit(2)
		}
		report.InheritMatches = matches
	}
	data, err := json.Marshal(report)
	if err != nil {
		os.Exit(2)
	}
	data = append(data, '\n')
	if _, err := os.Stdout.Write(data); err != nil {
		os.Exit(2)
	}
	code, _ := strconv.Atoi(os.Getenv(winTreeExitEnv))
	os.Exit(code)
}

type winTreeSystemHandleEntry struct {
	Object                uintptr
	UniqueProcessID       uintptr
	HandleValue           uintptr
	GrantedAccess         uint32
	CreatorBackTraceIndex uint16
	ObjectTypeIndex       uint16
	HandleAttributes      uint32
	Reserved              uint32
}

func winTreeFileIdentityFromInfo(info windows.ByHandleFileInformation) winTreeFileIdentity {
	return winTreeFileIdentity{
		Volume:    info.VolumeSerialNumber,
		IndexHigh: info.FileIndexHigh,
		IndexLow:  info.FileIndexLow,
	}
}

func winTreeOpenFileIdentity(path string) (winTreeFileIdentity, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return winTreeFileIdentity{}, err
	}
	handle, err := windows.CreateFile(
		name,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return winTreeFileIdentity{}, err
	}
	defer windows.CloseHandle(handle)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return winTreeFileIdentity{}, err
	}
	return winTreeFileIdentityFromInfo(info), nil
}

// winTreeCountProcessFileMatches enumerates this process's handles and
// compares file identities, so a matching file at another slot is also found.
func winTreeCountProcessFileMatches(target winTreeFileIdentity) (int, error) {
	size := uint32(64 * 1024)
	for {
		buffer := make([]byte, size)
		var needed uint32
		err := windows.NtQuerySystemInformation(
			windows.SystemExtendedHandleInformation,
			unsafe.Pointer(&buffer[0]),
			size,
			&needed,
		)
		if err == windows.STATUS_INFO_LENGTH_MISMATCH || err == windows.STATUS_BUFFER_TOO_SMALL {
			if needed > size {
				size = needed + 4096
			} else {
				size *= 2
			}
			if size > 1<<30 {
				return 0, errors.New("process handle snapshot exceeded 1 GiB")
			}
			continue
		}
		if err != nil {
			return 0, err
		}
		headerSize := 2 * unsafe.Sizeof(uintptr(0))
		entrySize := unsafe.Sizeof(winTreeSystemHandleEntry{})
		count := *(*uintptr)(unsafe.Pointer(&buffer[0]))
		if count > (uintptr(len(buffer))-headerSize)/entrySize {
			return 0, errors.New("truncated process handle snapshot")
		}
		entries := unsafe.Add(unsafe.Pointer(&buffer[0]), headerSize)
		self := uintptr(os.Getpid())
		matches := 0
		for i := uintptr(0); i < count; i++ {
			entry := (*winTreeSystemHandleEntry)(unsafe.Add(entries, i*entrySize))
			if entry.UniqueProcessID != self {
				continue
			}
			var duplicate windows.Handle
			err := windows.DuplicateHandle(
				windows.CurrentProcess(),
				windows.Handle(entry.HandleValue),
				windows.CurrentProcess(),
				&duplicate,
				0,
				false,
				windows.DUPLICATE_SAME_ACCESS,
			)
			if err != nil {
				continue
			}
			var info windows.ByHandleFileInformation
			infoErr := windows.GetFileInformationByHandle(duplicate, &info)
			_ = windows.CloseHandle(duplicate)
			if infoErr == nil && winTreeFileIdentityFromInfo(info) == target {
				matches++
			}
		}
		return matches, nil
	}
}

func runWinTreeWorker(exe, run, control string) {
	connection, err := newStdioTransport(Server{
		Command: exe,
		Args:    []string{"-test.run=^TestWinMCPTreeHelper$"},
		Env: map[string]string{
			winTreeHelperEnv:  "1",
			winTreeRunEnv:     run,
			winTreeRoleEnv:    "leader",
			winTreeControlEnv: control,
		},
	}, "").Connect(context.Background())
	if err != nil {
		os.Exit(2)
	}
	_ = connection
	select {}
}

type winTreeFixture struct {
	*testutil.MCPTreeFixture
	t   *testing.T
	exe string
}

func newWinTreeFixture(t *testing.T) *winTreeFixture {
	base := testutil.NewMCPTreeFixture(t, "TestWinMCPTreeHelper")
	return &winTreeFixture{MCPTreeFixture: base, t: t, exe: base.Executable()}
}

func (f *winTreeFixture) env(role string) map[string]string { return f.MCPTreeFixture.Env(role) }
func (f *winTreeFixture) startControl()                     { f.MCPTreeFixture.StartControl() }
func (f *winTreeFixture) acceptReady()                      { f.MCPTreeFixture.AcceptReady() }
func (f *winTreeFixture) openHandles()                      { f.MCPTreeFixture.OpenHandles() }
func (f *winTreeFixture) requireLive(roles ...string)       { f.MCPTreeFixture.RequireLive(roles...) }
func (f *winTreeFixture) ping(role string)                  { f.MCPTreeFixture.Ping(role) }
func (f *winTreeFixture) requireDead(role string)           { f.MCPTreeFixture.RequireDead(role) }
func (f *winTreeFixture) waitControlEvent(role, name string) {
	f.MCPTreeFixture.WaitControlEvent(role, name)
}

func winTreeProcessImage(handle windows.Handle) (string, error) {
	return testutil.ProcessImage(handle)
}

type winJobProcessIDList struct {
	NumberOfAssignedProcesses uint32
	NumberOfProcessIdsInList  uint32
	ProcessIDList             [3]uintptr
}

func (f *winTreeFixture) requireJobPids(stdio *stdioConnection, roles []string) {
	f.t.Helper()
	stdio.proc.jobMu.Lock()
	job := stdio.proc.job
	if job == 0 {
		stdio.proc.jobMu.Unlock()
		f.t.Fatal("job handle is already retired")
	}
	var list winJobProcessIDList
	var pinner runtime.Pinner
	pinner.Pin(&list)
	var returned uint32
	err := windows.QueryInformationJobObject(
		job,
		windows.JobObjectBasicProcessIdList,
		uintptr(unsafe.Pointer(&list)),
		uint32(unsafe.Sizeof(list)),
		&returned,
	)
	runtime.KeepAlive(&list)
	pinner.Unpin()
	stdio.proc.jobMu.Unlock()
	if err != nil {
		f.t.Fatalf("query job process IDs: %v", err)
	}
	if list.NumberOfAssignedProcesses != uint32(len(roles)) || list.NumberOfProcessIdsInList != uint32(len(roles)) {
		f.t.Fatalf("job process counts = assigned %d, listed %d; want %d", list.NumberOfAssignedProcesses, list.NumberOfProcessIdsInList, len(roles))
	}
	want := make(map[uintptr]string, len(roles))
	for _, role := range roles {
		want[uintptr(f.PID(role))] = role
	}
	got := make(map[uintptr]bool, len(roles))
	for _, pid := range list.ProcessIDList[:len(roles)] {
		role, ok := want[pid]
		if !ok || got[pid] {
			f.t.Fatalf("job process ID %d is unexpected or duplicated (role %q)", pid, role)
		}
		got[pid] = true
	}
}

func TestWinMCPCloseTree(t *testing.T) {
	f := newWinTreeFixture(t)
	transport := newStdioTransport(Server{
		Command: f.exe,
		Args:    []string{"-test.run=^TestWinMCPTreeHelper$"},
		Env:     f.env("leader"),
	}, t.TempDir())
	connection, err := transport.Connect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	stdio := connection.(*stdioConnection)
	t.Cleanup(func() { _ = stdio.Close() })

	f.startControl()
	f.acceptReady()
	f.openHandles()
	f.requireLive(winTreeRoles...)
	for _, role := range winTreeRoles {
		f.ping(role)
	}
	treeRoles := []string{"leader", "child", "grandchild"}
	f.requireJobPids(stdio, treeRoles)

	_ = stdio.Close()
	for _, role := range treeRoles {
		f.requireDead(role)
	}
	f.requireLive("control")
	f.ping("control")
}

type winLaunchRun struct {
	started  bool
	startErr error
	waitErr  error
	stdout   []byte
	stderr   []byte
	report   *winTreeProbeReport
}

func winProbeEnv(exitCode int, entries ...string) []string {
	env := []string{
		winTreeHelperEnv + "=1",
		winTreeProbeEnv + "=1",
		winTreeExitEnv + "=" + strconv.Itoa(exitCode),
	}
	return append(env, entries...)
}

func winProbeArgs(extra ...string) []string {
	args := []string{"-test.run=^TestWinMCPTreeHelper$", "--"}
	return append(args, extra...)
}

func runWinLaunch(t *testing.T, managed bool, name string, args []string, dir string, env []string, inherited ...syscall.Handle) winLaunchRun {
	t.Helper()
	ioDir := t.TempDir()
	outPath := filepath.Join(ioDir, "stdout")
	errPath := filepath.Join(ioDir, "stderr")
	outFile, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	errFile, err := os.Create(errPath)
	if err != nil {
		_ = outFile.Close()
		t.Fatal(err)
	}
	inFile, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		_ = outFile.Close()
		_ = errFile.Close()
		t.Fatal(err)
	}
	defer inFile.Close()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inFile, outFile, errFile
	if len(inherited) > 0 {
		if managed {
			t.Fatal("managed launch cannot receive test-only inherited handles")
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{AdditionalInheritedHandles: inherited}
	}
	var run winLaunchRun
	if managed {
		proc, err := startStdioProcess(context.Background(), cmd)
		run.startErr = err
		if err == nil {
			run.started = true
			run.waitErr = proc.wait()
		}
	} else {
		run.startErr = cmd.Start()
		if run.startErr == nil {
			run.started = true
			run.waitErr = cmd.Wait()
		}
	}
	if err := outFile.Close(); err != nil {
		t.Fatal(err)
	}
	if err := errFile.Close(); err != nil {
		t.Fatal(err)
	}
	run.stdout, err = os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	run.stderr, err = os.ReadFile(errPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(run.stdout) != 0 {
		var report winTreeProbeReport
		if err := json.Unmarshal(run.stdout, &report); err == nil {
			run.report = &report
		}
	}
	return run
}

type winExitResult struct {
	clean  bool
	exited bool
	code   int
}

func winWaitResult(err error) winExitResult {
	if err == nil {
		return winExitResult{clean: true, exited: true}
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return winExitResult{exited: exitErr.Exited(), code: exitErr.ExitCode()}
	}
	const prefix = "stdio process exited with status "
	if code, parseErr := strconv.Atoi(strings.TrimPrefix(err.Error(), prefix)); strings.HasPrefix(err.Error(), prefix) && parseErr == nil {
		return winExitResult{exited: true, code: code}
	}
	return winExitResult{}
}

func compareWinProbeRuns(t *testing.T, label string, base, managed winLaunchRun) {
	t.Helper()
	if base.started != managed.started {
		t.Fatalf("%s: started baseline=%v managed=%v (base start=%v wait=%v; managed start=%v wait=%v)", label, base.started, managed.started, base.startErr, base.waitErr, managed.startErr, managed.waitErr)
	}
	if !base.started {
		if managed.startErr == nil {
			t.Fatalf("%s: managed failed to start without an error", label)
		}
		if len(base.stdout) != len(managed.stdout) {
			t.Fatalf("%s: failed starts wrote stdout lengths baseline=%d managed=%d", label, len(base.stdout), len(managed.stdout))
		}
		return
	}
	if base.report == nil || managed.report == nil {
		t.Fatalf("%s: missing probe report; baseline stdout=%q stderr=%q; managed stdout=%q stderr=%q", label, base.stdout, base.stderr, managed.stdout, managed.stderr)
	}
	if !strings.EqualFold(filepath.Clean(base.report.Executable), filepath.Clean(managed.report.Executable)) {
		t.Fatalf("%s: selected image baseline=%q managed=%q", label, base.report.Executable, managed.report.Executable)
	}
	if !strings.EqualFold(filepath.Clean(base.report.CWD), filepath.Clean(managed.report.CWD)) {
		t.Fatalf("%s: cwd baseline=%q managed=%q", label, base.report.CWD, managed.report.CWD)
	}
	if !slices.Equal(base.report.Args, managed.report.Args) {
		t.Fatalf("%s: argv baseline=%q managed=%q", label, base.report.Args, managed.report.Args)
	}
	if !slices.Equal(base.report.Env, managed.report.Env) {
		t.Fatalf("%s: environment mismatch; baseline=%q managed=%q", label, base.report.Env, managed.report.Env)
	}
	baseExit := winWaitResult(base.waitErr)
	managedExit := winWaitResult(managed.waitErr)
	if !baseExit.exited || !managedExit.exited {
		t.Fatalf("%s: wait did not exit; baseline=%v managed=%v", label, base.waitErr, managed.waitErr)
	}
	if baseExit.clean != managedExit.clean || baseExit.code != managedExit.code {
		t.Fatalf("%s: exit baseline=%+v managed=%+v", label, baseExit, managedExit)
	}
}

func envValues(env []string, name string) []string {
	var values []string
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if ok && strings.EqualFold(key, name) {
			values = append(values, value)
		}
	}
	return values
}

func copyWinExecutable(t *testing.T, source, dest string) {
	t.Helper()
	in, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(dest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatalf("copy executable to %s: %v", dest, err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestWinMCPLaunch(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("probe round trip", func(t *testing.T) {
		workDir := filepath.Join(t.TempDir(), "work dir")
		if err := os.MkdirAll(workDir, 0o700); err != nil {
			t.Fatal(err)
		}
		env := winProbeEnv(0,
			"PSI_MCP_TEXT=hello world",
			"Psi_Case=first",
			"PSI_CASE=second",
			"psi_case=third",
			"PSI_EMPTY=",
			`PSI_TRAILING=ends\`,
		)
		args := winProbeArgs("", "arg with space", `quote"inside`, `trailing\`, `slashes\\\`, `C:\path with space\`, "tab\there", "雪と🚀")
		base := runWinLaunch(t, false, exe, args, workDir, env)
		managed := runWinLaunch(t, true, exe, args, workDir, env)
		compareWinProbeRuns(t, "round trip", base, managed)
		report := managed.report
		if report == nil {
			t.Fatal("managed probe produced no report")
		}
		if !strings.EqualFold(filepath.Clean(report.Executable), filepath.Clean(exe)) {
			t.Fatalf("selected image = %q; want %q", report.Executable, exe)
		}
		if !strings.EqualFold(filepath.Clean(report.CWD), filepath.Clean(workDir)) {
			t.Fatalf("cwd = %q; want %q", report.CWD, workDir)
		}
		wantArgs := append([]string{exe}, args...)
		if !slices.Equal(report.Args, wantArgs) {
			t.Fatalf("argv = %q; want %q", report.Args, wantArgs)
		}
		parentRoot := os.Getenv("SYSTEMROOT")
		if parentRoot == "" {
			t.Fatal("test process has no SYSTEMROOT")
		}
		if got := envValues(report.Env, "SYSTEMROOT"); len(got) != 1 || got[0] != parentRoot {
			t.Fatalf("omitted SYSTEMROOT = %q; want [%q]", got, parentRoot)
		}
		if got := envValues(report.Env, "psi_case"); len(got) != 1 || got[0] != "third" {
			t.Fatalf("case-folded variable = %q; want [third]", got)
		}
		for name, want := range map[string]string{
			"PSI_MCP_TEXT": "hello world",
			"PSI_EMPTY":    "",
			"PSI_TRAILING": `ends\`,
		} {
			if got := envValues(report.Env, name); len(got) != 1 || got[0] != want {
				t.Fatalf("%s = %q; want [%q]", name, got, want)
			}
		}
	})

	t.Run("nonzero exit", func(t *testing.T) {
		env := winProbeEnv(7, "PSI_MCP_TEXT=exit")
		dir := t.TempDir()
		base := runWinLaunch(t, false, exe, winProbeArgs(), dir, env)
		managed := runWinLaunch(t, true, exe, winProbeArgs(), dir, env)
		compareWinProbeRuns(t, "nonzero exit", base, managed)
		if exit := winWaitResult(managed.waitErr); exit.clean || exit.code != 7 {
			t.Fatalf("managed exit = %+v; want nonzero status 7", exit)
		}
	})

	t.Run("systemroot variants", func(t *testing.T) {
		parentRoot := os.Getenv("SYSTEMROOT")
		if parentRoot == "" {
			t.Fatal("test process has no SYSTEMROOT")
		}
		cases := []struct {
			name  string
			env   []string
			value string
		}{
			{"omitted", winProbeEnv(0), parentRoot},
			{"explicit empty", winProbeEnv(0, "SystemRoot="), ""},
			{"explicit value", winProbeEnv(0, "systemroot="+parentRoot), parentRoot},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				base := runWinLaunch(t, false, exe, winProbeArgs(), dir, tc.env)
				managed := runWinLaunch(t, true, exe, winProbeArgs(), dir, tc.env)
				compareWinProbeRuns(t, tc.name, base, managed)
				if got := envValues(managed.report.Env, "SYSTEMROOT"); len(got) != 1 || got[0] != tc.value {
					t.Fatalf("SYSTEMROOT = %q; want [%q]", got, tc.value)
				}
			})
		}
	})

	t.Run("unrelated inheritable handle", func(t *testing.T) {
		dir := t.TempDir()
		sentinelPath := filepath.Join(dir, winTreeInheritSentinel)
		attributes := windows.SecurityAttributes{
			Length:        uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
			InheritHandle: 1,
		}
		name, err := windows.UTF16PtrFromString(sentinelPath)
		if err != nil {
			t.Fatal(err)
		}
		sentinel, err := windows.CreateFile(
			name,
			windows.GENERIC_READ|windows.GENERIC_WRITE,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
			&attributes,
			windows.CREATE_ALWAYS,
			windows.FILE_ATTRIBUTE_NORMAL,
			0,
		)
		if err != nil {
			t.Fatalf("create inheritable sentinel: %v", err)
		}
		closed := false
		t.Cleanup(func() {
			if !closed {
				_ = windows.CloseHandle(sentinel)
			}
		})
		var info windows.ByHandleFileInformation
		if err := windows.GetFileInformationByHandle(sentinel, &info); err != nil {
			t.Fatalf("sentinel file identity: %v", err)
		}
		expected := winTreeFileIdentityFromInfo(info)
		env := winProbeEnv(0, winTreeInheritHandle+"="+strconv.FormatUint(uint64(sentinel), 10))
		base := runWinLaunch(t, false, exe, winProbeArgs(), dir, env, syscall.Handle(sentinel))
		managed := runWinLaunch(t, true, exe, winProbeArgs(), dir, env)
		if err := windows.CloseHandle(sentinel); err != nil {
			t.Fatalf("close inheritable sentinel: %v", err)
		}
		closed = true

		compareWinProbeRuns(t, "unrelated inheritable handle", base, managed)
		if base.report == nil || managed.report == nil {
			t.Fatal("missing sentinel probe report")
		}
		if base.report.ExpectedIdentity == nil || *base.report.ExpectedIdentity != expected {
			t.Fatalf("baseline expected identity = %+v; want %+v", base.report.ExpectedIdentity, expected)
		}
		if base.report.InheritIdentity == nil || *base.report.InheritIdentity != expected || base.report.InheritMatches < 1 {
			t.Fatalf("baseline inherited identity = %+v, matches = %d; want %+v and at least one match", base.report.InheritIdentity, base.report.InheritMatches, expected)
		}
		if managed.report.ExpectedIdentity == nil || *managed.report.ExpectedIdentity != expected {
			t.Fatalf("managed expected identity = %+v; want %+v", managed.report.ExpectedIdentity, expected)
		}
		if managed.report.InheritIdentity != nil && *managed.report.InheritIdentity == expected {
			t.Fatal("managed child received the sentinel handle value as a matching file")
		}
		if managed.report.InheritMatches != 0 {
			t.Fatalf("managed child has %d matching sentinel handles; want none", managed.report.InheritMatches)
		}
	})

	t.Run("parent path and pathext", func(t *testing.T) {
		dir := t.TempDir()
		parentDir := filepath.Join(dir, "parent bin")
		childDir := filepath.Join(dir, "child bin")
		if err := os.MkdirAll(parentDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(childDir, 0o700); err != nil {
			t.Fatal(err)
		}
		copyWinExecutable(t, exe, filepath.Join(parentDir, "winprobe.exe"))
		t.Setenv("PATH", parentDir)
		t.Setenv("PATHEXT", ".EXE")
		env := winProbeEnv(0, "PATH="+childDir, "PATHEXT=.CMD")
		base := runWinLaunch(t, false, "winprobe", winProbeArgs("from-parent-path"), dir, env)
		managed := runWinLaunch(t, true, "winprobe", winProbeArgs("from-parent-path"), dir, env)
		compareWinProbeRuns(t, "parent path and pathext", base, managed)
		report := managed.report
		if report == nil {
			t.Fatal("managed probe produced no report")
		}
		wantExe := filepath.Join(parentDir, "winprobe.exe")
		if !strings.EqualFold(filepath.Clean(report.Executable), filepath.Clean(wantExe)) {
			t.Fatalf("selected image = %q; want parent PATH image %q", report.Executable, wantExe)
		}
		if got := envValues(report.Env, "PATH"); len(got) != 1 || !strings.EqualFold(filepath.Clean(got[0]), filepath.Clean(childDir)) {
			t.Fatalf("child PATH = %q; want [%q]", got, childDir)
		}
		if got := envValues(report.Env, "PATHEXT"); len(got) != 1 || got[0] != ".CMD" {
			t.Fatalf("child PATHEXT = %q; want [.CMD]", got)
		}
	})

	t.Run("errdot", func(t *testing.T) {
		cwd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		relDir, err := filepath.Rel(cwd, dir)
		if err != nil {
			t.Fatal(err)
		}
		copyWinExecutable(t, exe, filepath.Join(dir, "winprobe.exe"))
		t.Setenv("GODEBUG", "execerrdot=1")
		t.Setenv("PATH", relDir)
		t.Setenv("PATHEXT", ".EXE")
		env := winProbeEnv(0, "PATH="+relDir)
		for _, managed := range []bool{false, true} {
			run := runWinLaunch(t, managed, "winprobe", winProbeArgs(), cwd, env)
			if run.started {
				t.Fatalf("managed=%v started relative PATH candidate", managed)
			}
			if !errors.Is(run.startErr, exec.ErrDot) {
				t.Fatalf("managed=%v start error = %v; want ErrDot", managed, run.startErr)
			}
			if len(run.stdout) != 0 || run.report != nil {
				t.Fatalf("managed=%v ran a process after ErrDot", managed)
			}
		}
	})

	t.Run("relative executable paths", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "work root")
		sub := filepath.Join(root, "sub dir")
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		copyWinExecutable(t, exe, filepath.Join(sub, "relprobe.exe"))
		copyWinExecutable(t, exe, filepath.Join(sub, "plainprobe.exe"))
		t.Setenv("PATHEXT", ".EXE;.CMD")
		env := winProbeEnv(0)
		cases := []struct {
			name    string
			command string
			want    string
		}{
			{"with extension", `sub dir\relprobe.exe`, filepath.Join(sub, "relprobe.exe")},
			{"without extension", `sub dir\plainprobe`, filepath.Join(sub, "plainprobe.exe")},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				base := runWinLaunch(t, false, tc.command, winProbeArgs("relative"), root, env)
				managed := runWinLaunch(t, true, tc.command, winProbeArgs("relative"), root, env)
				compareWinProbeRuns(t, tc.name, base, managed)
				report := managed.report
				if report == nil {
					t.Fatal("managed probe produced no report")
				}
				if !strings.EqualFold(filepath.Clean(report.Executable), filepath.Clean(tc.want)) {
					t.Fatalf("selected image = %q; want %q", report.Executable, tc.want)
				}
				if !strings.EqualFold(filepath.Clean(report.CWD), filepath.Clean(root)) {
					t.Fatalf("cwd = %q; want %q", report.CWD, root)
				}
			})
		}
	})

	t.Run("nul rejection", func(t *testing.T) {
		dir := t.TempDir()
		cases := []struct {
			name string
			args []string
			env  []string
		}{
			{"argument", append(winProbeArgs(), "bad\x00arg"), winProbeEnv(0)},
			{"environment value", winProbeArgs(), append(winProbeEnv(0), "PSI_MCP_BAD=before\x00after")},
			{"environment name", winProbeArgs(), append(winProbeEnv(0), "BAD\x00NAME=value")},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				managed := runWinLaunch(t, true, exe, tc.args, dir, tc.env)
				if managed.started || managed.startErr == nil {
					t.Fatalf("managed started=%v err=%v; want no process", managed.started, managed.startErr)
				}
				if class := ErrorClass(managed.startErr); class != "stdio-launch" {
					t.Fatalf("NUL error class = %q; want stdio-launch (%v)", class, managed.startErr)
				}
				if len(managed.stdout) != 0 || managed.report != nil {
					t.Fatal("process ran despite the invalid NUL input")
				}
			})
		}
	})

	t.Run("batch outcomes", func(t *testing.T) {
		dir := t.TempDir()
		for _, ext := range []string{".cmd", ".bat"} {
			t.Run(ext, func(t *testing.T) {
				path := filepath.Join(dir, "harmless"+ext)
				if err := os.WriteFile(path, []byte("@echo off\r\nexit /b 0\r\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				env := winProbeEnv(0)
				base := runWinLaunch(t, false, path, nil, dir, env)
				managed := runWinLaunch(t, true, path, nil, dir, env)
				if base.started != managed.started {
					t.Fatalf("batch %s started baseline=%v managed=%v; stop for a launch policy decision", ext, base.started, managed.started)
				}
				if base.started {
					baseExit := winWaitResult(base.waitErr)
					managedExit := winWaitResult(managed.waitErr)
					if !baseExit.exited || !managedExit.exited || baseExit.clean != managedExit.clean || baseExit.code != managedExit.code {
						t.Fatalf("batch %s exit baseline=%+v managed=%+v", ext, baseExit, managedExit)
					}
				} else if class := ErrorClass(managed.startErr); class != "stdio-launch" {
					t.Fatalf("batch %s start error class = %q; want stdio-launch (%v)", ext, class, managed.startErr)
				}
			})
		}
	})

	t.Run("path helpers", func(t *testing.T) {
		dir := t.TempDir()
		drive := filepath.VolumeName(dir)
		if len(drive) != 2 || drive[1] != ':' {
			t.Fatalf("unexpected drive for temporary directory: %q", drive)
		}
		d, err := windows.FullPath(dir)
		if err != nil {
			t.Fatal(err)
		}
		same, err := joinStdioExeDirAndFName(dir, drive+`relative\probe.exe`)
		if err != nil {
			t.Fatal(err)
		}
		wantSame, err := windows.FullPath(d + `\relative\probe.exe`)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.EqualFold(filepath.Clean(same), filepath.Clean(wantSame)) {
			t.Fatalf("same-drive relative path = %q; want %q", same, wantSame)
		}
		rootRel, err := joinStdioExeDirAndFName(dir, `\probe-root.exe`)
		if err != nil {
			t.Fatal(err)
		}
		wantRoot := drive + `\probe-root.exe`
		if !strings.EqualFold(filepath.Clean(rootRel), filepath.Clean(wantRoot)) {
			t.Fatalf("root-relative path = %q; want %q", rootRel, wantRoot)
		}
		otherDrive := "D:"
		if strings.EqualFold(drive, otherDrive) {
			otherDrive = "C:"
		}
		other, err := joinStdioExeDirAndFName(dir, otherDrive+`relative\probe.exe`)
		wantOther, wantErr := windows.FullPath(otherDrive + `relative\probe.exe`)
		if (err == nil) != (wantErr == nil) || (err == nil && !strings.EqualFold(filepath.Clean(other), filepath.Clean(wantOther))) {
			t.Fatalf("different-drive relative path = %q, %v; want %q, %v", other, err, wantOther, wantErr)
		}
		unc := `\\server\share\path\probe.exe`
		gotUNC, err := joinStdioExeDirAndFName(dir, unc)
		if err != nil || gotUNC != unc {
			t.Fatalf("UNC executable path = %q, %v; want %q", gotUNC, err, unc)
		}
		if _, err := normalizeStdioDir(`\\server\share\dir`); err == nil {
			t.Fatal("UNC directory unexpectedly accepted for a relative executable path")
		}
	})
}

type winSelectObservedContext struct {
	context.Context
	entered chan struct{}
	once    sync.Once
}

func (c *winSelectObservedContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.entered) })
	return c.Context.Done()
}

func TestWinMCPLifetime(t *testing.T) {
	t.Run("graceful EOF and launcher first exit", func(t *testing.T) {
		f := newWinTreeFixture(t)
		env := f.env("leader")
		env[winTreeEOFExitEnv] = "1"
		transport := newStdioTransport(Server{
			Command: f.exe,
			Args:    []string{"-test.run=^TestWinMCPTreeHelper$"},
			Env:     env,
		}, t.TempDir())
		connection, err := transport.Connect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		stdio := connection.(*stdioConnection)
		t.Cleanup(func() { _ = stdio.Close() })

		f.startControl()
		f.acceptReady()
		f.openHandles()
		f.requireLive(winTreeRoles...)

		stdio.closeStdin()
		select {
		case <-stdio.done:
		case <-time.After(winTreeWait):
			t.Fatal("leader did not exit after direct stdin close")
		}
		stdio.waitMu.Lock()
		waitErr := stdio.waitErr
		stdio.waitMu.Unlock()
		if waitErr != nil {
			t.Fatalf("leader exit after stdin EOF = %v; want clean exit", waitErr)
		}
		for _, role := range []string{"leader", "child", "grandchild"} {
			f.requireDead(role)
		}
		f.requireLive("control")
		f.ping("control")
	})

	t.Run("Read cancellation", func(t *testing.T) {
		f := newWinTreeFixture(t)
		transport := newStdioTransport(Server{
			Command: f.exe,
			Args:    []string{"-test.run=^TestWinMCPTreeHelper$"},
			Env:     f.env("leader"),
		}, t.TempDir())
		connection, err := transport.Connect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		stdio := connection.(*stdioConnection)
		t.Cleanup(func() { _ = stdio.Close() })

		f.startControl()
		f.acceptReady()
		f.openHandles()
		f.requireLive(winTreeRoles...)

		baseCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		observed := &winSelectObservedContext{Context: baseCtx, entered: make(chan struct{})}
		readDone := make(chan error, 1)
		go func() {
			_, err := connection.Read(observed)
			readDone <- err
		}()
		select {
		case <-observed.entered:
		case <-time.After(winTreeWait):
			t.Fatal("pending Read never reached its context select")
		}
		cancel()
		select {
		case err := <-readDone:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled Read = %v; want context.Canceled", err)
			}
		case <-time.After(winTreeWait):
			t.Fatal("canceled Read did not return")
		}
		for _, role := range []string{"leader", "child", "grandchild"} {
			f.requireDead(role)
		}
		f.requireLive("control")
		f.ping("control")
		if !stdio.closed.Load() {
			t.Fatal("Read cancellation did not abort the connection")
		}
	})

	t.Run("last handle close", func(t *testing.T) {
		f := newWinTreeFixture(t)
		f.startControl()

		worker := exec.Command(f.exe, "-test.run=^TestWinMCPTreeHelper$")
		worker.Env = mergeEnvironment([]string{}, f.env("worker"))
		devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer devNull.Close()
		worker.Stdin, worker.Stdout, worker.Stderr = devNull, devNull, devNull
		if err := worker.Start(); err != nil {
			t.Fatal(err)
		}
		workerPID := uint32(worker.Process.Pid)
		workerHandle, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, workerPID)
		if err != nil {
			_ = worker.Process.Kill()
			_ = worker.Wait()
			t.Fatal(err)
		}
		workerReaped := false
		t.Cleanup(func() {
			if !workerReaped && workerHandle != 0 {
				_ = windows.TerminateProcess(workerHandle, 1)
			}
			if workerHandle != 0 {
				_, _ = windows.WaitForSingleObject(workerHandle, uint32(winTreeCleanupWait/time.Millisecond))
				_ = windows.CloseHandle(workerHandle)
				workerHandle = 0
			}
			if !workerReaped {
				_ = worker.Wait()
				workerReaped = true
			}
		})
		if got, err := windows.GetProcessId(workerHandle); err != nil || got != workerPID {
			t.Fatalf("worker handle identity = %d, %v; want PID %d", got, err, workerPID)
		}
		image, err := winTreeProcessImage(workerHandle)
		if err != nil {
			t.Fatalf("worker process image: %v", err)
		}
		if !strings.EqualFold(filepath.Clean(image), filepath.Clean(f.exe)) {
			t.Fatalf("worker process image = %q; want %q", image, f.exe)
		}

		f.acceptReady()
		f.openHandles()
		f.requireLive(winTreeRoles...)
		for _, role := range winTreeRoles {
			f.ping(role)
		}

		if err := windows.TerminateProcess(workerHandle, 1); err != nil {
			t.Fatalf("terminate worker: %v", err)
		}
		event, err := windows.WaitForSingleObject(workerHandle, uint32(winTreeWait/time.Millisecond))
		if err != nil || event != windows.WAIT_OBJECT_0 {
			t.Fatalf("worker wait = %#x, %v; want WAIT_OBJECT_0", event, err)
		}
		_ = worker.Wait()
		workerReaped = true

		for _, role := range []string{"leader", "child", "grandchild"} {
			f.requireDead(role)
		}
		f.requireLive("control")
		f.ping("control")
	})
}

func TestWinMCPReplyHelper(t *testing.T) {
	if os.Getenv(winReplyHelperEnv) != "1" || flag.Lookup("test.run").Value.String() != "^TestWinMCPReplyHelper$" {
		return
	}
	server := sdk.NewServer(&sdk.Implementation{Name: "reply-fixture", Version: "1"}, nil)
	server.AddTool(sdkTool("hang", "Hold reply until released", map[string]any{"type": "object"}), func(_ context.Context, _ *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		control := os.Getenv(winReplyControlEnv)
		conn, err := net.DialTimeout("tcp4", control, 5*time.Second)
		if err != nil {
			return nil, err
		}
		defer conn.Close()
		if _, err := conn.Write([]byte("entered\n")); err != nil {
			return nil, err
		}
		reader := bufio.NewReader(conn)
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(line) != "release" {
			return nil, errors.New("unexpected release signal")
		}
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "released"}}}, nil
	})
	server.AddTool(sdkTool("echo", "Echo", map[string]any{"type": "object"}), func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		var args struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			return nil, err
		}
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: args.Text}}}, nil
	})
	if err := server.Run(context.Background(), &sdk.StdioTransport{}); err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

type winReplyWriteTransport struct {
	sdk.Transport
	wrote chan<- struct{}
}

func (t *winReplyWriteTransport) Connect(ctx context.Context) (sdk.Connection, error) {
	conn, err := t.Transport.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &winReplyWriteConnection{Connection: conn, wrote: t.wrote}, nil
}

type winReplyWriteConnection struct {
	sdk.Connection
	wrote chan<- struct{}
}

func (c *winReplyWriteConnection) Write(ctx context.Context, message jsonrpc.Message) error {
	err := c.Connection.Write(ctx, message)
	if err == nil {
		if request, ok := message.(*jsonrpc.Request); ok && request.Method == "tools/call" {
			select {
			case c.wrote <- struct{}{}:
			default:
			}
		}
	}
	return err
}

func TestWinMCPReplyCancellation(t *testing.T) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	transport := newStdioTransport(Server{
		Command: os.Args[0],
		Args:    []string{"-test.run=^TestWinMCPReplyHelper$"},
		Env: map[string]string{
			winReplyHelperEnv:  "1",
			winReplyControlEnv: listener.Addr().String(),
		},
	}, t.TempDir())
	wrote := make(chan struct{}, 4)
	client := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, &sdk.ClientOptions{
		Capabilities:   &sdk.ClientCapabilities{},
		MultiRoundTrip: &sdk.MultiRoundTripOptions{Disabled: true},
	})
	session, err := client.Connect(context.Background(), &winReplyWriteTransport{Transport: transport, wrote: wrote}, &sdk.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })

	callCtx, cancelCall := context.WithCancel(context.Background())
	defer cancelCall()
	callDone := make(chan error, 1)
	go func() {
		_, err := session.CallTool(callCtx, &sdk.CallToolParams{Name: "hang"})
		callDone <- err
	}()
	select {
	case <-wrote:
	case <-time.After(winTreeWait):
		t.Fatal("tools/call write did not complete")
	}
	if err := listener.SetDeadline(time.Now().Add(winTreeWait)); err != nil {
		t.Fatal(err)
	}
	controlConn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = controlConn.Close() })
	if err := controlConn.SetDeadline(time.Now().Add(winTreeWait)); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(controlConn)
	line, err := reader.ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "entered" {
		t.Fatalf("handler entry signal = %q, %v", line, err)
	}
	select {
	case err := <-callDone:
		t.Fatalf("gated call returned before cancellation: %v", err)
	default:
	}
	cancelCall()
	select {
	case err := <-callDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled CallTool = %v; want context.Canceled", err)
		}
	case <-time.After(winTreeWait):
		t.Fatal("caller cancellation waited for the gated handler")
	}
	if _, err := io.WriteString(controlConn, "release\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, controlConn); err != nil {
		t.Fatal(err)
	}
	echoCtx, cancelEcho := context.WithTimeout(context.Background(), winTreeWait)
	defer cancelEcho()
	result, err := session.CallTool(echoCtx, &sdk.CallToolParams{Name: "echo", Arguments: map[string]any{"text": "still responsive"}})
	if err != nil {
		t.Fatal(err)
	}
	if result == nil || result.IsError || len(result.Content) != 1 {
		t.Fatalf("echo result = %+v", result)
	}
	text, ok := result.Content[0].(*sdk.TextContent)
	if !ok || text.Text != "still responsive" {
		t.Fatalf("echo content = %#v", result.Content)
	}
}

func waitWinManager(t *testing.T, manager *Manager) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		manager.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(winTreeWait):
		t.Fatal("manager workers did not complete after Stop")
	}
}

func waitWinReloadSnapshot(t *testing.T, manager *Manager, previous uint64) *Snapshot {
	t.Helper()
	timer := time.NewTimer(winTreeWait)
	defer timer.Stop()
	for {
		snapshot := manager.Snapshot()
		_, hasRoute := snapshot.Find("mcp__fixture__echo")
		if snapshot.Revision > previous && snapshot.ConfigLoaded && !hasRoute && len(snapshot.Tools) == 0 {
			return snapshot
		}
		select {
		case <-manager.snapshotChange:
		case <-timer.C:
			t.Fatalf("reload never published a newer snapshot without the route: revision=%d servers=%+v tools=%d", snapshot.Revision, snapshot.Servers, len(snapshot.Tools))
		}
	}
}

func TestWinMCPReload(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("removed server tree exits before Stop", func(t *testing.T) {
		f := newWinTreeFixture(t)
		dir := t.TempDir()
		path := filepath.Join(dir, "mcp.json")
		env := f.env("leader")
		env[winTreeServeEnv] = "1"
		writeSettledConfig(t, path, map[string]any{
			"fixture": map[string]any{
				"command":  exe,
				"args":     []string{"-test.run=^TestWinMCPTreeHelper$"},
				"env":      env,
				"timeout":  60,
				"exposure": "direct",
			},
		})
		manager := NewManager(Options{Input: Input{UserPath: path, Cwd: dir}})
		t.Cleanup(func() {
			manager.Stop()
			manager.Wait()
		})
		f.startControl()
		manager.Start()
		f.acceptReady()
		ctx, cancel := context.WithTimeout(context.Background(), winTreeWait)
		snapshot, settled := manager.WaitSettled(ctx)
		cancel()
		if !settled {
			t.Fatalf("fixture manager did not settle: %+v", manager.Snapshot())
		}
		f.openHandles()
		f.requireLive(winTreeRoles...)
		oldTool, ok := snapshot.Find("mcp__fixture__echo")
		if !ok {
			t.Fatalf("initial snapshot lacks echo route: %+v", snapshot.Tools)
		}
		result := manager.Call(context.Background(), oldTool, tools.Invocation{
			Name:      oldTool.Name,
			Arguments: map[string]any{"text": "old tree reply"},
		})
		if result.IsError || len(result.Content) != 1 || result.Content[0].Text != "old tree reply" {
			t.Fatalf("initial echo = %+v", result)
		}

		writeSettledConfig(t, path, map[string]any{})
		manager.Reload(Input{UserPath: path, Cwd: dir})
		waitWinReloadSnapshot(t, manager, snapshot.Revision)
		stale := manager.Call(context.Background(), oldTool, tools.Invocation{
			Name:      oldTool.Name,
			Arguments: map[string]any{"text": "stale"},
		})
		if !stale.IsError || len(stale.Content) == 0 || !strings.Contains(stale.Content[0].Text, "(stale)") {
			t.Fatalf("captured route after reload = %+v; want stale error", stale)
		}
		for _, role := range []string{"leader", "child", "grandchild"} {
			f.requireDead(role)
		}
		f.requireLive("control")
		f.ping("control")

		manager.Stop()
		waitWinManager(t, manager)
	})

	t.Run("initialize wait cancelled by Stop", func(t *testing.T) {
		f := newWinTreeFixture(t)
		dir := t.TempDir()
		path := filepath.Join(dir, "mcp.json")
		env := f.env("leader")
		env[winTreeHangEnv] = "1"
		writeSettledConfig(t, path, map[string]any{
			"fixture": map[string]any{
				"command":  exe,
				"args":     []string{"-test.run=^TestWinMCPTreeHelper$"},
				"env":      env,
				"timeout":  60,
				"exposure": "direct",
			},
		})
		manager := NewManager(Options{Input: Input{UserPath: path, Cwd: dir}})
		t.Cleanup(func() {
			manager.Stop()
			manager.Wait()
		})
		f.startControl()
		manager.Start()
		f.acceptReady()
		f.openHandles()
		f.waitControlEvent("leader", "initialize")
		f.requireLive(winTreeRoles...)
		snapshot := manager.Snapshot()
		if _, ok := snapshot.Find("mcp__fixture__echo"); ok || len(snapshot.Tools) != 0 {
			t.Fatalf("route published before initialize reply: %+v", snapshot.Tools)
		}
		if len(snapshot.Servers) != 1 || snapshot.Servers[0].State != serverStateConnecting {
			t.Fatalf("hanging server status = %+v; want connecting", snapshot.Servers)
		}

		manager.Stop()
		waitWinManager(t, manager)
		if _, ok := manager.Snapshot().Find("mcp__fixture__echo"); ok || len(manager.Snapshot().Tools) != 0 {
			t.Fatal("route remained published after Stop")
		}
		for _, role := range []string{"leader", "child", "grandchild"} {
			f.requireDead(role)
		}
		f.requireLive("control")
		f.ping("control")
	})
}

func TestWinMCPOwnedUTF16GrowthWipesRetiredAllocation(t *testing.T) {
	old := make([]uint16, 0, 2)
	old = appendOwnedUTF16(old, 'a')
	alias := old[:cap(old)]
	// U+1F680 ROCKET requires a surrogate pair, so appending it forces growth.
	got := appendOwnedUTF16(old, '\U0001F680')
	want := []uint16{'a', 0xD83D, 0xDE80}
	if !slices.Equal(got, want) {
		t.Fatalf("grown UTF-16 = %#x; want %#x", got, want)
	}
	for i, unit := range alias {
		if unit != 0 {
			t.Fatalf("old UTF-16 unit %d survived growth: %#x", i, unit)
		}
	}
}

func TestWinMCPFailurePolicy(t *testing.T) {
	event, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		t.Fatalf("create event handle: %v", err)
	}
	defer windows.CloseHandle(event)
	err = configureStdioJob(event)
	if err == nil {
		t.Fatal("configureStdioJob accepted an event handle as a job")
	}
	if got := ErrorClass(err); got != "job-setup" {
		t.Fatalf("configureStdioJob error class = %q, want job-setup", got)
	}
	if retryableSetup(err) {
		t.Fatal("real job-setup error is retryable")
	}
	if retryableSetup(stdioLaunchErr()) {
		t.Fatal("stdio-launch error is retryable")
	}
	sleeps := 0
	manager := NewManager(Options{sleep: func(context.Context, time.Duration) bool {
		sleeps++
		return true
	}})
	t.Cleanup(func() {
		manager.Stop()
		manager.Wait()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if ctx.Err() != nil {
		t.Fatal("retry context is not live")
	}
	if manager.waitDiscoveryRetry(ctx, nil, 0, err) {
		t.Fatal("waitDiscoveryRetry retried a real job-setup error")
	}
	if sleeps != 0 {
		t.Fatalf("waitDiscoveryRetry sleep calls = %d, want 0", sleeps)
	}
}
