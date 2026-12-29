package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestChineseEditFailurePreservesTargets(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	const file = "fixture.txt"
	const original = "before\nrepeat\nrepeat\n"
	path := filepath.Join(reg.Cwd, file)
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		old  string
		want string
	}{
		{"", "需要字符串 oldText 和 newText"},
		{"absent", "未找到 oldText（编辑索引 1）"},
		{"repeat", "oldText 匹配多处（编辑索引 1）"},
	} {
		result := reg.Dispatch(Invocation{Name: Edit, Language: "zh", Arguments: map[string]any{
			"path": file,
			"edits": []any{
				map[string]any{"oldText": "before", "newText": "changed"},
				map[string]any{"oldText": tc.old, "newText": "replacement"},
			},
		}})
		if !result.IsError || len(result.Content) != 1 || !strings.Contains(result.Content[0].Text, tc.want) {
			t.Fatalf("edit for %q returned %+v; want %q", tc.old, result, tc.want)
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != original {
			t.Fatalf("failed edit changed file: %q, %v", data, err)
		}
	}
}

func TestChineseWriteCancellationDistinguishesMutation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write bool
		want  string
	}{
		{"before write", false, "此调用未改动文件"},
		{"after write", true, "文件已修改"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := NewRegistry(t.TempDir())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.write {
				reg.Write.WriteFile = func(path string, data []byte, mode os.FileMode) error {
					err := os.WriteFile(path, data, mode)
					cancel()
					return err
				}
			} else {
				reg.Write.AfterMkdir = cancel
			}
			result := reg.DispatchCtx(ctx, Invocation{Name: Write, Language: "zh", Arguments: map[string]any{
				"path": "fixture.txt", "content": "retained bytes",
			}})
			if !result.IsError || len(result.Content) != 1 || !strings.Contains(result.Content[0].Text, tc.want) {
				t.Fatalf("write result = %+v; want %q", result, tc.want)
			}
			data, err := os.ReadFile(filepath.Join(reg.Cwd, "fixture.txt"))
			if tc.write && (err != nil || string(data) != "retained bytes") || !tc.write && !os.IsNotExist(err) {
				t.Fatalf("file state contradicts result: data %q, error %v", data, err)
			}
		})
	}
}
