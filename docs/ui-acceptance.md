# PLAN4 UI acceptance ledger

## Status

The reduced Pi regular-mode UI is implemented and the local automated suite passes. A source-parity audit is continuing; the picker and resize corrections below address gaps found after the earlier acceptance passes. Timer frames, event-boundary frames, writer frames, and maximum write size are now measured in the REPL profile; ten settled idle seconds produce no output. The release gates are still **partial**: remote CI, native macOS runtime, broader Windows Terminal interactions, and human terminal review remain outstanding. Native Windows test-package suites and the full scripted ConPTY resize-operation matrix pass.

### Full-document resize reflow (current worktree)

The previous tail-only resize behavior is superseded. Psi now retains structured source for displayed transcript occurrences and rebuilds the main-screen document when terminal geometry changes. The rebuild follows Pi's `CSI 2J`, home, `CSI 3J` sequence and synchronized-output markers; it does not use CPR to reconstruct history. It can erase earlier shell scrollback and change native selection or scroll position. No human-terminal acceptance has measured those effects yet.

Current automated evidence includes a source-based reflow test, a clipped tool-summary restoration test, replay-source retention, an active-plus-stable Markdown resize test, and a real Linux PTY resize of a completed streamed assistant message. `./scripts/check.sh` is the current local gate. WSL2/Windows Terminal, ConPTY, macOS, SSH, tmux, and human selection/copy checks remain unmeasured for this full-document implementation.

Reference source: Pi `c3cc91632d0a1950fb122605b190233f2aa0006e` in the ignored `temp/pi-mono` checkout. Latest evidence revision: `32aa00e` (`fix(ui): match Pi context percent rounding`), following the stored-token integration test in `5696e2a` and the Pi token-rounding correction in `209a021` and the auto-compaction marker port in `5998009` and the exact footer clipping comparison in `130b462`, wide-grapheme coverage in `fce9403`, and the footer behavior correction in `6a671c9` and the Pi-derived session-name footer fixture in `8443db9` and trimmed-name coverage in `c3bde8c`, null-name coverage in `69579ff`, and the Pi session-name semantics correction in `3219438`, the session-name control test in `78e7cb8`, the active-session-name optimization in `b614826`, and stored session-name footer support in `888189e`, the Pi provider-visibility correction in `7e2c1d0`, the thinking-label correction in `f87851e`, and the cancellation test in `c9002e3`, plus the picker and completion fixtures in `6257946`, the tool-row margin change in `9fd37a6`, the one-row picker hint change in `f59bf34`, the active tool-row change in `fdc7c3d`, the picker-region change in `1608df7`, and the Pi picker-parity work in `23e147e`, `22f45e6`, `31776dc`, `cb79a93`, `ebe6337`, and `4a1bb10`; the earlier quantitative UI profiles were collected at `51a56e3`, with the picker remeasurement and resize audit recorded below. The reference was source-reviewed; no pinned Pi comparison session was run. An isolated `/tmp` archive was tried with `npm ci --offline --ignore-scripts`, but the local cache lacked `@anthropic-ai/sdk@0.52.0`; no network install or provider request was made.

### Reasoning blocks (current worktree)

Pi-parity reasoning blocks are implemented. A provider streams reasoning as its own delta kind, the transcript shows it as an italic block before the answer, and `Ctrl+T` collapses that block to one `Thinking...` label. The toggle works during a run, repaints the transcript, and is saved as `hideThinkingBlock` in the agent `settings.json`. Replay, resume, and interrupted runs keep the reasoning in the session file, in its original order.

Long reasoning prose and lists append rendered rows to native scrollback and keep up to four live rows in the composed fragment. If a short screen, status row, completion, or picker leaves less room, safe thinking rows that would be clipped are appended instead. When no tail row fits, later changes to an already appended partial row require a full-document redraw. Blocks containing table or inline-formatting markers stay active until a block boundary; this conservative guard also includes literal uses of those markers. Code fences and oversized fallback source keep their existing line-based commits. A full-document redraw, including resize, rebuilds the retained document from its stored source. The stream compares the plain text of rows it already emitted, including when a block settles in the same delta as new text. If those rows change, it rebuilds the document instead of appending a stale suffix. That rebuild erases native scrollback, as existing resize redraws do. Redraws keep unfinished code fences open. A code or fallback line that settles after redraw also requests a rebuild, so a matching next preview cannot hide changes to the settled line. Closing visible thinking after a displayed fence preview rebuilds the settled block, including a closing marker received without a newline.

