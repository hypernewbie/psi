//go:build windows

package app

import (
	"context"
	"net"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/testutil"
	"github.com/hypernewbie/psi/internal/tools"
)

const winMCPListTreeHelper = "TestWinMCPListTreeHelper"

func TestWinMCPListTreeHelper(t *testing.T) {
	testutil.RunMCPTreeHelper(t, winMCPListTreeHelper, func(net.Conn, testutil.MCPTreeEvent) error {
		return mcpListServer().Run(context.Background(), &sdk.StdioTransport{})
	})
}

func winMCPTreeServer(fixture *testutil.MCPTreeFixture) map[string]any {
	return map[string]any{
		"command":  fixture.Executable(),
		"args":     fixture.HelperArgs(),
		"env":      fixture.Env("leader"),
		"timeout":  60,
		"exposure": "direct",
	}
}

func TestWinMCPSessionReplacement(t *testing.T) {
	r := testRuntime(t)
	r.mcpAccount = &mcpAccount{}
	oldFixture := testutil.NewMCPTreeFixture(t, winMCPListTreeHelper)
	freshFixture := testutil.NewMCPTreeFixture(t, winMCPListTreeHelper)
	writeMCPListConfig(t, r.mcpInput().UserPath, map[string]any{
		"fixture": winMCPTreeServer(oldFixture),
	})
	oldFixture.StartControl()
	r.startMCP()
	t.Cleanup(func() {
		r.stopMCP()
		r.waitMCP(5 * time.Second)
	})
	old := r.mcpManager()
	if old == nil {
		t.Fatal("startup manager missing")
	}
	oldFixture.AcceptReady()
	oldFixture.OpenHandles()
	treeRoles := []string{"leader", "child", "grandchild", "control"}
	oldFixture.RequireLive(treeRoles...)
	oldCtx, cancelOld := context.WithTimeout(context.Background(), 10*time.Second)
	oldSnapshot, settled := old.WaitSettled(oldCtx)
	cancelOld()
	if !settled {
		t.Fatalf("old manager did not settle: %+v", old.Snapshot())
	}
	if _, ok := oldSnapshot.Find("mcp__fixture__echo"); !ok {
		t.Fatalf("old manager lacks echo route: %+v", oldSnapshot.Tools)
	}

	next, err := session.New(session.OpenOptions{
		Cwd:        r.store.Cwd(),
		SessionDir: t.TempDir(),
		AgentDir:   r.agentDir,
		Persist:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := next.TryLock(); err != nil {
		t.Fatal(err)
	}
	if err := r.replace(next); err == nil {
		t.Fatal("replace accepted a store that was already locked")
	}
	if r.mcpManager() != old {
		t.Fatal("failed replacement changed the active manager")
	}
	next.Unlock()

	freshFixture.StartControl()
	writeMCPListConfig(t, r.mcpInput().UserPath, map[string]any{
		"fixture": winMCPTreeServer(freshFixture),
	})
	if err := r.replace(next); err != nil {
		t.Fatal(err)
	}
	fresh := r.mcpManager()
	if fresh == nil || fresh == old {
		t.Fatal("committed replacement did not install a fresh manager")
	}
	candidate := *r
	r.adoptConfiguration(&candidate)
	if r.mcpManager() != fresh {
		t.Fatal("model/configuration install replaced the MCP manager")
	}

	for _, role := range []string{"leader", "child", "grandchild"} {
		oldFixture.RequireDead(role)
	}
	oldFixture.RequireLive("control")
	oldFixture.Ping("control")

	freshFixture.AcceptReady()
	freshFixture.OpenHandles()
	freshFixture.RequireLive(treeRoles...)
	freshCtx, cancelFresh := context.WithTimeout(context.Background(), 10*time.Second)
	freshSnapshot, settled := fresh.WaitSettled(freshCtx)
	cancelFresh()
	if !settled {
		t.Fatalf("fresh manager did not settle: %+v", fresh.Snapshot())
	}
	echo, ok := freshSnapshot.Find("mcp__fixture__echo")
	if !ok {
		t.Fatalf("fresh manager lacks echo route: %+v", freshSnapshot.Tools)
	}
	result := fresh.Call(context.Background(), echo, tools.Invocation{Name: echo.Name})
	if result.IsError || len(result.Content) != 1 || result.Content[0].Text != "ok" {
		t.Fatalf("fresh echo = %+v", result)
	}

	r.stopMCP()
	waitManager(t, fresh, 5*time.Second)
	waitManager(t, old, 5*time.Second)
	for _, role := range []string{"leader", "child", "grandchild"} {
		freshFixture.RequireDead(role)
	}
	freshFixture.RequireLive("control")
	freshFixture.Ping("control")
}
