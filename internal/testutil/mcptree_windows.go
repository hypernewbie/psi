//go:build windows

package testutil

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	MCPTreeHelperEnv  = "PSI_MCP_TREE_HELPER"
	MCPTreeRunEnv     = "PSI_MCP_TREE_RUN"
	MCPTreeRoleEnv    = "PSI_MCP_TREE_ROLE"
	MCPTreeControlEnv = "PSI_MCP_TREE_CONTROL"

	// MCPTreeHelperTestEnv selects the tagged helper test for a fixture leader
	// when a test binary hosts more than one helper protocol.
	MCPTreeHelperTestEnv = "PSI_MCP_TREE_HELPER_TEST"
	// MCPTreeNullChildStdioEnv makes fixture descendants start with null stdio
	// so only the leader holds the captured output pipe open.
	MCPTreeNullChildStdioEnv = "PSI_MCP_TREE_NULL_CHILD_STDIO"

	// mcpTreeWaitTimeout is WAIT_TIMEOUT from WaitForSingleObject.
	mcpTreeWaitTimeout = 0x00000102
	// mcpTreeWatchdog is the helper's self-exit bound if its controller dies.
	mcpTreeWatchdog = 30 * time.Second
	// mcpTreeWait bounds each deadlock watchdog wait.
	mcpTreeWait = 10 * time.Second
	// mcpTreeCleanupGrace lets helpers exit after their control streams close.
	mcpTreeCleanupGrace = 2 * time.Second
	// mcpTreeCleanupWait bounds fallback termination of a verified survivor.
	mcpTreeCleanupWait = 5 * time.Second
)

// MCPTreeEvent is one fixture control-stream message.
type MCPTreeEvent struct {
	Run       string      `json:"run"`
	Role      string      `json:"role"`
	Event     string      `json:"event"`
	PID       int         `json:"pid"`
	ParentPID int         `json:"parent_pid"`
	Job       *MCPTreeJob `json:"job,omitempty"`
}

// MCPTreeJob is a helper's report of its immediate Windows job.
type MCPTreeJob struct {
	Flags      uint32   `json:"flags"`
	Assigned   uint32   `json:"assigned"`
	Listed     uint32   `json:"listed"`
	PIDs       []uint32 `json:"pids,omitempty"`
	Incomplete bool     `json:"incomplete,omitempty"`
	Error      string   `json:"error,omitempty"`
}

var mcpTreeRoles = []string{"leader", "child", "grandchild", "control"}

// MCPTreeHelperActive reports whether this process was launched as the named
// tree fixture helper by exact selector and marker.
func MCPTreeHelperActive(testName string) bool {
	selector := "^" + testName + "$"
	lookup := flag.Lookup("test.run")
	return os.Getenv(MCPTreeHelperEnv) == "1" && lookup != nil && lookup.Value.String() == selector
}

// RunMCPTreeHelper runs the shared fixture process protocol for the named test.
// The leader optionally runs leader once the control stream is ready. The
// callback is ignored for child, grandchild and control roles.
func RunMCPTreeHelper(t *testing.T, testName string, leader func(net.Conn, MCPTreeEvent) error) {
	if !MCPTreeHelperActive(testName) {
		return
	}
	var withCommands func(net.Conn, MCPTreeEvent, <-chan string) error
	if leader != nil {
		withCommands = func(conn net.Conn, event MCPTreeEvent, _ <-chan string) error {
			return leader(conn, event)
		}
	}
	runMCPTreeHelper(t, testName, withCommands)
}

// RunMCPTreeHelperWithCommands runs the shared fixture protocol and delivers
// non-reserved control lines to leader. The commands channel is closed only by
// process exit; callbacks should select on it and exit explicitly.
func RunMCPTreeHelperWithCommands(t *testing.T, testName string, leader func(net.Conn, MCPTreeEvent, <-chan string) error) {
	if !MCPTreeHelperActive(testName) {
		return
	}
	runMCPTreeHelper(t, testName, leader)
}

