package mcp

import (
	"fmt"
	"os"
	"sort"
)

// ConfigServerNames reads only server names for a management picker. It does
// not expose stored transport values or apply project trust policy.
func ConfigServerNames(path string) ([]string, error) {
	data, err := readConfigFile(path)
	if err != nil {
		return nil, err
	}
	if data == nil {
		return nil, nil
	}
	root, err := parseJSON(data)
	if err != nil || root.kind != jsonObject || root.dup {
		return nil, fmt.Errorf("MCP config is malformed or has duplicate root keys")
	}
	index := memberIndex(root, "mcpServers")
	if index < 0 {
		return nil, nil
	}
	servers := root.members[index].value
	if servers.kind != jsonObject || servers.dup {
		return nil, fmt.Errorf("MCP server list is malformed or has duplicate names")
	}
	names := make([]string, 0, len(servers.members))
	for _, member := range servers.members {
		names = append(names, member.key)
	}
	sort.Strings(names)
	return names, nil
}

// EnsureConfigDirectory creates a missing scope directory with private mode.
// It refuses a symlink or non-directory at the requested location.
func EnsureConfigDirectory(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		if err := os.Mkdir(path, 0o700); err != nil && !os.IsExist(err) {
			return fmt.Errorf("cannot create MCP config directory")
		}
		info, err = os.Lstat(path)
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("MCP config directory is not a regular directory")
	}
	return nil
}
