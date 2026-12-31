package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/http/httpguts"

	"github.com/hypernewbie/psi/internal/secretmem"
	"github.com/hypernewbie/psi/internal/shellutil"
)

const (
	// maxConfigBytes bounds one mcp.json file before JSON decoding.
	maxConfigBytes = 1 << 20
	// maxCommandOutput bounds stdout from a whole-value !command value.
	maxCommandOutput = 64 << 10
	// maxCommandStderr bounds the retained stderr tail for diagnostics.
	maxCommandStderr = 64 << 10
	// commandTimeout bounds one interpolation command.
	commandTimeout = 10 * time.Second
	// commandDrainDelay bounds pipe cleanup after shell exit or cancellation.
	commandDrainDelay = time.Second
)

// Transport identifies the MCP wire transport for one server.
type Transport string

const (
	TransportStdio Transport = "stdio"
	TransportHTTP  Transport = "http"
)

// Exposure is the effective declaration policy for one tool.
type Exposure string

const (
	ExposureDirect   Exposure = "direct"
	ExposureCodemode Exposure = "codemode"
	ExposureDeferred Exposure = "deferred"
	ExposureHidden   Exposure = "hidden"
)

// ExposureRule maps a raw tool name pattern to an exposure policy.
type ExposureRule struct {
	Pattern  string
	Exposure Exposure
}

// OAuthConfig enables OAuth for an eligible user-configured HTTP MCP server.
// A nil Scopes means discovery; a non-nil empty slice requests no scopes.
type OAuthConfig struct {
	ClientID     string
	ClientSecret string
	Issuer       string
	Scopes       []string
	RedirectHost string
	RedirectPort int
}

// Server is one validated MCP server entry.
type Server struct {
	Name        string
	Transport   Transport
	Command     string
	Args        []string
	Cwd         string
	Env         map[string]string
	URL         string
	OAuth       *OAuthConfig
	Headers     map[string]string
	Enabled     bool
	Description string
	Timeout     time.Duration
	Exposure    Exposure
	ToolRules   []ExposureRule
	// Source records where the effective connection definition came from.
	Source string
	// EnabledSource records the scope of the last explicit enabled key, or
	// empty when neither entry set it. It stays separate from Source because
	// a project overlay can disable a user definition.
	EnabledSource string
	// ProjectDisabled is the user-local preference for this exact project.
	// It is not part of the connection definition.
	ProjectDisabled bool
	// EnvSource and HeaderSource record per-key provenance ("user" or "project").
	EnvSource    map[string]string
	HeaderSource map[string]string
	// ProjectCommand reports that at least one retained value came from a
	// project file and needs the user-level command opt-in.
	ProjectCommand bool
}

// Config is the accepted merged server configuration.
type Config struct {
	Servers  []Server
	Warnings []string
}

// ConfigError is a safe, classified configuration failure.
type ConfigError struct {
	Class   string
	Message string
}

func (e *ConfigError) Error() string { return e.Message }

func configErr(class, format string, args ...any) error {
	return &ConfigError{Class: class, Message: fmt.Sprintf(format, args...)}
}

// ErrorClass returns a bounded diagnostic class for any error.
func ErrorClass(err error) string {
	if err == nil {
		return ""
	}
	var ce *ConfigError
	if errors.As(err, &ce) {
		return ce.Class
	}
	var le *limitError
	if errors.As(err, &le) {
		return "limit"
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "error"
}

type limitError struct{ what string }

func (e *limitError) Error() string { return e.what + " exceeds the configured limit" }

func errLimit(what string) error { return &limitError{what: what} }

// LoadConfig reads the user file, then the project file only when trusted.
// A malformed root fails the whole load. Invalid entries are omitted and
// reported as warnings so valid siblings can load.
func LoadConfig(userPath, projectPath string, projectTrusted bool) (*Config, error) {
	userRaw, err := readConfigFile(userPath)
	if err != nil {
		return nil, err
	}
	var userEntries []rawServer
	var warnings []string
	if userRaw != nil {
		userEntries, warnings, err = parseServers(userRaw, "user")
		if err != nil {
			return nil, err
		}
	}
	entries := userEntries
	if projectTrusted && projectPath != "" {
		projectRaw, readErr := readConfigFile(projectPath)
		if readErr != nil {
			return nil, readErr
		}
		if projectRaw != nil {
			projectEntries, projectWarnings, parseErr := parseServers(projectRaw, "project")
			if parseErr != nil {
				return nil, parseErr
			}
			entries, warnings = mergeServers(entries, projectEntries, warnings, projectWarnings)
		}
	}
	servers, collisionWarnings := resolveNamespaces(entries)
	warnings = append(warnings, collisionWarnings...)
	return &Config{Servers: servers, Warnings: warnings}, nil
}

func readConfigFile(path string) ([]byte, error) {
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, configErr("io", "cannot read %s", filepath.Base(path))
	}
	defer f.Close()
	data, err := readBounded(f, maxConfigBytes)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, configErr("json", "%s is empty", filepath.Base(path))
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	return data, nil
}

