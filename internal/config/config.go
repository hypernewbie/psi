// Package config loads the narrow supported subset (Phase 4).
//
// Supported keys (COMPATIBILITY.md): defaultProvider, defaultModel,
// defaultThinkingLevel, modelThinkingLevels, sessionDir, defaultTools, skills,
// enableSkillCommands, language,
// compaction{enabled,reserveTokens,keepRecentTokens,modelOverrides}, shellPath,
// compaction.evictToolResults, compaction.keepRecentToolResults,
// shellCommandPrefix, network timeouts/retries, instructions, models.json
// endpoint metadata, auth env refs, quietStartup. Everything else is
// ignored (harmless UI prefs) or rejected (active providers/credentials).
package config

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/hypernewbie/psi/internal/modelmeta"
	"github.com/hypernewbie/psi/internal/providerregistry"
)

// Thinking levels in the supported mapping.
var ValidThinkingLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

func numericSetting(value any) (float64, bool) {
	f, ok := value.(float64)
	return f, ok && !math.IsNaN(f) && !math.IsInf(f, 0)
}

func clampDisplaySetting(value float64, minValue, maxValue int) int {
	if value <= float64(minValue) {
		return minValue
	}
	if value >= float64(maxValue) {
		return maxValue
	}
	return int(math.Floor(value))
}

func validThinking(s string) bool {
	for _, v := range ValidThinkingLevels {
		if v == s {
			return true
		}
	}
	return false
}

func validCompactionModelKey(key string) bool {
	parts := strings.SplitN(key, "/", 2)
	return len(parts) == 2 && strings.TrimSpace(parts[0]) == parts[0] && parts[0] != "" && strings.TrimSpace(parts[1]) == parts[1] && parts[1] != ""
}

// Compaction settings subset.
type CompactionConfig struct {
	Enabled               bool
	ReserveTokens         int
	KeepRecentTokens      int
	EvictToolResults      bool
	KeepRecentToolResults int
	ModelOverrides        map[string]CompactionModelOverride
}

type CompactionModelOverride struct {
	ReserveTokens *int
}

func (c CompactionConfig) ReserveForModel(providerID, modelID string) int {
	if override, ok := c.ModelOverrides[providerID+"/"+modelID]; ok && override.ReserveTokens != nil {
		return *override.ReserveTokens
	}
	return c.ReserveTokens
}

// Settings is the supported configuration subset with resolution bases.
type Settings struct {
	Theme                   string
	ThemePaths              []string
	UserThemePaths          []string
	ProjectThemePaths       []string
	TerminalTrueColor       string // "auto", "true", or "false"
	EditorPaddingX          int
	OutputPad               int
	AutocompleteMaxVisible  int
	MarkdownCodeBlockIndent string
	// ContextUsageDisplay selects the footer context caption: "percent" or
	// "tokens". The bar keeps percentage-based fill and color either way.
	ContextUsageDisplay string
	DefaultProvider     string
	DefaultModel        string
	DefaultThinking     string
	// DefaultThinkingSet reports that a settings file provided
	// defaultThinkingLevel. Pi uses that value when the model changes.
	DefaultThinkingSet bool
	// ModelThinkingLevels maps "provider/modelId" to a default thinking
	// level. Pi stores the same map under modelThinkingLevels.
	ModelThinkingLevels map[string]string
	SteeringMode        string // "one-at-a-time" (Pi default) or "all"
	FollowUpMode        string // "one-at-a-time" (Pi default) or "all"
	Language            string // built-in prompt language: "en" or "zh"
	SessionDir          string
	SessionDirSource    string // "cli"|"env"|"settings"|"default"
	DefaultTools        []string
	Skills              []string
	EnableSkills        bool
	// HideThinkingBlock hides reasoning blocks behind Pi's collapsed label.
	HideThinkingBlock bool
	// SoftWrap emits committed prose as complete logical lines so the
	// terminal wraps them. Copying a paragraph then keeps it intact.
	SoftWrap             bool
	Compaction           CompactionConfig
	ShellPath            string
	ShellPrefix          string
	HTTPIdleTimeoutMs    int64 // milliseconds; 0 or -1 disables the idle timer
	MaxRetries           int
	RetryBaseDelayMs     int
	RetryMaxAgentDelayMs int
	QuietStartup         bool
	// DefaultProjectTrust is the global trust default: "ask", "always", or
	// "never". It matches pi's defaultProjectTrust setting.
	DefaultProjectTrust string
	// MCPAllowProjectCommands permits whole-value !command interpolation in a
	// trusted project's .pi/mcp.json. It is user-only.
	MCPAllowProjectCommands bool
	MCPOAuthTimeouts        MCPOAuthTimeouts
	// Diagnostics for skipped unsupported resources.
	Warnings []string
}

var defaultToolNames = []string{"read", "bash", "edit", "write", "web_search", "fetch_content", "get_search_content"}

// selectableToolNames includes optional built-in tools (such as powershell on
// Windows, and the multi-file read_many tool) in canonical order without
// enabling them in defaultSettings().
var selectableToolNames = []string{"read", "read_many", "bash", "powershell", "edit", "write", "web_search", "fetch_content", "get_search_content"}

// multiFileToolBases maps each multi-file tool to the single-file tool it
// needs. A multi-file tool never restores file access that tool selection
// disabled.
var multiFileToolBases = map[string]string{"read_many": "read"}

// DefaultToolsCSV lists the selectable built-in tools in their canonical order.
func DefaultToolsCSV() string {
	return strings.Join(selectableToolNames, ",")
}

func defaultSettings() Settings {
	return Settings{
		Theme:                   "system",
		TerminalTrueColor:       "auto",
		OutputPad:               1,
		AutocompleteMaxVisible:  5,
		MarkdownCodeBlockIndent: "  ",
		ContextUsageDisplay:     "percent",
		DefaultThinking:         "off",
		ModelThinkingLevels:     map[string]string{},
		SteeringMode:            "one-at-a-time",
		FollowUpMode:            "one-at-a-time",
		Language:                LanguageEnglish,
		DefaultTools:            slices.Clone(defaultToolNames),
		EnableSkills:            true,
		SoftWrap:                true,
		Compaction:              CompactionConfig{Enabled: true, ReserveTokens: 16384, KeepRecentTokens: 20000, EvictToolResults: true, KeepRecentToolResults: 4},
		MaxRetries:              3,
		RetryBaseDelayMs:        2000,
		RetryMaxAgentDelayMs:    60000,
		HTTPIdleTimeoutMs:       300000,
		DefaultProjectTrust:     "ask",
		MCPOAuthTimeouts:        (MCPOAuthTimeouts{}).WithDefaults(),
	}
}

