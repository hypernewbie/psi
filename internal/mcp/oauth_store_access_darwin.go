//go:build darwin

package mcp

import "os"

func checkOAuthStoreExtendedAccess(file *os.File) error {
	acl, err := configExtendedAccess(file)
	if err != nil || acl != "" {
		return configErr("access", "MCP OAuth store has unsupported access controls")
	}
	return nil
}

func checkOAuthStoreDirectoryExtendedAccess(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return configErr("access", "cannot verify MCP OAuth store directory access controls")
	}
	defer file.Close()
	acl, err := configExtendedAccess(file)
	if err != nil || acl != "" {
		return configErr("access", "MCP OAuth store directory has unsupported access controls")
	}
	return nil
}