// DisplayRows uses saved definitions only until the manager publishes its
// first read. Even an empty live snapshot is authoritative for permitted servers.
// Callers must treat the returned rows as read-only: they can alias the snapshot.
func DisplayRows(input Input, snapshot *Snapshot) ([]ServerStatus, []string, error) {
	rows := snapshot.Servers
	invalid := len(snapshot.Warnings) > 0
	if !snapshot.ConfigLoaded {
		cfg, err := LoadConfig(input.UserPath, input.ProjectPath, input.ProjectTrusted)
		if err != nil {
			return nil, nil, err
		}
		invalid = len(cfg.Warnings) > 0
		rows = make([]ServerStatus, len(cfg.Servers))
		for i := range cfg.Servers {
			rows[i] = cfg.Servers[i].status("configured")
		}
	}
	var warnings []string
	if !input.ProjectTrusted {
		project, badEntries, err := untrustedProjectStatus(input.Cwd)
		if err != nil {
			warnings = append(warnings, "project configuration warning ("+ErrorClass(err)+")")
		} else if len(project) > 0 {
			// Never append into the manager's immutable snapshot.
			rows = slices.Concat(rows, project)
		}
		invalid = invalid || badEntries
	}
	// Raw parser warnings can quote arbitrary input, including header names.
	if invalid {
		warnings = append(warnings, "configuration contains invalid entries")
	}
	return rows, warnings, nil
}

// Return only display metadata, never executable definitions. A partial
// override cannot affect a user server until the project is trusted.
func untrustedProjectStatus(projectRoot string) ([]ServerStatus, bool, error) {
	data, err := readProjectDisplayFile(projectRoot)
	if err != nil || data == nil {
		return nil, false, err
	}
	// JSON decoding makes separate string copies; retire the source buffer.
	defer secretmem.Wipe(data)
	entries, warnings, err := parseServers(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), "project")
	if err != nil {
		return nil, false, err
	}
	full := slices.DeleteFunc(entries, func(entry rawServer) bool { return isPartialEntry(&entry) })
	servers, invalid := resolveNamespaces(full)
	rows := make([]ServerStatus, len(servers))
	for i := range servers {
		rows[i] = servers[i].status(StateUntrusted)
	}
	return rows, len(warnings)+len(invalid) > 0, nil
}

// Pin both the project directory and its .pi child. os.Root confines paths
// but permits relative symlinks within a root; reject those as well.
func openDisplayDir(parent *os.Root, name string) (*os.Root, error) {
	lstat, open := os.Lstat, os.OpenRoot
	if parent != nil {
		lstat, open = parent.Lstat, parent.OpenRoot
	}
	before, err := lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
		return nil, configErr("io", "project directory is not a regular directory")
	}
	root, err := open(name)
	if err != nil {
		return nil, configErr("io", "cannot open project directory")
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(before, opened) {
		root.Close()
		return nil, configErr("io", "project directory changed while opening")
	}
	return root, nil
}

// readProjectDisplayFile transfers the checked bytes to its caller for wiping.
func readProjectDisplayFile(projectRoot string) ([]byte, error) {
	if projectRoot == "" {
		return nil, nil
	}
	absolute, err := filepath.Abs(projectRoot)
	if err != nil {
		return nil, configErr("io", "cannot resolve project directory")
	}
	root, err := openDisplayDir(nil, absolute)
	if err != nil || root == nil {
		return nil, err
	}
	defer root.Close()
	pi, err := openDisplayDir(root, ".pi")
	if err != nil || pi == nil {
		return nil, err
	}
	defer pi.Close()
	before, err := pi.Lstat("mcp.json")
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !before.Mode().IsRegular() || before.Size() < 0 {
		return nil, configErr("io", "project MCP config is not a regular file")
	}
	file, err := pi.OpenFile("mcp.json", projectConfigReadFlags, 0)
	if err != nil {
		return nil, configErr("io", "cannot open project MCP config")
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		return nil, configErr("io", "project MCP config changed while opening")
	}
	return readConfigData(file)
}

// readConfigData borrows the open file and transfers its bytes to the caller.
func readConfigData(file *os.File) ([]byte, error) {
	data, err := readBounded(file, maxConfigBytes)
	if err != nil {
		if ErrorClass(err) == "limit" {
			return nil, err
		}
		return nil, configErr("io", "cannot read MCP config")
	}
	if len(data) == 0 {
		return nil, configErr("json", "MCP config is empty")
	}
	return data, nil
}

func readBounded(r io.Reader, limit int) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err == nil && len(data) > limit {
		err = errLimit("MCP config file")
	}
	if err != nil {
		secretmem.Wipe(data)
		return nil, err
	}
	return data, nil
}

// rawServer preserves field presence and JSON order.
type rawServer struct {
	name   string
	source string
	fields map[string]*jsonValue
	order  []string
	dup    bool
	// enabledSource is the scope of the last entry that set enabled.
	enabledSource string
}

type jsonKind byte

const (
	jsonObject jsonKind = '{'
	jsonArray  jsonKind = '['
	jsonString jsonKind = '"'
	jsonNumber jsonKind = 'n'
	jsonBool   jsonKind = 'b'
	jsonNull   jsonKind = 'z'
)

type jsonMember struct {
	key   string
	value *jsonValue
}

type jsonValue struct {
	kind    jsonKind
	members []jsonMember
	items   []*jsonValue
	str     string
	num     json.Number
	boolean bool
	dup     bool
}