Current automated evidence covers the typed provider deltas (Anthropic and OpenAI Completions), empty and malformed reasoning blocks, interrupted-run persistence, a thinking mismatch that must not fail the turn, the terminal ledger with visible and hidden modes, the visibility toggle, whitespace-only deltas, the session timeline, and two actual-app PTY tests: one holds the answer back while 60 reasoning lines reach native scrollback, then checks hide/show restores every line exactly once; the other checks the persisted setting. `TestThinkingLongProseStreamsIntoScrollback`, `TestThinkingLongSingleLineStreamsIntoScrollback`, `TestThinkingListsStreamIntoScrollback`, `TestThinkingByteAtATimeDeltas`, `TestThinkingCRLFAndLoneCR`, `TestThinkingWideChars`, `TestThinkingUnbreakableOversizeLine`, `TestThinkingQuoteAndIndentedCodeStream`, `TestThinkingResizeRebuildsOnce`, `TestThinkingHideShowMidRun`, and `TestThinkingMultiParagraphRedraw` pin the row accounting: every reasoning row appears once in scrollback plus screen, live and after the run closes. `TestThinkingBoldSpanNeverCommitsMarkers` and `TestThinkingTableDoesNotCorruptScrollback` pin the two shapes that stay folded until the block closes, and `TestStreamingThinkingBlockRendersItalic` pins the live style. Accepted limit: a long table or a long inline Markdown span still folds until it closes, because native scrollback rows cannot be rewritten; a change to an already shown row instead triggers the full-document redraw. `TestThinkingCommitsRowsClippedByLayout` checks short and tiny screens, batched delivery, status rows, and picker changes: reasoning rows displaced by the layout remain present exactly once, live and after close. `TestThinkingSanitizesAcrossDeltas` covers split UTF-8 and control sequences: Unicode is retained and control payloads do not become transcript text. `TestThinkingTableSettlesWithWiderCellsInOneDelta` covers a table that changes width and settles in one burst. `TestThinkingFenceRedrawDoesNotSettleOpenFence` checks that redraw does not close an unfinished fence. `TestThinkingSettledLineAfterRedrawKeepsSourceOrder` checks code and fallback lines when the next preview matches the old one: changed text stays in source order, live and after close. `TestThinkingCloseAfterRedrawSettlesPendingFenceMarker` checks that closing an empty or nonempty fence leaves exactly two correctly indented markers after redraw. Human readability, flicker, and side-by-side Pi checks remain unmeasured.

## Evidence by level

| Level | Evidence | Result |
|---|---|---|
| Component | `go test ./internal/terminal ./internal/app`; Markdown, styled-row, editor, completion, picker, notice, and settlement fixtures | Pass |
| VT emulator | `testutil.VTModel` screen/cursor/scrollback checks across the 120×40, 80×24, 60×16, 40×12, and 20×6 geometry matrix; 1×1 and 2×2 safety cases | Pass for automated cell and cursor assertions |
| Actual app | Synthetic-provider PTYs and subprocess tests, including offline model/thinking selection, resume, startup consent, picker cancellation, suspend/resume, shutdown, and privacy canaries; Windows ConPTY exercises typing, local SSE streaming, a running Git Bash tool, and model-picker navigation at all six sizes | Automated pass on Linux/WSL2 and native Windows; human checks remain blocked |
| Human terminal | Native selection/copy, perceived redraw flicker, light/dark theme readability, and Pi side-by-side review | Blocked; no human terminal session was available |

No live provider request was made. Tests use synthetic credentials, temporary workspaces, and local protocol servers.

## Journey ledger

| Cases | Automated evidence | Human/platform status |
|---|---|---|
| A4-01–02 | Inline startup/editor, grapheme editing, literal paste, recall, cursor, overflow, and responsive geometry tests; actual-app PTY coverage | Human readability and copy check blocked |
| A4-03 | Slow-stream and actual-app PTY tests preserve the indicator, footer, editor, and partial text. A loopback provider sends 10,000 one-character deltas in 30 paced batches; order and persistence are checked. The REPL profile separately counts timer and event-boundary frames, writer frames/writes, and maximum write size. | Automated pass; human perception/flicker check remains blocked |
| A4-04–07 | Tool-state privacy/deduplication, shared live/replay Markdown, chunk-boundary, partial-fence, session replay, and settlement tests. The active tool row sits above the editor with the message margin, the settled line replaces it once, and the replayed tool row uses the same margin. | Automated pass |
| A4-08–13 | Inline completion/pickers, 10,000-entry search, model/thinking persistence, startup resume, Pi's project-trust choices and stored decisions, pending-input preservation, and picker lifecycle tests. The picker replaces the editor region with its own border and `> ` query row; navigation and filtering do not append a result page to native scrollback. Pi-derived picker and completion fixtures pin the row shape. The footer shows thinking only for reasoning-capable models and spells the disabled state `thinking off`. | Automated pass on Linux PTY; Windows ConPTY opens/cancels and navigates the model picker at all six sizes |
| A4-14–17 | Synthetic compaction phase, cancellation settlement, busy paste, storage-failure, and durable/interrupted/unsaved outcome tests. Escape during a running tool settles it as cancelled and leaves the next prompt usable. | Automated pass |
| A4-18 | Maintained VT keeps an active draft and committed sentinel through all six sizes. Native Windows ConPTY exercises the actual app at those sizes while typing, streaming from a local SSE provider, running a five-second Git Bash tool, and navigating the model picker. | Automated pass for the resize matrix; human flicker/readability checks remain blocked |
| A4-19 | `NO_COLOR`, semantic token, and no-generated-SGR fixtures | Automated pass; light/dark human checks blocked |
| A4-20 | Unix PTY suspend/resume, EOF, shutdown, and termios restoration; comparison masks only macOS PENDIN. Native Windows ConPTY draft/clear/quit smoke also passes. | Linux lifecycle and Windows ConPTY smoke pass; macOS runtime and human shell restoration remain blocked |
| A4-21 | Malicious control, path, provider, Markdown, tool-body, and secret canaries across display tests | Automated pass for covered paths |
| A4-22 | Native terminal behavior is preserved by the inline writer; no application mouse capture or clipboard path exists | **Blocked:** prose/code selection and copy were not checked by a human |

## Source-parity audit at `543eaa3`

The audit found implementation gaps, not just missing external evidence:

- **P4-023:** Removed the unplanned fuzzy search. Queries use case-insensitive substrings and source ordering. A matching selection keeps its identity; otherwise the first match is selected, not the active item elsewhere in the results.
- **P4-023 editor replacement:** The picker now replaces the editor region, as Pi's `showSelector` does. `interactive-mode.ts` clears the editor container, installs the selector component, and moves focus to the selector; the selector owns its top `DynamicBorder`, its `> ` search input, and its list. psi previously rendered the picker rows below the editor's bottom border, in the same slot as the slash-command completion list. The picker region now owns its top border, the `> ` query row, the bounded list, and the closing border, and the editor block is not rendered underneath it. The committed transcript above and the footer below are unchanged. Startup trust and workspace confirmation use the same region without a query row.
- **P4-024:** Matched Pi's `model-selector.ts` rows: `→` pointer, separate `✓` current marker, model ID before `[provider]`, and selected-only credential/API/context details. No full metadata paragraph repeats on every row.
- **P4-025:** Matched `session-selector.ts` primary name/prompt and compact age treatment. An active session's own lock no longer hides its preview behind an unavailable warning.
- **P4-027:** Lists use up to ten entries and the actual available height. Page keys move by the visible count. Tiny views retain a real selected row instead of a duplicate selected-item header.
- **P4-009/P4-031 (earlier implementation; superseded by the full-document resize follow-up above):** Native ConPTY exposed stale differential row assumptions when the old picker exceeded the resized viewport. That version invalidated only the owned tail, used CRLF, and performed no screen clear or committed transcript replay. Windows posted changed-size events to the application owner, corresponding to Pi's `ProcessTerminal.start` resize callback. Its 100 ms size watcher produced no events for an unchanged size and stopped with console input ownership.

Validation: `./scripts/check.sh`, Windows vet/build, and Darwin amd64/arm64 builds plus app/terminal test-binary compilation passed. The full native Windows app and terminal packages passed. Five repeated ConPTY journeys checked all six sizes, including draft and picker redraws without a new key. Tests wait for the selected row **and** editor cursor, not a partial output chunk. Three synthetic PTY journeys also passed against the rebuilt `./psi` executable: streaming/tools, model/thinking/restart, and resume/recall.

### Picker-region and Pi-parity evidence at `1608df7` through `9b81b8e`

- Component: `internal/terminal/picker_region_test.go` asserts that the picker owns exactly one border pair, renders the `> ` query row, places the cursor on that row, keeps the query scrolling horizontally, stays inside the terminal height at 120×40, 80×24, 60×16, 40×12, 20×6, 20×4, and 20×3, emits no SGR under `NO_COLOR`, and gives the choice picker no query row. `internal/app/selectors_test.go` re-runs the plan-size geometry matrix against the picker composition.
- Actual app: `TestActualPickerReplacesTheEditorWithoutFloodingScrollback` opens the model picker in a real PTY, asserts one border pair and a query row, filters and navigates, and proves that native scrollback gained no result rows. Cancelling restores the submitted `/model` draft.
- Delivered binary: the rebuilt `./psi` executable was driven in a PTY. The startup header and editor border appear, `/model` opens a picker with a query row and a selection pointer, filtering appends no second result page, and `Ctrl+C` restores the draft.
- Native Windows: the `internal/app` and `internal/terminal` package binaries passed on Windows 11 `10.0.26200.8875` through WSL2 interop after the picker-region change, including `TestActualWindowsConPTYInteraction` with the six-size picker resize matrix.

Additional Pi-source transcriptions after the picker-region change:

