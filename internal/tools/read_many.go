// read_many is a Go translation of the read_many tool from the pi-read-many
// Pi extension, v0.1.0, commit 5211ee8ce37495e1b80ff7d13a856c88044161aa:
// https://github.com/Gurpartap/pi-read-many/blob/5211ee8ce37495e1b80ff7d13a856c88044161aa/read-many.ts
//
// The translated portions are covered by the extension's MIT license:
//
// MIT License
//
// Copyright (c) 2026 Gurpartap Singh
//
// Permission is hereby granted, free of charge, to any person obtaining a copy
// of this software and associated documentation files (the "Software"), to deal
// in the Software without restriction, including without limitation the rights
// to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
// copies of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in all
// copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
// SOFTWARE.

package tools

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

// maxManyFiles is the extension's files bound (maxItems: 26, one entry per
// delimiter word).
const maxManyFiles = 26

var delimiterWords = []string{
	"PINE",
	"MANGO",
	"ORBIT",
	"RAVEN",
	"CEDAR",
	"LOTUS",
	"EMBER",
	"NOVA",
	"DUNE",
	"KITE",
	"TIDAL",
	"QUARTZ",
	"ACORN",
	"BLAZE",
	"FJORD",
	"GLYPH",
	"HARBOR",
	"IVORY",
	"JUNIPER",
	"SIERRA",
	"UMBRA",
	"VIOLET",
	"WILLOW",
	"XENON",
	"YARROW",
	"ZEPHYR",
}

// ReadManyTool reads several files in one call through the registry's read
// tool and packs the results into one bounded text block.
type ReadManyTool struct {
	Read *ReadTool
}

type readManyFileDetail struct {
	Path       string `json:"path"`
	OK         bool   `json:"ok"`
	Error      string `json:"error,omitempty"`
	ImageCount int    `json:"imageCount"`
	// Truncated carries read's own truncation flag. psi's read tool reports a
	// boolean where Pi's read tool reports a TruncationResult.
	Truncated bool `json:"truncated"`
}

type readManyPacking struct {
	Strategy                 string   `json:"strategy"`
	SwitchedForCoverage      bool     `json:"switchedForCoverage"`
	FullIncludedCount        int      `json:"fullIncludedCount"`
	FullIncludedSuccessCount int      `json:"fullIncludedSuccessCount"`
	PartialIncludedPath      string   `json:"partialIncludedPath,omitempty"`
	OmittedPaths             []string `json:"omittedPaths"`
}

type readManyDetails struct {
	ProcessedCount     int                  `json:"processedCount"`
	SuccessCount       int                  `json:"successCount"`
	ErrorCount         int                  `json:"errorCount"`
	Files              []readManyFileDetail `json:"files"`
	Packing            readManyPacking      `json:"packing"`
	CombinedTruncation *Truncation          `json:"combinedTruncation,omitempty"`
}

type textMetrics struct {
	bytes int
	lines int
}

type fileCandidate struct {
	index       int
	path        string
	ok          bool
	fullText    string
	fullMetrics textMetrics
	body        string // present for successful text/image-summary reads; used for partial rendering
	hasBody     bool
}

type packedSection struct {
	index int
	text  string
}

type packingStrategy string

const (
	strategyRequestOrder  packingStrategy = "request-order"
	strategySmallestFirst packingStrategy = "smallest-first"
)

type packingPlan struct {
	strategy         packingStrategy
	fullIncluded     map[int]bool
	partialSection   *packedSection
	omittedIndexes   []int
	fullCount        int
	fullSuccessCount int
}

// packingState tracks what the packed output has used so far.
type packingState struct {
	usedBytes    int
	usedLines    int
	sectionCount int
}

func measureText(text string) textMetrics {
	return textMetrics{bytes: len(text), lines: strings.Count(text, "\n") + 1}
}