// rawSettings mirrors the JSON shape for supported keys; unknown keys are ignored.
type rawSettings struct {
	Theme    *string  `json:"theme"`
	Themes   []string `json:"themes"`
	Terminal *struct {
		TrueColor any `json:"trueColor"`
	} `json:"terminal"`
	EditorPaddingX         any `json:"editorPaddingX"`
	OutputPad              any `json:"outputPad"`
	SoftWrap               any `json:"softWrap"`
	AutocompleteMaxVisible any `json:"autocompleteMaxVisible"`
	Markdown               *struct {
		CodeBlockIndent *string `json:"codeBlockIndent"`
	} `json:"markdown"`
	ContextUsageDisplay *string           `json:"contextUsageDisplay"`
	DefaultProvider     *string           `json:"defaultProvider"`
	DefaultModel        *string           `json:"defaultModel"`
	DefaultThinking     *string           `json:"defaultThinkingLevel"`
	ModelThinkingLevels map[string]string `json:"modelThinkingLevels"`
	SteeringMode        *string           `json:"steeringMode"`
	FollowUpMode        *string           `json:"followUpMode"`
	Language            *string           `json:"language"`
	SessionDir          *string           `json:"sessionDir"`
	DefaultTools        []string          `json:"defaultTools"`
	Skills              any               `json:"skills"`
	EnableSkillCommands *bool             `json:"enableSkillCommands"`
	HideThinkingBlock   *bool             `json:"hideThinkingBlock"`
	Compaction          *struct {
		Enabled               *bool `json:"enabled"`
		ReserveTokens         *int  `json:"reserveTokens"`
		KeepRecentTokens      *int  `json:"keepRecentTokens"`
		EvictToolResults      *bool `json:"evictToolResults"`
		KeepRecentToolResults *int  `json:"keepRecentToolResults"`
		ModelOverrides        map[string]struct {
			ReserveTokens *int `json:"reserveTokens"`
		} `json:"modelOverrides"`
	} `json:"compaction"`
	ShellPath           *string `json:"shellPath"`
	ShellCommandPrefix  *string `json:"shellCommandPrefix"`
	HTTPIdleTimeoutMs   any     `json:"httpIdleTimeoutMs"`
	QuietStartup        any     `json:"quietStartup"`
	DefaultProjectTrust *string `json:"defaultProjectTrust"`
	MCP                 *struct {
		AllowProjectCommands *bool `json:"allowProjectCommands"`
	} `json:"mcp"`
	MaxRetries *int `json:"maxRetries"`
	Retry      *struct {
		Enabled         *bool `json:"enabled"`
		MaxRetries      *int  `json:"maxRetries"`
		BaseDelayMs     *int  `json:"baseDelayMs"`
		MaxAgentDelayMs *int  `json:"maxAgentDelayMs"`
	} `json:"retry"`
}

// LoadResult carries merged settings plus per-file diagnostics.
type LoadResult struct {
	Settings Settings
	// Sources records which file provided each scalar (for precedence tests).
	Sources map[string]string
}

// LoadSettings reads user settings.json then project .pi/settings.json.
// Project overrides user for supported scalars; defaultTools uses Pi's
// replacement and +/- semantics; compaction merges per-field and by model.
func LoadSettings(userPath, projectPath string, projectConsent bool) (LoadResult, error) {
	loaded := LoadResult{Settings: defaultSettings(), Sources: map[string]string{}}
	var err error
	if loaded, err = applySettingsFile(loaded, userPath, "user:"+userPath); err != nil {
		return LoadResult{}, err
	}
	if projectConsent {
		if loaded, err = applySettingsFile(loaded, projectPath, "project:"+projectPath); err != nil {
			return LoadResult{}, err
		}
	}
	return validateSettings(loaded)
}

// LoadProjectSettings applies project settings.json on top of an earlier load.
// base is consumed: applyRaw mutates its slices and maps in place.
func LoadProjectSettings(base LoadResult, projectPath string) (LoadResult, error) {
	loaded, err := applySettingsFile(base, projectPath, "project:"+projectPath)
	if err != nil {
		return LoadResult{}, err
	}
	return validateSettings(loaded)
}

func applySettingsFile(loaded LoadResult, path, src string) (LoadResult, error) {
	if loaded.Sources == nil {
		loaded.Sources = map[string]string{}
	}
	data, err := readJSONFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return loaded, nil
		}
		return LoadResult{}, fmt.Errorf("%s: %w", path, err)
	}
	if err := applyRaw(data, &loaded.Settings, loaded.Sources, src); err != nil {
		return LoadResult{}, fmt.Errorf("%s: %w", path, err)
	}
	return loaded, nil
}

func validateSettings(loaded LoadResult) (LoadResult, error) {
	if loaded.Settings.DefaultThinking != "" && !validThinking(loaded.Settings.DefaultThinking) {
		return LoadResult{}, fmt.Errorf("unsupported defaultThinkingLevel %q", loaded.Settings.DefaultThinking)
	}
	keys := make([]string, 0, len(loaded.Settings.ModelThinkingLevels))
	for key := range loaded.Settings.ModelThinkingLevels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if level := loaded.Settings.ModelThinkingLevels[key]; !validThinking(level) {
			return LoadResult{}, fmt.Errorf("unsupported modelThinkingLevels[%q] %q", key, level)
		}
	}
	return loaded, nil
}

func readJSONFile(path string) (map[string]any, error) {
	if path == "" {
		return nil, os.ErrNotExist
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	// Strip BOM like Pi.
	b = stripBOM(b)
	if !json.Valid(b) {
		return nil, fmt.Errorf("malformed JSON")
	}
	var v map[string]any
	dec := json.NewDecoder(bytesReader(b))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("malformed JSON: %w", err)
	}
	return v, nil
}

// configHomeDir prefers an explicitly set HOME, which tests and cross-platform
// tooling rely on, before the platform user-home lookup. On Windows,
// os.UserHomeDir returns USERPROFILE even when HOME points elsewhere.
func configHomeDir() string {
	if home := os.Getenv("HOME"); home != "" {
		return home
	}
	if home, err := os.UserHomeDir(); err == nil {
		return home
	}
	return ""
}

func resolveConfiguredResourcePath(base, input string) string {
	prefix, path := "", input
	if len(path) > 0 && strings.ContainsRune("!+-", rune(path[0])) {
		prefix, path = path[:1], path[1:]
	}
	if path == "~" || strings.HasPrefix(path, "~/") {
		if home := configHomeDir(); home != "" {
			if path == "~" {
				path = home
			} else {
				path = filepath.Join(home, strings.TrimPrefix(path, "~/"))
			}
		}
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(base, path)
	}
	return prefix + filepath.Clean(path)
}