// parseServers parses one file. It returns entry-level warnings, and a
// file-level error for malformed roots or duplicate root/server keys.
func parseServers(data []byte, source string) ([]rawServer, []string, error) {
	root, err := parseJSON(data)
	if err != nil {
		return nil, nil, configErr("json", "malformed mcp.json")
	}
	if root.kind != jsonObject {
		return nil, nil, configErr("json", "mcp.json root must be an object")
	}
	if root.dup {
		return nil, nil, configErr("json", "mcp.json has duplicate root keys")
	}
	var serversValue *jsonValue
	for _, member := range root.members {
		if member.key == "mcpServers" {
			serversValue = member.value
		}
	}
	if serversValue == nil || serversValue.kind == jsonNull {
		if serversValue != nil {
			return nil, nil, configErr("json", "mcpServers must be an object")
		}
		return nil, nil, nil
	}
	if serversValue.kind != jsonObject {
		return nil, nil, configErr("json", "mcpServers must be an object")
	}
	if serversValue.dup {
		return nil, nil, configErr("json", "mcpServers has duplicate server names")
	}
	var entries []rawServer
	var warnings []string
	for _, member := range serversValue.members {
		entry, entryErr := parseServerEntry(member.key, member.value, source)
		if entryErr != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %s", mcpServerLabel(member.key), safeMCPConfigMessage(entryErr)))
			continue
		}
		if entry.has("autoEnableCodemode") {
			warnings = append(warnings, fmt.Sprintf("%s: autoEnableCodemode is ignored in this MVP", mcpServerLabel(member.key)))
		}
		entries = append(entries, *entry)
	}
	return entries, warnings, nil
}

// mcpServerLabel names a server only when its name uses the validated MCP
// grammar. Unvalidated input becomes a fixed label.
func mcpServerLabel(name string) string {
	if serverNamePattern.MatchString(name) {
		return fmt.Sprintf("mcp server %q", name)
	}
	return "mcp server entry"
}

// safeMCPConfigMessage forwards only exact psi-authored messages that never
// interpolate untrusted config values. Everything else gets a fixed message.
func safeMCPConfigMessage(err error) string {
	var ce *ConfigError
	if errors.As(err, &ce) && safeMCPConfigMessages[ce.Message] {
		return ce.Message
	}
	var le *limitError
	if errors.As(err, &le) {
		return "value exceeds the configured limit"
	}
	return "invalid MCP server definition"
}

// maxMCPConfigDetailBytes caps a safe failure detail.
const maxMCPConfigDetailBytes = 200

// safeMCPConfigDetail returns an exact allowlisted fixed ConfigError message
// for status detail, or empty when the error text is not one of them. Longer
// messages are cut at a UTF-8 rune boundary.
func safeMCPConfigDetail(err error) string {
	if err == nil {
		return ""
	}
	var ce *ConfigError
	if !errors.As(err, &ce) || !safeMCPConfigMessages[ce.Message] {
		return ""
	}
	message := ce.Message
	if len(message) <= maxMCPConfigDetailBytes {
		return message
	}
	cut := maxMCPConfigDetailBytes
	for cut > 0 && !utf8.RuneStart(message[cut]) {
		cut--
	}
	return message[:cut]
}

var safeMCPConfigMessages = buildSafeMCPConfigMessages()

func buildSafeMCPConfigMessages() map[string]bool {
	messages := []string{
		"auth is not supported",
		"project entries cannot configure OAuth",
		"OAuth is supported only for user HTTP entries",
		"public OAuth MCP URLs must use https",
		"oauth issuer is not permitted",
		"Authorization header cannot be combined with OAuth",
		"oauth must be an object with unique fields",
		"oauth clientId must be a non-empty string",
		"oauth clientSecret must be a non-empty string",
		"oauth issuer must be a non-empty string",
		"oauth scopes must be an array of strings",
		"oauth scopes must contain unique valid scope tokens",
		"oauth redirectHost must be 127.0.0.1 or localhost",
		"oauth redirectPort must be an integer between 0 and 65535",
		"unknown oauth field",
		"oauth clientSecret requires clientId",
		"type must be a string",
		"legacy SSE transport is not supported",
		"unsupported transport type",
		"command must be a non-empty string",
		"url must be a non-empty string",
		"entry must not define both command and url",
		"entry needs command or url",
		"stdio entry needs command",
		"http entry needs url",
		"MCP url must be an absolute http or https URL",
		"MCP url must use http or https",
		"MCP url port must be between 1 and 65535",
		"MCP url must not contain user information",
		"MCP url must not contain a fragment",
		"args must be an array of strings",
		"cwd must be a string",
		"env must be an object with unique string values",
		"headers must be an object with unique string values",
		"invalid header name",
		"header contains an invalid value",
		"header is reserved by the MCP transport",
		"duplicate header name",
		"enabled must be a boolean",
		"description must be a string",
		"timeout must be a positive number of seconds",
		"timeout must be a positive finite number of seconds",
		"timeout is too small",
		"timeout is too large for the hard deadline",
		"exposure must be a string",
		"unsupported exposure",
		"toolExposure must be an object with unique exposure values",
		"entry must be an object",
		"entry has duplicate fields",
		"server name must match ^[A-Za-z0-9_-]+$",
		"project override may set only enabled, exposure, and toolExposure",
		"malformed mcp.json",
		"mcp.json root must be an object",
		"mcp.json has duplicate root keys",
		"mcpServers must be an object",
		"mcpServers has duplicate server names",
		"input schema must be a JSON object",
		"empty tools/list result",
		"tool declaration could not be encoded",
		"server returned duplicate tool",
		"server produced a tool name collision",
		"tools/list repeated a cursor",
		"MCP server is no longer permitted",
		"server selected an unsupported protocol version",
		"project command interpolation is disabled; set mcp.allowProjectCommands in user settings",
		"empty interpolation command",
		"cannot start interpolation command",
		"interpolation command output pipes stayed open",
		"interpolation command failed",
	}
	allow := make(map[string]bool, len(messages)+len(knownServerFields))
	for _, message := range messages {
		allow[message] = true
	}
	for field := range knownServerFields {
		allow[field+" must not be null"] = true
	}
	return allow
}

