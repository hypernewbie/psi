package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/hypernewbie/psi/internal/app"
	"github.com/hypernewbie/psi/internal/terminal"
)

var version = "0.6.2"

func main() {
	if err := app.Run(os.Args[1:], version); err != nil {
		if errors.Is(err, app.ErrRPCInterrupted) {
			os.Exit(143)
		}
		if code, handled := app.UsageCLIExitCode(err); handled {
			os.Exit(code)
		}
		fmt.Fprintf(os.Stderr, "psi: %s\n", terminal.Sanitize(err.Error()))
		os.Exit(1)
	}
}
