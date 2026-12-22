//go:build windows

package testutil

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

const (
	MCPTreeHelperEnv  = "PSI_MCP_TREE_HELPER"
	MCPTreeRunEnv     = "PSI_MCP_TREE_RUN"
	MCPTreeRoleEnv    = "PSI_MCP_TREE_ROLE"
	MCPTreeControlEnv = "PSI_MCP_TREE_CONTROL"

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
	Run       string `json:"run"`
	Role      string `json:"role"`
	Event     string `json:"event"`
	PID       int    `json:"pid"`
	ParentPID int    `json:"parent_pid"`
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
	go handleMCPTreeControl(conn, encoder, event)
	if role == "leader" && leader != nil {
		if err := leader(conn, event); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	select {}
}

func handleMCPTreeControl(conn net.Conn, encoder *json.Encoder, event MCPTreeEvent) {
	commands := bufio.NewScanner(conn)
	for commands.Scan() {
		switch commands.Text() {
		case "ping":
			ping := MCPTreeEvent{Run: event.Run, Role: event.Role, Event: "alive", PID: event.PID}
			if err := encoder.Encode(ping); err != nil {
				os.Exit(2)
			}
		case "exit":
			os.Exit(0)
		}
	}
	os.Exit(0)
}

func startMCPTreeChild(exe, testName, run, control, role string) error {
	cmd := exec.Command(exe, "-test.run=^"+testName+"$")
	cmd.Env = mergeMCPTreeEnv(os.Environ(), map[string]string{
		MCPTreeHelperEnv:  "1",
		MCPTreeRunEnv:     run,
		MCPTreeRoleEnv:    role,
		MCPTreeControlEnv: control,
	})
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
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
