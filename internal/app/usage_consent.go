package app

import (
	"crypto/sha256"
	"maps"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/providerregistry"
)

// usageRoutes binds a lookup to the configured provider base (empty model ID)
// and each selected model route. Never retain configured URLs in a warning.
type usageRoutes struct {
	fingerprints map[string][sha256.Size]byte
}

func (routes usageRoutes) equal(other usageRoutes) bool {
	return maps.Equal(routes.fingerprints, other.fingerprints)
}

func (routes *usageRoutes) add(id, model, api, base string) bool {
	if api != "" && !providerregistry.SupportsAPI(id, api) {
		return false
	}
	if base != "" && !usageDirectRoute(id, api, base) {
		return false
	}
	if routes.fingerprints == nil {
		routes.fingerprints = make(map[string][sha256.Size]byte)
	}
	routes.fingerprints[model] = sha256.Sum256([]byte(api + "\x00" + base))
	return true
}

func (routes *usageRoutes) provider(id string, p config.ProviderMeta) bool {
	if p.AuthHeader || usageAuthHeader(p.Headers) {
		return false
	}
	api := p.API
	if api == "" {
		api = providerregistry.DefaultAPI(id)
	}
	return routes.add(id, "", api, p.BaseURL)
}

func (routes *usageRoutes) model(id string, p config.ProviderMeta, m config.ModelMeta) bool {
	return !m.Custom && m.ID != "" && m.API != "" && m.BaseURL != "" && (p.API == "" || p.API == m.API) &&
		!m.AuthHeader && !usageAuthHeader(m.Headers) &&
		routes.add(id, m.ID, m.API, m.BaseURL)
}