- **P4-024/P4-026:** Pi's no-match treatment is component-specific: the model selector says `No matching models`, the session list says `No sessions found`, and the thinking selector inherits the shared `SelectList` wording. Pi's thinking selector uses the `SelectList` pointer, so psi's thinking rows use `→ ` and only the session list keeps `› `. The completion menu is a `SelectList` too, so its selected row uses `→ `.
- **P4-024:** Pi's model selector adds `  (position/total)` when the bounded window cannot show every filtered item. psi shows the same indicator and keeps the optional selected detail until the row budget is tight.
- **P4-030:** Pi's `trust-selector.ts` shows a title, the options with a `→ ` pointer and a `✓ ` current marker, the visible folder, and its navigation hint. psi's project-trust region uses that shape with Pi's option set (`Trust`, `Trust parent folder (…)`, `Trust (this session only)`, `Do not trust`, `Do not trust (this session only)`) and `Trust` selected by default; the workspace-confirmation region keeps the same shape.
- **P4-012:** Pi's `CompactionStatusIndicator` distinguishes a manual compaction from an automatic one and names the overflow reason. psi uses Pi's exact labels: `Compacting context... (escape to cancel)`, `Auto-compacting... (escape to cancel)`, and `Context overflow detected, Auto-compacting... (escape to cancel)`.
- **P4-006:** Pi's custom editor puts the working status at the left of the top border and centers the overflow count with `createScrollBorder`. psi's editor border now uses that layout.
- **R4-04/P4-007:** Pi's footer names a thinking level only when the selected model supports reasoning; its disabled label is `thinking off`. psi no longer shows the misleading `• off` for models without reasoning support. Pi also shows the provider only when more than one provider has models and the complete label fits with its two-cell gap. psi derives that count from local model metadata and omits the optional provider when it would clip usage or model details. The first footer row also includes an imported `session_info` name when present. Following Pi's `getSessionName`, `Store.SessionName` scans indexed entries in reverse file order, trims the latest name, and treats an empty/null name as a clear; it does not load message bodies. The footer cache key includes the leaf ID and `AutoCompact` configuration for branch-dependent footer state. Pi's `(auto)` marker now follows `r.cfg.AutoCompact` when an estimated context value is present. Pi's `truncateToWidth` also supplies `...` for an overlong folder/session row and stats string, then preserves the left stats while clipping the model side if the minimum two-cell gap cannot fit. psi now follows that priority after omitting a provider that does not fit. A disposable Node adapter invoked pinned `utils.ts` directly with `get-east-asian-width` 1.6.0 and confirmed the tested ASCII/CJK truncation outputs. It also called the pinned `FooterComponent.render` with synthetic session data at 40/23/18 cells and the pinned `formatTokens` on boundary values (including `1250 → 1.3k`); a 10.25% context value rendered as `10.3%` via Pi's `toFixed(1)`. Using the pinned width helpers and a no-op theme stub, folder/name, `(auto)`, provider fallback, clipping, and token/percent formatting matched the source. This is component-level evidence, not a full Pi UI session. `TestFooterThinkingLabelFollowsPi`, `TestFooterProviderCountUsesAvailableCatalogs`, `TestFooterTokenFormattingMatchesPi`, `TestFooterPercentFormattingMatchesPi`, `TestFooterSnapshotUsesPiTokenFormatting`, `TestFooterSnapshotShowsLatestSessionNameAndTracksLeaf`, `TestFooterShowsPiAutoCompactMarker`, `TestFooterUsesPiEllipsisForLongPathAndStats`, and the actual picker PTY cover these rules; terminal tests cover narrow-width fallback and sanitize session-name control bytes.
- **P4-035 inline context bar:** The same two-row footer draws a width-adaptive bar between cumulative usage and the model when a context estimate and window are known: `↑57k [▋░░░░░░░░░] 5.7%/1.0M (auto)`. The footer fits the counters, context caption, model and thinking level first. It adds quota, speed and the optional provider name in that order. If a label does not fit, the footer omits that label and all lower priority items, including both meters. Each track has 4 to 10 cells between its brackets. The context and remaining-quota tracks (Codex and Z.AI) shrink together and stay equal in width. If the minimum does not fit, psi shows the labels without tracks. Extra cells stay in the gap between the left and right groups. The track is split into three theme-token bands — `success` below 40%, `warning` from 40% to below 70%, `error` at 70% or above — with no separator glyphs, so consumed cells show which band they fall in. Empty cells use `dim` `░`; eighth-block glyphs keep low usage visible. Cell quantization places a band boundary on the nearest cell, so a band changes a fraction of a cell early or late. The caption is selectable with psi's `contextUsageDisplay` setting: `percent/window` by default, or a compact estimated token count such as `80k/200k` when set to `tokens`. Both modes are compact: no `~`, and no spaces around `/`. The caption after the bar takes the same band color, so `99.9%/1.0M` and `999k/1.0M` both read red next to a full red band. The numeric percentage, not the caption text, selects the color. The bar keeps percentage-based fill and band color in both modes, and a token count above the window is not text-clamped. Usage counters, caption, quota and speed text, and the model side keep their complete text before any track is sized; text is not clipped to make room for a meter. The text-only fallback keeps the complete labels across the wrap-safe row and leaves no track. At 80 columns with the model label visible, the row uses all 79 wrap-safe cells; at narrow widths the complete caption stays visible without a track. A zero remaining quota draws an empty track, not missing data. Missing or expired quota readings do not affect the context track, and a text-only quota provider leaves room for a context track of up to 10 cells. Counters stay first and truncate at the full wrap-safe width, so a long counter group can remove the context label. `NO_COLOR` keeps the glyphs and removes SGR. This is an intentional psi extension, so the Pi component fixture still pins the textual fallback. Tests: `TestFooterDrawsInlineContextBar`, `TestFooterDrawsTokenContextCaption`, `TestFooterContextBarAdaptsToWidth`, `TestFooterContextBarColorBands`, `TestFooterColorsContextLabelByBand`, `TestFooterBarRendersExactWidth`, `TestFooterBarZonesKeepEveryBandVisible`, `TestFooterMetersShareRemainingWidth`, `TestFooterResizeKeepsQuotaBeforeSpeedProviderAndMeters`, `TestFooterQuotaExpiresAtCompositionTime`, `TestFooterFallsBackToTextOnNarrowTerminal`, `TestFooterFallsBackToTokenTextOnNarrowTerminal`, `TestCodexQuotaCaptionRounding`, `TestCodexQuotaOwnerKeepsZeroRemainingMeter`, `TestCodexQuotaIndicatorThroughREPL`, `TestPlanQuotaShowsAllGoWindowsAndSwitches`, `TestFooterTokenCaptionFitsOneColumnViewport`, `TestFooterTokenCaptionPreservesCountOutsideBarRange`, `TestFooterContextUsageDisplay`, `TestFooterContextTracksProviderUsageAcrossProjectionCacheAndCompaction`, `TestFooterContextUsageAfterInterruptedTurn`, `TestContextUsageDisplayReloadIsTransactional`, `TestReplUpdatesFooterContextDuringToolLoop`, `TestActualAppContextUsageConfig`, `TestActualAppContextUsageSettingsReload`, and the expanded footer snapshot assertions in `TestFooterEstimateDoesNotBuildProjection`. `TestActualAppContextBarAdaptsToWidth` ran against the built executable on macOS arm64 with a synthetic 1.0M-token window; `TestActualAppPTYResize` checked a paused stream through the test-helper process. No Windows or Linux runtime is claimed for this change.
- **P4-014:** Pi's `tool-execution.ts` keeps the running tool row above the editor while the border carries the working indicator, and pads it like the surrounding transcript content. psi renders the active tool row in the owned tail with the shared message margin, and the settled line uses the same margin. The settled line and the row removal share one frame, so no duplicate running row stays visible. The active row is clipped to one physical row at the emission width.
- **P4-035:** Pi's footer shows the work-tree branch after the folder and the prompt-cache counters with the hit rate in the stats row. Pi's `findGitPaths` walks up from the working directory to the nearest `.git/HEAD` (`packages/coding-agent/src/core/footer-data-provider.ts:16-52`) and `resolveGitBranchSync` renders a detached HEAD as `detached` (`:239-250`); psi reads the same file with the same walk and the same label, refreshed when the footer is rebuilt, and shows no branch outside a work tree. Pi's footer rows place the branch before the session name and append `R`, `W`, and `CH` after the token counters (`packages/coding-agent/src/modes/interactive/components/footer.ts:167-177`, `:181-187`); psi follows that order. Pi's hit rate is `cacheRead / (input + cacheRead + cacheWrite)` on the latest assistant message (`packages/coding-agent/src/modes/interactive/components/footer.ts:128-134`); psi computes the same rate over the active branch. Pinned Pi revision `d5b3de22d0e24a3e9c38a9410d3329b099717283` in `https://github.com/earendil-works/pi`; check out that commit to read the cited files. `TestGitHeadPathFindsRepositoryFromSubdirectory`, `TestGitHeadPathReadsWorktreeGitFile`, `TestGitHeadPathReportsNoRepositoryWhenHeadIsMissing`, `TestGitHeadPathKeepsWalkingPastAnUnrelatedGitFile`, `TestGitHeadPathIgnoresOversizedGitFile`, `TestGitBranchFromHeadParsesBranchNames`, `TestFooterSnapshotIncludesGitBranch`, `TestFooterRendersGitBranchBeforeSessionName`, `TestFooterSanitizesGitBranch`, `TestActualAppFooterShowsGitBranch`, `TestActualAppFooterOmitsBranchOutsideARepository`, `TestAccountingCacheHitRateUsesLatestAssistantMessage`, `TestAccountingCacheHitRateIsAbsentWithoutAssistantMessages`, `TestAccountingCacheHitRateClearedWhenLatestMessageHasNoPromptTokens`, `TestFooterCacheStatsMatchPi`, `TestFooterCacheStatsOmitZeroCounters`, and `TestFooterRowWidthHoldsWithCacheStats` cover these rules; the two actual-app PTY tests prove the branch segment in a real app run.