func createPathHash(path string) string {
	// Deterministic tiny hash (no crypto dependency). The extension hashes
	// JavaScript UTF-16 code units, so astral characters count as two units.
	var hash uint32 = 5381
	for _, unit := range utf16.Encode([]rune(path)) {
		hash = hash<<5 + hash + uint32(unit)
	}
	hashed := fmt.Sprintf("%06X", hash)
	if len(hashed) > 6 {
		hashed = hashed[:6]
	}
	return hashed
}

func buildLineSet(content string) map[string]struct{} {
	set := map[string]struct{}{}
	for _, line := range strings.Split(content, "\n") {
		set[strings.TrimSuffix(line, "\r")] = struct{}{}
	}
	return set
}

func pickDelimiter(path string, index int, content string) string {
	lineSet := buildLineSet(content)
	word := fmt.Sprintf("FILE%d", index)
	if index >= 1 && index <= len(delimiterWords) {
		word = delimiterWords[index-1]
	}
	hash := createPathHash(path)
	base := fmt.Sprintf("%s_%d_%s", word, index, hash)

	if _, taken := lineSet[base]; !taken {
		return base
	}

	for attempt := 1; attempt <= 256; attempt++ {
		candidate := fmt.Sprintf("%s_%d", base, attempt)
		if _, taken := lineSet[candidate]; !taken {
			return candidate
		}
	}

	// Safety fallback: keep deriving deterministic candidates until one is guaranteed free.
	fallbackBase := fmt.Sprintf("%s_%s", base, strings.ToUpper(strconv.FormatInt(int64(len(utf16.Encode([]rune(content)))), 36)))
	if _, taken := lineSet[fallbackBase]; !taken {
		return fallbackBase
	}

	for suffix := 1; ; suffix++ {
		candidate := fmt.Sprintf("%s_%d", fallbackBase, suffix)
		if _, taken := lineSet[candidate]; !taken {
			return candidate
		}
	}
}

func formatContentBlock(path, body string, index int) string {
	delimiter := pickDelimiter(path, index, body)
	return fmt.Sprintf("@%s\n<<'%s'\n%s\n%s", path, delimiter, body, delimiter)
}

func canFitSection(state packingState, metrics textMetrics) bool {
	sepBytes, sepLines := sectionSeparator(state)
	return state.usedBytes+sepBytes+metrics.bytes <= DefaultMaxBytes &&
		state.usedLines+sepLines+metrics.lines <= DefaultMaxLines
}

func addSection(state *packingState, metrics textMetrics) {
	sepBytes, sepLines := sectionSeparator(*state)
	state.usedBytes += sepBytes + metrics.bytes
	state.usedLines += sepLines + metrics.lines
	state.sectionCount += 1
}

// sectionSeparator returns what joining one more section with "\n\n" costs.
func sectionSeparator(state packingState) (bytes, lines int) {
	if state.sectionCount == 0 {
		return 0, 0
	}
	return 2, 1
}

func buildPartialSection(candidate fileCandidate, remainingLines, remainingBytes int) string {
	if !candidate.hasBody {
		return ""
	}

	// Wrapper adds 3 structural lines around body in `formatContentBlock`.
	maxBodyLines := remainingLines - 3
	if maxBodyLines < 1 || remainingBytes < 32 {
		return ""
	}

	maxBodyBytes := max(1, remainingBytes-96) // reserve room for wrapper + delimiter

	for attempt := 0; attempt < 16; attempt++ {
		trunc := truncateHead(candidate.body, maxBodyLines, maxBodyBytes)

		if trunc.Content == "" {
			return ""
		}

		partialText := formatContentBlock(candidate.path, trunc.Content, candidate.index+1)
		metrics := measureText(partialText)

		if metrics.lines <= remainingLines && metrics.bytes <= remainingBytes {
			return partialText
		}

		if metrics.lines > remainingLines && maxBodyLines > 1 {
			maxBodyLines = max(1, maxBodyLines-(metrics.lines-remainingLines))
		}
		if metrics.bytes > remainingBytes && maxBodyBytes > 1 {
			maxBodyBytes = max(1, maxBodyBytes-(metrics.bytes-remainingBytes)-8)
		}
	}

	return ""
}