func runMCPTreeHelper(t *testing.T, testName string, leader func(net.Conn, MCPTreeEvent, <-chan string) error) {
	watchdog := time.AfterFunc(mcpTreeWatchdog, func() { os.Exit(3) })
	defer watchdog.Stop()

	run := os.Getenv(MCPTreeRunEnv)
	role := os.Getenv(MCPTreeRoleEnv)
	control := os.Getenv(MCPTreeControlEnv)
	if run == "" || role == "" || control == "" {
		os.Exit(2)
	}
	exe, err := os.Executable()
	if err != nil {
		os.Exit(2)
	}
	switch role {
	case "leader":
		if err := startMCPTreeChild(exe, testName, run, control, "child"); err != nil {
			os.Exit(2)
		}
	case "child":
		if err := startMCPTreeChild(exe, testName, run, control, "grandchild"); err != nil {
			os.Exit(2)
		}
	}

	conn, err := net.DialTimeout("tcp4", control, 5*time.Second)
	if err != nil {
		os.Exit(2)
	}
	defer conn.Close()
	encoder := json.NewEncoder(conn)
	event := MCPTreeEvent{Run: run, Role: role, Event: "ready", PID: os.Getpid(), ParentPID: os.Getppid()}
	if err := encoder.Encode(event); err != nil {
		os.Exit(2)
	}
	var commands chan string
	if leader != nil {
		commands = make(chan string, 8)
	}
	go handleMCPTreeControl(conn, encoder, event, commands)
	if role == "leader" && leader != nil {
		if err := leader(conn, event, commands); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	select {}
}

func handleMCPTreeControl(conn net.Conn, encoder *json.Encoder, event MCPTreeEvent, commands chan<- string) {
	scanner := bufio.NewScanner(conn)
	for scanner.Scan() {
		text := scanner.Text()
		switch text {
		case "ping":
			ping := MCPTreeEvent{Run: event.Run, Role: event.Role, Event: "alive", PID: event.PID}
			if err := encoder.Encode(ping); err != nil {
				os.Exit(2)
			}
		case "exit":
			os.Exit(0)
		case "job":
			job := queryMCPTreeJob()
			reply := MCPTreeEvent{Run: event.Run, Role: event.Role, Event: "job", PID: event.PID, Job: &job}
			if err := encoder.Encode(reply); err != nil {
				os.Exit(2)
			}
		default:
			if commands != nil && text != "" {
				commands <- text
			}
		}
	}
	os.Exit(0)
}

// queryMCPTreeJob reports the calling process's immediate job without
// duplicating the job handle (NULL selects the current process's job).
func queryMCPTreeJob() MCPTreeJob {
	return queryMCPTreeJobHandle(0)
}

// queryMCPTreeJobHandle reports the job for jobHandle (zero selects the
// calling process's job). The process list is retried with the reported
// assigned count because QueryInformationJobObject returns ERROR_MORE_DATA
// when the fixed initial buffer is too small.
func queryMCPTreeJobHandle(jobHandle windows.Handle) MCPTreeJob {
	var job MCPTreeJob
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	var pinner runtime.Pinner
	pinner.Pin(&limits)
	var returned uint32
	err := windows.QueryInformationJobObject(
		jobHandle,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)),
		uint32(unsafe.Sizeof(limits)),
		&returned,
	)
	runtime.KeepAlive(&limits)
	pinner.Unpin()
	if err != nil {
		job.Error = fmt.Sprintf("query immediate job limits: %v", err)
		return job
	}
	job.Flags = limits.BasicLimitInformation.LimitFlags

	const (
		initialSlots = 16
		maxSlots     = 1 << 16
	)
	slots := initialSlots
	for {
		headerSize := uintptr(2 * unsafe.Sizeof(uint32(0)))
		entrySize := unsafe.Sizeof(uintptr(0))
		buf := make([]byte, headerSize+uintptr(slots)*entrySize)
		var listReturned uint32
		err := windows.QueryInformationJobObject(
			jobHandle,
			windows.JobObjectBasicProcessIdList,
			uintptr(unsafe.Pointer(&buf[0])),
			uint32(len(buf)),
			&listReturned,
		)
		runtime.KeepAlive(buf)
		assigned := *(*uint32)(unsafe.Pointer(&buf[0]))
		listed := *(*uint32)(unsafe.Pointer(&buf[unsafe.Sizeof(uint32(0))]))
		job.Assigned = assigned
		job.Listed = listed
		if err != nil && !errors.Is(err, windows.ERROR_MORE_DATA) {
			job.Error = fmt.Sprintf("query immediate job processes: %v", err)
			return job
		}
		if err != nil || assigned > uint32(slots) || listed > uint32(slots) {
			required := assigned
			if required <= uint32(slots) {
				required = uint32(slots) * 2
			}
			if required > maxSlots {
				job.Incomplete = true
				job.Error = "immediate job process list exceeds 65536 entries"
				return job
			}
			slots = int(required)
			continue
		}
		job.PIDs = make([]uint32, 0, listed)
		for i := uint32(0); i < listed; i++ {
			pid := *(*uintptr)(unsafe.Pointer(&buf[headerSize+uintptr(i)*entrySize]))
			job.PIDs = append(job.PIDs, uint32(pid))
		}
		job.Incomplete = job.Listed != job.Assigned || uint32(len(job.PIDs)) != job.Listed
		return job
	}
}

