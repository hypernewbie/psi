//go:build windows

package mcp

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"

	"github.com/hypernewbie/psi/internal/managedproc"
)

func stdioLaunchErr() error {
	return configErr("stdio-launch", "MCP stdio launch failed")
}

func stdioJobSetupErr() error {
	return configErr("job-setup", "MCP stdio job setup failed")
}

// classifyStdioStartError keeps MCP-specific error classes at the MCP
// boundary while returning context and executable lookup errors unchanged.
func classifyStdioStartError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, managedproc.ErrJobSetup):
		return stdioJobSetupErr()
	case errors.Is(err, managedproc.ErrLaunch):
		return stdioLaunchErr()
	default:
		return err
	}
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
