package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/hypernewbie/psi/internal/lockfile"
)

// AddServer writes one validated server definition to a single mcp.json file.
// It does not resolve interpolations or start the server.
func AddServer(ctx context.Context, path string, server Server) error {
	entry, err := serverEntryJSON(server)
	if err != nil {
		return err
	}
	return editServerConfig(ctx, path, server.Name, entry, false)
}

// RemoveServer removes one entry from a single mcp.json file. It does not
// create a missing file and never removes an entry from another scope.
func RemoveServer(ctx context.Context, path, name string) error {
	if !serverNamePattern.MatchString(name) {
		return configErr("config", "invalid MCP server name")
	}
	return editServerConfig(ctx, path, name, nil, true)
}

func serverEntryJSON(server Server) ([]byte, error) {
	if !serverNamePattern.MatchString(server.Name) {
		return nil, configErr("config", "server name must match ^[A-Za-z0-9_-]+$")
	}
	var value map[string]any
	switch server.Transport {
	case TransportStdio:
		if server.Command == "" {
			return nil, configErr("config", "stdio entry needs command")
		}
		args := server.Args
		if args == nil {
			args = []string{}
		}
		value = map[string]any{"type": "stdio", "command": server.Command, "args": args}
	case TransportHTTP:
		if server.URL == "" {
			return nil, configErr("config", "http entry needs url")
		}
		value = map[string]any{"type": "http", "url": server.URL}
	default:
		return nil, configErr("config", "unsupported transport type")
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, configErr("config", "invalid MCP server definition")
	}
	parsed, err := parseJSON(data)
	if err != nil {
		return nil, configErr("config", "invalid MCP server definition")
	}
	raw, err := parseServerEntry(server.Name, parsed, "user")
	if err != nil {
		return nil, err
	}
	if _, err := parseTransportEntry(raw); err != nil {
		return nil, err
	}
	return data, nil
}

func editServerConfig(ctx context.Context, path, name string, entry []byte, remove bool) error {
	return editServerConfigWithOptions(ctx, path, name, entry, remove, lockfile.Options{})
}

func editServerConfigWithOptions(ctx context.Context, path, name string, entry []byte, remove bool, lockOptions lockfile.Options) error {
	if ctx == nil {
		ctx = context.Background()
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return configErr("io", "cannot resolve MCP config path")
	}
	parent := filepath.Dir(absolute)
	parentInfo, err := os.Lstat(parent)
	if errors.Is(err, os.ErrNotExist) && remove {
		return configErr("missing", "MCP server entry does not exist")
	}
	if err != nil || !parentInfo.IsDir() || parentInfo.Mode()&os.ModeSymlink != 0 {
		return configErr("io", "MCP config directory is not a regular directory")
	}
	unlock, valid, err := lockfile.Acquire(ctx, absolute+".lock", lockOptions)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, lockfile.ErrBusy) {
			return configErr("busy", "MCP config is locked by another process")
		}
		return configErr("io", "cannot lock MCP config")
	}
	defer unlock()

	before, mode, targetInfo, exists, err := readEditTarget(absolute)
	if err != nil {
		return err
	}
	if !exists && remove {
		return configErr("missing", "MCP server entry does not exist")
	}
	if len(before) > maxConfigBytes {
		return errLimit("MCP config file")
	}
	root := &jsonValue{kind: jsonObject}
	if exists {
		root, err = parseJSON(bytes.TrimPrefix(before, []byte("\xef\xbb\xbf")))
		if err != nil || root.kind != jsonObject || root.dup || hasDuplicateJSONValue(root) {
			return configErr("json", "MCP config is malformed or has duplicate root keys")
		}
	}
	serversIndex := memberIndex(root, "mcpServers")
	var servers *jsonValue
	if serversIndex >= 0 {
		servers = root.members[serversIndex].value
		if servers.kind != jsonObject || servers.dup {
			return configErr("json", "mcpServers must be an object with unique server names")
		}
	} else {
		servers = &jsonValue{kind: jsonObject}
	}
	serverIndex := memberIndex(servers, name)
	if remove && serverIndex < 0 {
		return configErr("missing", "MCP server entry does not exist")
	}
	if !remove && serverIndex >= 0 {
		return configErr("exists", "MCP server name already exists in this scope")
	}

	if !remove {
		newEntry, parseErr := parseJSON(entry)
		if parseErr != nil {
			return configErr("config", "invalid MCP server definition")
		}
		if _, parseErr = parseServerEntry(name, newEntry, "user"); parseErr != nil {
			return parseErr
		}
		servers.members = append(servers.members, jsonMember{key: name, value: newEntry})
		entries, _, parseErr := parseServers(encodeJSON(serversRoot(servers)), "user")
		if parseErr != nil {
			return parseErr
		}
		_, warnings := resolveNamespaces(entries)
		for _, warning := range warnings {
			if warningMentionsName(warning, name) {
				return configErr("collision", "MCP server name conflicts with another tool namespace")
			}
		}
	} else {
		servers.members = append(servers.members[:serverIndex], servers.members[serverIndex+1:]...)
	}
	if serversIndex < 0 {
		root.members = append(root.members, jsonMember{key: "mcpServers", value: servers})
	}
	output := append(encodeJSON(root), '\n')
	if len(output) > maxConfigBytes {
		return errLimit("MCP config file")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := writeEditedConfig(absolute, parent, parentInfo, targetInfo, before, exists, mode, output, valid); err != nil {
		return err
	}
	return nil
}

