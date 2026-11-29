package mcp

import (
	"fmt"
	"os"
	"sort"

	"github.com/hypernewbie/psi/internal/secretmem"
)

// ConfigServerNames reads only server names for a management picker. It does
// not expose stored transport values or apply project trust policy.
func ConfigServerNames(path string) ([]string, error) {
	target, err := readEditTarget(path, false)
	if err != nil || target.info == nil {
		return nil, err
	}
	defer secretmem.Wipe(target.data)
	root, err := parseEditableConfig(target.data)
	if err != nil {
		return nil, err
	}
	index := memberIndex(root, "mcpServers")
	if index < 0 {
		return nil, nil
	}
	servers := root.members[index].value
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
