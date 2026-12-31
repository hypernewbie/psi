package app

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/tools"
)

func TestSubagentWorkerReportHandler(t *testing.T) {
	var out bytes.Buffer
	stop := &subagentWorkerStop{}
	worker := &subagentWorker{id: "worker-report", language: config.LanguageEnglish, writer: &subagentFrameWriter{w: &out}, stop: stop}
	result := tools.Result{}
	for _, args := range []map[string]any{
		{"text": " "},
		{"text": "finding", "extra": true},
		{"text": 42},
		{},
	} {
		result := worker.report(t.Context(), tools.Invocation{Arguments: args})
		if !result.IsError || len(result.Content) != 1 || !strings.Contains(result.Content[0].Text, "Invalid report") {
			t.Errorf("invalid report args %v = %+v", args, result)
		}
	}
	if out.Len() != 0 {
		t.Fatal("invalid arguments emitted a report")
	}
	chinese := &subagentWorker{id: "worker-report", language: config.LanguageChinese, writer: &subagentFrameWriter{w: &out}, stop: stop}
	result = chinese.report(t.Context(), tools.Invocation{Arguments: map[string]any{"text": "发现"}})
	if result.IsError || len(result.Content) != 1 || result.Content[0].Text != "报告已发送给父代理。" {
		t.Fatalf("Chinese report result = %+v", result)
	}
	if status, _ := stop.state(); status != "" {
		t.Fatalf("valid report changed stop state: %s", status)
	}
	stop = &subagentWorkerStop{}
	brokenWriter := &subagentWorker{id: "worker-report", language: config.LanguageEnglish, writer: &subagentFrameWriter{w: errWriter{}}, stop: stop}
	result = brokenWriter.report(t.Context(), tools.Invocation{Arguments: map[string]any{"text": "finding"}})
	status, reason := stop.state()
	if !result.IsError || status != subagentStatusFailed || reason != "report frame could not be sent" {
		t.Fatalf("broken report result = %+v stop=%s/%s", result, status, reason)
	}
}

type errWriter struct{}

func (errWriter) Write([]byte) (int, error) { return 0, errors.New("synthetic write failure") }

func TestSubagentWorkerSections(t *testing.T) {
	start := subagentTestStart("http://127.0.0.1:1/v1", "worker-prompt", 1000)
	start.Language = config.LanguageChinese
	sections := subagentWorkerSections("/workspace/project", start)
	var names []string
	var joined strings.Builder
	for _, section := range sections {
		names = append(names, section.Name)
		joined.WriteString(section.Body)
		joined.WriteByte('\n')
	}
	if len(names) < 4 || names[0] != "preamble" || names[len(names)-1] != "role" {
		t.Fatalf("worker sections = %v", names)
	}
	for _, marker := range []string{"隔离 Psi 进程", "不要以任何方式启动另一个 Psi 子代理", "role instructions marker", "context file marker", "/workspace/project"} {
		if !strings.Contains(joined.String(), marker) {
			t.Errorf("worker prompt missing %q: %s", marker, joined.String())
		}
	}
}
