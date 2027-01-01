package app

import (
	"context"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/terminal"
	"github.com/hypernewbie/psi/internal/theme"
)

func (r *runtime) usageOtherCapture(id string) (usageCapture, bool) {
	if r.models == nil || !usageSupported(id) || id == r.ov.Provider {
		return usageCapture{}, false
	}
	capture, ok := usageCaptureForModels(r.models, r.agentDir, id)
	if ok {
		capture.checkPlan = r.manualUsagePlanCheck()
		capture.checkBalance = r.usageBalanceCheck
		capture.detailTransport = r.usageDetailTransport
	}
	return capture, ok
}

// usageCaptureForModels classifies a built-in account without choosing an
// active inference model. It is shared by /usage and the headless CLI.
func usageCaptureForModels(models *config.ModelsFile, agentDir, id string) (usageCapture, bool) {
	if models == nil || !usageSupported(id) {
		return usageCapture{}, false
	}
	configured := models.Providers[id]
	var routes usageRoutes
	if !routes.provider(id, configured) {
		return usageCapture{}, false
	}
	addModel := func(modelID string) bool {
		if strings.TrimSpace(modelID) == "" {
			return false
		}
		meta, err := models.SelectModel(id, modelID)
		return err == nil && routes.model(id, configured, meta)
	}
	declared := make(map[string]bool, len(configured.Models))
	for _, model := range configured.Models {
		if declared[model.ID] || !addModel(model.ID) {
			return usageCapture{}, false
		}
		declared[model.ID] = true
	}
	for modelID := range configured.ModelOverrides {
		if !declared[modelID] && !addModel(modelID) {
			return usageCapture{}, false
		}
	}
	capture := usageCapture{providerID: id, routes: routes, models: models, authPath: filepath.Join(agentDir, "auth.json")}
	if id != "openai-codex" {
		capture.keyInput, capture.allowMissing = apiKeyPolicy(id, config.ModelMeta{}, configured)
	}
	return capture, true
}

func (r *runtime) usageAccountCandidates(shown string) []usageCapture {
	var candidates []usageCapture
	add := func(id string) {
		if !usageSupported(id) {
			return
		}
		if id == r.ov.Provider {
			if capture, _, ok := r.usageActiveCapture(id); ok {
				candidates = append(candidates, capture)
			}
		} else if capture, ok := r.usageOtherCapture(id); ok {
			candidates = append(candidates, capture)
		}
	}
	add(shown)
	for _, id := range usageProviders {
		if id != shown {
			add(id)
		}
	}
	return candidates
}

// discoverUsageAccounts only checks local credentials. Its result does not
// carry key material, fingerprints, or credential sources to the editor.
func discoverUsageAccounts(ctx context.Context, candidates []usageCapture) ([]string, usageReason) {
	var accounts []string
	for _, capture := range candidates {
		var reason usageReason
		if capture.providerID == "openai-codex" {
			_, reason = checkedCodexUsageCredential(ctx, capture.authPath)
		} else {
			_, _, reason = checkedUsageKey(ctx, capture)
		}
		switch reason {
		case "":
			accounts = append(accounts, capture.providerID)
		case usageReasonTimeout, usageReasonAuthBusy:
			return nil, reason
		}
	}
	if ctx.Err() != nil {
		return nil, usageReasonTimeout
	}
	return accounts, ""
}

// usageView keeps the report and account choices in the same editor region.
type usageView struct {
	confirmation *usageConfirmation
	usagePanel
	chinese      bool
	providerID   string
	picker       *terminal.ChoicePicker
	accounts     []string
	accountRow   usageRow
	oneRowDetail bool // Give detail the row after paging or confirming a choice.
	// Geometry of the prepared account or confirmation rows.
	choiceWidth, choiceBudget int
}

func (v *usageView) setDetail(id string, rows []usageRow) {
	changed := v.providerID != id
	v.providerID = id
	v.usagePanel = usagePanel{rows: rows}
	if changed && v.picker != nil {
		highlighted := v.accounts[v.picker.Selected]
		v.showAccounts(v.accounts)
		v.picker.Selected = slices.Index(v.accounts, highlighted)
	}
}

func (v *usageView) showReport(report usageReport) {
	v.setDetail(report.providerID, report.panelRows(v.chinese))
}

