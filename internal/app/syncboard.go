package app

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/i18n"
	"github.com/hypernewbie/psi/internal/pibridge"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/tools"

	pibridgepb "github.com/hypernewbie/psi/internal/pibridge/pb"
)

// Native Syncboard tool. It is advertised only while the Phi bridge
// negotiated pi.syncboard.v1, and every call rechecks: availability can
// change on reconnect. Validation, the safe reason vocabulary, and the
// result mapping translate the reference extension's syncboard tool; the
// uncertainty rule is load-bearing, so it is kept verbatim.
const (
	syncboardToolName       = "syncboard"
	syncboardMaxValueBytes  = 64 * 1024
	syncboardUncertaintyMsg = "Outcome unknown. Do not retry automatically. Read the key after reconnection before deciding what to do."
)

type syncboardFailure struct {
	key       i18n.Key
	args      []any // only fixed reason codes or an HTTP status, never response data
	uncertain bool
}

func (e syncboardFailure) Error() string { return e.text(config.LanguageEnglish) }

func (e syncboardFailure) text(language string) string {
	text := requestText(language, e.key)
	if len(e.args) > 0 {
		text = fmt.Sprintf(text, e.args...)
	}
	if e.uncertain {
		text += " " + syncboardUncertaintyMsg
		if language == config.LanguageChinese {
			text += " " + requestText(language, "syncboard.uncertainty")
		}
	}
	return text
}

func syncboardErrorText(language string, err error) string {
	if failure, ok := err.(syncboardFailure); ok {
		return failure.text(language)
	}
	return err.Error()
}

type syncboardCall struct {
	opName string
	op     pibridgepb.SyncboardOperation
	key    string
	value  []byte
}

func syncboardToolDefinition(language string) provider.ToolDef {
	return provider.ToolDef{
		Name:        syncboardToolName,
		Description: requestText(language, "syncboard"),
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"operation": map[string]any{"type": "string", "enum": []string{"list", "get", "upsert", "delete"}},
				"key":       map[string]any{"type": "string", "description": requestText(language, "syncboard.key")},
				"value":     map[string]any{"description": requestText(language, "syncboard.value")},
			},
			"required":             []string{"operation"},
			"additionalProperties": false,
		},
	}
}

// validateSyncboardCall rejects operation/input mismatches before any bridge
// work. Keys use the same rules as Phi's own validation.
func validateSyncboardCall(args map[string]any) (syncboardCall, error) {
	op, _ := args["operation"].(string)
	key, keyIsString := args["key"].(string)
	_, hasKey := args["key"]
	_, hasValue := args["value"]
	switch op {
	case "list":
		if hasKey || hasValue {
			return syncboardCall{}, syncboardFailure{key: "syncboard.list-args"}
		}
		return syncboardCall{opName: "list", op: pibridgepb.SyncboardOperation_SYNCBOARD_OPERATION_LIST}, nil
	case "get", "upsert", "delete":
	default:
		return syncboardCall{}, syncboardFailure{key: "syncboard.operation"}
	}
	if !keyIsString {
		return syncboardCall{}, syncboardFailure{key: "syncboard.missing-key"}
	}
	if op != "upsert" && hasValue {
		return syncboardCall{}, syncboardFailure{key: "syncboard.unexpected-value"}
	}
	if op == "upsert" && !hasValue {
		return syncboardCall{}, syncboardFailure{key: "syncboard.missing-value"}
	}
	key = strings.TrimSpace(key)
	if !validSyncboardKey(key) {
		return syncboardCall{}, syncboardFailure{key: "syncboard.invalid-key"}
	}
	switch op {
	case "get":
		return syncboardCall{opName: "get", op: pibridgepb.SyncboardOperation_SYNCBOARD_OPERATION_GET, key: key}, nil
	case "delete":
		return syncboardCall{opName: "delete", op: pibridgepb.SyncboardOperation_SYNCBOARD_OPERATION_DELETE, key: key}, nil
	}
	if !isSyncboardJSONValue(args["value"]) {
		return syncboardCall{}, syncboardFailure{key: "syncboard.invalid-value"}
	}
	text, err := json.Marshal(args["value"])
	if err != nil {
		return syncboardCall{}, syncboardFailure{key: "syncboard.invalid-value"}
	}
	if len(text) == 0 || len(text) > syncboardMaxValueBytes {
		return syncboardCall{}, syncboardFailure{key: "syncboard.value-limit"}
	}
	return syncboardCall{opName: "upsert", op: pibridgepb.SyncboardOperation_SYNCBOARD_OPERATION_UPSERT, key: key, value: text}, nil
}

