//go:build darwin || linux

package mcp

import (
	"fmt"
	"os"
	"syscall"
)

func configAccessMetadata(file *os.File, info os.FileInfo) (string, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", fmt.Errorf("missing file ownership information")
	}
	extra, err := configExtendedAccess(file)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d:%d:%s", stat.Uid, stat.Gid, extra), nil
}