func buildPlan(strategy packingStrategy, order []int, candidates []fileCandidate) packingPlan {
	state := packingState{}
	fullIncluded := map[int]bool{}
	fullSuccessCount := 0

	for _, index := range order {
		candidate := candidates[index]
		if canFitSection(state, candidate.fullMetrics) {
			addSection(&state, candidate.fullMetrics)
			fullIncluded[index] = true
			if candidate.ok {
				fullSuccessCount += 1
			}
		} else if strategy == strategyRequestOrder {
			// Strict request-order behavior: once a full block doesn't fit, stop full-block packing.
			break
		}
	}

	var partialSection *packedSection
	for index := range candidates {
		if fullIncluded[index] {
			continue
		}

		sepBytes, sepLines := sectionSeparator(state)
		remainingBytes := DefaultMaxBytes - state.usedBytes - sepBytes
		remainingLines := DefaultMaxLines - state.usedLines - sepLines

		if remainingBytes <= 0 || remainingLines <= 0 {
			break
		}

		partialText := buildPartialSection(candidates[index], remainingLines, remainingBytes)
		if partialText == "" {
			continue
		}

		metrics := measureText(partialText)
		partialSection = &packedSection{index: index, text: partialText}
		addSection(&state, metrics)
		break
	}

	var omittedIndexes []int
	for i := range candidates {
		if fullIncluded[i] || (partialSection != nil && partialSection.index == i) {
			continue
		}
		omittedIndexes = append(omittedIndexes, i)
	}

	return packingPlan{
		strategy:         strategy,
		fullIncluded:     fullIncluded,
		partialSection:   partialSection,
		omittedIndexes:   omittedIndexes,
		fullCount:        len(fullIncluded),
		fullSuccessCount: fullSuccessCount,
	}
}