func warningMentionsName(warning, name string) bool {
	return bytes.Contains([]byte(warning), []byte(fmt.Sprintf("server %q:", name)))
}

func memberIndex(value *jsonValue, name string) int {
	for i, member := range value.members {
		if member.key == name {
			return i
		}
	}
	return -1
}

func serversRoot(servers *jsonValue) *jsonValue {
	return &jsonValue{kind: jsonObject, members: []jsonMember{{key: "mcpServers", value: servers}}}
}

func encodeJSON(value *jsonValue) []byte {
	var out bytes.Buffer
	writeJSONValue(&out, value)
	return out.Bytes()
}

func writeJSONValue(out *bytes.Buffer, value *jsonValue) {
	switch value.kind {
	case jsonObject:
		out.WriteByte('{')
		for i, member := range value.members {
			if i > 0 {
				out.WriteByte(',')
			}
			key, _ := json.Marshal(member.key)
			out.Write(key)
			out.WriteByte(':')
			writeJSONValue(out, member.value)
		}
		out.WriteByte('}')
	case jsonArray:
		out.WriteByte('[')
		for i, item := range value.items {
			if i > 0 {
				out.WriteByte(',')
			}
			writeJSONValue(out, item)
		}
		out.WriteByte(']')
	case jsonString:
		encoded, _ := json.Marshal(value.str)
		out.Write(encoded)
	case jsonNumber:
		out.WriteString(value.num.String())
	case jsonBool:
		if value.boolean {
			out.WriteString("true")
		} else {
			out.WriteString("false")
		}
	case jsonNull:
		out.WriteString("null")
	}
}

func hasDuplicateJSONValue(value *jsonValue) bool {
	if value.kind == jsonObject && value.dup {
		return true
	}
	for _, member := range value.members {
		if hasDuplicateJSONValue(member.value) {
			return true
		}
	}
	for _, item := range value.items {
		if hasDuplicateJSONValue(item) {
			return true
		}
	}
	return false
}

func readEditTarget(path string) ([]byte, os.FileMode, os.FileInfo, bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil, false, nil
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, 0, nil, false, configErr("io", "MCP config target is not a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, 0, nil, false, configErr("io", "cannot read MCP config")
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, 0, nil, false, configErr("io", "MCP config target changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(maxConfigBytes)+1))
	if err != nil || len(data) > maxConfigBytes {
		return nil, 0, nil, false, errLimit("MCP config file")
	}
	if len(data) == 0 {
		return nil, 0, nil, false, configErr("json", "MCP config is empty")
	}
	return data, info.Mode().Perm(), info, true, nil
}

func sameFileIdentity(expected, actual os.FileInfo, existed bool) bool {
	if !existed {
		return actual == nil
	}
	return expected != nil && actual != nil && os.SameFile(expected, actual)
}

// writeEditedConfig stages beside the target and checks the lease, parent, file
// identity, and bytes before replacement. A non-cooperating writer can still
// race after the final path check; the lock does not make that check atomic.
func writeEditedConfig(path, parent string, parentInfo, targetInfo os.FileInfo, before []byte, existed bool, mode os.FileMode, output []byte, valid func() bool) error {
	currentParent, err := os.Lstat(parent)
	if err != nil || currentParent.Mode()&os.ModeSymlink != 0 || !os.SameFile(parentInfo, currentParent) {
		return configErr("io", "MCP config directory changed; refusing to write")
	}
	current, currentMode, currentInfo, currentExists, err := readEditTarget(path)
	if err != nil || currentExists != existed || currentMode != mode || !sameFileIdentity(targetInfo, currentInfo, existed) || !bytes.Equal(current, before) {
		return configErr("changed", "MCP config changed; refusing to write")
	}
	if !valid() {
		return configErr("lock", "MCP config lock changed; refusing to write")
	}
	if mode == 0 {
		mode = 0o600
	}
	temp, err := os.CreateTemp(parent, ".psi-mcp-*")
	if err != nil {
		return configErr("io", "cannot stage MCP config")
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	if err := temp.Chmod(mode); err != nil {
		temp.Close()
		return configErr("io", "cannot set MCP config permissions")
	}
	if _, err := temp.Write(output); err != nil {
		temp.Close()
		return configErr("io", "cannot write MCP config")
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return configErr("io", "cannot sync MCP config")
	}
	if err := temp.Close(); err != nil {
		return configErr("io", "cannot close staged MCP config")
	}
	currentParent, err = os.Lstat(parent)
	if err != nil || currentParent.Mode()&os.ModeSymlink != 0 || !os.SameFile(parentInfo, currentParent) {
		return configErr("io", "MCP config directory changed; refusing to write")
	}
	current, currentMode, currentInfo, currentExists, err = readEditTarget(path)
	if err != nil || currentExists != existed || currentMode != mode && existed || !sameFileIdentity(targetInfo, currentInfo, existed) || !bytes.Equal(current, before) {
		return configErr("changed", "MCP config changed; refusing to write")
	}
	if !valid() {
		return configErr("lock", "MCP config lock changed; refusing to write")
	}
	if err := os.Rename(tempName, path); err != nil {
		return configErr("io", "cannot replace MCP config")
	}
	if directory, err := os.Open(parent); err == nil {
		_ = directory.Sync()
		_ = directory.Close()
	}
	return nil
}
