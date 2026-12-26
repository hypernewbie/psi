//go:build windows && acceptance

package app

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/mcp"
	"github.com/hypernewbie/psi/internal/testutil"
	"github.com/hypernewbie/psi/internal/tools"
)

const (
	winMCPJobWorkerEnv      = "PSI_MCP_JOB_WORKER"
	winMCPJobControlEnv     = "PSI_MCP_JOB_CONTROL"
	winMCPJobWorkerSelector = "^TestWinMCPJobWorker$"

	winMCPJobArgSentinel    = "argument-sentinel-job"
	winMCPJobEnvSentinel    = "environment-sentinel-job"
	winMCPJobURLSentinel    = "url-sentinel-job"
	winMCPJobHeaderSentinel = "header-sentinel-job"

	winMCPJobOutcomeReady    = "ready-tree-exited"
	winMCPJobOutcomeRejected = "launch-rejected-chat-ok"

	winMCPJobShellHelperTest = "TestWinMCPJobShellHelper"
)

type winMCPJobEvent struct {
	Event   string `json:"event"`
	PID     int    `json:"pid,omitempty"`
	Outcome string `json:"outcome,omitempty"`
}

type winMCPJobControl struct {
	conn    net.Conn
	encoder *json.Encoder
	reader  *bufio.Reader
}

func (c *winMCPJobControl) send(t *testing.T, event winMCPJobEvent) {
	t.Helper()
	if err := c.encoder.Encode(event); err != nil {
		t.Fatalf("send worker event %q: %v", event.Event, err)
	}
}

func (c *winMCPJobControl) expect(t *testing.T, want string) {
	t.Helper()
	line, err := c.reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read worker command %q: %v", want, err)
	}
	if got := strings.TrimSpace(line); got != want {
		t.Fatalf("worker command = %q, want %q", got, want)
	}
}

