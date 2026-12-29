//go:build profile && !unix && !windows

package app

import (
	"fmt"
	"os"
)

func profileNotice(line string) {
	fmt.Fprintln(os.Stderr, line)
}