func applyRaw(data map[string]any, out *Settings, sources map[string]string, src string) error {
	// Re-marshal through rawSettings for typed validation of supported keys.
	b, _ := json.Marshal(data)
	var raw rawSettings
	if err := json.Unmarshal(b, &raw); err != nil {
		return fmt.Errorf("malformed values: %w", err)
	}
	set := func(key, val string) {
		if val != "" {
			sources[key] = src
		}
	}
	if _, present := data["theme"]; present && raw.Theme == nil {
		return fmt.Errorf("theme must be a string")
	}
	if raw.Theme != nil {
		out.Theme = *raw.Theme
		sources["theme"] = src
	}
	if _, present := data["themes"]; present && raw.Themes == nil {
		return fmt.Errorf("themes must be an array of paths")
	}
	if raw.Themes != nil {
		base := filepath.Dir(strings.SplitN(src, ":", 2)[1])
		for _, path := range raw.Themes {
			if strings.TrimSpace(path) == "" {
				return fmt.Errorf("themes entries must not be empty")
			}
			resolved := resolveConfiguredResourcePath(base, path)
			out.ThemePaths = append(out.ThemePaths, resolved)
			if strings.HasPrefix(src, "project:") {
				out.ProjectThemePaths = append(out.ProjectThemePaths, resolved)
			} else {
				out.UserThemePaths = append(out.UserThemePaths, resolved)
			}
		}
		sources["themes"] = src
	}
	if _, present := data["terminal"]; present && raw.Terminal == nil {
		return fmt.Errorf("terminal must be an object")
	}
	if raw.Terminal != nil {
		terminalSettings, _ := data["terminal"].(map[string]any)
		_, hasTrueColor := terminalSettings["trueColor"]
		if hasTrueColor && raw.Terminal.TrueColor == nil {
			return fmt.Errorf("terminal.trueColor must be boolean or \"auto\"")
		}
	}
	if raw.Terminal != nil && raw.Terminal.TrueColor != nil {
		switch value := raw.Terminal.TrueColor.(type) {
		case bool:
			out.TerminalTrueColor = strconv.FormatBool(value)
		case string:
			if value != "auto" {
				return fmt.Errorf("terminal.trueColor must be boolean or \"auto\"")
			}
			out.TerminalTrueColor = value
		default:
			return fmt.Errorf("terminal.trueColor must be boolean or \"auto\"")
		}
		sources["terminal.trueColor"] = src
	}
	if _, present := data["editorPaddingX"]; present {
		value, ok := numericSetting(raw.EditorPaddingX)
		if !ok {
			return fmt.Errorf("editorPaddingX must be a number")
		}
		out.EditorPaddingX = clampDisplaySetting(value, 0, 3)
		sources["editorPaddingX"] = src
	}
	if _, present := data["outputPad"]; present {
		value, ok := numericSetting(raw.OutputPad)
		if !ok {
			return fmt.Errorf("outputPad must be a number")
		}
		out.OutputPad = 1
		if value == 0 {
			out.OutputPad = 0
		}
		sources["outputPad"] = src
	}
	if _, present := data["softWrap"]; present {
		value, ok := raw.SoftWrap.(bool)
		if !ok {
			return fmt.Errorf("softWrap must be a boolean")
		}
		out.SoftWrap = value
		sources["softWrap"] = src
	}
	if _, present := data["autocompleteMaxVisible"]; present {
		value, ok := numericSetting(raw.AutocompleteMaxVisible)
		if !ok {
			return fmt.Errorf("autocompleteMaxVisible must be a number")
		}
		out.AutocompleteMaxVisible = clampDisplaySetting(value, 3, 20)
		sources["autocompleteMaxVisible"] = src
	}
	if _, present := data["markdown"]; present && raw.Markdown == nil {
		return fmt.Errorf("markdown must be an object")
	}
	if raw.Markdown != nil {
		markdownSettings, _ := data["markdown"].(map[string]any)
		if _, present := markdownSettings["codeBlockIndent"]; present && raw.Markdown.CodeBlockIndent == nil {
			return fmt.Errorf("markdown.codeBlockIndent must be a string")
		}
		if raw.Markdown.CodeBlockIndent != nil {
			out.MarkdownCodeBlockIndent = *raw.Markdown.CodeBlockIndent
			sources["markdown.codeBlockIndent"] = src
		}
	}
	if _, present := data["contextUsageDisplay"]; present && raw.ContextUsageDisplay == nil {
		return fmt.Errorf("contextUsageDisplay must be a string")
	}
	if raw.ContextUsageDisplay != nil {
		switch *raw.ContextUsageDisplay {
		case "percent", "tokens":
			out.ContextUsageDisplay = *raw.ContextUsageDisplay
			sources["contextUsageDisplay"] = src
		default:
			return fmt.Errorf("contextUsageDisplay must be \"percent\" or \"tokens\"")
		}
	}
	if raw.DefaultProvider != nil {
		out.DefaultProvider = *raw.DefaultProvider
		set("defaultProvider", *raw.DefaultProvider)
	}
	if raw.DefaultModel != nil {
		out.DefaultModel = *raw.DefaultModel
		set("defaultModel", *raw.DefaultModel)
	}
	if raw.DefaultThinking != nil {
		out.DefaultThinking = *raw.DefaultThinking
		out.DefaultThinkingSet = true
		set("defaultThinkingLevel", *raw.DefaultThinking)
	}
	if raw.ModelThinkingLevels != nil {
		if out.ModelThinkingLevels == nil {
			out.ModelThinkingLevels = map[string]string{}
		}
		for key, level := range raw.ModelThinkingLevels {
			out.ModelThinkingLevels[key] = level
		}
		sources["modelThinkingLevels"] = src
	}
	if raw.SteeringMode != nil {
		if *raw.SteeringMode != "all" && *raw.SteeringMode != "one-at-a-time" {
			return fmt.Errorf("steeringMode must be \"all\" or \"one-at-a-time\"")
		}
		out.SteeringMode = *raw.SteeringMode
		set("steeringMode", *raw.SteeringMode)
	}
	if raw.FollowUpMode != nil {
		if *raw.FollowUpMode != "all" && *raw.FollowUpMode != "one-at-a-time" {
			return fmt.Errorf("followUpMode must be \"all\" or \"one-at-a-time\"")
		}
		out.FollowUpMode = *raw.FollowUpMode
		set("followUpMode", *raw.FollowUpMode)
	}
	if _, present := data["language"]; present && raw.Language == nil {
		return fmt.Errorf("language must be \"en\" or \"zh\"")
	}
	if raw.Language != nil {
		if !ValidLanguage(*raw.Language) {
			return fmt.Errorf("unsupported language %q", *raw.Language)
		}
		out.Language = *raw.Language
		set("language", *raw.Language)
	}
	if raw.SessionDir != nil {
		out.SessionDir = *raw.SessionDir
		out.SessionDirSource = "settings"
		set("sessionDir", *raw.SessionDir)
	}
	if raw.DefaultTools != nil {
		tools, err := ResolveTools(raw.DefaultTools, out.DefaultTools)
		if err != nil {
			return err
		}
		out.DefaultTools = tools
		set("defaultTools", strings.Join(tools, ","))
	}
	if raw.Skills != nil {
		skills, err := parseSkillsField(raw.Skills)
		if err != nil {
			return fmt.Errorf("skills: %w", err)
		}
		// Resolve each source before combining resource lists.
		base := filepath.Dir(strings.SplitN(src, ":", 2)[1])
		for _, path := range skills {
			prefix := ""
			if strings.HasPrefix(path, "+") || strings.HasPrefix(path, "-") || strings.HasPrefix(path, "!") {
				prefix, path = path[:1], path[1:]
			}
			if strings.HasPrefix(path, "~/") {
				path = filepath.Join(configHomeDir(), path[2:])
			} else if !filepath.IsAbs(path) {
				path = filepath.Join(base, path)
			}
			out.Skills = append(out.Skills, prefix+path)
		}
		set("skills", strings.Join(skills, ","))
	}
	if raw.EnableSkillCommands != nil {
		out.EnableSkills = *raw.EnableSkillCommands
		set("enableSkillCommands", "set")
	}
	if raw.HideThinkingBlock != nil {
		out.HideThinkingBlock = *raw.HideThinkingBlock
		set("hideThinkingBlock", "set")
	}
	if raw.Compaction != nil {
		if raw.Compaction.Enabled != nil {
			out.Compaction.Enabled = *raw.Compaction.Enabled
			set("compaction.enabled", "set")
		}
		if raw.Compaction.ReserveTokens != nil {
			if *raw.Compaction.ReserveTokens < 0 {
				return fmt.Errorf("compaction.reserveTokens must be >= 0")
			}
			out.Compaction.ReserveTokens = *raw.Compaction.ReserveTokens
			set("compaction.reserveTokens", "set")
		}
		if raw.Compaction.KeepRecentTokens != nil {
			if *raw.Compaction.KeepRecentTokens < 0 {
				return fmt.Errorf("compaction.keepRecentTokens must be >= 0")
			}
			out.Compaction.KeepRecentTokens = *raw.Compaction.KeepRecentTokens
			set("compaction.keepRecentTokens", "set")
		}
		compactionSettings, _ := data["compaction"].(map[string]any)
		if _, present := compactionSettings["evictToolResults"]; present && raw.Compaction.EvictToolResults == nil {
			return fmt.Errorf("compaction.evictToolResults must be a boolean")
		}
		if raw.Compaction.EvictToolResults != nil {
			out.Compaction.EvictToolResults = *raw.Compaction.EvictToolResults
			set("compaction.evictToolResults", "set")
		}
		if _, present := compactionSettings["keepRecentToolResults"]; present && raw.Compaction.KeepRecentToolResults == nil {
			return fmt.Errorf("compaction.keepRecentToolResults must be an integer")
		}
		if raw.Compaction.KeepRecentToolResults != nil {
			if *raw.Compaction.KeepRecentToolResults < 0 {
				return fmt.Errorf("compaction.keepRecentToolResults must be >= 0")
			}
			out.Compaction.KeepRecentToolResults = *raw.Compaction.KeepRecentToolResults
			set("compaction.keepRecentToolResults", "set")
		}
		if raw.Compaction.ModelOverrides != nil {
			if out.Compaction.ModelOverrides == nil {
				out.Compaction.ModelOverrides = make(map[string]CompactionModelOverride)
			}
			for modelKey, rawOverride := range raw.Compaction.ModelOverrides {
				if !validCompactionModelKey(modelKey) {
					return fmt.Errorf("compaction.modelOverrides key %q must be provider/model", modelKey)
				}
				override := out.Compaction.ModelOverrides[modelKey]
				if rawOverride.ReserveTokens != nil {
					if *rawOverride.ReserveTokens < 0 {
						return fmt.Errorf("compaction.modelOverrides[%q].reserveTokens must be >= 0", modelKey)
					}
					value := *rawOverride.ReserveTokens
					override.ReserveTokens = &value
				}
				out.Compaction.ModelOverrides[modelKey] = override
			}
			set("compaction.modelOverrides", "set")
		}
	}
	if raw.ShellPath != nil {
		out.ShellPath = *raw.ShellPath
		set("shellPath", *raw.ShellPath)
	}
	if raw.ShellCommandPrefix != nil {
		out.ShellPrefix = *raw.ShellCommandPrefix
		set("shellCommandPrefix", *raw.ShellCommandPrefix)
	}
	if raw.HTTPIdleTimeoutMs != nil {
		switch v := raw.HTTPIdleTimeoutMs.(type) {
		case float64:
			if v < 0 || v > 86400000 || v != float64(int64(v)) {
				return fmt.Errorf("httpIdleTimeoutMs must be an integer from 0 to 86400000")
			}
			out.HTTPIdleTimeoutMs = int64(v)
		case string:
			if v == "disabled" {
				out.HTTPIdleTimeoutMs = -1
			} else {
				return fmt.Errorf("httpIdleTimeoutMs must be a number or \"disabled\"")
			}
		default:
			return fmt.Errorf("httpIdleTimeoutMs must be a number or \"disabled\"")
		}
		set("httpIdleTimeoutMs", "set")
	}
	if raw.QuietStartup != nil {
		switch v := raw.QuietStartup.(type) {
		case bool:
			out.QuietStartup = v
		case string:
			out.QuietStartup = (v == "header" || v == "true")
		default:
			return fmt.Errorf("quietStartup must be boolean or \"header\"")
		}
		set("quietStartup", "set")
	}
	if raw.MaxRetries != nil {
		out.MaxRetries = *raw.MaxRetries
	}
	if raw.DefaultProjectTrust != nil {
		switch *raw.DefaultProjectTrust {
		case "ask", "always", "never":
			// Pi reads this setting from the global settings only.
			if strings.HasPrefix(src, "user:") {
				out.DefaultProjectTrust = *raw.DefaultProjectTrust
			}
		default:
			return fmt.Errorf("defaultProjectTrust must be \"ask\", \"always\", or \"never\"")
		}
		set("defaultProjectTrust", "set")
	}
	if raw.MCP != nil && raw.MCP.AllowProjectCommands != nil {
		if strings.HasPrefix(src, "user:") {
			out.MCPAllowProjectCommands = *raw.MCP.AllowProjectCommands
			set("mcp.allowProjectCommands", "set")
		} else {
			out.Warnings = append(out.Warnings, "mcp.allowProjectCommands is user-only and was ignored")
			set("mcp.allowProjectCommands", "ignored")
		}
	}
	if err := applyMCPOAuthTimeouts(data, out, sources, src, strings.HasPrefix(src, "user:")); err != nil {
		return err
	}
	if raw.Retry != nil {
		if raw.Retry.MaxRetries != nil {
			out.MaxRetries = *raw.Retry.MaxRetries
		}
		if raw.Retry.BaseDelayMs != nil {
			out.RetryBaseDelayMs = *raw.Retry.BaseDelayMs
		}
		if raw.Retry.MaxAgentDelayMs != nil {
			out.RetryMaxAgentDelayMs = *raw.Retry.MaxAgentDelayMs
		}
		if raw.Retry.Enabled != nil && !*raw.Retry.Enabled {
			out.MaxRetries = 0
		}
	}
	if out.MaxRetries < 0 || out.MaxRetries > 10 {
		return fmt.Errorf("retry.maxRetries must be between 0 and 10")
	}
	return nil
}

