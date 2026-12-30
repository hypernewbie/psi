package tools

// Tests adapted from pi-read-many's test/unit/read-many.test.ts, v0.1.0,
// commit 5211ee8ce37495e1b80ff7d13a856c88044161aa. The extension's MIT
// license notice is reproduced in read_many.go and covers these adaptations.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/event"
)

func makeCandidate(path, text string, ok bool, index int, body ...string) fileCandidate {
	candidate := fileCandidate{index: index, path: path, ok: ok, fullText: text, fullMetrics: measureText(text)}
	if len(body) > 0 {
		candidate.body, candidate.hasBody = body[0], true
	}
	return candidate
}

func TestReadManyDelimiterHashes(t *testing.T) {
	if createPathHash("/tmp/a.txt") != createPathHash("/tmp/a.txt") {
		t.Error("hash is not deterministic")
	}
	if createPathHash("/tmp/a.txt") == createPathHash("/tmp/b.txt") {
		t.Error("different paths share a hash")
	}
	if !regexp.MustCompile(`^[0-9A-F]{6}$`).MatchString(createPathHash("/tmp/a.txt")) {
		t.Errorf("hash is not six uppercase hex digits: %q", createPathHash("/tmp/a.txt"))
	}
	// Expected values come from the extension's JavaScript createPathHash.
	// The astral characters (U+1F680 ROCKET, U+1D4B3 MATHEMATICAL SCRIPT
	// CAPITAL X) are surrogate pairs there, so they count as two units each.
	// "p10" hashes to seven hex digits, which the extension slices to six.
	for path, want := range map[string]string{
		"/tmp/a.txt": "761CE6",
		"/tmp/b.txt": "762EFE",
		"a/b/🚀.txt":  "D6A61D",
		"/tmp/𝒳.txt": "43ADAF",
		"p10":        "B8895D",
	} {
		if got := createPathHash(path); got != want {
			t.Errorf("createPathHash(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestReadManyDelimiterCollisionSuffix(t *testing.T) {
	path := "/tmp/collide.txt"
	base := "PINE_1_" + createPathHash(path)
	content := "hello\n" + base + "\nworld"
	if picked := pickDelimiter(path, 1, content); picked != base+"_1" {
		t.Fatalf("pickDelimiter = %q, want %q", picked, base+"_1")
	}
}

func TestReadManyDelimiterFallbackAfter256Collisions(t *testing.T) {
	path := "/tmp/deep-collide.txt"
	base := "PINE_1_" + createPathHash(path)
	collisions := []string{base}
	for i := 1; i <= 256; i++ {
		collisions = append(collisions, fmt.Sprintf("%s_%d", base, i))
	}
	content := strings.Join(collisions, "\n")

	picked := pickDelimiter(path, 1, content)
	if slicesContains(collisions, picked) {
		t.Fatalf("fallback delimiter %q collides with content", picked)
	}
	if !strings.HasPrefix(picked, base+"_") {
		t.Fatalf("fallback delimiter %q does not extend %q", picked, base)
	}
}

func slicesContains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestReadManyHeredocBlock(t *testing.T) {
	block := formatContentBlock("/tmp/file.txt", "line 1\nline 2", 3)
	lines := strings.Split(block, "\n")
	if lines[0] != "@/tmp/file.txt" {
		t.Errorf("first line = %q", lines[0])
	}
	if !regexp.MustCompile(`^<<'ORBIT_3_[0-9A-F]{6}(?:_.*)?'$`).MatchString(lines[1]) {
		t.Errorf("opening line = %q", lines[1])
	}
	delimiter := lines[1][3 : len(lines[1])-1]
	if body := strings.Join(lines[2:len(lines)-1], "\n"); body != "line 1\nline 2" {
		t.Errorf("body = %q", body)
	}
	if last := lines[len(lines)-1]; last != delimiter {
		t.Errorf("closing line = %q, want %q", last, delimiter)
	}
}

func TestReadManyPartialSectionFitsBudget(t *testing.T) {
	lines := make([]string, 200)
	for i := range lines {
		lines[i] = fmt.Sprintf("line-%d-%s", i, strings.Repeat("x", 20))
	}
	body := strings.Join(lines, "\n")
	candidate := makeCandidate("/tmp/large.txt", "ignored", true, 0, body)
	partial := buildPartialSection(candidate, 40, 1500)
	if partial == "" {
		t.Fatal("no partial section")
	}

	metrics := measureText(partial)
	if metrics.lines > 40 || metrics.bytes > 1500 {
		t.Fatalf("partial section exceeds budget: %+v", metrics)
	}
	if !strings.Contains(partial, "@/tmp/large.txt") {
		t.Errorf("partial section does not name its file: %q", partial)
	}
}

func TestReadManyRequestOrderPacking(t *testing.T) {
	huge := strings.Repeat("H", DefaultMaxBytes+128)
	candidates := []fileCandidate{
		makeCandidate("/a", "small-a", true, 0),
		makeCandidate("/b", huge, true, 1),
		makeCandidate("/c", "small-c", true, 2),
	}

	requestPlan := buildPlan(strategyRequestOrder, []int{0, 1, 2}, candidates)
	if !requestPlan.fullIncluded[0] || requestPlan.fullIncluded[2] {
		t.Fatalf("request-order plan = %v, want only index 0", requestPlan.fullIncluded)
	}

	smallestPlan := buildPlan(strategySmallestFirst, []int{0, 2, 1}, candidates)
	if !smallestPlan.fullIncluded[2] {
		t.Fatalf("smallest-first plan = %v, want index 2", smallestPlan.fullIncluded)
	}
}

func TestReadManyCountsSuccessfulFullBlocks(t *testing.T) {
	candidates := []fileCandidate{
		makeCandidate("/ok-1", "x", true, 0),
		makeCandidate("/err", "y", false, 1),
		makeCandidate("/ok-2", "z", true, 2),
	}
	plan := buildPlan(strategyRequestOrder, []int{0, 1, 2}, candidates)
	if plan.fullCount != 3 || plan.fullSuccessCount != 2 {
		t.Fatalf("fullCount = %d, fullSuccessCount = %d; want 3 and 2", plan.fullCount, plan.fullSuccessCount)
	}
}

// writeReadManyFile writes content into dir and returns the path the call
// requests, which is also how the output frames it.
func writeReadManyFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func fileRequests(paths ...string) []any {
	files := make([]any, len(paths))
	for i, path := range paths {
		files[i] = map[string]any{"path": path}
	}
	return files
}

func executeReadMany(t *testing.T, reg *Registry, files []any, extra ...map[string]any) (string, readManyDetails) {
	t.Helper()
	args := map[string]any{"files": files}
	for _, fields := range extra {
		for key, value := range fields {
			args[key] = value
		}
	}
	res := reg.DispatchCtx(context.Background(), Invocation{ID: "call-1", Name: ReadMany, Arguments: args})
	if res.IsError {
		t.Fatalf("read_many failed: %+v", res.Content)
	}
	if len(res.Content) != 1 || res.Content[0].Type != "text" {
		t.Fatalf("read_many returned %d blocks, want one text block", len(res.Content))
	}
	details, ok := res.Details.(readManyDetails)
	if !ok {
		t.Fatalf("details are %T, want readManyDetails", res.Details)
	}
	return res.Content[0].Text, details
}

func TestReadManySwitchesToSmallestFirstForCoverage(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	lines := make([]string, 3200)
	for i := range lines {
		lines[i] = fmt.Sprintf("line-%d-%s", i, strings.Repeat("x", 20))
	}
	a := writeReadManyFile(t, reg.Cwd, "a", strings.Join(lines, "\n"))
	b := writeReadManyFile(t, reg.Cwd, "b", "small-b")
	c := writeReadManyFile(t, reg.Cwd, "c", "small-c")

	text, details := executeReadMany(t, reg, fileRequests(a, b, c))

	if details.Packing.Strategy != "smallest-first" || !details.Packing.SwitchedForCoverage {
		t.Fatalf("packing = %+v, want smallest-first for coverage", details.Packing)
	}
	if details.Packing.FullIncludedSuccessCount != 2 {
		t.Errorf("fullIncludedSuccessCount = %d, want 2", details.Packing.FullIncludedSuccessCount)
	}
	if details.Packing.PartialIncludedPath != a {
		t.Errorf("partialIncludedPath = %q, want %q", details.Packing.PartialIncludedPath, a)
	}
	if !details.Files[0].Truncated {
		t.Error("the oversized read must report its own truncation")
	}
	posA, posB, posC := strings.Index(text, "@"+a), strings.Index(text, "@"+b), strings.Index(text, "@"+c)
	if posA < 0 || posB <= posA || posC <= posB {
		t.Fatalf("sections are not in request order: %d %d %d", posA, posB, posC)
	}
}

func TestReadManyDoesNotSwitchForErrorCoverageOnly(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	lines := make([]string, 3200)
	for i := range lines {
		lines[i] = fmt.Sprintf("line-%d-%s", i, strings.Repeat("x", 20))
	}
	a := writeReadManyFile(t, reg.Cwd, "a", strings.Join(lines, "\n"))
	e1 := filepath.Join(reg.Cwd, "e1")
	e2 := filepath.Join(reg.Cwd, "e2")

	_, details := executeReadMany(t, reg, fileRequests(a, e1, e2))

	if details.Packing.Strategy != "request-order" || details.Packing.SwitchedForCoverage {
		t.Fatalf("packing = %+v, want request-order", details.Packing)
	}
	if details.Packing.FullIncludedSuccessCount != 0 {
		t.Errorf("fullIncludedSuccessCount = %d, want 0", details.Packing.FullIncludedSuccessCount)
	}
	if details.Packing.PartialIncludedPath != a {
		t.Errorf("partialIncludedPath = %q, want %q", details.Packing.PartialIncludedPath, a)
	}
	if !reflect.DeepEqual(details.Packing.OmittedPaths, []string{e1, e2}) {
		t.Errorf("omittedPaths = %v, want the two failed files", details.Packing.OmittedPaths)
	}
}

func TestReadManyErrorFramingAndStopOnError(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	bad := filepath.Join(reg.Cwd, "bad")
	good := writeReadManyFile(t, reg.Cwd, "good", "ok")

	text, details := executeReadMany(t, reg, fileRequests(bad, good), map[string]any{"stopOnError": true})

	if details.ProcessedCount != 1 || details.ErrorCount != 1 || details.SuccessCount != 0 || len(details.Files) != 1 {
		t.Fatalf("counts = %d/%d/%d with %d files, want 1/1/0 with 1 file", details.ProcessedCount, details.ErrorCount, details.SuccessCount, len(details.Files))
	}
	if !strings.Contains(text, "@"+bad) || !strings.Contains(text, "[Error: read: ") || !strings.Contains(text, bad+": ") {
		t.Errorf("failed read is not framed as an error block: %q", text)
	}
	if strings.Contains(text, "@"+good) {
		t.Errorf("stopOnError did not stop before %q: %q", good, text)
	}
}

func TestReadManyContinuesAfterErrorByDefault(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	bad := filepath.Join(reg.Cwd, "bad")
	good := writeReadManyFile(t, reg.Cwd, "good", "ok")

	text, details := executeReadMany(t, reg, fileRequests(bad, good))

	if details.ProcessedCount != 2 || details.ErrorCount != 1 || details.SuccessCount != 1 {
		t.Fatalf("counts = %d/%d/%d, want 2/1/1", details.ProcessedCount, details.ErrorCount, details.SuccessCount)
	}
	if !strings.Contains(text, "[Error: read: ") || !strings.Contains(text, "\nok\n") {
		t.Errorf("output must hold both the error block and the file body: %q", text)
	}
}

func TestReadManySummarizesImageAttachments(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	img := writeReadManyFile(t, reg.Cwd, "img.png", "\x89PNG\r\n\x1a\n")

	text, details := executeReadMany(t, reg, fileRequests(img))

	if !strings.Contains(text, "Read image file [image/png]") {
		t.Errorf("image read text is missing: %q", text)
	}
	if !strings.Contains(text, "[1 image attachment(s) omitted; use read on this file for image payload.]") {
		t.Errorf("image omission note is missing: %q", text)
	}
	if details.Files[0].ImageCount != 1 {
		t.Errorf("imageCount = %d, want 1", details.Files[0].ImageCount)
	}
	if strings.Contains(text, "iVBOR") {
		t.Error("image payload leaked into the combined text")
	}
}

func TestReadManyCombinedTruncationUnsetWhenOutputFits(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	a := writeReadManyFile(t, reg.Cwd, "a", "a")
	b := writeReadManyFile(t, reg.Cwd, "b", "b")

	_, details := executeReadMany(t, reg, fileRequests(a, b))

	if details.CombinedTruncation != nil {
		t.Errorf("combinedTruncation = %+v, want none", details.CombinedTruncation)
	}
	if details.Files[0].Truncated || details.Files[1].Truncated {
		t.Errorf("complete reads must not report truncation: %+v", details.Files)
	}
}

func TestReadManyForwardsOffsetAndLimit(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	a := writeReadManyFile(t, reg.Cwd, "a", "1\n2\n3\n4\n5\n")

	text, _ := executeReadMany(t, reg, []any{map[string]any{"path": a, "offset": float64(3), "limit": float64(2)}})

	if !strings.Contains(text, "\n3\n4\n") || strings.Contains(text, "\n1\n") || strings.Contains(text, "\n5\n") {
		t.Errorf("offset/limit were not forwarded to read: %q", text)
	}
}

func TestReadManyRejectsInvalidInput(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	valid := map[string]any{"path": writeReadManyFile(t, reg.Cwd, "a", "a")}
	tooMany := make([]any, maxManyFiles+1)
	for i := range tooMany {
		tooMany[i] = valid
	}
	tests := []struct {
		name string
		args map[string]any
		want string
	}{
		{"missing files", map[string]any{}, "files must be an array of 1 to 26 file objects"},
		{"files not an array", map[string]any{"files": "a"}, "files must be an array of 1 to 26 file objects"},
		{"empty files", map[string]any{"files": []any{}}, "files must be an array of 1 to 26 file objects"},
		{"too many files", map[string]any{"files": tooMany}, "files must be an array of 1 to 26 file objects"},
		{"entry not an object", map[string]any{"files": []any{"a"}}, "files[0] must be an object with a path"},
		{"stopOnError not a boolean", map[string]any{"files": []any{valid}, "stopOnError": "yes"}, "stopOnError must be a boolean"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := reg.Dispatch(Invocation{ID: "call-1", Name: ReadMany, Arguments: tt.args})
			if !res.IsError || !strings.Contains(res.Content[0].Text, tt.want) {
				t.Fatalf("result = %+v, want an error containing %q", res.Content, tt.want)
			}
		})
	}
}

func TestReadManyStopsWhenCancelled(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	a := writeReadManyFile(t, reg.Cwd, "a", "a")
	b := writeReadManyFile(t, reg.Cwd, "b", "b")
	ctx, cancel := context.WithCancel(context.Background())
	// The first read is already in flight when the call is cancelled.
	reg.Read.AfterOpen = func(string) { cancel() }

	res := reg.DispatchCtx(ctx, Invocation{ID: "call-1", Name: ReadMany, Arguments: map[string]any{"files": fileRequests(a, b)}})

	if !res.IsError || res.Content[0].Text != "Operation aborted" {
		t.Fatalf("result = %+v, want the Operation aborted error", res.Content)
	}
}

func TestReadManySummaryShowsOnlyTheName(t *testing.T) {
	args := map[string]any{"files": fileRequests("/tmp/a", "/tmp/b")}
	summaries := []event.ToolSummary{
		SummarizeArguments(ReadMany, args, "/tmp", "/home"),
		SummarizeArgumentsJSON(ReadMany, []byte(`{"files":[{"path":"/tmp/a"},{"path":"/tmp/b"}]}`), "/tmp", "/home"),
	}
	for _, summary := range summaries {
		if !summary.Available || summary.Path != "" || summary.Note != "" || summary.Command != "" || summary.LineRange != "" {
			t.Fatalf("summary = %+v, want only the tool name", summary)
		}
	}
}

func TestReadManySchemaReusesReadFileShape(t *testing.T) {
	defs := Definitions([]string{Read, ReadMany})
	if len(defs) != 2 {
		t.Fatalf("Definitions returned %d tools, want 2", len(defs))
	}
	files, ok := defs[1].Schema["properties"].(map[string]any)["files"].(map[string]any)
	if !ok {
		t.Fatalf("read_many schema has no files array: %v", defs[1].Schema)
	}
	if files["minItems"] != 1 || files["maxItems"] != maxManyFiles {
		t.Errorf("files bounds = %v..%v, want 1..%d", files["minItems"], files["maxItems"], maxManyFiles)
	}
	if !reflect.DeepEqual(files["items"], defs[0].Schema) {
		t.Errorf("files item schema = %v, want the read schema %v", files["items"], defs[0].Schema)
	}
	if defs[1].Schema["required"] == nil {
		t.Error("read_many schema does not require files")
	}
}
