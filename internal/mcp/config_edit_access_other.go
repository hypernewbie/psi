//go:build !darwin && !linux && !windows

package mcp

import (
	"fmt"
	"os"
)

func configAccessMetadata(_ *os.File, _ os.FileInfo) (string, error) {
	return "", fmt.Errorf("file access inspection is unavailable")
}
