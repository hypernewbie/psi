//go:build profile && !unix

package app

import (
	"fmt"
	"os"
)

func profileNotice(line string) {
	fmt.Fprintln(os.Stderr, line)
}