func parseJSON(data []byte) (*jsonValue, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	value, err := parseValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err == nil {
		return nil, errors.New("trailing JSON data")
	} else if !errors.Is(err, io.EOF) {
		return nil, err
	}
	return value, nil
}

func parseValue(dec *json.Decoder) (*jsonValue, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			value := &jsonValue{kind: jsonObject}
			seen := map[string]bool{}
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, ok := keyTok.(string)
				if !ok {
					return nil, errors.New("object key is not a string")
				}
				child, err := parseValue(dec)
				if err != nil {
					return nil, err
				}
				if seen[key] {
					value.dup = true
					continue
				}
				seen[key] = true
				value.members = append(value.members, jsonMember{key: key, value: child})
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return value, nil
		case '[':
			value := &jsonValue{kind: jsonArray}
			for dec.More() {
				child, err := parseValue(dec)
				if err != nil {
					return nil, err
				}
				value.items = append(value.items, child)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return value, nil
		default:
			return nil, errors.New("unexpected JSON delimiter")
		}
	case string:
		return &jsonValue{kind: jsonString, str: t}, nil
	case json.Number:
		return &jsonValue{kind: jsonNumber, num: t}, nil
	case bool:
		return &jsonValue{kind: jsonBool, boolean: t}, nil
	case nil:
		return &jsonValue{kind: jsonNull}, nil
	default:
		return nil, errors.New("unsupported JSON token")
	}
}

func (r *rawServer) has(name string) bool { return r.fields[name] != nil }

func parseServerEntry(name string, value *jsonValue, source string) (*rawServer, error) {
	if value.kind != jsonObject {
		return nil, configErr("json", "entry must be an object")
	}
	if value.dup {
		return nil, configErr("json", "entry has duplicate fields")
	}
	if !serverNamePattern.MatchString(name) {
		return nil, configErr("config", "server name must match ^[A-Za-z0-9_-]+$")
	}
	entry := &rawServer{name: name, source: source, fields: map[string]*jsonValue{}, dup: value.dup}
	for _, member := range value.members {
		entry.fields[member.key] = member.value
		entry.order = append(entry.order, member.key)
	}
	if entry.fields["enabled"] != nil {
		entry.enabledSource = source
	}
	return entry, nil
}

var (
	serverNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	variablePattern   = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
)

var knownServerFields = map[string]bool{
	"type": true, "command": true, "args": true, "cwd": true, "env": true,
	"url": true, "headers": true, "enabled": true, "description": true,
	"timeout": true, "exposure": true, "toolExposure": true, "oauth": true,
	"auth": true, "autoEnableCodemode": true,
}

func checkNullFields(raw *rawServer) error {
	for name, value := range raw.fields {
		if knownServerFields[name] && value.kind == jsonNull {
			return configErr("config", "%s must not be null", name)
		}
	}
	return nil
}

func parseExposure(value string) (Exposure, error) {
	switch value {
	case "direct":
		return ExposureDirect, nil
	case "codemode", "codemode-deferred":
		return ExposureCodemode, nil
	case "deferred":
		return ExposureDeferred, nil
	case "hidden":
		return ExposureHidden, nil
	default:
		return "", configErr("config", "unsupported exposure")
	}
}

