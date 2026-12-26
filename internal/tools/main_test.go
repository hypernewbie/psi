package tools

import (
	"os"
	"testing"

	"github.com/hypernewbie/psi/internal/testutil"
)

// winManagedShellHelperRunArg selects the synthetic managed shell helper. The
// helper runs inside an already isolated parent environment and never reads
// settings or credentials, so it skips a second isolation pass that would
// clear the inherited environment under test.
const winManagedShellHelperRunArg = "-test.run=^TestWinManagedShellHelper$"

func TestMain(m *testing.M) {
	if len(os.Args) >= 4 && os.Args[1] == winManagedShellHelperRunArg && os.Args[2] == "--" {
		os.Exit(m.Run())
	}
	os.Exit(testutil.RunIsolated(m.Run))
}