New coverage added with those changes:

- `TestActualCompactionShowsPiIndicatorAndSettles` shows Pi's compaction indicator in a real PTY, proves the provider received a summary request, and checks the committed summary.
- `TestFailedModelPersistenceKeepsPriorRuntimeAndDraft` proves a refused store keeps the prior provider, configuration, session file, footer, draft, cursor, and recall.
- `TestActualCancelInsidePartialFenceKeepsTextAndNextPrompt` cancels a real run inside an open code fence and checks that the partial text stays visible, the interrupted outcome is stated, no style escape leaks, and the next prompt stays usable.
- `TestActualCtrlDInPickerDoesNotExitTheSession` proves Ctrl+D stays with the focused picker instead of ending the session.
- `TestActualToolRowIsTransientAndSettlesOnce` shows the running tool row above the editor during a real tool call and proves the settled line replaces it without a duplicate running row.
- `TestActiveToolRowKeepsMarginAndOnePhysicalRow` proves the active tool row keeps the message margin and stays on one physical row.
- `TestReplayedToolRowKeepsTheLiveMargin` proves the replayed tool row uses the same margin as the live settled row.
- `TestPickerHelpTextFitsNarrowWidths` and `TestChoicePickerHintFitsNarrowWidths` prove the picker key hints stay on one row instead of clipping a word.
- `TestActualCancelDuringToolSettles` proves Escape cancels a running tool, settles the call as `cancelled`, and leaves the next prompt usable.
- `TestPlan4PiPickerFixture` and `TestPlan4PiCompletionFixture` compare the picker and completion rows with Pi-derived expected fixtures.
- `TestFooterThinkingLabelFollowsPi`, `TestFooterProviderCountUsesAvailableCatalogs`, `TestFooterTokenFormattingMatchesPi`, `TestFooterPercentFormattingMatchesPi`, `TestFooterSnapshotUsesPiTokenFormatting`, `TestFooterSnapshotShowsLatestSessionNameAndTracksLeaf`, `TestFooterShowsPiAutoCompactMarker`, `TestSessionNameUsesLatestEntryRegardlessOfBranch`, `TestSessionNameHonorsLatestClear`, `TestFooterSessionNameSanitizesTerminalControls`, `TestPlan4PiEditorAndFooterFixture`, `TestFooterOmitsProviderWhenOnlyOneProviderIsAvailable`, `TestFooterOmitsProviderWhenPiWouldNeedMoreRoom`, `TestFooterUsesPiEllipsisForLongPathAndStats`, `TestGitHeadPathFindsRepositoryFromSubdirectory`, `TestGitHeadPathReadsWorktreeGitFile`, `TestGitHeadPathReportsNoRepositoryWhenHeadIsMissing`, `TestGitHeadPathKeepsWalkingPastAnUnrelatedGitFile`, `TestGitHeadPathIgnoresOversizedGitFile`, `TestGitBranchFromHeadParsesBranchNames`, `TestFooterSnapshotIncludesGitBranch`, `TestFooterRendersGitBranchBeforeSessionName`, `TestFooterSanitizesGitBranch`, `TestActualAppFooterShowsGitBranch`, `TestActualAppFooterOmitsBranchOutsideARepository`, `TestAccountingCacheHitRateUsesLatestAssistantMessage`, `TestAccountingCacheHitRateIsAbsentWithoutAssistantMessages`, `TestAccountingCacheHitRateClearedWhenLatestMessageHasNoPromptTokens`, `TestFooterCacheStatsMatchPi`, `TestFooterCacheStatsOmitZeroCounters`, `TestFooterRowWidthHoldsWithCacheStats`, `TestFooterDrawsInlineContextBar`, `TestFooterContextBarColorBands`, `TestFooterColorsContextLabelByBand`, `TestFooterBarRendersExactWidth`, `TestFooterFallsBackToTextOnNarrowTerminal`, and the actual picker PTY pin Pi's footer behavior plus psi's inline context-bar extension.
- `TestActualSessionPickerSelectsAndCancelsInWorkspace` selects A → B → A across workspace sessions and restores the submitted draft when the picker is cancelled.
- `TestBusyRunIgnoresOrdinaryKeysWithoutQueueingThem` proves ordinary keys are ignored during an active run.
- `TestStartupHeaderUsesPiCompactHints` checks Pi's compact startup hints.
- `TestCompactionActivityFollowsPiPhases`, `TestPickerNoMatchTreatmentAndPointerFollowPiComponents`, `TestEditorBorderFollowsPiLayout`, and `TestIndexedFallbackMatchesPiPaletteSlots` cover the transcribed wording, layout, and palette slots.