func parseTransportEntry(raw *rawServer) (Server, error) {
	if err := checkNullFields(raw); err != nil {
		return Server{}, err
	}
	server := Server{
		Name:         raw.name,
		Source:       raw.source,
		Enabled:      true,
		Timeout:      60 * time.Second,
		Exposure:     ExposureCodemode,
		Env:          map[string]string{},
		Headers:      map[string]string{},
		EnvSource:    map[string]string{},
		HeaderSource: map[string]string{},
	}
	if raw.has("auth") {
		return Server{}, configErr("unsupported", "auth is not supported")
	}
	if value := raw.fields["autoEnableCodemode"]; value != nil {
		// Compatibility-only field. Keep parsing; discovery ignores it.
	}
	if value := raw.fields["type"]; value != nil {
		if value.kind != jsonString {
			return Server{}, configErr("config", "type must be a string")
		}
		switch value.str {
		case "stdio":
			server.Transport = TransportStdio
		case "http", "streamable-http":
			server.Transport = TransportHTTP
		case "sse":
			return Server{}, configErr("unsupported", "legacy SSE transport is not supported")
		default:
			return Server{}, configErr("config", "unsupported transport type")
		}
	}
	if value := raw.fields["command"]; value != nil {
		if value.kind != jsonString || strings.TrimSpace(value.str) == "" {
			return Server{}, configErr("config", "command must be a non-empty string")
		}
		server.Command = value.str
	}
	if value := raw.fields["url"]; value != nil {
		if value.kind != jsonString || strings.TrimSpace(value.str) == "" {
			return Server{}, configErr("config", "url must be a non-empty string")
		}
		server.URL = value.str
	}
	if server.Command != "" && server.URL != "" {
		return Server{}, configErr("config", "entry must not define both command and url")
	}
	if server.Command == "" && server.URL == "" {
		return Server{}, configErr("config", "entry needs command or url")
	}
	if server.Transport == "" {
		if server.Command != "" {
			server.Transport = TransportStdio
		} else {
			server.Transport = TransportHTTP
		}
	}
	if server.Transport == TransportStdio && server.Command == "" {
		return Server{}, configErr("config", "stdio entry needs command")
	}
	if server.Transport == TransportHTTP && server.URL == "" {
		return Server{}, configErr("config", "http entry needs url")
	}
	var endpoint *url.URL
	if server.Transport == TransportHTTP {
		var err error
		endpoint, err = validateEndpoint(server.URL)
		if err != nil {
			return Server{}, err
		}
	}
	if raw.has("oauth") {
		if raw.source == "project" {
			return Server{}, configErr("unsupported", "project entries cannot configure OAuth")
		}
		oauth, err := parseOAuthConfig(raw.fields["oauth"])
		if err != nil {
			return Server{}, err
		}
		if server.Transport != TransportHTTP {
			return Server{}, configErr("unsupported", "OAuth is supported only for user HTTP entries")
		}
		if endpoint.Scheme != "https" && !isLoopbackHost(endpoint.Hostname()) {
			return Server{}, configErr("config", "public OAuth MCP URLs must use https")
		}
		// Use the same resource URL as the HTTP request and the SDK's
		// discovery flow, including normalization of the URI scheme.
		server.URL = endpoint.String()
		if oauth.Issuer != "" && (strings.ContainsAny(oauth.Issuer, "?#") || !validOAuthEndpoint(oauth.Issuer, oauthPolicyForResource(server.URL))) {
			return Server{}, configErr("config", "oauth issuer is not permitted")
		}
		if oauth.ClientID != "" && oauth.Issuer == "" {
			oauth.Issuer = resourceOrigin(server.URL)
		}
		server.OAuth = oauth
	}
	if value := raw.fields["args"]; value != nil {
		if value.kind != jsonArray {
			return Server{}, configErr("config", "args must be an array of strings")
		}
		for _, item := range value.items {
			if item.kind != jsonString {
				return Server{}, configErr("config", "args must be an array of strings")
			}
			server.Args = append(server.Args, item.str)
		}
	}
	if value := raw.fields["cwd"]; value != nil {
		if value.kind != jsonString {
			return Server{}, configErr("config", "cwd must be a string")
		}
		server.Cwd = value.str
	}
	if value := raw.fields["env"]; value != nil {
		if value.kind != jsonObject || value.dup {
			return Server{}, configErr("config", "env must be an object with unique string values")
		}
		for _, member := range value.members {
			if member.value.kind != jsonString {
				return Server{}, configErr("config", "env must be an object with unique string values")
			}
			server.Env[member.key] = member.value.str
			server.EnvSource[member.key] = raw.source
		}
	}
	if value := raw.fields["headers"]; value != nil {
		if value.kind != jsonObject || value.dup {
			return Server{}, configErr("config", "headers must be an object with unique string values")
		}
		headerNames := make(map[string]bool, len(value.members))
		for _, member := range value.members {
			if member.value.kind != jsonString {
				return Server{}, configErr("config", "headers must be an object with unique string values")
			}
			if !httpguts.ValidHeaderFieldName(member.key) {
				return Server{}, configErr("config", "invalid header name")
			}
			if !validHeaderValue(member.value.str) {
				return Server{}, configErr("config", "header contains an invalid value")
			}
			lower := strings.ToLower(member.key)
			if reservedHeaders[lower] {
				return Server{}, configErr("config", "header is reserved by the MCP transport")
			}
			if headerNames[lower] {
				return Server{}, configErr("config", "duplicate header name")
			}
			headerNames[lower] = true
			server.Headers[member.key] = member.value.str
			server.HeaderSource[member.key] = raw.source
		}
		if server.OAuth != nil {
			for name := range server.Headers {
				if strings.EqualFold(name, "Authorization") {
					return Server{}, configErr("config", "Authorization header cannot be combined with OAuth")
				}
			}
		}
	}
	if value := raw.fields["enabled"]; value != nil {
		if value.kind != jsonBool {
			return Server{}, configErr("config", "enabled must be a boolean")
		}
		server.Enabled = value.boolean
		server.EnabledSource = raw.enabledSource
	}
	if value := raw.fields["description"]; value != nil {
		if value.kind != jsonString {
			return Server{}, configErr("config", "description must be a string")
		}
		server.Description = value.str
	}
	if value := raw.fields["timeout"]; value != nil {
		if value.kind != jsonNumber {
			return Server{}, configErr("config", "timeout must be a positive number of seconds")
		}
		seconds, err := strconv.ParseFloat(value.num.String(), 64)
		if err != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= 0 || seconds > float64(math.MaxInt64)/float64(time.Second) {
			return Server{}, configErr("config", "timeout must be a positive finite number of seconds")
		}
		server.Timeout = time.Duration(seconds * float64(time.Second))
		if server.Timeout <= 0 {
			return Server{}, configErr("config", "timeout is too small")
		}
		if server.Timeout > time.Duration(math.MaxInt64/10) {
			return Server{}, configErr("config", "timeout is too large for the hard deadline")
		}
	}
	if value := raw.fields["exposure"]; value != nil {
		if value.kind != jsonString {
			return Server{}, configErr("config", "exposure must be a string")
		}
		exposure, err := parseExposure(value.str)
		if err != nil {
			return Server{}, err
		}
		server.Exposure = exposure
	}
	if value := raw.fields["toolExposure"]; value != nil {
		if value.kind != jsonObject || value.dup {
			return Server{}, configErr("config", "toolExposure must be an object with unique exposure values")
		}
		for _, member := range value.members {
			if member.value.kind != jsonString {
				return Server{}, configErr("config", "toolExposure must be an object with unique exposure values")
			}
			exposure, err := parseExposure(member.value.str)
			if err != nil {
				return Server{}, err
			}
			server.ToolRules = append(server.ToolRules, ExposureRule{Pattern: member.key, Exposure: exposure})
		}
	}
	for _, key := range raw.order {
		if !knownServerFields[key] {
			continue
		}
	}
	for key, source := range server.EnvSource {
		if source == "project" && isCommand(server.Env[key]) {
			server.ProjectCommand = true
		}
	}
	for key, source := range server.HeaderSource {
		if source == "project" && isCommand(server.Headers[key]) {
			server.ProjectCommand = true
		}
	}
	return server, nil
}