func startMCPTreeChild(exe, testName, run, control, role string) error {
	cmd := exec.Command(exe, "-test.run=^"+testName+"$")
	cmd.Env = mergeMCPTreeEnv(os.Environ(), map[string]string{
		MCPTreeHelperEnv:  "1",
		MCPTreeRunEnv:     run,
		MCPTreeRoleEnv:    role,
		MCPTreeControlEnv: control,
	})
	if os.Getenv(MCPTreeNullChildStdioEnv) != "1" {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	}
	return cmd.Start()
}

func mergeMCPTreeEnv(base []string, overlay map[string]string) []string {
	out := append([]string(nil), base...)
	index := map[string]int{}
	for i, entry := range out {
		if eq := strings.IndexByte(entry, '='); eq >= 0 {
			index[entry[:eq]] = i
		}
	}
	for name, value := range overlay {
		entry := name + "=" + value
		if i, ok := index[name]; ok {
			out[i] = entry
		} else {
			index[name] = len(out)
			out = append(out, entry)
		}
	}
	return out
}

func mcpTreeEnvSlice(env map[string]string) []string {
	names := make([]string, 0, len(env))
	for name := range env {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]string, 0, len(names))
	for _, name := range names {
		out = append(out, name+"="+env[name])
	}
	return out
}

type mcpTreeProc struct {
	role      string
	pid       uint32
	parentPID uint32
	conn      net.Conn
	decoder   *json.Decoder
	handle    windows.Handle
}

// MCPTreeFixture owns one leader/child/grandchild/control fixture set.
type MCPTreeFixture struct {
	t        *testing.T
	run      string
	selector string
	listener *net.TCPListener
	exe      string
	procs    map[string]*mcpTreeProc
	conns    []net.Conn

	controlCmd  *exec.Cmd
	controlWait chan error
}

// NewMCPTreeFixture creates a fixture set whose helpers use testName.
func NewMCPTreeFixture(t *testing.T, testName string) *MCPTreeFixture {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	f := &MCPTreeFixture{
		t:        t,
		run:      mcpTreeRunID(t),
		selector: "^" + testName + "$",
		listener: listener,
		exe:      exe,
		procs:    map[string]*mcpTreeProc{},
	}
	t.Cleanup(f.cleanup)
	return f
}

func mcpTreeRunID(t *testing.T) string {
	t.Helper()
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(raw[:])
}

// Executable returns the test binary that serves the helper roles.
func (f *MCPTreeFixture) Executable() string { return f.exe }

// RunID returns the fixture run identifier.
func (f *MCPTreeFixture) RunID() string { return f.run }

// ParentPID returns the observed parent PID for a fixture role.
func (f *MCPTreeFixture) ParentPID(role string) uint32 {
	f.t.Helper()
	proc := f.procs[role]
	if proc == nil {
		f.t.Fatalf("fixture role %q is not ready", role)
	}
	return proc.parentPID
}