// ResolveTools implements Pi defaultTools semantics: plain names replace the
// inherited selection; +name/-name add or remove.
func ResolveTools(list, inherited []string) ([]string, error) {
	if len(list) == 0 {
		return []string{}, nil
	}
	hasPlain := false
	for _, t := range list {
		if t != "" && t[0] != '+' && t[0] != '-' {
			hasPlain = true
			break
		}
	}
	var base []string
	if hasPlain {
		for _, name := range list {
			if name != "" && name[0] != '+' && name[0] != '-' {
				base = append(base, name)
			}
		}
	} else {
		base = inherited
	}
	set := map[string]bool{}
	for _, t := range base {
		set[t] = true
	}
	for _, t := range list {
		switch {
		case t == "":
			return nil, fmt.Errorf("empty tool name")
		case t[0] == '+':
			name := t[1:]
			if !slices.Contains(selectableToolNames, name) {
				return nil, fmt.Errorf("unknown tool %q", name)
			}
			set[name] = true
		case t[0] == '-':
			name := t[1:]
			if !slices.Contains(selectableToolNames, name) {
				return nil, fmt.Errorf("unknown tool %q", name)
			}
			delete(set, name)
		default:
			if !slices.Contains(selectableToolNames, t) {
				return nil, fmt.Errorf("unknown tool %q", t)
			}
			// Plain names formed the base before modifiers were applied.
		}
	}
	var out []string
	for _, k := range selectableToolNames {
		if !set[k] {
			continue
		}
		if base, multiFile := multiFileToolBases[k]; multiFile && !set[base] {
			continue
		}
		out = append(out, k)
	}
	// Preserve canonical order; empty means --no-tools.
	if hasPlain && len(out) == 0 {
		return []string{}, nil
	}
	return out, nil
}

