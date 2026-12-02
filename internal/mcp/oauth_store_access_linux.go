//go:build linux

package mcp

import "os"

func checkOAuthStoreExtendedAccess(file *os.File) error {
	_, err := configExtendedAccess(file)
	if err != nil {
		return configErr("access", "cannot verify MCP OAuth store access controls")
	}
	return nil
}

func checkOAuthStoreDirectoryExtendedAccess(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return configErr("access", "cannot verify MCP OAuth store directory access controls")
	}
	defer file.Close()
	_, err = configExtendedAccess(file)
	if err != nil {
		return configErr("access", "cannot verify MCP OAuth store directory access controls")
	}
	return nil
}
