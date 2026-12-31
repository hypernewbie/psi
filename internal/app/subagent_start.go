package app

import (
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
)

const (
	subagentProtocolVersion = 1
	// subagentMaxFrameBytes bounds one encoded private JSONL line, including
	// its terminating newline.
	subagentMaxFrameBytes = 10 << 20
	// subagentMaxDeadline is the worker's own bound from process startup until
	// the host supplied remaining deadline takes over.
	subagentMaxDeadline = 5 * time.Minute
	subagentFrameStart  = "start"
)

var (
	errSubagentProtocol      = errors.New("worker protocol error")
	errSubagentFrameTooLarge = errors.New("worker frame exceeds limit")
)

func subagentProtocolError(message string) error {
	return fmt.Errorf("%w: %s", errSubagentProtocol, message)
}

type subagentRole struct {
	Name         string `json:"name"`
	Instructions string `json:"instructions"`
}

// subagentPolicy carries the host bounded grants. The MVP worker accepts only
// an explicit empty tool list; later landings extend this structure.
type subagentPolicy struct {
	Tools []string `json:"tools"`
}

// subagentContextFile carries only host-approved context-file content, so the
// worker does not need to rediscover project files.
type subagentContextFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Kind    string `json:"kind"`
}

// subagentStartModel is the allowed model metadata from the host. Credentials
// and headers are deliberately absent.
type subagentStartModel struct {
	Provider         string             `json:"provider"`
	ID               string             `json:"id"`
	API              string             `json:"api"`
	BaseURL          string             `json:"baseUrl"`
	ContextWindow    int                `json:"contextWindow"`
	MaxTokens        int                `json:"maxTokens"`
	Reasoning        bool               `json:"reasoning"`
	InputImage       bool               `json:"inputImage"`
	ThinkingLevelMap map[string]*string `json:"thinkingLevelMap,omitempty"`
	Compat           config.ModelCompat `json:"compat,omitempty"`
	Custom           bool               `json:"custom"`
}

type subagentStart struct {
	Type       string                `json:"type"`
	Version    int                   `json:"version"`
	ID         string                `json:"id"`
	Task       string                `json:"task"`
	Role       subagentRole          `json:"role"`
	Language   string                `json:"language"`
	DeadlineMs int64                 `json:"deadlineMs"`
	Thinking   string                `json:"thinking"`
	Model      subagentStartModel    `json:"model"`
	Policy     subagentPolicy        `json:"policy"`
	Context    []subagentContextFile `json:"context,omitempty"`
}

func (m subagentStartModel) configModel() config.ModelMeta {
	return config.ModelMeta{
		Compat:           m.Compat,
		ID:               m.ID,
		API:              m.API,
		BaseURL:          m.BaseURL,
		ContextWindow:    m.ContextWindow,
		MaxTokens:        m.MaxTokens,
		Reasoning:        m.Reasoning,
		InputImage:       m.InputImage,
		ThinkingLevelMap: m.ThinkingLevelMap,
		Custom:           m.Custom,
	}
}

// subagentStartModelFrom validates a configured host model for the temporary
// keyless loopback worker scope. The returned metadata contains no
// credentials, headers or other provider fields.
func subagentStartModelFrom(providerID string, meta config.ModelMeta, configured config.ProviderMeta) (subagentStartModel, error) {
	// Validate before export. The start frame supplies the actual thinking level.
	if _, err := validateSubagentModelRoute(providerID, meta, configured, "off"); err != nil {
		return subagentStartModel{}, err
	}
	return subagentStartModel{
		Provider:         providerID,
		ID:               meta.ID,
		API:              meta.API,
		BaseURL:          meta.BaseURL,
		ContextWindow:    meta.ContextWindow,
		MaxTokens:        meta.MaxTokens,
		Reasoning:        meta.Reasoning,
		InputImage:       meta.InputImage,
		ThinkingLevelMap: meta.ThinkingLevelMap,
		Compat:           meta.Compat,
		Custom:           meta.Custom,
	}, nil
}

