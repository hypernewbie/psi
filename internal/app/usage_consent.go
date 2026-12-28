package app

import (
	"crypto/sha256"
	"maps"
	"net/url"
	"strconv"
	"strings"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/providerregistry"
	"github.com/hypernewbie/psi/internal/terminal"
	"github.com/hypernewbie/psi/internal/theme"
)

// usageRoutes binds a lookup to the configured provider base (empty model ID)
// and each selected model route. Never retain configured URLs in a warning.
type usageRoutes struct {
	custom       bool
	fingerprints map[string][sha256.Size]byte
}

func (routes usageRoutes) equal(other usageRoutes) bool {
	return routes.custom == other.custom && maps.Equal(routes.fingerprints, other.fingerprints)
}

func (routes *usageRoutes) add(id, model, api, base string, explicit bool) bool {
	if api != "" && !providerregistry.SupportsAPI(id, api) {
		return false
	}
	if base != "" && !usageDirectRoute(id, api, base) {
		// A known official path with the wrong API is not a gateway.
		if !explicit || !validUsageGateway(base) || (id == "opencode-go" && usageDirectRoute(id, "", base)) {
			return false
		}
		routes.custom = true
	}
	if routes.fingerprints == nil {
		routes.fingerprints = make(map[string][sha256.Size]byte)
	}
	routes.fingerprints[model] = sha256.Sum256([]byte(api + "\x00" + base))
	return true
}

func validUsageGateway(base string) bool {
	if strings.ContainsAny(base, "?#\\") {
		return false
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return false
		}
	}
	if strings.Contains(u.Path, "//") || strings.ContainsAny(u.Path, "\\\r\n\x00") {
		return false
	}
	for _, segment := range strings.Split(u.Path, "/") {
		if segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

func (routes *usageRoutes) provider(id string, p config.ProviderMeta) bool {
	if p.AuthHeader || usageAuthHeader(p.Headers) || (id == "openai-codex" && p.APIKey != "") {
		return false
	}
	api := p.API
	if api == "" {
		api = providerregistry.DefaultAPI(id)
	}
	return routes.add(id, "", api, p.BaseURL, true)
}

func (routes *usageRoutes) model(id string, p config.ProviderMeta, m config.ModelMeta) bool {
	return !m.Custom && m.ID != "" && m.API != "" && m.BaseURL != "" && (p.API == "" || p.API == m.API) &&
		(id != "openai-codex" || m.APIKey == "") && !m.AuthHeader && !usageAuthHeader(m.Headers) &&
		routes.add(id, m.ID, m.API, m.BaseURL, m.BaseURLOverride)
}

const usageConsentTitle = "Custom inference endpoint"

func usageConsentWarning(id string) string {
	return "Send this credential directly to " + usageProviderName(id) + ", not the gateway?"
}

// Pending state must not retain the capture, catalog or any credentials.
type usageConfirmation struct {
	id                              string
	fromPicker                      bool
	picker                          terminal.ChoicePicker
	visible                         bool
	routes                          usageRoutes
	installed, configured, authPath [sha256.Size]byte
	active                          bool
}

func newUsageConfirmation(c usageCapture, fromPicker bool) *usageConfirmation {
	return &usageConfirmation{id: c.providerID, fromPicker: fromPicker, routes: c.routes, active: c.models == nil,
		installed: c.installed.keySHA, configured: sha256.Sum256([]byte(c.keyInput.Value)), authPath: sha256.Sum256([]byte(c.authPath)),
		picker: terminal.ChoicePicker{Title: usageConsentTitle, Context: usageConsentWarning(c.providerID), Hint: "↑↓ select · Enter confirm · Esc cancel", Options: []terminal.ChoiceOption{{Label: "Cancel"}, {Label: "Send once"}}}}
}

func (p *usageConfirmation) approves(c usageCapture) bool {
	return p.visible && p.picker.Selected == 1 && p.id == c.providerID && p.active == (c.models == nil) && p.routes.equal(c.routes) &&
		p.installed == c.installed.keySHA && p.configured == sha256.Sum256([]byte(c.keyInput.Value)) && p.authPath == sha256.Sum256([]byte(c.authPath))
}

func (p *usageConfirmation) rows(width, budget int, noColor bool, palette *theme.Theme) []string {
	// RowsWithin can omit the context or an option. Require all five rows,
	// including both actions, and leave the wrap column free.
	rows, visible := p.picker.RowsWithin(width, budget, noColor, palette)
	p.visible = visible && len(rows) == 5 && terminal.CellWidth(p.picker.Context) < width && terminal.CellWidth(p.picker.Title) < width && terminal.CellWidth("→   Send once") < width
	return rows
}
