package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/hypernewbie/psi/internal/app"
	"github.com/hypernewbie/psi/internal/terminal"
)

var version = "0.5.1"

func main() {
	if err := app.Run(os.Args[1:], version); err != nil {
		if errors.Is(err, app.ErrRPCInterrupted) {
			os.Exit(143)
		}
		fmt.Fprintf(os.Stderr, "psi: %s\n", terminal.Sanitize(err.Error()))
		os.Exit(1)
	}
}