func validSyncboardKey(key string) bool {
	if key == "" || len(key) > 256 {
		return false
	}
	for _, segment := range strings.Split(key, "/") {
		if segment != "" && strings.Trim(segment, ".") == "" {
			return false
		}
	}
	return true
}

// isSyncboardJSONValue mirrors the reference check: finite numbers, valid
// UTF-8 strings, and plain JSON structure. Decoded provider arguments can
// only hold these shapes, so this is a guard, not a conversion.
func isSyncboardJSONValue(value any) bool {
	switch v := value.(type) {
	case nil, bool:
		return true
	case string:
		return utf8.ValidString(v)
	case float64:
		return !math.IsNaN(v) && !math.IsInf(v, 0)
	case float32:
		f := float64(v)
		return !math.IsNaN(f) && !math.IsInf(f, 0)
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return true
	case []any:
		for _, item := range v {
			if !isSyncboardJSONValue(item) {
				return false
			}
		}
		return true
	case map[string]any:
		for key, item := range v {
			if !utf8.ValidString(key) || !isSyncboardJSONValue(item) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// parseSyncboardResult maps one coordinator answer to the model-facing
// value. Errors carry the uncertainty rule for mutations, because a failed
// upsert or delete may still have run.
func parseSyncboardResult(res pibridge.SyncboardResult, call syncboardCall) (any, error) {
	switch res.Outcome {
	case pibridgepb.SyncboardOutcome_SYNCBOARD_OUTCOME_NOT_SENT:
		return nil, syncboardFailure{key: "syncboard.not-sent", args: []any{syncboardSafeReason(res.Reason)}}
	case pibridgepb.SyncboardOutcome_SYNCBOARD_OUTCOME_UNKNOWN:
		return nil, syncboardFailure{key: "syncboard.unknown", args: []any{syncboardSafeReason(res.Reason)}, uncertain: true}
	case pibridgepb.SyncboardOutcome_SYNCBOARD_OUTCOME_HTTP_RESPONSE:
	default:
		return nil, syncboardFailure{key: "syncboard.unavailable", uncertain: true}
	}
	mutation := call.op == pibridgepb.SyncboardOperation_SYNCBOARD_OPERATION_UPSERT ||
		call.op == pibridgepb.SyncboardOperation_SYNCBOARD_OPERATION_DELETE
	if res.HTTPStatus == 404 && call.op == pibridgepb.SyncboardOperation_SYNCBOARD_OPERATION_GET {
		return map[string]any{"found": false, "key": call.key}, nil
	}
	if res.HTTPStatus == 404 && call.op == pibridgepb.SyncboardOperation_SYNCBOARD_OPERATION_DELETE {
		return map[string]any{"deleted": true, "key": call.key, "already_absent": true}, nil
	}
	if res.HTTPStatus != 200 {
		return nil, syncboardFailure{key: "syncboard.http-error", args: []any{res.HTTPStatus, syncboardSafeReason(res.Reason)}, uncertain: mutation}
	}
	invalid := syncboardFailure{key: "syncboard.invalid-response", uncertain: true}
	if call.op == pibridgepb.SyncboardOperation_SYNCBOARD_OPERATION_DELETE {
		if len(res.Body) != 0 {
			return nil, invalid
		}
		return map[string]any{"deleted": true, "key": call.key, "already_absent": false}, nil
	}
	var body any
	if err := json.Unmarshal(res.Body, &body); err != nil {
		return nil, invalid
	}
	if call.op == pibridgepb.SyncboardOperation_SYNCBOARD_OPERATION_LIST {
		rows, ok := body.([]any)
		if !ok {
			return nil, invalid
		}
		for _, row := range rows {
			if !isSyncboardMessage(row, "") {
				return nil, invalid
			}
		}
		return rows, nil
	}
	if !isSyncboardMessage(body, call.key) {
		return nil, invalid
	}
	return body, nil
}

func isSyncboardMessage(value any, expectedKey string) bool {
	row, ok := value.(map[string]any)
	if !ok {
		return false
	}
	key, _ := row["key"].(string)
	content, _ := row["value"].(string)
	created, _ := row["created_at"].(string)
	updated, _ := row["updated_at"].(string)
	if key == "" || row["key"] == nil || row["value"] == nil || row["created_at"] == nil || row["updated_at"] == nil {
		return false
	}
	if expectedKey != "" && key != expectedKey {
		return false
	}
	if _, err := time.Parse(time.RFC3339Nano, created); err != nil {
		return false
	}
	if _, err := time.Parse(time.RFC3339Nano, updated); err != nil {
		return false
	}
	_ = content
	return true
}

// syncboardCallErrorText formats a failed bridge call the way the reference
// tool does: unknown outcomes carry the no-retry rule.
func syncboardCallErrorText(language string, err error) string {
	se, ok := err.(*pibridge.SyncboardError)
	if !ok {
		return requestText(language, "syncboard.failed")
	}
	failure := syncboardFailure{key: "syncboard.not-sent", args: []any{syncboardSafeReason(se.Reason)}}
	if se.Outcome == "unknown" {
		failure.key = "syncboard.unknown"
		failure.uncertain = true
	}
	return failure.text(language)
}

func syncboardSafeReason(reason string) string {
	switch reason {
	case "unavailable", "invalid-request", "invalid-config", "not-ready", "busy",
		"timeout", "cancelled", "too-large", "invalid-response", "http-error", "transport-error":
		return reason
	default:
		return "invalid-response"
	}
}

// syncboardAvailable reports whether the tool may be advertised. The bridge
// may be absent (plain pane) or connected without the capability (a Phi
// without a coordinator handler): both hide the tool.
func (r *runtime) syncboardAvailable() bool {
	return r != nil && r.bridge != nil && r.bridge.SyncboardAccepted()
}

// runSyncboard executes one validated tool call. Validation runs before the
// bridge check so argument errors read the same with or without Phi.
func (r *runtime) runSyncboard(ctx context.Context, args map[string]any, language string) tools.Result {
	call, err := validateSyncboardCall(args)
	if err != nil {
		return tools.Result{IsError: true, Content: []tools.Block{{Type: "text", Text: syncboardErrorText(language, err)}}}
	}
	if r.bridge == nil {
		return tools.Result{IsError: true, Content: []tools.Block{{Type: "text", Text: requestText(language, "syncboard.no-bridge")}}}
	}
	res, err := r.bridge.CallSyncboard(ctx, call.op, call.key, call.value)
	if err != nil {
		return tools.Result{IsError: true, Content: []tools.Block{{Type: "text", Text: syncboardCallErrorText(language, err)}}}
	}
	value, err := parseSyncboardResult(res, call)
	if err != nil {
		return tools.Result{IsError: true, Content: []tools.Block{{Type: "text", Text: syncboardErrorText(language, err)}}, Details: map[string]any{"operation": call.opName}}
	}
	text, merr := json.MarshalIndent(value, "", "  ")
	if merr != nil {
		failure := syncboardFailure{key: "syncboard.invalid-response", uncertain: true}
		return tools.Result{IsError: true, Content: []tools.Block{{Type: "text", Text: failure.text(language)}}}
	}
	return tools.Result{
		Content: []tools.Block{{Type: "text", Text: string(text)}},
		Details: map[string]any{"operation": call.opName, "result": value},
	}
}

// syncboardInternalHandler adapts the tool to the agent's internal-tool
// table. The error text distinguishes a failed call from a failed bridge.
func (r *runtime) syncboardInternalHandler(ctx context.Context, invocation tools.Invocation) tools.Result {
	return r.runSyncboard(ctx, invocation.Arguments, invocation.Language)
}