func (v *usageView) showAccountStatus(text string, token terminal.ThemeToken) {
	v.accountRow = usageRow{text: usageText(v.chinese, "accounts.status", text), token: token}
}

func (v *usageView) showAccounts(ids []string) {
	v.accounts, v.picker = nil, nil
	if slices.Contains(ids, v.providerID) {
		v.accounts = append(v.accounts, v.providerID)
	}
	for _, id := range usageProviders {
		if id != v.providerID && slices.Contains(ids, id) {
			v.accounts = append(v.accounts, id)
		}
	}
	if len(v.accounts) == 0 {
		v.showAccountStatus(usageText(v.chinese, "accounts.empty"), terminal.TokenMuted)
		return
	}
	v.picker = &terminal.ChoicePicker{
		Title: usageText(v.chinese, "accounts"),
		Hint:  usageText(v.chinese, "accounts.hint"),
	}
	for _, id := range v.accounts {
		v.picker.Options = append(v.picker.Options, terminal.ChoiceOption{Label: usageProviderName(id), Current: id == v.providerID})
	}
}

func (v *usageView) removeAccount(id string) {
	if i := slices.Index(v.accounts, id); i >= 0 {
		v.showAccounts(slices.Delete(v.accounts, i, i+1))
	}
}

func (v *usageView) confirmedSend(console *terminal.Console) bool {
	return v.confirmation != nil && v.confirmation.picker.Selected == sendOnceChoice &&
		console.PickerFrameCurrent(v.choiceWidth, v.choiceBudget)
}

func (v *usageView) confirmedAccount(console *terminal.Console) string {
	if !console.PickerFrameCurrent(v.choiceWidth, v.choiceBudget) {
		return ""
	}
	return v.selectedAccount()
}

func (v *usageView) selectedAccount() string {
	option, ok := v.picker.SelectedOption()
	// ChoicePicker reserves the last column to avoid wrapping.
	if !ok || terminal.CellWidth("→   ")+terminal.CellWidth(option.Label) >= v.choiceWidth {
		return ""
	}
	return v.accounts[v.picker.Selected]
}

func (v *usageView) view(width, budget int, noColor bool, palette *theme.Theme) []string {
	v.choiceWidth, v.choiceBudget = 0, 0
	if pending := v.confirmation; pending != nil {
		// RowsWithin can omit the warning or an action. Require the title,
		// warning, both actions and hint. The warning is the widest row.
		rows, visible := pending.picker.RowsWithin(width, budget, noColor, palette)
		if visible && len(rows) == 5 && terminal.CellWidth(pending.picker.Context) < width {
			v.choiceWidth, v.choiceBudget = width, budget
			return rows
		}
		// A later resize cannot restore approval for an unseen warning.
		*v = usageView{chinese: v.chinese}
		v.setDetail("", []usageRow{{text: usageText(v.chinese, "consent.clipped"), token: terminal.TokenWarning}})
	}
	if v.picker != nil {
		if budget == 1 && v.oneRowDetail {
			return v.usagePanel.view(width, 1, noColor, palette)
		}
		v.choiceWidth, v.choiceBudget = width, budget
		// Keep up to two detail rows before investing in more choice rows.
		// BoundedRows always keeps the selection in the remaining space.
		choices := v.picker.BoundedRows(width, max(1, budget-2), noColor, palette)
		if len(choices) >= budget {
			// Paging switches this one row from choices back to detail.
			v.limit = 1
			return choices
		}
		return append(v.usagePanel.view(width, budget-len(choices), noColor, palette), choices...)
	}
	if v.accountRow.text != "" && budget > 1 {
		detail := v.usagePanel.view(width, budget-1, noColor, palette)
		return append(detail, formatUsageRow(v.accountRow, width, noColor, palette))
	}
	return v.usagePanel.view(width, budget, noColor, palette)
}

func (v *usageView) moveAccount(delta int) {
	if v.confirmation != nil {
		v.confirmation.picker.Move(delta)
		return
	}
	v.oneRowDetail = false
	v.picker.Move(delta)
}

func (v *usageView) pageDetail(direction int) {
	v.oneRowDetail = true
	v.usagePanel.move(direction * max(1, v.limit))
}