// ExecuteCtx reads every requested file in order. A failed read is framed in
// the output like file content, so the result itself is not an error.
func (t *ReadManyTool) ExecuteCtx(ctx context.Context, inv Invocation) Result {
	files, ok := inv.Arguments["files"].([]any)
	if !ok || len(files) < 1 || len(files) > maxManyFiles {
		return errResult(fmt.Sprintf("read_many: files must be an array of 1 to %d file objects", maxManyFiles))
	}
	stopOnError := false
	if raw, present := inv.Arguments["stopOnError"]; present {
		flag, isBool := raw.(bool)
		if !isBool {
			return errResult("read_many: stopOnError must be a boolean")
		}
		stopOnError = flag
	}
	requests := make([]map[string]any, len(files))
	for i, raw := range files {
		file, ok := raw.(map[string]any)
		if !ok {
			return errResult(fmt.Sprintf("read_many: files[%d] must be an object with a path", i))
		}
		// read treats an absent offset or limit as its default; a nil value
		// would be rejected, so only present keys are forwarded.
		request := map[string]any{}
		for _, key := range []string{"path", "offset", "limit"} {
			if value, present := file[key]; present {
				request[key] = value
			}
		}
		requests[i] = request
	}

	fileDetails := make([]readManyFileDetail, 0, len(requests))
	candidates := make([]fileCandidate, 0, len(requests))

	for i, request := range requests {
		if ctx.Err() != nil {
			return errResult("Operation aborted")
		}

		path, _ := argString(request, "path")
		result := t.Read.ExecuteCtx(ctx, Invocation{ID: fmt.Sprintf("%s:%d", inv.ID, i), Name: Read, Arguments: request, Language: inv.Language})
		text, imageCount := joinResultText(result)

		if result.IsError {
			fullText := formatContentBlock(path, fmt.Sprintf("[Error: %s]", text), i+1)
			candidates = append(candidates, fileCandidate{
				index:       i,
				path:        path,
				fullText:    fullText,
				fullMetrics: measureText(fullText),
			})

			fileDetails = append(fileDetails, readManyFileDetail{Path: path, Error: text})

			if stopOnError {
				break
			}
			continue
		}

		body := text
		if body == "" {
			if imageCount > 0 {
				body = fmt.Sprintf("[%d image attachment(s) omitted; use read on this file for image payload.]", imageCount)
			} else {
				body = "[No text content returned]"
			}
		} else if imageCount > 0 {
			body += fmt.Sprintf("\n[%d image attachment(s) omitted; use read on this file for image payload.]", imageCount)
		}

		fullText := formatContentBlock(path, body, i+1)
		candidates = append(candidates, fileCandidate{
			index:       i,
			path:        path,
			ok:          true,
			fullText:    fullText,
			fullMetrics: measureText(fullText),
			body:        body,
			hasBody:     true,
		})

		fileDetails = append(fileDetails, readManyFileDetail{Path: path, OK: true, ImageCount: imageCount, Truncated: readTruncated(result.Details)})
	}

	requestOrder := make([]int, len(candidates))
	for i := range requestOrder {
		requestOrder[i] = i
	}
	smallestFirstOrder := slices.Clone(requestOrder)
	slices.SortFunc(smallestFirstOrder, func(a, b int) int {
		if sizeDelta := candidates[a].fullMetrics.bytes - candidates[b].fullMetrics.bytes; sizeDelta != 0 {
			return sizeDelta
		}
		if lineDelta := candidates[a].fullMetrics.lines - candidates[b].fullMetrics.lines; lineDelta != 0 {
			return lineDelta
		}
		return a - b
	})

	requestPlan := buildPlan(strategyRequestOrder, requestOrder, candidates)
	smallestPlan := buildPlan(strategySmallestFirst, smallestFirstOrder, candidates)
	switchedForCoverage := smallestPlan.fullSuccessCount > requestPlan.fullSuccessCount
	plan := requestPlan
	if switchedForCoverage {
		plan = smallestPlan
	}

	var sections []string
	for i := range candidates {
		if plan.fullIncluded[i] {
			sections = append(sections, candidates[i].fullText)
		} else if plan.partialSection != nil && plan.partialSection.index == i {
			sections = append(sections, plan.partialSection.text)
		}
	}

	plannedOutputText := strings.Join(sections, "\n\n")
	outputTruncation := truncateHead(plannedOutputText, DefaultMaxLines, DefaultMaxBytes)
	outputText := outputTruncation.Content

	omittedPaths := make([]string, 0, len(plan.omittedIndexes))
	for _, index := range plan.omittedIndexes {
		omittedPaths = append(omittedPaths, candidates[index].path)
	}
	details := readManyDetails{
		ProcessedCount: len(fileDetails),
		Files:          fileDetails,
		Packing: readManyPacking{
			Strategy:                 string(plan.strategy),
			SwitchedForCoverage:      switchedForCoverage,
			FullIncludedCount:        plan.fullCount,
			FullIncludedSuccessCount: plan.fullSuccessCount,
			OmittedPaths:             omittedPaths,
		},
	}
	for _, file := range fileDetails {
		if file.OK {
			details.SuccessCount += 1
		} else {
			details.ErrorCount += 1
		}
	}
	if plan.partialSection != nil {
		details.Packing.PartialIncludedPath = candidates[plan.partialSection.index].path
	}
	if outputTruncation.Truncated {
		details.CombinedTruncation = &outputTruncation
	}

	return Result{Content: []Block{{Type: "text", Text: outputText}}, Details: details}
}

// readTruncated reports read's own truncation flag.
func readTruncated(details any) bool {
	flags, _ := details.(map[string]any)
	truncated, _ := flags["truncated"].(bool)
	return truncated
}