func validateSubagentStart(start subagentStart) (provider.ModelMeta, error) {
	if start.Type != subagentFrameStart {
		return provider.ModelMeta{}, errors.New("start frame type is invalid")
	}
	if start.Version != subagentProtocolVersion {
		return provider.ModelMeta{}, errors.New("worker protocol version is incompatible")
	}
	if !validSubagentID(start.ID) {
		return provider.ModelMeta{}, errors.New("worker ID is invalid")
	}
	if strings.TrimSpace(start.Task) == "" {
		return provider.ModelMeta{}, errors.New("task is empty")
	}
	if !config.ValidLanguage(start.Language) {
		return provider.ModelMeta{}, errors.New("language is invalid")
	}
	if start.DeadlineMs <= 0 || start.DeadlineMs > subagentMaxDeadline.Milliseconds() {
		return provider.ModelMeta{}, errors.New("deadline must be positive and at most five minutes")
	}
	if !validSubagentID(start.Role.Name) {
		return provider.ModelMeta{}, errors.New("role name is invalid")
	}
	if strings.TrimSpace(start.Role.Instructions) == "" {
		return provider.ModelMeta{}, errors.New("role instructions are empty")
	}
	if start.Policy.Tools == nil {
		return provider.ModelMeta{}, errors.New("tool policy must be an explicit list")
	}
	if len(start.Policy.Tools) != 0 {
		return provider.ModelMeta{}, errors.New("worker tool grants are not supported")
	}
	for _, file := range start.Context {
		if strings.TrimSpace(file.Path) == "" {
			return provider.ModelMeta{}, errors.New("context file path is empty")
		}
		if file.Kind != "agents" && file.Kind != "agents-override" {
			return provider.ModelMeta{}, errors.New("context file kind is unsupported")
		}
	}
	return validateSubagentModelRoute(start.Model.Provider, start.Model.configModel(), config.ProviderMeta{}, start.Thinking)
}

func encodeSubagentFrame(frame any) ([]byte, error) {
	// Reject invalid UTF-8 instead of replacing it. A missing tool policy must
	// stay null, not turn into the explicit empty list required by the worker.
	payload, err := jsonv2.Marshal(frame, jsonv2.FormatNilSliceAsNull(true))
	if err != nil {
		return nil, errors.New("cannot encode worker frame")
	}
	if len(payload) >= subagentMaxFrameBytes {
		return nil, fmt.Errorf("%w: %d bytes", errSubagentFrameTooLarge, len(payload)+1)
	}
	return append(payload, '\n'), nil
}

// decodeStrictSubagentJSON validates one JSON document with duplicate member
// names, unknown members, invalid Unicode and trailing data rejected.
func decodeStrictSubagentJSON(payload []byte, value any) error {
	return jsonv2.Unmarshal(payload, value, jsonv2.RejectUnknownMembers(true))
}

func subagentPayload(line []byte) ([]byte, error) {
	if len(line) == 0 || line[len(line)-1] != '\n' {
		return nil, subagentProtocolError("incomplete frame")
	}
	if len(line) > subagentMaxFrameBytes {
		return nil, subagentProtocolError("frame exceeds limit")
	}
	return line[:len(line)-1], nil
}

// decodeSubagentStartLine validates one host-to-worker private JSONL frame.
func decodeSubagentStartLine(line []byte) (subagentStart, provider.ModelMeta, error) {
	payload, err := subagentPayload(line)
	if err != nil {
		return subagentStart{}, provider.ModelMeta{}, err
	}
	var start subagentStart
	if err := decodeStrictSubagentJSON(payload, &start); err != nil {
		return subagentStart{}, provider.ModelMeta{}, subagentProtocolError("malformed start frame")
	}
	model, err := validateSubagentStart(start)
	if err != nil {
		return subagentStart{}, provider.ModelMeta{}, subagentProtocolError("invalid start frame: " + err.Error())
	}
	return start, model, nil
}