### Platform and delivery evidence at `32aa00e`

- Native Windows: all nine package test binaries passed on Windows 11 `10.0.26200.8875` through native PowerShell with Git for Windows on `PATH`. `TestActualWindowsConPTYInteraction` passed three consecutive runs with its six-size matrix after the footer session-name, truncation, auto-marker, and token-format changes.
- Native Windows: all nine package suites passed, and `TestActualWindowsConPTYInteraction` passed three six-size runs, after token-format and context-percent changes at `32aa00e`. The app package also passed on native Windows after the stored-usage integration test at `5696e2a`.
- Cross-builds: `GOOS=windows go vet ./...`, `GOOS=windows go build ./...`, the Darwin amd64/arm64 package builds, and Darwin app/terminal test-binary compilation passed. macOS binaries were not executed.
- CI: the workflow now runs the race suite and the acceptance-tagged idle, metadata, and compacted-session profiles on Linux and macOS. The Windows race step stays out because that runner has no cgo. The workflow itself was not executed by a remote runner.



On the same Linux/amd64 host, 100 edits over 10,000 picker entries measured p50 `2.895408ms`, p95 `3.927489ms`, max `4.799042ms`. All remained below the 50 ms p95 budget. Audit fixture hashes:

```text
internal/app/picker_perf_test.go       3b20091169b79f7ef9eefe220ee8adf7ea5fd0e2b4e640fa8380e910b3a1ae1b
internal/app/selectors_test.go         9bdcc970a77e0e0558db1a9d107db85bee0680c6c731fc1a0a7848f06c478a7e
internal/app/conpty_windows_test.go    071b677bf05e11a8ae80fb4900cf14123713eed1351723a3668d6af55763e95a
internal/terminal/maintained_test.go    cae637bec61339370782861eb3a7cda73f0fbb345541fbeb3028fc8a4e55e912
internal/terminal/picker_region_test.go fbb25a8fd18b5fa5945158932737c7282aeb44e451f4d6743641bc742c69669e
internal/terminal/presentation.go      6e0176045d5e4d75de6ff95bd43f79a062e246ec0b63b35eccd0765dbedbfbfd
internal/terminal/console.go            dc760be5f20606fdbc4881039b2dbdbf7fbd7ddc95e16ad723b216bec436d573
internal/terminal/picker.go             1bb311edc41922c83fe74bc7b8cde14ac3c56bd689bffbf492e03053953b3edb
internal/terminal/status.go             7a33957c8f92929214ac1fbd3ac0133e22944ad1186c40591c68fe7e76d7bea7
internal/terminal/markdown.go           447ed044d4f91f404d5d60d0b75566ea3f17a86e923ef43149276fca75a5ebb3
internal/app/selectors.go              8e5a45ea167c8869d17ba733499034cf9e7f9f296e9ce7ce4eb58135c67493d9
internal/app/app.go                    4df9078b8d6d5c74a6e6ef54374c8337dba952146953d85098eddeaf4733c652
internal/app/app_test.go               6510514b5b3b860f54b3a447abb48f9dfc5119c468a6d59687e658ecf4ddc413
internal/app/model_picker_test.go       eab63ee957ca20281b30d1b4715824616da6b47185c7e5f73f89dbee9f6394d6
internal/app/helpers.go                fd29926f236318bb67416e181644ff840b95a6c93f69581f1c8c76a836a63293
internal/app/replay.go                 3c03198aacd46f1f9eaf39b25af088d3984302e4b18d90e195274c31aa063694
internal/app/review_test.go             68b7e10c7c1b786bf3e2e72b762a3cb172430ab410252696d9ffc3e6d59c32a9
internal/app/resume_test.go             b6527a5add4652cdde431d6aec6e40c48135ef813f78aaf3704eed910e8c8e93
internal/app/selectors_fixture_test.go  314331785099fda3e6c783490c168386d618fefcc0d3a4ed5319a00756cb707a
internal/app/testdata/plan4-pi-pickers.json 43760215dd73da24a421852a486e80e16e2a560f7dceaff5e1335ebb3b93ba11
internal/session/store.go               eb0ce40ba792f4c40c0e7555822db46568983344532452493cf8eaa2b812e0d1
internal/session/session_name_test.go   df28e9dd7d684ca8ee7b8aa209b56ec9ec68c54f7591d9b30615f771f88e8c56
internal/terminal/presentation_fixtures_test.go d488a523f1d203fdcbdb16273f11207e4a1a250c6d56127689e1be045f4772fe
internal/terminal/testdata/plan4-pi-completion.json e733af5ede9d711d32adbe94859909d8f1ffd14e1a84ccee4dade300d7153e28
internal/terminal/stream_composition_test.go 40018fb16be221021dd71920d7892391e621022c63120c3776465ee30b5bc6a3
internal/terminal/presentation_test.go  993616d55a3fc4821491a3d32c6eca3e217629b65fd7ed53d3b749931bf40b54
internal/terminal/presentation_matrix_test.go 0cf1da306aebd6fdf6cc017a56df192fd3075bbfa7fe76cc7deaa8c89038816a
internal/terminal/testdata/plan4-pi-components.json 89c7da01e520648e27e0e30b4386b3d0034beed6587a159a382910bce4eca4cc
internal/terminal/status_test.go         3fc2811e5ac75d6365dc53cb9926a0e72c26ec5dc6f04ccaa99c4d88d3b364d8
```