// TestWinMCPJobWorker is the isolated application process controlled by
// TestWinMCPJobRejection. It connects to the parent's gate before creating a
// runtime and starting MCP, so the parent can assign it to an outer job first.
func TestWinMCPJobWorker(t *testing.T) {
	selector := flag.Lookup("test.run")
	if os.Getenv(winMCPJobWorkerEnv) != "1" || selector == nil || selector.Value.String() != winMCPJobWorkerSelector {
		return
	}
	conn, err := net.DialTimeout("tcp4", os.Getenv(winMCPJobControlEnv), 5*time.Second)
	if err != nil {
		t.Fatalf("connect job control: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	control := &winMCPJobControl{conn: conn, encoder: json.NewEncoder(conn), reader: bufio.NewReader(conn)}
	control.send(t, winMCPJobEvent{Event: "started", PID: os.Getpid()})
	control.expect(t, "release")
	outcome := runWinMCPJobScenario(t)
	control.send(t, winMCPJobEvent{Event: "pass", Outcome: outcome})
	control.expect(t, "exit")
}

func runWinMCPJobScenario(t *testing.T) string {
	t.Helper()
	r := testRuntime(t)
	healthy, healthyRequests := mcpListHTTPServer(t)
	blocked := testutil.NewMCPTreeFixture(t, winMCPListTreeHelper)
	blockedEnv := blocked.Env("leader")
	blockedEnv["PSI_MCP_JOB_TOKEN"] = winMCPJobEnvSentinel
	healthyURL := healthy.URL + "?token=" + winMCPJobURLSentinel
	writeMCPListConfig(t, r.mcpInput().UserPath, map[string]any{
		"blocked": map[string]any{
			"command":  blocked.Executable(),
			"args":     append(blocked.HelperArgs(), winMCPJobArgSentinel),
			"env":      blockedEnv,
			"timeout":  60,
			"exposure": "direct",
		},
		"healthy": map[string]any{
			"url":      healthyURL,
			"headers":  map[string]string{"X-Token": winMCPJobHeaderSentinel},
			"timeout":  10,
			"exposure": "direct",
		},
	})
	r.startMCP()
	manager := r.mcpManager()
	t.Cleanup(func() {
		r.stopMCP()
		r.waitMCP(5 * time.Second)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	snapshot, settled := manager.WaitSettled(ctx)
	cancel()
	if !settled {
		t.Fatalf("job worker manager did not settle: %+v", snapshot.Servers)
	}
	blockedStatus := winMCPServerStatus(t, snapshot, "blocked")
	healthyStatus := winMCPServerStatus(t, snapshot, "healthy")
	switch {
	case blockedStatus.State == "ready" && healthyStatus.State == "ready":
		return runWinMCPJobReadyScenario(t, r, manager, snapshot, blocked)
	case blockedStatus.State == "failed" && blockedStatus.ErrorClass == "stdio-launch" && healthyStatus.State == "ready":
		runWinMCPJobRejectedScenario(t, r, manager, snapshot, blocked, healthyURL, healthyRequests)
		return winMCPJobOutcomeRejected
	default:
		t.Fatalf("unexpected job worker server states: blocked=%+v healthy=%+v", blockedStatus, healthyStatus)
		return ""
	}
}

func winMCPServerStatus(t *testing.T, snapshot *mcp.Snapshot, name string) mcp.ServerStatus {
	t.Helper()
	for _, status := range snapshot.Servers {
		if status.Name == name {
			return status
		}
	}
	t.Fatalf("server %q missing from snapshot: %+v", name, snapshot.Servers)
	return mcp.ServerStatus{}
}

func runWinMCPJobReadyScenario(t *testing.T, r *runtime, manager *mcp.Manager, snapshot *mcp.Snapshot, blocked *testutil.MCPTreeFixture) string {
	t.Helper()
	echo, ok := snapshot.Find("mcp__blocked__echo")
	if !ok {
		t.Fatalf("ready job worker lacks blocked echo route: %+v", snapshot.Tools)
	}
	if _, ok := snapshot.Find("mcp__healthy__echo"); !ok {
		t.Fatalf("ready job worker lacks healthy echo route: %+v", snapshot.Tools)
	}
	blocked.StartControl()
	blocked.AcceptReady()
	blocked.OpenHandles()
	roles := []string{"leader", "child", "grandchild", "control"}
	blocked.RequireLive(roles...)
	for _, role := range roles {
		blocked.Ping(role)
	}
	checkWinMCPJobShell(t, true)
	result := manager.Call(context.Background(), echo, tools.Invocation{Name: echo.Name})
	if result.IsError || len(result.Content) != 1 || result.Content[0].Text != "ok" {
		t.Fatalf("blocked echo = %+v", result)
	}

	r.stopMCP()
	waitManager(t, manager, 10*time.Second)
	for _, role := range []string{"leader", "child", "grandchild"} {
		blocked.RequireDead(role)
	}
	blocked.RequireLive("control")
	blocked.Ping("control")
	return winMCPJobOutcomeReady
}

func runWinMCPJobRejectedScenario(t *testing.T, r *runtime, manager *mcp.Manager, snapshot *mcp.Snapshot, blocked *testutil.MCPTreeFixture, healthyURL string, healthyRequests *atomic.Int32) {
	t.Helper()
	if _, ok := snapshot.Find("mcp__blocked__echo"); ok {
		t.Fatalf("failed stdio launch exposed a tool route: %+v", snapshot.Tools)
	}
	healthyEcho, ok := snapshot.Find("mcp__healthy__echo")
	if !ok {
		t.Fatalf("healthy route missing beside failed stdio launch: %+v", snapshot.Tools)
	}
	checkWinMCPJobShell(t, false)
	output := mcpCommandOutput(t, r)
	blockedRow := requireMCPHealthRow(t, output, "user", "blocked", "stdio", "failed")
	if !strings.Contains(blockedRow, "(stdio-launch)") {
		t.Fatalf("blocked status lacks (stdio-launch): %q\n%s", blockedRow, output)
	}
	requireMCPHealthRow(t, output, "user", "healthy", "http", "ready")
	helperEnv := blocked.Env("leader")
	leakedInputs := append([]string{
		blocked.Executable(), healthyURL,
		winMCPJobArgSentinel, winMCPJobEnvSentinel, winMCPJobURLSentinel, winMCPJobHeaderSentinel,
		helperEnv[testutil.MCPTreeRunEnv], helperEnv[testutil.MCPTreeControlEnv],
	}, blocked.HelperArgs()...)
	for _, value := range leakedInputs {
		if value != "" && strings.Contains(output, value) {
			t.Fatalf("status leaked server input %q:\n%s", value, output)
		}
	}

	before := healthyRequests.Load()
	echoResult := manager.Call(context.Background(), healthyEcho, tools.Invocation{Name: healthyEcho.Name})
	if echoResult.IsError || len(echoResult.Content) != 1 || echoResult.Content[0].Text != "ok" {
		t.Fatalf("healthy echo = %+v", echoResult)
	}
	if healthyRequests.Load() <= before {
		t.Fatal("healthy echo did not reach mcpListHTTPServer")
	}

	var gotChatAuth atomic.Bool
	var chatRequests atomic.Int64
	chatServer := newOptionalKeyServer(t, &gotChatAuth, &chatRequests)
	r.models = writeOptionalKeyModels(t, r.agentDir, chatServer.URL+"/v1", "")
	if err := r.configure(config.StartupOverrides{Provider: "local-openai", Model: "qwen2.5-coder", Thinking: "off"}); err != nil {
		t.Fatal(err)
	}
	runner, log := optionalKeyRPCRunner(t, r)
	log.notify = make(chan struct{}, 1)
	resp := runner.handle(rpcCommand{ID: strptr("blocked-job-chat"), Type: "prompt", Message: "Reply with OK only."})
	if resp == nil || !resp.Success {
		t.Fatalf("chat prompt response = %+v", resp)
	}
	objects := log.waitObjects(t, "agent_settled", func(objects []map[string]any) bool {
		return len(objects) > 0 && objects[len(objects)-1]["type"] == "agent_settled"
	})
	var text strings.Builder
	for _, object := range objects {
		if object["type"] != "message_update" {
			continue
		}
		event, _ := object["assistantMessageEvent"].(map[string]any)
		if event["type"] != "text_delta" {
			continue
		}
		delta, _ := event["delta"].(string)
		if delta != "" {
			text.WriteString(delta)
		}
	}
	if strings.TrimSpace(text.String()) != "keyless" {
		t.Fatalf("chat text = %q in %v", text.String(), objects)
	}
	settled := objects[len(objects)-1]
	if settled["type"] != "agent_settled" || settled["aborted"] != false {
		t.Fatalf("chat settlement = %v", settled)
	}
	if chatRequests.Load() != 1 {
		t.Fatalf("chat requests = %d, want one", chatRequests.Load())
	}
	if gotChatAuth.Load() {
		t.Fatal("keyless chat request carried an Authorization field")
	}
	after := manager.Snapshot()
	if _, ok := after.Find("mcp__blocked__echo"); ok {
		t.Fatalf("failed stdio route appeared during chat: %+v", after.Tools)
	}
	if status := winMCPServerStatus(t, after, "blocked"); status.State != "failed" || status.ErrorClass != "stdio-launch" {
		t.Fatalf("blocked server changed during chat: %+v", status)
	}
	r.stopMCP()
	waitManager(t, manager, 10*time.Second)
}

type winMCPJobLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *winMCPJobLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *winMCPJobLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// TestWinMCPJobShellHelper is the exact-selector helper used as a synthetic
// shell. It prints the fresh marker carried in the fixture run environment.
func TestWinMCPJobShellHelper(t *testing.T) {
	if !testutil.MCPTreeHelperActive(winMCPJobShellHelperTest) {
		return
	}
	marker := os.Getenv(testutil.MCPTreeRunEnv)
	if marker == "" {
		os.Exit(2)
	}
	if _, err := os.Stdout.WriteString(marker + "\n"); err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

func checkWinMCPJobShell(t *testing.T, expectSuccess bool) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	marker := "psi-job-shell-" + hex.EncodeToString(raw[:])
	envNames := []string{
		testutil.MCPTreeHelperEnv,
		testutil.MCPTreeRoleEnv,
		testutil.MCPTreeRunEnv,
		testutil.MCPTreeHelperTestEnv,
	}
	envValues := []string{"1", "leader", marker, winMCPJobShellHelperTest}
	type prior struct {
		value string
		set   bool
	}
	priors := make([]prior, len(envNames))
	for i, name := range envNames {
		value, ok := os.LookupEnv(name)
		priors[i] = prior{value: value, set: ok}
	}
	defer func() {
		for i, name := range envNames {
			if priors[i].set {
				_ = os.Setenv(name, priors[i].value)
			} else {
				_ = os.Unsetenv(name)
			}
		}
	}()
	for i, name := range envNames {
		if err := os.Setenv(name, envValues[i]); err != nil {
			t.Fatalf("set synthetic shell environment %s: %v", name, err)
		}
	}

	tool := &tools.BashTool{Cwd: t.TempDir(), ShellPath: exe}
	run := tool.Run(context.Background(), marker, 0, nil)
	if expectSuccess {
		if run.InfraErr != nil || run.Cancelled || run.TimedOut || run.ExitCode == nil || *run.ExitCode != 0 {
			t.Fatalf("unrestricted shell launch = infra:%v cancelled:%v timedOut:%v exit:%v", run.InfraErr, run.Cancelled, run.TimedOut, run.ExitCode)
		}
		if run.Output != marker+"\n" {
			t.Fatalf("unrestricted shell output length = %d, want fresh marker line", len(run.Output))
		}
		return
	}
	if run.InfraErr == nil || run.Cancelled || run.TimedOut {
		t.Fatalf("restricted shell launch = infra:%v cancelled:%v timedOut:%v", run.InfraErr, run.Cancelled, run.TimedOut)
	}
	if run.Output != "" {
		t.Fatalf("restricted shell launch produced output of length %d", len(run.Output))
	}
	if strings.Contains(run.InfraErr.Error(), marker) {
		t.Fatal("restricted shell launch error leaked the fresh marker")
	}
	if !strings.Contains(run.InfraErr.Error(), "managed process launch failed") {
		t.Fatalf("restricted shell launch error = %v, want shell infrastructure error", run.InfraErr)
	}
}

func TestWinMCPJobRejection(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	workerHome := t.TempDir()
	workerAgent := filepath.Join(workerHome, "agent")
	workerTmp := filepath.Join(workerHome, "tmp")
	for _, dir := range []string{workerAgent, workerTmp} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	workerEnv := append(appTestEnv(workerHome, workerAgent),
		winMCPJobWorkerEnv+"=1",
		winMCPJobControlEnv+"="+listener.Addr().String(),
	)
	workerArgs := []string{"-test.run=" + winMCPJobWorkerSelector}

	cases := []struct {
		name        string
		wantOutcome string
		limitOne    bool
	}{
		{name: "positive_unrestricted_outer_job", wantOutcome: winMCPJobOutcomeReady},
		{name: "negative_active_process_limit_one", wantOutcome: winMCPJobOutcomeRejected, limitOne: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var output winMCPJobLog
			cmd := exec.Command(exe, workerArgs...)
			cmd.Env = append([]string(nil), workerEnv...)
			cmd.Dir = workerHome
			cmd.Stdout, cmd.Stderr = &output, &output
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			workerPID := uint32(cmd.Process.Pid)
			var (
				conn         net.Conn
				workerHandle windows.Handle
				job          windows.Handle
				workerReaped bool
			)
			t.Cleanup(func() {
				if job != 0 && !workerReaped {
					_ = windows.TerminateJobObject(job, 1)
				}
				if workerHandle != 0 {
					if !workerReaped {
						_, _ = windows.WaitForSingleObject(workerHandle, 5000)
					}
					_ = windows.CloseHandle(workerHandle)
				}
				if conn != nil {
					_ = conn.Close()
				}
				if !workerReaped {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
					workerReaped = true
				}
				if job != 0 {
					_ = windows.CloseHandle(job)
				}
				if t.Failed() && output.String() != "" {
					t.Logf("worker output:\n%s", output.String())
				}
			})

			if err := listener.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
				t.Fatal(err)
			}
			conn, err = listener.Accept()
			if err != nil {
				t.Fatalf("accept worker control: %v", err)
			}
			if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
				t.Fatal(err)
			}
			decoder := json.NewDecoder(conn)
			readEvent := func(what string) winMCPJobEvent {
				var event winMCPJobEvent
				if err := decoder.Decode(&event); err != nil {
					t.Fatalf("read worker %s event: %v\nworker output:\n%s", what, err, output.String())
				}
				return event
			}
			started := readEvent("started")
			if started.Event != "started" || started.PID != int(workerPID) {
				t.Fatalf("worker started event = %+v, want PID %d", started, workerPID)
			}
			access := uint32(windows.SYNCHRONIZE | windows.PROCESS_QUERY_LIMITED_INFORMATION |
				windows.PROCESS_TERMINATE | windows.PROCESS_SET_QUOTA)
			workerHandle, err = windows.OpenProcess(access, false, workerPID)
			if err != nil {
				t.Fatalf("open worker process: %v", err)
			}
			if got, err := windows.GetProcessId(workerHandle); err != nil || got != workerPID {
				t.Fatalf("worker process identity = %d, %v; want %d", got, err, workerPID)
			}
			job, err = windows.CreateJobObject(nil, nil)
			if err != nil {
				t.Fatalf("create outer job: %v", err)
			}
			if err := windows.AssignProcessToJobObject(job, workerHandle); err != nil {
				t.Fatalf("assign worker to outer job: %v", err)
			}
			if tc.limitOne {
				winSetActiveProcessLimitOne(t, job)
			}
			if event, err := windows.WaitForSingleObject(workerHandle, 0); err != nil || event != uint32(windows.WAIT_TIMEOUT) {
				t.Fatalf("worker before release wait = %#x, %v; want WAIT_TIMEOUT", event, err)
			}
			if _, err := conn.Write([]byte("release\n")); err != nil {
				t.Fatalf("release worker gate: %v", err)
			}

			passed := readEvent("pass")
			if passed.Event != "pass" || passed.Outcome != tc.wantOutcome {
				t.Fatalf("worker event = %+v, want pass outcome %q", passed, tc.wantOutcome)
			}
			keepWorkerAndJobLive(t, workerHandle, workerPID, job)
			if _, err := conn.Write([]byte("exit\n")); err != nil {
				t.Fatalf("release worker exit: %v", err)
			}
			if event, err := windows.WaitForSingleObject(workerHandle, 20000); err != nil || event != uint32(windows.WAIT_OBJECT_0) {
				t.Fatalf("worker exit wait = %#x, %v; want WAIT_OBJECT_0", event, err)
			}
			waitErr := cmd.Wait()
			workerReaped = true
			if waitErr != nil {
				t.Fatalf("worker exit: %v\nworker output:\n%s", waitErr, output.String())
			}
		})
	}
}

func winSetActiveProcessLimitOne(t *testing.T, job windows.Handle) {
	t.Helper()
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS
	limits.BasicLimitInformation.ActiveProcessLimit = 1
	var pinner goruntime.Pinner
	pinner.Pin(&limits)
	_, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)))
	pinner.Unpin()
	if err != nil {
		t.Fatalf("set outer job active process limit: %v", err)
	}
	var observed windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	pinner.Pin(&observed)
	var returned uint32
	err = windows.QueryInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&observed)), uint32(unsafe.Sizeof(observed)), &returned)
	pinner.Unpin()
	if err != nil {
		t.Fatalf("query outer job active process limit: %v", err)
	}
	if observed.BasicLimitInformation.LimitFlags&windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS == 0 || observed.BasicLimitInformation.ActiveProcessLimit != 1 {
		t.Fatalf("outer job limits = %+v, want active process limit 1", observed.BasicLimitInformation)
	}
}

