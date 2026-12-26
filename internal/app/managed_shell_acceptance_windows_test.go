//go:build windows && acceptance

package app

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/hypernewbie/psi/internal/testutil"
)

const (
	winManagedShellOwnerTest = "TestWinManagedShellOwnerExit"
	winManagedShellMarker    = "psi-managed-shell-marker"
	winManagedShellWait      = 10 * time.Second
)

// TestMain redirects only the exact -c <run-id> invocation of a fixture leader
// launched as Psi's shell to its selected helper test.
func TestMain(m *testing.M) {
	if os.Getenv(testutil.MCPTreeHelperEnv) == "1" &&
		os.Getenv(testutil.MCPTreeRoleEnv) == "leader" &&
		len(os.Args) == 3 &&
		os.Args[1] == "-c" &&
		os.Args[2] == os.Getenv(testutil.MCPTreeRunEnv) {
		switch helperTest := os.Getenv(testutil.MCPTreeHelperTestEnv); helperTest {
		case winManagedShellOwnerTest, winManagedShellLifecycleTest, winMCPJobShellHelperTest:
			os.Args = []string{os.Args[0], "-test.run=^" + helperTest + "$"}
		}
	}
	os.Exit(m.Run())
}

func TestWinManagedShellOwnerExit(t *testing.T) {
	if testutil.MCPTreeHelperActive(winManagedShellOwnerTest) {
		testutil.RunMCPTreeHelper(t, winManagedShellOwnerTest, func(_ net.Conn, _ testutil.MCPTreeEvent) error {
			if _, err := fmt.Fprintln(os.Stdout, winManagedShellMarker); err != nil {
				return err
			}
			select {}
		})
		return
	}

	binary := winManagedShellRPCBinary(t)
	fixture, rpc := startWinManagedShellTree(t, binary, winManagedShellOwnerTest)
	rpc.frames.wait(t, "streamed shell marker", func(frames []map[string]any) bool {
		var output strings.Builder
		for _, frame := range frames {
			if frame["type"] == "bash_execution_update" && frame["id"] == "tree" {
				delta, _ := frame["delta"].(string)
				output.WriteString(delta)
			}
		}
		return strings.Contains(output.String(), winManagedShellMarker)
	})

	// Kill only the verified owner. Leave its RPC input and the fixture's
	// control connections open so neither can account for descendant exit.
	if err := windows.TerminateProcess(rpc.handle, 1); err != nil {
		t.Fatalf("terminate Psi process: %v", err)
	}
	err := rpc.waitExit()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		t.Fatalf("Psi exit = %v; want forced exit status 1", err)
	}

	for _, role := range []string{"leader", "child", "grandchild"} {
		fixture.RequireDead(role)
		exited, code := fixture.Exited(role)
		if !exited || code == 2 || code == 3 {
			t.Fatalf("%s did not exit cleanly after Psi death: exited=%v code=%d", role, exited, code)
		}
	}
	fixture.RequireLive("control")
	fixture.Ping("control")
}