func parseSkillsField(v any) ([]string, error) {
	switch t := v.(type) {
	case []any:
		var out []string
		for _, e := range t {
			s, ok := e.(string)
			if !ok {
				return nil, fmt.Errorf("skills must be strings")
			}
			out = append(out, s)
		}
		return out, nil
	case []string:
		return t, nil
	default:
		return nil, fmt.Errorf("skills must be an array of strings")
	}
}

// StartupOverrides resolves CLI > session-restored > settings > defaults.
// Returns the effective provider/model/thinking/sessionDir and a concise
// explanation when an explicit value conflicts.
type StartupOverrides struct {
	Provider   string
	Model      string
	Thinking   string
	SessionDir string
	NoSession  bool
	Explain    string
	// ThinkingExplicit reports that CLI, a restored session, or a direct
	// command supplied the level, so model and global defaults must not
	// replace it.
	ThinkingExplicit bool
}

// ResolveStartup implements precedence with conflict explanation.
func ResolveStartup(cliProvider, cliModel, cliThinking, cliSessionDir string, cliNoSession bool, restoredProvider, restoredModel, restoredThinking string, settings Settings, envSessionDir string) StartupOverrides {
	var notes []string
	provider := settings.DefaultProvider
	if restoredProvider != "" {
		provider = restoredProvider
	}
	if cliProvider != "" {
		if restoredProvider != "" && restoredProvider != cliProvider {
			notes = append(notes, fmt.Sprintf("CLI --provider %q overrides restored %q", cliProvider, restoredProvider))
		}
		provider = cliProvider
	}
	model := settings.DefaultModel
	if restoredModel != "" {
		model = restoredModel
	}
	if cliModel != "" {
		if restoredModel != "" && restoredModel != cliModel {
			notes = append(notes, fmt.Sprintf("CLI --model %q overrides restored %q", cliModel, restoredModel))
		}
		model = cliModel
	}
	thinking := settings.DefaultThinking
	if restoredThinking != "" {
		thinking = restoredThinking
	}
	if cliThinking != "" {
		if restoredThinking != "" && restoredThinking != cliThinking {
			notes = append(notes, fmt.Sprintf("CLI --thinking %q overrides restored %q", cliThinking, restoredThinking))
		}
		thinking = cliThinking
	}
	sessionDir := settings.SessionDir
	if settings.SessionDir != "" {
		sessionDir = settings.SessionDir
	}
	if envSessionDir != "" {
		sessionDir = envSessionDir
		notes = append(notes, "session-dir from environment")
	}
	if cliSessionDir != "" {
		if sessionDir != "" && sessionDir != cliSessionDir {
			notes = append(notes, fmt.Sprintf("CLI --session-dir %q overrides %q", cliSessionDir, sessionDir))
		}
		sessionDir = cliSessionDir
	}
	sort.Strings(notes)
	return StartupOverrides{Provider: provider, Model: model, Thinking: thinking, SessionDir: sessionDir, NoSession: cliNoSession, Explain: strings.Join(notes, "; "),
		ThinkingExplicit: cliThinking != "" || restoredThinking != ""}
}

// ResolveThinkingLevel returns the thinking level for providerID/modelID.
// An explicit level (CLI, restored session, or a direct /thinking choice)
// wins. Otherwise a per-model override wins, then the global default when
// the settings file set one, then the carried level.
func ResolveThinkingLevel(settings Settings, providerID, modelID, carried string, explicit bool) string {
	if explicit {
		return carried
	}
	if level, ok := settings.ModelThinkingLevels[providerID+"/"+modelID]; ok {
		return level
	}
	if settings.DefaultThinkingSet {
		return settings.DefaultThinking
	}
	return carried
}

// ResolveCredential supports literal and environment-reference forms.
// Supported: "text", "$VAR", "${VAR}", mixed "prefix-$VAR-suffix" with $$
// escaping. Rejects command values ("!cmd") unless explicitly enabled (never
// in the first release): returns an error instead of executing.
func ResolveCredential(raw string) (string, error) {
	return ResolveCredentialWithEnv(raw, os.LookupEnv)
}