func keepWorkerAndJobLive(t *testing.T, worker windows.Handle, workerPID uint32, job windows.Handle) {
	t.Helper()
	if event, err := windows.WaitForSingleObject(worker, 0); err != nil || event != uint32(windows.WAIT_TIMEOUT) {
		t.Fatalf("worker liveness wait = %#x, %v; want WAIT_TIMEOUT", event, err)
	}
	if got, err := windows.GetProcessId(worker); err != nil || got != workerPID {
		t.Fatalf("worker liveness identity = %d, %v; want %d", got, err, workerPID)
	}
	type basicProcessIDList struct {
		NumberOfAssignedProcesses uint32
		NumberOfProcessIdsInList  uint32
		ProcessIDList             [64]uintptr
	}
	var list basicProcessIDList
	var pinner goruntime.Pinner
	pinner.Pin(&list)
	var returned uint32
	err := windows.QueryInformationJobObject(job, windows.JobObjectBasicProcessIdList,
		uintptr(unsafe.Pointer(&list)), uint32(unsafe.Sizeof(list)), &returned)
	pinner.Unpin()
	if err != nil {
		t.Fatalf("query live outer job processes: %v", err)
	}
	if list.NumberOfProcessIdsInList > uint32(len(list.ProcessIDList)) {
		t.Fatalf("outer job returned %d process IDs into %d slots", list.NumberOfProcessIdsInList, len(list.ProcessIDList))
	}
	for _, pid := range list.ProcessIDList[:list.NumberOfProcessIdsInList] {
		if pid == uintptr(workerPID) {
			return
		}
	}
	t.Fatalf("live outer job lacks worker PID %d: %+v", workerPID, list.ProcessIDList[:list.NumberOfProcessIdsInList])
}
