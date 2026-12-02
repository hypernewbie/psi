//go:build !darwin && !linux && !windows

package mcp

import "os"

func checkOAuthStoreDirectory(string, os.FileInfo) error {
	return configErr("access", "MCP OAuth store directory security is unsupported on this platform")
}

func checkOAuthStoreFile(*os.File, os.FileInfo) error {
	return configErr("access", "MCP OAuth store security is unsupported on this platform")
}

func prepareOAuthStoreStage(*os.File) error {
	return configErr("access", "MCP OAuth store security is unsupported on this platform")
}

func verifyOAuthStoreStage(*os.File, os.FileInfo) error {
	return configErr("access", "MCP OAuth store security is unsupported on this platform")
}

func checkOAuthStoreDirectoryExtendedAccess(string) error { return nil }
func checkOAuthStoreExtendedAccess(*os.File) error        { return nil }