func parseOAuthConfig(value *jsonValue) (*OAuthConfig, error) {
	if value == nil || value.kind != jsonObject || value.dup {
		return nil, configErr("config", "oauth must be an object with unique fields")
	}
	oauth := &OAuthConfig{RedirectHost: "127.0.0.1"}
	for _, member := range value.members {
		switch member.key {
		case "clientId":
			if member.value.kind != jsonString || member.value.str == "" || len(member.value.str) > 1024 || strings.ContainsFunc(member.value.str, unicode.IsControl) {
				return nil, configErr("config", "oauth clientId must be a non-empty string")
			}
			oauth.ClientID = member.value.str
		case "clientSecret":
			if member.value.kind != jsonString || !validOAuthClientSecret(member.value.str) {
				return nil, configErr("config", "oauth clientSecret must be a non-empty string")
			}
			oauth.ClientSecret = member.value.str
		case "issuer":
			if member.value.kind != jsonString || member.value.str == "" {
				return nil, configErr("config", "oauth issuer must be a non-empty string")
			}
			oauth.Issuer = member.value.str
		case "scopes":
			if member.value.kind != jsonArray {
				return nil, configErr("config", "oauth scopes must be an array of strings")
			}
			oauth.Scopes = []string{}
			seenScopes := map[string]bool{}
			for _, item := range member.value.items {
				if item.kind != jsonString || !validOAuthScopeToken(item.str) || seenScopes[item.str] {
					return nil, configErr("config", "oauth scopes must contain unique valid scope tokens")
				}
				seenScopes[item.str] = true
				oauth.Scopes = append(oauth.Scopes, item.str)
			}
		case "redirectHost":
			if member.value.kind != jsonString || !validRedirectHost(member.value.str) {
				return nil, configErr("config", "oauth redirectHost must be 127.0.0.1 or localhost")
			}
			oauth.RedirectHost = member.value.str
		case "redirectPort":
			if member.value.kind != jsonNumber {
				return nil, configErr("config", "oauth redirectPort must be an integer between 0 and 65535")
			}
			port, err := strconv.ParseUint(member.value.num.String(), 10, 16)
			if err != nil {
				return nil, configErr("config", "oauth redirectPort must be an integer between 0 and 65535")
			}
			oauth.RedirectPort = int(port)
		default:
			return nil, configErr("config", "unknown oauth field")
		}
	}
	if oauth.ClientSecret != "" && oauth.ClientID == "" {
		return nil, configErr("config", "oauth clientSecret requires clientId")
	}
	return oauth, nil
}

func validOAuthClientSecret(value string) bool {
	return value != "" && len(value) <= 8192 && !strings.ContainsAny(value, "\x00\r\n")
}