## Resource profiles

Measurements below were collected at revision `51a56e3` on `Linux Minerva 6.6.87.2-microsoft-standard-WSL2`, AMD Ryzen 9 3950X, `linux/amd64`, 32 logical CPUs, Go `1.26.4`. Revalidation after Pi context-percent parity at `32aa00e` passed: ten idle seconds produced no scheduled frames; 10,000-session metadata reached a usable first page in `744.418773ms`; the 512 MiB activation completed in `2,550ms` at `44,516 KiB` peak RSS.

| Profile | Samples / fixture | Raw result | Assessment |
|---|---|---|---|
| Editor key-to-frame | 100 warm local interactions | p50 `175.050µs`, p95 `223.080µs`, max `266.181µs` | Pass, p95 ≤50 ms |
| Cancellation dispatch | 100 busy Ctrl+C dispatches | p50 `30ns`, p95 `50ns`, max `110ns` | Pass for dispatch only; descendant cleanup is separate |
| 256 KiB paste | One warm end-marker-to-frame sample | `93.070487ms` | Pass, ≤200 ms |
| 1,000 vs 10,000 one-character Markdown deltas | One allocation sample each | `107,752` / `887,288` bytes; ratio `8.24×` | Pass, ≤15× allocation growth; component stream path, not a runtime frame-count measurement |
| Picker search/render, 10,000 entries | 100 edits | p50 `2.509537ms`, p95 `3.295760ms`, max `3.421518ms` | Pass, p95 ≤50 ms |
| 10,000-session metadata activation | One synthetic workspace | `673.730235ms` to a usable 20-item first page | Pass for measured activation path |
| 512 MiB compacted session | 15,328 historical tool records; 15,331 total entries | activation `2,408ms`, peak RSS `43,868 KiB` | Pass existing 3 s / 160 MiB budgets |
| 1 MiB prose stream | One benchmark iteration | `477,780,897ns/op`, `2.22 MB/s`, `66,882,488 B/op`, `707,161 allocs/op` | Recorded; allocations are cumulative churn, not retained response size. Active source remains bounded by tests. |
| Long fenced code | 8,192 completed lines plus an over-limit single-line case | active source ≤64 KiB; completed code lines commit incrementally; output matches replay | Pass component bounds and shared formatting |
| Large writes | Existing short-write and 64 KiB batching tests | no write unit exceeds 64 KiB; suffix bytes preserved | Pass |
| Scheduled frame composition | One VT component frame | stable append + active tail + status use one `Writer.Emit` frame; runtime batches timer-flush and spinner updates | Pass |
| Six-size resize | Maintained VT plus actual Windows ConPTY app with synthetic SSE and Git Bash tool | component retains draft/sentinel; actual app exercises typing, streaming, running-tool redraws, and picker selection at each size | Pass for all four scripted operations; human flicker review remains blocked |
| Ten-second idle | One settled REPL session | zero new frames, writes, or bytes over 10 seconds | Pass for the measured idle path |
| Idle output | Cached-footer redraw test | unchanged redraw emits zero additional bytes | Pass |
| 10,000 tiny output deltas | Actual-app PTY plus paced in-process REPL profile | PTY `1.095512757s`; REPL `1.143269396s`, 12 timer frames, 6 event frames, 26 writer frames, 24 writes, `20,761` bytes, max write `11,284` bytes | Pass: timer rate <30/s, categories counted separately, write units <64 KiB; PTY confirms ordered persistence and footer |

Historical profile fixture hashes (the newer picker/resize fixtures are recorded above):

```text
internal/app/conpty_windows_test.go    ecdc7b90cdace9da295bf450bfe7d04999c373a59d4c4e38614849b270bf306c
internal/app/conpty_provider_windows_test.go f557d3b375d586583499da9365d0404feeb0083dabd911934cc4bcb6ec5a1844
internal/app/app_test.go              2358b6fe0abb0686f0ab37e38f0921075994adc0c8c7903068555fd0419a7001
internal/app/review_test.go            2e4c30ee82f217d84427d8bbf7fcaddf3c85a895689ad9a589c06afdfe0e9e9d
internal/app/idle_profile_test.go       f0251fc7cbbed3339d16afd3e3cd2f66dbafd167f7c2be512399e82025117985
internal/terminal/review_test.go        59c4ae810a9156b7acdcbb367a67be2bfd04e544df9a43939f92d99e32b4c6b3
internal/terminal/maintained_test.go    7cfc51ad0a4119a6170d57efa248c7f9226c3f74ce44d30ba7c97de172a8f442
internal/app/picker_perf_test.go       64e1e8bb98fe076a623bca933be25c192648405841748b0485686b6327d553f8
internal/terminal/markdown_stream_test.go f045bef2f2a763154948a278ae6d0143894b0ad7549e7f57cdc18bbb3f886bbf
internal/app/scale_test.go             9cbb18c8593ca28c0997040256ccee1911145feb719ce96f33773bb4c47362af
```