// HelperArgs returns the exact helper test selector arguments.
func (f *MCPTreeFixture) HelperArgs() []string {
	return []string{"-test.run=" + f.selector}
}

// Env returns the fixture environment for one role.
func (f *MCPTreeFixture) Env(role string) map[string]string {
	return map[string]string{
		MCPTreeHelperEnv:  "1",
		MCPTreeRunEnv:     f.run,
		MCPTreeRoleEnv:    role,
		MCPTreeControlEnv: f.listener.Addr().String(),
	}
}

// StartControl launches the separate control helper outside the transport.
func (f *MCPTreeFixture) StartControl() {
	f.t.Helper()
	cmd := exec.Command(f.exe, f.HelperArgs()...)
	cmd.Env = mcpTreeEnvSlice(f.Env("control"))
	if err := cmd.Start(); err != nil {
		f.t.Fatal(err)
	}
	f.controlCmd = cmd
	f.controlWait = make(chan error, 1)
	go func() { f.controlWait <- cmd.Wait() }()
}

// AcceptReady accepts and validates all four helper ready events.
func (f *MCPTreeFixture) AcceptReady() {
	f.t.Helper()
	deadline := time.Now().Add(mcpTreeWait)
	if err := f.listener.SetDeadline(deadline); err != nil {
		f.t.Fatal(err)
	}
	for len(f.procs) < len(mcpTreeRoles) {
		conn, err := f.listener.Accept()
		if err != nil {
			f.t.Fatalf("accept fixture helper: %v", err)
		}
		f.conns = append(f.conns, conn)
		if err := conn.SetDeadline(deadline); err != nil {
			f.t.Fatal(err)
		}
		decoder := json.NewDecoder(conn)
		var event MCPTreeEvent
		if err := decoder.Decode(&event); err != nil {
			f.t.Fatalf("read fixture handshake: %v", err)
		}
		if event.Event != "ready" || event.Run != f.run || event.PID <= 0 {
			f.t.Fatalf("unexpected fixture handshake: %+v", event)
		}
		if _, duplicate := f.procs[event.Role]; duplicate || !validMCPTreeRole(event.Role) {
			f.t.Fatalf("unexpected fixture role: %q", event.Role)
		}
		f.procs[event.Role] = &mcpTreeProc{
			role:      event.Role,
			pid:       uint32(event.PID),
			parentPID: uint32(event.ParentPID),
			conn:      conn,
			decoder:   decoder,
		}
	}
	if got := f.procs["child"].parentPID; got != f.procs["leader"].pid {
		f.t.Fatalf("child parent PID = %d; want leader %d", got, f.procs["leader"].pid)
	}
	if got := f.procs["grandchild"].parentPID; got != f.procs["child"].pid {
		f.t.Fatalf("grandchild parent PID = %d; want child %d", got, f.procs["child"].pid)
	}
	if got := f.procs["control"].parentPID; got != uint32(os.Getpid()) {
		f.t.Fatalf("control parent PID = %d; want test process %d", got, os.Getpid())
	}
}

func validMCPTreeRole(role string) bool {
	for _, candidate := range mcpTreeRoles {
		if role == candidate {
			return true
		}
	}
	return false
}

// OpenHandles opens retained process handles for every helper role.
func (f *MCPTreeFixture) OpenHandles() {
	f.t.Helper()
	access := uint32(windows.SYNCHRONIZE | windows.PROCESS_QUERY_LIMITED_INFORMATION | windows.PROCESS_TERMINATE)
	for _, role := range mcpTreeRoles {
		proc := f.procs[role]
		handle, err := windows.OpenProcess(access, false, proc.pid)
		if err != nil {
			f.t.Fatalf("open %s process handle: %v", role, err)
		}
		proc.handle = handle
		id, err := windows.GetProcessId(handle)
		if err != nil || id != proc.pid {
			f.t.Fatalf("%s handle identity = %d, %v; want PID %d", role, id, err, proc.pid)
		}
		image, err := ProcessImage(handle)
		if err != nil {
			f.t.Fatalf("%s process image: %v", role, err)
		}
		if !strings.EqualFold(filepath.Clean(image), filepath.Clean(f.exe)) {
			f.t.Fatalf("%s process image = %q; want %q", role, image, f.exe)
		}
	}
}