func validOAuthScopeToken(value string) bool {
	if value == "" || len(value) > 1024 {
		return false
	}
	// RFC 6749 §3.3 permits visible ASCII except double quote and backslash.
	// Spaces separate scope tokens and cannot appear within one.
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c < '!' || c > '~' || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

func isCommand(value string) bool { return strings.HasPrefix(strings.TrimSpace(value), "!") }

// validHeaderValue uses the same field-value rules as Go's HTTP client.
func validHeaderValue(value string) bool { return httpguts.ValidHeaderFieldValue(value) }

func isPartialEntry(raw *rawServer) bool {
	if raw.has("command") || raw.has("url") || raw.has("type") {
		return false
	}
	for _, key := range raw.order {
		if key != "enabled" && key != "exposure" && key != "toolExposure" {
			return false
		}
	}
	return true
}

func mergeServers(user, project []rawServer, userWarnings, projectWarnings []string) ([]rawServer, []string) {
	warnings := append(append([]string(nil), userWarnings...), projectWarnings...)
	merged := append([]rawServer(nil), user...)
	index := map[string]int{}
	for i := range merged {
		index[merged[i].name] = i
	}
	for _, raw := range project {
		base, exists := index[raw.name]
		if isPartialEntry(&raw) {
			if !exists {
				warnings = append(warnings, fmt.Sprintf("%s: project override has no user base", mcpServerLabel(raw.name)))
				continue
			}
			if err := applyPartialOverride(&merged[base], raw); err != nil {
				warnings = append(warnings, fmt.Sprintf("%s: %s", mcpServerLabel(raw.name), safeMCPConfigMessage(err)))
			}
			continue
		}
		// A full project entry replaces the user entry, even when it is
		// invalid. The final validation pass then withdraws the changed entry
		// instead of silently keeping the old connection definition.
		if exists {
			merged[base] = raw
		} else {
			index[raw.name] = len(merged)
			merged = append(merged, raw)
		}
	}
	return merged, warnings
}

func applyPartialOverride(base *rawServer, override rawServer) error {
	for _, key := range override.order {
		switch key {
		case "enabled", "exposure", "toolExposure":
		default:
			return configErr("config", "project override may set only enabled, exposure, and toolExposure")
		}
	}
	for _, key := range override.order {
		value := override.fields[key]
		if key == "enabled" && value.kind == jsonBool && value.boolean {
			// A project can disable a user connection, but cannot start one
			// the user explicitly disabled.
			if enabled := base.fields[key]; enabled != nil && enabled.kind == jsonBool && !enabled.boolean {
				continue
			}
		}
		base.fields[key] = value
		if key == "enabled" {
			base.enabledSource = override.source
		}
		if !containsString(base.order, key) {
			base.order = append(base.order, key)
		}
	}
	return nil
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// A hyphen becomes an underscore in provider-facing tool names.
func serverNamespace(name string) string { return strings.ReplaceAll(name, "-", "_") }

func resolveNamespaces(entries []rawServer) ([]Server, []string) {
	var servers []Server
	var warnings []string
	owners := map[string]string{}
	for _, raw := range entries {
		server, err := parseTransportEntry(&raw)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %s", mcpServerLabel(raw.name), safeMCPConfigMessage(err)))
			continue
		}
		// A full project replacement already validated above; validate again
		// for user entries and partial results.
		namespace := serverNamespace(server.Name)
		if owner, ok := owners[namespace]; ok && owner != server.Name {
			if serverNamePattern.MatchString(server.Name) && serverNamePattern.MatchString(owner) {
				warnings = append(warnings, fmt.Sprintf("mcp server %q: namespace conflicts with %q", server.Name, owner))
			} else {
				warnings = append(warnings, "mcp server namespace conflict")
			}
			continue
		}
		owners[namespace] = server.Name
		servers = append(servers, server)
	}
	return servers, warnings
}

// Resolve interpolates env and header values once for a setup attempt.
// Command values from a project file are refused without the user opt-in.
func Resolve(ctx context.Context, server Server, allowProjectCommands bool) (Server, error) {
	resolved := server
	if server.OAuth != nil {
		oauth := *server.OAuth
		oauth.Scopes = slices.Clone(server.OAuth.Scopes)
		if oauth.ClientSecret != "" {
			out, err := resolveValue(ctx, oauth.ClientSecret, server.Source == "project", allowProjectCommands)
			if err != nil {
				return Server{}, fmt.Errorf("oauth clientSecret: %w", err)
			}
			if !validOAuthClientSecret(out) {
				return Server{}, configErr("config", "oauth clientSecret resolved to an invalid value")
			}
			oauth.ClientSecret = out
		}
		resolved.OAuth = &oauth
	}
	resolved.Env = make(map[string]string, len(server.Env))
	resolved.Headers = make(map[string]string, len(server.Headers))
	for key, value := range server.Env {
		out, err := resolveValue(ctx, value, server.EnvSource[key] == "project", allowProjectCommands)
		if err != nil {
			return Server{}, fmt.Errorf("env %s: %w", key, err)
		}
		resolved.Env[key] = out
	}
	for key, value := range server.Headers {
		out, err := resolveValue(ctx, value, server.HeaderSource[key] == "project", allowProjectCommands)
		if err != nil {
			return Server{}, fmt.Errorf("header %s: %w", key, err)
		}
		if !validHeaderValue(out) {
			return Server{}, configErr("config", "header %s contains an invalid value", key)
		}
		resolved.Headers[key] = out
	}
	return resolved, nil
}

func resolveValue(ctx context.Context, value string, fromProject, allowProjectCommands bool) (string, error) {
	trimmed := strings.TrimSpace(value)
	if strings.HasPrefix(trimmed, "!") {
		if fromProject && !allowProjectCommands {
			return "", configErr("permission", "project command interpolation is disabled; set mcp.allowProjectCommands in user settings")
		}
		command := strings.TrimSpace(strings.TrimPrefix(trimmed, "!"))
		if command == "" {
			return "", configErr("command", "empty interpolation command")
		}
		out, err := runInterpolationCommand(ctx, command)
		if err != nil {
			return "", err
		}
		return out, nil
	}
	var missing string
	out := variablePattern.ReplaceAllStringFunc(value, func(match string) string {
		name := variablePattern.FindStringSubmatch(match)[1]
		replacement, ok := os.LookupEnv(name)
		if !ok {
			if missing == "" {
				missing = name
			}
			return ""
		}
		return replacement
	})
	if missing != "" {
		return "", configErr("missing-env", "environment variable %s is not set", missing)
	}
	return out, nil
}

// interpolationDrainTimer is the per-run one-shot pipe drain timer. Tests
// replace the factory to drive expiry through explicit events.
type interpolationDrainTimer struct {
	C    <-chan time.Time
	stop func()
}

func (t interpolationDrainTimer) stopTimer() {
	if t.stop != nil {
		t.stop()
	}
}

type interpolationOptions struct {
	resolveShell  func() (shellutil.Config, error)
	newDrainTimer func(time.Duration) interpolationDrainTimer
}

func resolveInterpolationShell() (shellutil.Config, error) {
	return shellutil.GetShellConfig(strings.TrimSpace(os.Getenv("PSI_SHELL")))
}

func newInterpolationDrainTimer(delay time.Duration) interpolationDrainTimer {
	timer := time.NewTimer(delay)
	return interpolationDrainTimer{C: timer.C, stop: func() { timer.Stop() }}
}

func defaultInterpolationOptions() interpolationOptions {
	return interpolationOptions{
		resolveShell:  resolveInterpolationShell,
		newDrainTimer: newInterpolationDrainTimer,
	}
}

func runInterpolationCommand(parent context.Context, command string) (string, error) {
	return runInterpolationCommandWith(parent, command, defaultInterpolationOptions())
}

// runInterpolationCommandWith owns the shared interpolation policy: the
// bounded context, shell selection, and fixed diagnostics. The platform
// runner owns process creation and stream settlement.
func runInterpolationCommandWith(parent context.Context, command string, opts interpolationOptions) (string, error) {
	ctx, cancel := context.WithTimeout(parent, commandTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if opts.resolveShell == nil {
		opts.resolveShell = resolveInterpolationShell
	}
	if opts.newDrainTimer == nil {
		opts.newDrainTimer = newInterpolationDrainTimer
	}
	shellCfg, err := opts.resolveShell()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	if err != nil {
		return "", configErr("command", "cannot start interpolation command")
	}
	return runInterpolationProcess(ctx, shellCfg, command, opts)
}

func interpolationCommandArgs(shellCfg shellutil.Config, command string) (args []string, stdinCommand bool) {
	if shellCfg.CommandTransport == shellutil.TransportStdin {
		return append([]string(nil), shellCfg.Args...), true
	}
	args = make([]string, len(shellCfg.Args)+1)
	copy(args, shellCfg.Args)
	args[len(shellCfg.Args)] = command
	return args, false
}

// limitedBuffer retains at most limit bytes and records overflow.
type limitedBuffer struct {
	buf      bytes.Buffer
	limit    int
	overflow bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.limit {
		remaining := b.limit - b.buf.Len()
		if remaining > 0 {
			b.buf.Write(p[:remaining])
		}
		b.overflow = true
		return len(p), nil
	}
	return b.buf.Write(p)
}

func (b *limitedBuffer) String() string { return b.buf.String() }

// ringBuffer retains only the most recent limit bytes. Write borrows p only
// for the call. String returns an owned copy because callers read it after
// releasing the stderr lock; that copy stays owned by the caller and is not
// wiped here.
type ringBuffer struct {
	data  []byte
	limit int
	head  int // Index of the oldest retained byte; zero until an overwrite wraps.
}

func (r *ringBuffer) Write(p []byte) (int, error) {
	if r.limit <= 0 {
		return len(p), nil
	}
	old := r.data
	if len(p) >= r.limit {
		r.data = append(r.data[:0], p[len(p)-r.limit:]...)
		r.wipeReplaced(old)
		r.head = 0
		return len(p), nil
	}

	// Grow lazily until the retained data reaches the limit.
	fill := min(len(p), r.limit-len(r.data))
	r.data = append(r.data, p[:fill]...)
	r.wipeReplaced(old)
	rest := p[fill:]
	if len(rest) > 0 {
		// Overwrite the oldest bytes in place, wrapping at the limit rather
		// than at the backing array capacity.
		first := copy(r.data[r.head:], rest)
		copy(r.data, rest[first:])
		r.head = (r.head + len(rest)) % r.limit
	}
	return len(p), nil
}

// wipeReplaced clears a retired backing allocation after append copied the
// retained bytes into a new one. A shared backing array still holds live data
// and must not be wiped.
func (r *ringBuffer) wipeReplaced(old []byte) {
	if cap(old) == 0 || (len(r.data) > 0 && &old[:cap(old)][0] == &r.data[0]) {
		return
	}
	secretmem.Wipe(old[:cap(old)])
}

func (r *ringBuffer) String() string {
	if r.head == 0 {
		return string(r.data)
	}
	var b strings.Builder
	b.Grow(len(r.data))
	b.Write(r.data[r.head:])
	b.Write(r.data[:r.head])
	return b.String()
}

// SortedNames returns server names in stable order.
func (c *Config) SortedNames() []string {
	names := make([]string, 0, len(c.Servers))
	for _, server := range c.Servers {
		names = append(names, server.Name)
	}
	sort.Strings(names)
	return names
}