Re-run from the repository root:

```sh
go test ./internal/app -run '^TestTenThousandPickerQueriesStayResponsive$' -count=1 -v
go test ./internal/app -run '^TestActualAppPTYWorkflow$' -count=1 -v
go test ./internal/app -run '^TestRuntimeFrameMetricsForPacedText$' -count=1 -v
go test -tags acceptance ./internal/app -run '^TestTenIdleSecondsProduceNoScheduledFrames$' -count=1 -v
go test ./internal/app -tags acceptance -run 'TestScale10000MetadataFirstPage|TestScale512MiBActivation' -count=1 -v
go test ./internal/terminal -run 'Test(EditorKeyToFrameLatencyP95|CancellationDispatchP95|256KiBPasteUpdatesWithinBudget|MarkdownStreamDeltaAllocationGrowthBounded|ScheduledFrameBatchCombinesAppendAndStatus|MaintainedVTResizeKeepsActiveDraftAndCommittedHistory)$' -count=1 -v
go test ./internal/terminal -run '^$' -bench '^BenchmarkMarkdownStream1MiB$' -benchtime=1x -benchmem
```

## Build and platform evidence

- Local `go test ./...`, `go test -race ./...`, `go vet ./...`, and `go build ./...` passed.
- Package builds and test-binary compilation passed for `darwin/amd64`, `darwin/arm64`, and `windows/amd64`; `GOOS=windows go vet ./...` and `GOOS=windows go build ./...` passed. macOS binaries were not executed.
- All Windows test-package binaries passed on native Windows 11 `10.0.26200.8875` through WSL2 interop: `agent`, `app`, `config`, `provider`, `session`, `skills`, `terminal`, `testutil`, and `tools`. Git for Windows `usr/bin` was added to `PATH` for shell tests, as in `.github/workflows/ci.yml`. Unix-only PTY tests were skipped.
- The Windows ConPTY test launched the real app with a local Anthropic-protocol server. It exercised typing, a paused stream, a `sleep 5` Bash call, and model-picker selection through the six-size matrix. Five repeated journeys and the full Windows app and terminal test packages passed; draft and picker resize redraws no longer require a key. No live provider request ran. This evidence predates the full-document rebuild follow-up and does not validate its destructive-clear behavior.
- `vci wait-ready` could not run because `/home/example/.vci/config.toml` is absent. The Vci client was not configured because no existing coordinator destination was supplied.
- Remote Linux/macOS/Windows CI, macOS runtime tests, SSH/tmux checks, Windows Terminal/Git Bash human checks, and all human visual/copy checks remain blocked. The ConPTY test covers only its scripted Windows interaction.

### Final executable provenance

Built from repository tree revision `32aa00e` with `CGO_ENABLED=0 go build -trimpath -buildvcs=false -o psi ./cmd/psi` on Linux amd64 using Go 1.26.4. Component and app tests verify the selected session name, active-leaf cache key, model/thinking labels, token formatting, stored-usage integration, auto marker, optional-provider fallback, and Pi's narrow-width footer truncation. The built executable also passed an offline startup/footer/exit PTY smoke with an isolated HOME and no provider request; the default auto-compaction marker appeared in the footer. The documentation-only ledger update follows this build.

```text
SHA-256  9f0381415a3f70f4e52ace1febb808cca1a6c5823663f697b6ca49f1cbf90c43
```

## Gate disposition

| Gate | Status | Reason |
|---|---|---|
| G4-01 Pi subset / no unrelated UI | Partial | Source mapping and omission list exist; pinned Pi side-by-side human review was not run |
| G4-02 editor/footer/scrollback | Automated pass; human partial | VT and PTY evidence passes; human flicker/selection check unavailable |
| G4-03 messages/Markdown/tools/restart | Automated pass | Shared formatter and synthetic replay/settlement tests pass |
| G4-04 completion and pickers | Automated pass | Search, keyboard precedence, persistence, lifecycle, and editor-replacement picker-region tests pass |
| G4-05 startup/cancellation/lifecycle | Linux and Windows automated pass; platform partial | Windows package suites and ConPTY draft/clear/quit plus the six-size interaction matrix pass; macOS execution and human terminal lifecycle remain unverified |
| G4-06 supported platforms/delivery | Blocked | Final Linux binary provenance and native Windows test evidence are recorded. Remote CI, macOS runtime, and Windows Terminal/human checks remain outstanding |

## Handoff for blocked acceptance

| Required input | Acceptance work | Record in this ledger |
|---|---|---|
| An existing VCI coordinator destination and explicit client-configuration authorization | Configure only the VCI client, then run the repository CI workflow through VCI. Do not create or administer a coordinator. | Run ID, target states, and any unavailable targets for P4-034/G4-06 |
| A native macOS host or runner | Execute the repository macOS CI jobs, including PTY and terminal-state comparisons. Cross-compilation is not runtime evidence. | Job result and any platform-specific failures for A4-20/G4-05/G4-06 |
| A human with access to a supported terminal and a pinned-Pi comparison runtime | Compare regular-mode structure; check delayed-stream flicker, light/dark and `NO_COLOR` readability, shell restoration, and native selection/copy of prose and code. No application-controlled mouse or clipboard path should appear. | Terminal/emulator/version, comparison basis, and pass/fail notes for A4-19/A4-20/A4-22 and G4-01/G4-02/G4-06 |
