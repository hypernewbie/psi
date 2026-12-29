package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/hypernewbie/psi/internal/fileutil"
	"github.com/hypernewbie/psi/internal/lockfile"
	"github.com/hypernewbie/psi/internal/secretmem"
)

// AddServer writes one validated server definition to a single mcp.json file.
// It does not resolve interpolations or start the server.
func AddServer(ctx context.Context, path string, server Server) error {
	entry, err := editableServerEntry(server)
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

func editableServerEntry(server Server) (*jsonValue, error) {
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
		if server.OAuth != nil {
			value["oauth"] = map[string]any{}
		}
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
	return parsed, nil
}

func editServerConfig(ctx context.Context, path, name string, entry *jsonValue, remove bool) error {
	return editServerConfigWithOptions(ctx, path, name, entry, remove, lockfile.Options{})
}

func editServerConfigWithOptions(ctx context.Context, path, name string, entry *jsonValue, remove bool, lockOptions lockfile.Options) error {
	if ctx == nil {
		ctx = context.Background()
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return configErr("io", "cannot resolve MCP config path")
	}
	parent := filepath.Dir(absolute)
	parentInfo, err := fileutil.SnapshotDir(parent)
	if errors.Is(err, os.ErrNotExist) && remove {
		return configErr("missing", "MCP server entry does not exist")
	}
	if err != nil {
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

	before, err := readEditTarget(absolute, true)
	if err != nil {
		return err
	}
	defer secretmem.Wipe(before.data)
	if before.info == nil && remove {
		return configErr("missing", "MCP server entry does not exist")
	}
	root := &jsonValue{kind: jsonObject}
	if before.info != nil {
		root, err = parseEditableConfig(before.data)
		if err != nil {
			return err
		}
	}
	serversIndex := memberIndex(root, "mcpServers")
	var servers *jsonValue
	if serversIndex >= 0 {
		servers = root.members[serversIndex].value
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
		namespace := serverNamespace(name)
		// An entry can be a partial project overlay. Compare the saved names
		// without interpreting their transport definitions in isolation.
		for _, member := range servers.members {
			if serverNamespace(member.key) == namespace {
				return configErr("collision", "MCP server name conflicts with another tool namespace")
			}
		}
		servers.members = append(servers.members, jsonMember{key: name, value: entry})
	} else {
		servers.members = append(servers.members[:serverIndex], servers.members[serverIndex+1:]...)
	}
	if serversIndex < 0 {
		root.members = append(root.members, jsonMember{key: "mcpServers", value: servers})
	}
	output := encodeJSON(root)
	defer secretmem.Wipe(output)
	if len(output) > maxConfigBytes {
		return errLimit("MCP config file")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return writeEditedConfig(absolute, parent, parentInfo, before, output, valid)
}

func parseEditableConfig(data []byte) (*jsonValue, error) {
	// Accept a UTF-8 byte order mark, as the runtime loader does.
	root, err := parseJSON(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")))
	if err != nil || root.kind != jsonObject || hasDuplicateJSONValue(root) {
		return nil, configErr("json", "MCP config is malformed or has duplicate JSON keys")
	}
	if index := memberIndex(root, "mcpServers"); index >= 0 && root.members[index].value.kind != jsonObject {
		return nil, configErr("json", "mcpServers must be an object")
	}
	return root, nil
}

func memberIndex(value *jsonValue, name string) int {
	for i, member := range value.members {
		if member.key == name {
			return i
		}
	}
	return -1
}

func encodeJSON(value *jsonValue) []byte {
	var out bytes.Buffer
	writeJSONValue(&out, value)
	out.WriteByte('\n')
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

type configEditTarget struct {
	info   os.FileInfo
	access string
	data   []byte
}

// OpenManagementFile opens a regular file for MCP config edits and preference
// updates. It rejects a non-regular final entry and checks that the open
// handle matches the entry it inspected. These checks are not atomic.
// If the initial lookup finds no file, it returns nil, nil, nil. On success,
// the caller owns the handle and receives its metadata for later rechecks.
func OpenManagementFile(path string) (*os.File, os.FileInfo, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return nil, nil, configErr("io", "MCP config target is not a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, configErr("io", "cannot read MCP config")
	}
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		file.Close()
		return nil, nil, configErr("io", "MCP config target changed while opening")
	}
	return file, opened, nil
}

// readEditTarget transfers ownership of its data buffer to the caller.
func readEditTarget(path string, inspectAccess bool) (configEditTarget, error) {
	file, info, err := OpenManagementFile(path)
	if err != nil || file == nil {
		return configEditTarget{}, err
	}
	defer file.Close()
	target := configEditTarget{info: info}
	if inspectAccess {
		target.access, err = configAccessMetadata(file, info)
		if err != nil {
			return configEditTarget{}, configAccessError()
		}
	}
	target.data, err = readConfigData(file)
	if err != nil {
		return configEditTarget{}, err
	}
	return target, nil
}

func configAccessError() error {
	return configErr("access", "cannot preserve MCP config access controls; refusing to write")
}

func (before configEditTarget) recheck(path string) error {
	current, err := readEditTarget(path, true)
	defer secretmem.Wipe(current.data)
	if ErrorClass(err) == "access" {
		return err
	}
	if err != nil || (before.info == nil) != (current.info == nil) {
		return configErr("changed", "MCP config changed; refusing to write")
	}
	if before.info != nil {
		if !os.SameFile(before.info, current.info) || !bytes.Equal(current.data, before.data) {
			return configErr("changed", "MCP config changed; refusing to write")
		}
		if current.info.Mode() != before.info.Mode() || current.access != before.access {
			return configAccessError()
		}
	}
	return nil
}

func (before configEditTarget) checkStage(file *os.File, info os.FileInfo) error {
	if before.info == nil {
		return nil
	}
	access, err := configAccessMetadata(file, info)
	if err != nil || before.info.Mode() != info.Mode() || before.access != access {
		return configAccessError()
	}
	return nil
}

func checkEditParent(path string, expected os.FileInfo) error {
	current, err := fileutil.SnapshotDir(path)
	if err != nil || !os.SameFile(expected, current) {
		return configErr("io", "MCP config directory changed; refusing to write")
	}
	return nil
}

// writeEditedConfig checks access before the stage receives any bytes, then
// rechecks access, the lease, and file identities before replacement. The lock
// does not make these checks atomic against non-cooperating writers.
func writeEditedConfig(path, parent string, parentInfo os.FileInfo, before configEditTarget, output []byte, valid func() bool) error {
	return writeEditedConfigWithStage(path, parent, parentInfo, before, output, valid, nil, os.Rename)
}

func writeEditedConfigWithStage(path, parent string, parentInfo os.FileInfo, before configEditTarget, output []byte, valid func() bool, stageAccess func(*os.File, os.FileInfo, bool) error, replace func(string, string) error) error {
	if err := checkEditParent(parent, parentInfo); err != nil {
		return err
	}
	if err := before.recheck(path); err != nil {
		return err
	}
	if !valid() {
		return configErr("lock", "MCP config lock changed; refusing to write")
	}
	stageMode := os.FileMode(0o600)
	if before.info != nil {
		stageMode = before.info.Mode().Perm()
	}
	temp, err := os.CreateTemp(parent, ".psi-mcp-*")
	if err != nil {
		return configErr("io", "cannot stage MCP config")
	}
	originalInfo, err := temp.Stat()
	if err != nil {
		_ = temp.Close()
		return configErr("io", "cannot inspect staged MCP config")
	}
	tempName := temp.Name()
	open, owned := true, true
	defer func() {
		if open {
			_ = temp.Close()
		}
		if owned {
			fileutil.RemoveOwnedStage(tempName, parentInfo, originalInfo)
		}
	}()
	if err := temp.Chmod(stageMode); err != nil {
		return configErr("io", "cannot set MCP config permissions")
	}
	stageInfo, err := temp.Stat()
	if err != nil {
		return configErr("io", "cannot inspect staged MCP config")
	}
	if stageAccess != nil {
		if err := stageAccess(temp, stageInfo, true); err != nil {
			return err
		}
	}
	if err := before.checkStage(temp, stageInfo); err != nil {
		return err
	}
	if _, err := temp.Write(output); err != nil {
		return configErr("io", "cannot write MCP config")
	}
	if err := temp.Sync(); err != nil {
		return configErr("io", "cannot sync MCP config")
	}
	open = false
	if err := temp.Close(); err != nil {
		return configErr("io", "cannot close staged MCP config")
	}
	if err := checkEditParent(parent, parentInfo); err != nil {
		return err
	}
	stage, currentStage, err := OpenManagementFile(tempName)
	if err != nil || stage == nil {
		return configErr("changed", "staged MCP config changed; refusing to write")
	}
	stageErr := before.checkStage(stage, currentStage)
	if stageAccess != nil {
		if err := stageAccess(stage, currentStage, false); err != nil && stageErr == nil {
			stageErr = err
		}
	}
	stage.Close()
	if !os.SameFile(stageInfo, currentStage) {
		return configErr("changed", "staged MCP config changed; refusing to write")
	}
	if stageErr != nil {
		return stageErr
	}
	if err := before.recheck(path); err != nil {
		return err
	}
	if !valid() {
		return configErr("lock", "MCP config lock changed; refusing to write")
	}
	if err := replace(tempName, path); err != nil {
		// An OAuth commit guard can refuse the write before the rename.
		// Preserve its fixed diagnostic, never the OS error with file paths.
		if refusal, ok := err.(*ConfigError); ok {
			return refusal
		}
		return configErr("io", "cannot replace MCP config")
	}
	owned = false
	if directory, err := os.Open(parent); err == nil {
		_ = directory.Sync()
		_ = directory.Close()
	}
	return nil
}