// ProcessImage queries the executable image path for a process handle.
func ProcessImage(handle windows.Handle) (string, error) {
	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(handle, 0, &buf[0], &size); err != nil {
		return "", err
	}
	return windows.UTF16ToString(buf[:size]), nil
}

// PID returns the observed PID for a fixture role.
func (f *MCPTreeFixture) PID(role string) uint32 {
	f.t.Helper()
	proc := f.procs[role]
	if proc == nil {
		f.t.Fatalf("fixture role %q is not ready", role)
	}
	return proc.pid
}

// RequireLive verifies each retained handle has not been signaled.
func (f *MCPTreeFixture) RequireLive(roles ...string) {
	f.t.Helper()
	for _, role := range roles {
		proc := f.procs[role]
		event, err := windows.WaitForSingleObject(proc.handle, 0)
		if err != nil || event != mcpTreeWaitTimeout {
			f.t.Fatalf("%s process is not live: wait=%#x err=%v", role, event, err)
		}
	}
}

// SendControl writes one non-empty control command line to a role. Reserved
// commands (ping, exit, job) are handled by the fixture protocol; other
// commands are delivered to a leader using RunMCPTreeHelperWithCommands.
func (f *MCPTreeFixture) SendControl(role, command string) {
	f.t.Helper()
	proc := f.procs[role]
	if proc == nil {
		f.t.Fatalf("fixture role %q is not ready", role)
	}
	if command == "" || strings.ContainsAny(command, "\r\n") {
		f.t.Fatalf("invalid fixture control command %q", command)
	}
	if err := proc.conn.SetWriteDeadline(time.Now().Add(mcpTreeWait)); err != nil {
		f.t.Fatal(err)
	}
	if _, err := proc.conn.Write([]byte(command + "\n")); err != nil {
		f.t.Fatalf("send %s control command: %v", role, err)
	}
}

// Ping asks one role to reply on its control stream.
func (f *MCPTreeFixture) Ping(role string) {
	f.t.Helper()
	proc := f.procs[role]
	if err := proc.conn.SetDeadline(time.Now().Add(mcpTreeWait)); err != nil {
		f.t.Fatal(err)
	}
	if _, err := proc.conn.Write([]byte("ping\n")); err != nil {
		f.t.Fatalf("ping %s: %v", role, err)
	}
	var event MCPTreeEvent
	if err := proc.decoder.Decode(&event); err != nil {
		f.t.Fatalf("read %s ping reply: %v", role, err)
	}
	if event.Run != f.run || event.Role != role || event.Event != "alive" || event.PID != int(proc.pid) {
		f.t.Fatalf("unexpected %s ping reply: %+v", role, event)
	}
}

// QueryJob asks one role to report its immediate Windows job. The report is
// validated for identity, completeness, and exact counts before return.
func (f *MCPTreeFixture) QueryJob(role string) MCPTreeJob {
	f.t.Helper()
	proc := f.procs[role]
	if proc == nil {
		f.t.Fatalf("fixture role %q is not ready", role)
	}
	if err := proc.conn.SetDeadline(time.Now().Add(mcpTreeWait)); err != nil {
		f.t.Fatal(err)
	}
	if _, err := proc.conn.Write([]byte("job\n")); err != nil {
		f.t.Fatalf("query %s job: %v", role, err)
	}
	var event MCPTreeEvent
	if err := proc.decoder.Decode(&event); err != nil {
		f.t.Fatalf("read %s job report: %v", role, err)
	}
	if event.Run != f.run {
		f.t.Fatalf("job report run mismatch for role %q", role)
	}
	if event.Role != role || event.Event != "job" || event.PID != int(proc.pid) {
		f.t.Fatalf("unexpected %s job report identity: role=%q event=%q pid=%d", role, event.Role, event.Event, event.PID)
	}
	if event.Job == nil {
		f.t.Fatalf("%s job report has no job data", role)
	}
	job := *event.Job
	if job.Error != "" {
		f.t.Fatalf("%s immediate job query failed: %s", role, job.Error)
	}
	if job.Incomplete || job.Assigned != job.Listed || uint32(len(job.PIDs)) != job.Listed {
		f.t.Fatalf("%s immediate job list is incomplete: assigned=%d listed=%d pids=%d", role, job.Assigned, job.Listed, len(job.PIDs))
	}
	return job
}

