//go:build darwin || linux

package mcp

import (
	"fmt"
	"os"
	"syscall"
)

func checkOAuthStoreDirectory(path string, info os.FileInfo) error {
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return configErr("access", "MCP OAuth store directory is not private")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) {
		return configErr("access", "MCP OAuth store directory owner is invalid")
	}
	return checkOAuthStoreDirectoryExtendedAccess(path)
}

func checkOAuthStoreFile(file *os.File, info os.FileInfo) error {
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return configErr("access", "MCP OAuth store file permissions are not private")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) {
		return configErr("access", "MCP OAuth store file owner is invalid")
	}
	return checkOAuthStoreExtendedAccess(file)
}

func prepareOAuthStoreStage(file *os.File) error {
	if err := file.Chmod(0o600); err != nil {
		return configErr("access", "cannot secure the MCP OAuth store stage")
	}
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("inspect private OAuth stage: %w", err)
	}
	return checkOAuthStoreFile(file, info)
}

func verifyOAuthStoreStage(file *os.File, info os.FileInfo) error {
	return checkOAuthStoreFile(file, info)
}