func ResolveCredentialWithEnv(raw string, lookupEnv func(string) (string, bool)) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("empty credential")
	}
	if strings.HasPrefix(raw, "!") {
		return "", fmt.Errorf("credential commands are not supported (value starts with '!'); use env references")
	}
	var sb strings.Builder
	i := 0
	for i < len(raw) {
		c := raw[i]
		if c == '$' {
			if i+1 < len(raw) && raw[i+1] == '!' {
				sb.WriteByte('!')
				i += 2
				continue
			}
			if i+1 < len(raw) && raw[i+1] == '$' {
				sb.WriteByte('$')
				i += 2
				continue
			}
			if i+1 < len(raw) && raw[i+1] == '{' {
				end := strings.IndexByte(raw[i+2:], '}')
				if end < 0 {
					return "", fmt.Errorf("unterminated ${ in credential")
				}
				name := raw[i+2 : i+2+end]
				if !validEnvName(name) {
					return "", fmt.Errorf("invalid env name %q", name)
				}
				v, ok := lookupEnv(name)
				if !ok {
					return "", fmt.Errorf("env %s is not set", name)
				}
				sb.WriteString(v)
				i += 2 + end + 1
				continue
			}
			// $VAR form.
			j := i + 1
			for j < len(raw) && isEnvChar(raw[j], j == i+1) {
				j++
			}
			if j == i+1 {
				sb.WriteByte('$')
				i++
				continue
			}
			name := raw[i+1 : j]
			v, ok := lookupEnv(name)
			if !ok {
				return "", fmt.Errorf("env %s is not set", name)
			}
			sb.WriteString(v)
			i = j
			continue
		}
		sb.WriteByte(c)
		i++
	}
	if sb.Len() == 0 {
		return "", fmt.Errorf("resolved credential is empty")
	}
	return sb.String(), nil
}

func validEnvName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isEnvChar(s[i], i == 0) {
			return false
		}
	}
	return true
}

func isEnvChar(c byte, first bool) bool {
	if c == '_' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') {
		return true
	}
	if !first && c >= '0' && c <= '9' {
		return true
	}
	return false
}

// RedactCredential redacts secrets in errors (keys, tokens, headers).
func RedactCredential(s string) string {
	if len(s) <= 4 {
		return "****"
	}
	return s[:2] + "****" + s[len(s)-2:]
}

// ModelMeta follows Pi's provider.models[] shape, not a private top-level catalog.
type ModelCompat = modelmeta.Compat

type ModelMeta struct {
	Compat        modelmeta.Compat  `json:"compat"`
	ID            string            `json:"id"`
	Name          string            `json:"name,omitempty"`
	API           string            `json:"api"`
	BaseURL       string            `json:"baseUrl"`
	ContextWindow int               `json:"contextWindow"`
	MaxTokens     int               `json:"maxTokens"`
	Reasoning     bool              `json:"reasoning"`
	Input         []string          `json:"input"`
	Headers       map[string]string `json:"headers"`
	InputImage    bool              `json:"-"`
	APIKey        string            `json:"-"`
	// BaseURLOverride records that a nonempty user baseUrl supplied the
	// effective endpoint. Catalog and cache defaults leave it false.
	BaseURLOverride       bool               `json:"-"`
	UnavailableReason     string             `json:"-"`
	CacheEndpointRejected bool               `json:"-"`
	ThinkingLevelMap      map[string]*string `json:"thinkingLevelMap"`
	// AuthHeader adds the resolved key as an Authorization bearer header.
	AuthHeader bool `json:"-"`
	// Custom marks a provider that models.json declares, not a built-in one.
	Custom bool `json:"-"`
}

type ModelsFile struct {
	Providers    map[string]ProviderMeta `json:"providers"`
	cachedModels map[string]map[string]ModelMeta
}

type ProviderMeta struct {
	API            string                     `json:"api"`
	BaseURL        string                     `json:"baseUrl"`
	APIKey         string                     `json:"apiKey"`
	Name           string                     `json:"name,omitempty"`
	AuthHeader     bool                       `json:"authHeader,omitempty"`
	Headers        map[string]string          `json:"headers"`
	Compat         modelmeta.Compat           `json:"compat"`
	Models         []ModelMeta                `json:"models"`
	ModelOverrides map[string]json.RawMessage `json:"modelOverrides"`
	// APIKeyPresent records whether models.json contained apiKey, including
	// null and the empty string. Decoding otherwise collapses both values into
	// APIKey, so an explicitly blank key would look like an omitted one.
	APIKeyPresent bool `json:"-"`
}

// apiKeyField decodes the models.json apiKey field and keeps its presence.
// A present blank value is an invalid credential, not an omitted one.
type apiKeyField struct {
	Value   string
	Present bool
}

func (f *apiKeyField) UnmarshalJSON(data []byte) error {
	f.Present = true
	if strings.TrimSpace(string(data)) == "null" {
		f.Value = ""
		return nil
	}
	if err := json.Unmarshal(data, &f.Value); err != nil {
		return fmt.Errorf("apiKey must be a string or null")
	}
	return nil
}

func (p *ProviderMeta) UnmarshalJSON(data []byte) error {
	type plain ProviderMeta
	var decoded struct {
		plain
		APIKey apiKeyField `json:"apiKey"`
	}
	decoded.plain = plain(*p)
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*p = ProviderMeta(decoded.plain)
	p.APIKey = decoded.APIKey.Value
	p.APIKeyPresent = decoded.APIKey.Present
	return nil
}