// Exited reports whether a role's retained process handle is signaled and its
// exit code when it is. A still-live process returns false.
func (f *MCPTreeFixture) Exited(role string) (bool, uint32) {
	f.t.Helper()
	proc := f.procs[role]
	if proc == nil || proc.handle == 0 {
		f.t.Fatalf("fixture role %q has no retained handle", role)
	}
	event, err := windows.WaitForSingleObject(proc.handle, 0)
	if err != nil {
		f.t.Fatalf("%s wait = %#x, %v", role, event, err)
	}
	switch event {
	case windows.WAIT_OBJECT_0:
		var code uint32
		if err := windows.GetExitCodeProcess(proc.handle, &code); err != nil {
			f.t.Fatalf("%s exit code: %v", role, err)
		}
		return true, code
	case uint32(windows.WAIT_TIMEOUT):
		return false, 0
	default:
		f.t.Fatalf("%s unexpected wait result %#x", role, event)
		return false, 0
	}
}

// WaitControlEvent waits for a named control event from one role.
func (f *MCPTreeFixture) WaitControlEvent(role, name string) {
	f.t.Helper()
	proc := f.procs[role]
	if err := proc.conn.SetDeadline(time.Now().Add(mcpTreeWait)); err != nil {
		f.t.Fatal(err)
	}
	var event MCPTreeEvent
	if err := proc.decoder.Decode(&event); err != nil {
		f.t.Fatalf("read %s %s event: %v", role, name, err)
	}
	if event.Run != f.run || event.Role != role || event.Event != name || event.PID != int(proc.pid) {
		f.t.Fatalf("unexpected %s control event: %+v", role, event)
	}
}

// RequireDead requires the retained handle to be signaled within the bound.
func (f *MCPTreeFixture) RequireDead(role string) {
	f.t.Helper()
	proc := f.procs[role]
	event, err := windows.WaitForSingleObject(proc.handle, uint32(mcpTreeWait/time.Millisecond))
	if err != nil || event != windows.WAIT_OBJECT_0 {
		f.t.Fatalf("%s wait = %#x, %v; want WAIT_OBJECT_0", role, event, err)
	}
}

func (f *MCPTreeFixture) cleanup() {
	if f.listener != nil {
		_ = f.listener.Close()
	}
	for _, conn := range f.conns {
		_ = conn.Close()
	}
	for _, role := range mcpTreeRoles {
		proc := f.procs[role]
		if proc == nil || proc.handle == 0 {
			continue
		}
		event, err := windows.WaitForSingleObject(proc.handle, uint32(mcpTreeCleanupGrace/time.Millisecond))
		if err == nil && event == mcpTreeWaitTimeout {
			terminateErr := windows.TerminateProcess(proc.handle, 1)
			event, err = windows.WaitForSingleObject(proc.handle, uint32(mcpTreeCleanupWait/time.Millisecond))
			if err == nil && event == windows.WAIT_OBJECT_0 {
				err = nil
			} else if terminateErr != nil {
				f.t.Errorf("terminate %s fixture helper: %v", role, terminateErr)
			}
		}
		if err != nil || event != windows.WAIT_OBJECT_0 {
			f.t.Errorf("%s fixture helper survived teardown: wait=%#x err=%v", role, event, err)
		}
		_ = windows.CloseHandle(proc.handle)
		proc.handle = 0
	}
	if f.controlWait != nil {
		select {
		case <-f.controlWait:
		case <-time.After(5 * time.Second):
			f.t.Errorf("control fixture process was not reaped")
		}
	}
}