// ProviderIDs returns every provider this configuration can use: the built-in
// providers plus the providers models.json declares. The set is sorted and
// deduplicated, and it never changes the global registry.
func (mf *ModelsFile) ProviderIDs() []string {
	ids := make(map[string]bool, len(providerregistry.IDs())+len(mf.Providers))
	for _, id := range providerregistry.IDs() {
		ids[id] = true
	}
	for id := range mf.Providers {
		if id == "" {
			continue
		}
		ids[id] = true
	}
	out := make([]string, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// ConfiguredProvider reports whether models.json declares the provider. Such a
// provider can use the generic protocol adapters and nothing else.
func (mf *ModelsFile) ConfiguredProvider(providerID string) bool {
	if _, builtin := providerregistry.Lookup(providerID); builtin {
		return false
	}
	_, ok := mf.Providers[providerID]
	return ok
}

func LoadModels(path string) (*ModelsFile, error) {
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	var mf ModelsFile
	if err == nil {
		// Pi accepts a byte order mark, // line comments, and trailing commas
		// in models.json.
		if err := json.Unmarshal(stripJSONComments(stripBOM(b)), &mf); err != nil {
			return nil, fmt.Errorf("%s: malformed models.json", path)
		}
	}
	mf.cachedModels = loadPiModelCache(filepath.Join(filepath.Dir(path), "models-store.json"))
	return &mf, nil
}

// SelectModel resolves only the active provider. Unrelated Pi provider entries
// can remain in the shared file without preventing supported providers' use.
func (mf *ModelsFile) SelectModel(providerID, id string) (ModelMeta, error) {
	spec, builtin := providerregistry.Lookup(providerID)
	p := mf.Providers[providerID]
	if !builtin {
		if _, declared := mf.Providers[providerID]; !declared {
			return ModelMeta{}, fmt.Errorf("unsupported provider %q: available providers are %s", providerID, strings.Join(mf.ProviderIDs(), ", "))
		}
		return mf.selectConfiguredModel(providerID, id, p)
	}
	if id == "" {
		switch providerID {
		case "anthropic":
			// claude-sonnet-4-5 left the upstream catalogs; 4.6 is the
			// same-tier successor.
			id = "claude-sonnet-4-6"
		case "deepseek":
			id = "deepseek-v4-pro"
		case "google":
			id = "gemini-3.1-pro-preview"
		case "kimi-coding":
			id = "kimi-for-coding"
		case "minimax":
			id = "MiniMax-M2.7"
		case "opencode-go":
			id = "kimi-k3"
		case "zai":
			id = "glm-5.3"
		case "openai":
			id = "gpt-6.1-sol"
		case "openai-codex":
			id = "gpt-5.6-luna"
		case "xiaomi", "xiaomi-token-plan-cn", "xiaomi-token-plan-ams", "xiaomi-token-plan-sgp":
			id = "mimo-v2.6-pro"
		case "moonshotai":
			id = "kimi-k2.7-code"
		case "qwen-token-plan":
			id = "qwen3.8-max"
		case "openrouter":
			id = "moonshotai/kimi-k2.7-code"
		case "xai":
			id = "grok-4.7"
		case "groq":
			id = "openai/gpt-oss-120b"
		case "mistral":
			// devstral-medium-latest left the upstream catalog; this is
			// Pi's own Mistral provider default.
			id = "mistral-medium-latest"
		default:
			return ModelMeta{}, fmt.Errorf("provider %q needs an explicit model selection", providerID)
		}
	}

	m, known := bundledModel(providerID, id)
	if providerID == "anthropic" && !known {
		m = ModelMeta{ID: id, API: "anthropic-messages", ContextWindow: 200000, MaxTokens: 16384, Reasoning: true, Input: []string{"text", "image"}, InputImage: true}
		known = id == "claude-opus-4-1" || id == "claude-sonnet-4-0" || id == "claude-opus-4-0"
	}
	if providerID == "openai-codex" && !known {
		m = ModelMeta{ID: id, API: "openai-codex-responses"}
	}
	if cached, ok := mf.cachedModels[providerID][id]; ok {
		m, known = cached, true
	}

	configuredModelBase := ""
	for _, configured := range p.Models {
		if configured.ID != id {
			continue
		}
		m, known = configured, true
		m.InputImage = containsString(configured.Input, "image")
		configuredModelBase = configured.BaseURL
		break
	}
	if !known {
		return ModelMeta{}, fmt.Errorf("model %q needs explicit metadata in models.json providers.%s.models", id, providerID)
	}
	cacheEndpointRejected := m.CacheEndpointRejected
	catalogBaseURL := m.BaseURL
	modelCompat := m.Compat
	if override, exists := p.ModelOverrides[id]; exists {
		var overrideObject map[string]json.RawMessage
		if err := json.Unmarshal(override, &overrideObject); err != nil || overrideObject == nil {
			return ModelMeta{}, fmt.Errorf("invalid metadata override for model %q", id)
		}
		var overrideCompat modelmeta.Compat
		if raw, hasCompat := overrideObject["compat"]; hasCompat {
			if err := json.Unmarshal(raw, &overrideCompat); err != nil {
				return ModelMeta{}, fmt.Errorf("invalid compatibility override for model %q", id)
			}
		}
		if err := json.Unmarshal(override, &m); err != nil {
			return ModelMeta{}, fmt.Errorf("invalid metadata override for model %q", id)
		}
		m.Compat = mergeCompat(modelCompat, overrideCompat)
		if m.Input != nil {
			m.InputImage = containsString(m.Input, "image")
		}
	}
	m.Compat = mergeCompat(p.Compat, m.Compat)
	if m.API == "" {
		m.API = p.API
	}
	if m.API == "" {
		m.API = spec.DefaultAPI
	}
	if !providerregistry.SupportsAPI(providerID, m.API) {
		return ModelMeta{}, fmt.Errorf("model %q unavailable: provider %q does not support API %q", id, providerID, m.API)
	}
	if m.UnavailableReason != "" {
		if !cacheEndpointRejected || (p.BaseURL == "" && configuredModelBase == "" && m.BaseURL == catalogBaseURL) {
			return ModelMeta{}, fmt.Errorf("model %q unavailable: %s", id, m.UnavailableReason)
		}
		m.UnavailableReason = ""
		m.CacheEndpointRejected = false
	}
	if m.ContextWindow <= 0 {
		m.ContextWindow = 128000
	}
	if m.MaxTokens <= 0 {
		m.MaxTokens = 16384
	}
	m.ID = id
	if m.Name == "" {
		m.Name = id
	}

	m.BaseURL = catalogBaseURL
	explicitModelOverrideBase := false
	if p.BaseURL != "" {
		m.BaseURL = p.BaseURL
	}
	if configuredModelBase != "" {
		m.BaseURL = configuredModelBase
	}
	if override, exists := p.ModelOverrides[id]; exists {
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(override, &fields)
		if raw, present := fields["baseUrl"]; present {
			var explicit string
			if err := json.Unmarshal(raw, &explicit); err != nil {
				return ModelMeta{}, fmt.Errorf("invalid baseUrl override for model %q", id)
			}
			if explicit != "" {
				m.BaseURL = explicit
				explicitModelOverrideBase = true
			}
		}
	}
	if m.BaseURL == "" {
		m.BaseURL = spec.Endpoints[m.API]
	}
	m.BaseURLOverride = p.BaseURL != "" || configuredModelBase != "" || explicitModelOverrideBase
	if providerID == "opencode-go" && p.BaseURL == "" && configuredModelBase == "" && !explicitModelOverrideBase {
		if !providerregistry.TrustedCachedEndpoint(providerID, m.API, m.BaseURL) {
			return ModelMeta{}, fmt.Errorf("model %q unavailable: public OpenCode endpoint is not in the reviewed API path allowlist", id)
		}
	}
	m.APIKey = p.APIKey
	headers := make(map[string]string)
	for k, v := range p.Headers {
		headers[k] = v
	}
	for k, v := range m.Headers {
		headers[k] = v
	}
	m.Headers = headers
	return m, nil
}

// selectConfiguredModel resolves a model of a provider that models.json
// declares. Pi composes such a model from the provider entry: the provider
// supplies the API, the endpoint, and the compatibility defaults, the model
// entry overrides them, and modelOverrides apply last.
func (mf *ModelsFile) selectConfiguredModel(providerID, id string, provider ProviderMeta) (ModelMeta, error) {
	if id == "" {
		return ModelMeta{}, fmt.Errorf("provider %q needs an explicit model selection", providerID)
	}
	model, found := ModelMeta{}, false
	for _, configured := range provider.Models {
		if configured.ID == id {
			model, found = configured, true
			break
		}
	}
	if !found {
		return ModelMeta{}, fmt.Errorf("model %q needs explicit metadata in models.json providers.%s.models", id, providerID)
	}
	model.InputImage = containsString(model.Input, "image")
	modelCompat := model.Compat
	if override, exists := provider.ModelOverrides[id]; exists {
		var overrideObject map[string]json.RawMessage
		if err := json.Unmarshal(override, &overrideObject); err != nil || overrideObject == nil {
			return ModelMeta{}, fmt.Errorf("invalid metadata override for model %q", id)
		}
		var overrideCompat modelmeta.Compat
		if raw, hasCompat := overrideObject["compat"]; hasCompat {
			if err := json.Unmarshal(raw, &overrideCompat); err != nil {
				return ModelMeta{}, fmt.Errorf("invalid compatibility override for model %q", id)
			}
		}
		if err := json.Unmarshal(override, &model); err != nil {
			return ModelMeta{}, fmt.Errorf("invalid metadata override for model %q", id)
		}
		model.Compat = mergeCompat(modelCompat, overrideCompat)
		if model.Input != nil {
			model.InputImage = containsString(model.Input, "image")
		}
	}
	model.Compat = mergeCompat(provider.Compat, model.Compat)
	if model.API == "" {
		model.API = provider.API
	}
	if model.API == "" {
		return ModelMeta{}, fmt.Errorf("provider %q, model %q: no %q specified. Set it at provider or model level", providerID, id, "api")
	}
	if !providerregistry.SupportsGenericAPI(model.API) {
		return ModelMeta{}, fmt.Errorf("model %q unavailable: provider %q does not support API %q", id, providerID, model.API)
	}
	if model.BaseURL == "" {
		model.BaseURL = provider.BaseURL
	}
	if model.BaseURL == "" {
		return ModelMeta{}, fmt.Errorf("provider %q: %q is required when defining custom models", providerID, "baseUrl")
	}
	if model.ContextWindow <= 0 {
		model.ContextWindow = 128000
	}
	if model.MaxTokens <= 0 {
		model.MaxTokens = 16384
	}
	if model.Name == "" {
		model.Name = id
	}
	if len(model.Input) == 0 {
		model.Input = []string{"text"}
		model.InputImage = false
	}
	model.ID = id
	model.APIKey = provider.APIKey
	model.AuthHeader = provider.AuthHeader
	model.Custom = true
	model.BaseURLOverride = true
	headers := make(map[string]string)
	for k, v := range provider.Headers {
		headers[k] = v
	}
	for k, v := range model.Headers {
		headers[k] = v
	}
	model.Headers = headers
	return model, nil
}

func mergeCompat(base, override modelmeta.Compat) modelmeta.Compat {
	if len(base)+len(override) == 0 {
		return nil
	}
	merged := make(modelmeta.Compat, len(base)+len(override))
	for key, value := range base {
		merged[key] = append(json.RawMessage(nil), value...)
	}
	for key, value := range override {
		merged[key] = append(json.RawMessage(nil), value...)
	}
	return merged
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// Instruction discovery (Phase 4 Step 37).
// Order: broad scope -> workspace scope; AGENTS.override.md wins over
// AGENTS.md; supported fallbacks; SYSTEM.md replaces, APPEND_SYSTEM.md adds.
// Project files require consent.

// InstructionFile is one discovered instruction file.
type InstructionFile struct {
	Path    string
	Content string
	Kind    string // "agents"|"agents-override"|"system"|"append-system"|"fallback"
}

// DiscoverInstructions returns the deterministic sequence without duplicates.
func DiscoverInstructions(cwd, agentDir string, projectConsent bool) ([]InstructionFile, error) {
	var out []InstructionFile
	seen := map[string]bool{}
	add := func(path, kind string) (bool, error) {
		if seen[path] {
			return true, nil
		}
		b, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("instruction file %s: %w", path, err)
		}
		seen[path] = true
		out = append(out, InstructionFile{Path: path, Content: string(stripBOM(b)), Kind: kind})
		return true, nil
	}
	// One winning context file per directory, including each ancestor.
	for _, dir := range append([]string{agentDir}, ancestorDirs(cwd)...) {
		if dir == "" {
			continue
		}
		for _, name := range []string{"AGENTS.override.md", "AGENTS.md", "AGENTS.MD", "CLAUDE.md", "CLAUDE.MD"} {
			kind := "agents"
			if name == "AGENTS.override.md" {
				kind = "agents-override"
			}
			found, err := add(filepath.Join(dir, name), kind)
			if err != nil {
				return nil, err
			}
			if found {
				break
			}
		}
	}
	for _, spec := range []struct{ name, kind string }{{"SYSTEM.md", "system"}, {"APPEND_SYSTEM.md", "append-system"}} {
		path := filepath.Join(agentDir, spec.name)
		if projectConsent {
			project := filepath.Join(cwd, ".pi", spec.name)
			if _, err := os.Stat(project); err == nil {
				path = project
			}
		}
		if _, err := add(path, spec.kind); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func ancestorDirs(cwd string) []string {
	abs, err := filepath.Abs(cwd)
	if err != nil {
		abs = cwd
	}
	var chain []string
	cur := abs
	for {
		chain = append(chain, cur)
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	// Reverse to broad->specific, excluding duplicates.
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return chain
}

// AssemblePrompt builds the effective system prompt: short psi base for the
// selected tools + instructions + workspace + skill descriptions. Deterministic.
func AssemblePrompt(cwd string, instructions []InstructionFile, skillDescs []string, tools []string) string {
	return AssemblePromptWithOverrides(cwd, instructions, skillDescs, tools, "", false, nil)
}

// AssemblePromptWithOverrides applies Pi-style CLI system-prompt overrides
// without removing project context, skill descriptions, or the tool loadout.
func AssemblePromptWithOverrides(cwd string, instructions []InstructionFile, skillDescs []string, tools []string, systemPrompt string, useSystemPrompt bool, appendSystemPrompts []string) string {
	return RenderSections(BuildPromptSections(cwd, instructions, skillDescs, tools, systemPrompt, useSystemPrompt, appendSystemPrompts, LanguageEnglish))
}
