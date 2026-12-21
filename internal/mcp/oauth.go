package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hypernewbie/psi/internal/lockfile"
	"github.com/hypernewbie/psi/internal/secretmem"
	"github.com/hypernewbie/psi/internal/webaccess"
	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
)

const (
	oauthStoreVersion = 1
	maxOAuthStoreSize = 1 << 20
)

// OAuthResult is the neutral callback result exposed to the app. It keeps the
// MCP SDK out of non-MCP packages.
type OAuthResult struct {
	Code   string
	State  string
	Issuer string
}

// OAuthInteraction is called only by Manager.Login after the user starts a
// login. It receives the authorization URL, the local callback event stream,
// and a parser for a manually pasted redirect. The parser is the same one used
// for the loopback callback, so pasted input follows the same validation.
type OAuthInteraction func(context.Context, string, <-chan OAuthResult, func([]byte) (*OAuthResult, error)) (*OAuthResult, error)

type oauthLoginAttempt struct {
	manager       *Manager
	server        Server
	epoch         uint64
	authPath      string
	interaction   OAuthInteraction
	listener      net.Listener
	extraListener net.Listener
	httpServer    *http.Server
	callbackURL   string
	callback      chan OAuthResult
	backend       *http.Client

	mu               sync.Mutex
	expectedState    string
	selectedIssuer   string
	selectedResource string
	discovery        oauthDiscovery
	pending          *oauthGrant
	permit           atomic.Bool
}

func (c *connection) setupOAuthAttempt() *oauthLoginAttempt {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.oauthAttempt
}

func (c *connection) disarmOAuthAttempt() {
	c.mu.Lock()
	c.oauthAttempt = nil
	c.mu.Unlock()
}

type oauthSetupRequestKey struct{}

func withOAuthSetupRequest(ctx context.Context, attempt *oauthLoginAttempt) context.Context {
	return context.WithValue(ctx, oauthSetupRequestKey{}, attempt)
}

func oauthSetupRequest(ctx context.Context) *oauthLoginAttempt {
	attempt, _ := ctx.Value(oauthSetupRequestKey{}).(*oauthLoginAttempt)
	return attempt
}

func newOAuthLoginAttempt(manager *Manager, server Server, epoch uint64, authPath string, interaction OAuthInteraction) (*oauthLoginAttempt, error) {
	redirectHost, redirectPort := "127.0.0.1", 0
	if server.OAuth != nil {
		if server.OAuth.RedirectHost != "" {
			redirectHost = server.OAuth.RedirectHost
		}
		redirectPort = server.OAuth.RedirectPort
	}
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", fmt.Sprintf("%d", redirectPort)))
	if err != nil {
		return nil, configErr("oauth", "cannot start the OAuth callback listener")
	}
	port := listener.Addr().(*net.TCPAddr).Port
	var extraListener net.Listener
	if redirectHost == "localhost" {
		// Browsers may resolve localhost to either loopback family. Bind the
		// other family when the host supports it; never bind a wildcard.
		extraListener, err = net.Listen("tcp6", net.JoinHostPort("::1", fmt.Sprintf("%d", port)))
		if err != nil && !errors.Is(err, syscall.EAFNOSUPPORT) && !errors.Is(err, syscall.EADDRNOTAVAIL) {
			// Do not hand off localhost if a different listener owns its IPv6 port.
			_ = listener.Close()
			return nil, configErr("oauth", "cannot reserve the localhost callback port")
		}
	}
	attempt := &oauthLoginAttempt{
		manager: manager, server: server, epoch: epoch, authPath: authPath, interaction: interaction,
		listener: listener, extraListener: extraListener, callback: make(chan OAuthResult, 1),
		callbackURL: "http://" + net.JoinHostPort(redirectHost, fmt.Sprintf("%d", port)) + "/callback",
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", attempt.handleCallback)
	attempt.httpServer = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 16 << 10}
	go func() { _ = attempt.httpServer.Serve(listener) }()
	if extraListener != nil {
		go func() { _ = attempt.httpServer.Serve(extraListener) }()
	}
	attempt.permit.Store(true)
	return attempt, nil
}

func (a *oauthLoginAttempt) current() bool {
	if a == nil || a.manager == nil {
		return false
	}
	m := a.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.currentOAuthLoginLocked(a)
}

func (m *Manager) currentOAuthLoginLocked(attempt *oauthLoginAttempt) bool {
	state := m.servers[attempt.server.Name]
	return !m.stopped && state != nil && state.epoch == attempt.epoch && state.setupActive &&
		state.loginCancel != nil && state.cfg.Source == "user" && sameConnectionConfig(state.cfg, attempt.server) && m.input.AuthPath == attempt.authPath
}

func (a *oauthLoginAttempt) replace(ctx context.Context, temporary, target string) error {
	m := a.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	if ctx.Err() != nil || !m.currentOAuthLoginLocked(a) {
		return configErr("cancelled", "MCP OAuth login is no longer current")
	}
	return os.Rename(temporary, target)
}

func (a *oauthLoginAttempt) close() {
	if a == nil {
		return
	}
	if a.backend != nil {
		if cache, ok := a.backend.Transport.(*oauthBackendTransport); ok {
			cache.clear()
			a.backend.CloseIdleConnections()
		}
	}
	if a.httpServer != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		err := a.httpServer.Shutdown(ctx)
		cancel()
		if err != nil {
			_ = a.httpServer.Close()
		}
	}
	if a.listener != nil {
		_ = a.listener.Close()
	}
	if a.extraListener != nil {
		_ = a.extraListener.Close()
	}
}

func (a *oauthLoginAttempt) handleCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || r.URL.Path != "/callback" || r.Host != a.callbackHost() || len(r.RequestURI) > 8192 {
		http.Error(w, "Invalid OAuth callback.", http.StatusBadRequest)
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		http.Error(w, "Invalid OAuth callback.", http.StatusBadRequest)
		return
	}
	result, err := a.authorizationResult(query)
	if err != nil {
		http.Error(w, "Invalid OAuth callback.", http.StatusBadRequest)
		return
	}
	select {
	case a.callback <- *result:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "Authorization received. You can close this window.")
	default:
		http.Error(w, "OAuth callback already received.", http.StatusConflict)
	}
}

func (a *oauthLoginAttempt) authorizationResult(query url.Values) (*OAuthResult, error) {
	for _, key := range []string{"code", "state", "iss", "error"} {
		if len(query[key]) > 1 {
			return nil, configErr("oauth", "OAuth callback has duplicate parameters")
		}
	}
	code, state := query.Get("code"), query.Get("state")
	a.mu.Lock()
	expectedState := a.expectedState
	a.mu.Unlock()
	if code == "" || state == "" || expectedState == "" || state != expectedState || query.Has("error") || query.Has("iss") && query.Get("iss") == "" {
		return nil, configErr("oauth", "OAuth callback is invalid")
	}
	return &OAuthResult{Code: code, State: state, Issuer: query.Get("iss")}, nil
}

func (a *oauthLoginAttempt) parseManualRedirect(input []byte) (*OAuthResult, error) {
	if len(input) == 0 || len(input) > 8192 || bytes.ContainsAny(input, "\r\n") {
		return nil, configErr("oauth", "Paste the full OAuth redirect URL")
	}
	u, err := url.Parse(string(input))
	if err != nil || u.Scheme != "http" || u.Host != a.callbackHost() || u.Path != "/callback" || u.RawQuery == "" || u.Fragment != "" || u.User != nil {
		return nil, configErr("oauth", "Paste the full OAuth redirect URL")
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, configErr("oauth", "Paste the full OAuth redirect URL")
	}
	return a.authorizationResult(query)
}

func (a *oauthLoginAttempt) callbackHost() string {
	parsed, err := url.Parse(a.callbackURL)
	if err != nil {
		return ""
	}
	return parsed.Host
}

type oauthDiscovery struct {
	issuer, resource, authorizationEndpoint, tokenEndpoint, registrationEndpoint, revocationEndpoint string
	tokenAuthMethods, revocationAuthMethods                                                          []string
}

type oauthTokenRecord struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	TokenType    string    `json:"token_type,omitempty"`
	Expiry       time.Time `json:"expiry,omitempty"`
	Scope        string    `json:"scope,omitempty"`
}

type oauthGrant struct {
	ServerURL             string           `json:"server_url"`
	Issuer                string           `json:"issuer"`
	Resource              string           `json:"resource"`
	ClientID              string           `json:"client_id"`
	Preregistered         bool             `json:"preregistered,omitempty"`
	ConfiguredSecretHash  string           `json:"configured_secret_hash,omitempty"`
	ConfiguredPort        int              `json:"configured_port,omitempty"`
	ConfiguredIssuer      string           `json:"configured_issuer,omitempty"`
	ClientSecret          string           `json:"client_secret,omitempty"`
	TokenURL              string           `json:"token_url"`
	AuthorizationURL      string           `json:"authorization_url,omitempty"`
	RegistrationURL       string           `json:"registration_url,omitempty"`
	RevocationURL         string           `json:"revocation_url,omitempty"`
	TokenAuthMethods      []string         `json:"token_auth_methods,omitempty"`
	RevocationAuthMethods []string         `json:"revocation_auth_methods,omitempty"`
	AuthStyle             oauth2.AuthStyle `json:"auth_style"`
	RedirectURL           string           `json:"redirect_url"`
	RequestedScopes       []string         `json:"requested_scopes"`
	ScopesConfigured      bool             `json:"scopes_configured,omitempty"`
	GrantedScopes         []string         `json:"granted_scopes,omitempty"`
	Token                 oauthTokenRecord `json:"token"`
}

type oauthStore struct {
	Version int                   `json:"version"`
	Servers map[string]oauthGrant `json:"servers"`
}

func (g oauthGrant) token() *oauth2.Token {
	token := &oauth2.Token{AccessToken: g.Token.AccessToken, RefreshToken: g.Token.RefreshToken, TokenType: g.Token.TokenType, Expiry: g.Token.Expiry}
	if g.Token.Scope != "" {
		token = token.WithExtra(map[string]any{"scope": g.Token.Scope})
	}
	return token
}

func privateOAuthStoreParent(path string) (absolute, parent string, info os.FileInfo, err error) {
	absolute, err = filepath.Abs(path)
	if err != nil {
		return "", "", nil, configErr("store", "cannot resolve the MCP OAuth store path")
	}
	parent = filepath.Dir(absolute)
	info, err = os.Lstat(parent)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", "", nil, configErr("access", "MCP OAuth store directory is not private")
	}
	if err := checkOAuthStoreDirectory(parent, info); err != nil {
		return "", "", nil, err
	}
	return absolute, parent, info, nil
}

func checkOAuthStoreTarget(path string, expected os.FileInfo) error {
	file, info, err := openEditTarget(path)
	if err != nil || file == nil || expected == nil || !os.SameFile(expected, info) {
		if file != nil {
			_ = file.Close()
		}
		return configErr("changed", "MCP OAuth store target changed; refusing access")
	}
	defer file.Close()
	return checkOAuthStoreFile(file, info)
}

func readOAuthGrant(path, name, serverURL string) (*oauthGrant, error) {
	if path == "" {
		return nil, nil
	}
	absolute, _, _, err := privateOAuthStoreParent(path)
	if err != nil {
		return nil, err
	}
	target, err := readEditTarget(absolute, true)
	if errors.Is(err, os.ErrNotExist) || target.info == nil && err == nil {
		return nil, nil
	}
	if err != nil {
		return nil, configErr("store", "cannot read the MCP OAuth store")
	}
	defer secretmem.Wipe(target.data)
	if err := checkOAuthStoreTarget(absolute, target.info); err != nil {
		return nil, err
	}
	var store oauthStore
	if len(target.data) > maxOAuthStoreSize || decodeOAuthStore(target.data, &store) != nil || store.Version != oauthStoreVersion || store.Servers == nil {
		return nil, configErr("store", "MCP OAuth store is invalid")
	}
	grant, ok := store.Servers[name]
	if !ok || !validOAuthGrantRecord(grant, serverURL) {
		return nil, nil
	}
	return &grant, nil
}

func validOAuthGrantRecord(grant oauthGrant, serverURL string) bool {
	policy := oauthPolicyForResource(serverURL)
	if grant.ServerURL != serverURL || !validOAuthResource(serverURL, grant.Resource) || grant.ClientID == "" ||
		!validOAuthEndpoint(grant.Issuer, policy) || !validOAuthEndpoint(grant.AuthorizationURL, policy) ||
		!validOAuthEndpoint(grant.TokenURL, policy) ||
		(grant.RegistrationURL != "" && !validOAuthEndpoint(grant.RegistrationURL, policy)) ||
		(grant.RevocationURL != "" && !validOAuthEndpoint(grant.RevocationURL, policy)) ||
		!validLoopbackCallback(grant.RedirectURL) || grant.Token.AccessToken == "" || !strings.EqualFold(grant.Token.TokenType, "Bearer") {
		return false
	}
	if grant.ScopesConfigured && grant.RequestedScopes == nil {
		return false
	}
	return true
}

func validOAuthResource(serverURL, resource string) bool {
	if serverURL == resource {
		return true
	}
	parsed, err := url.Parse(serverURL)
	if err != nil {
		return false
	}
	parsed.Path, parsed.RawPath = "", ""
	return resource == parsed.String()
}

func validLoopbackCallback(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "http" && validRedirectHost(u.Hostname()) && u.Path == "/callback" && u.RawQuery == "" && u.User == nil
}

func validRedirectHost(host string) bool {
	return host == "127.0.0.1" || host == "localhost"
}

type oauthGrantLease struct {
	path, parent string
	parentInfo   os.FileInfo
	valid        func() bool
	unlock       func()
}

func lockOAuthStore(ctx context.Context, path string) (func(), func() bool, error) {
	unlock, valid, err := lockfile.Acquire(ctx, path, lockfile.Options{Wait: 5 * time.Second})
	switch {
	case err == nil:
		return unlock, valid, nil
	case ctx.Err() != nil:
		return nil, nil, ctx.Err()
	case errors.Is(err, lockfile.ErrBusy):
		return nil, nil, configErr("busy", "MCP OAuth store is locked by another process")
	default:
		return nil, nil, configErr("lock", "cannot lock the MCP OAuth store")
	}
}

func acquireOAuthGrant(ctx context.Context, path, name string) (*oauthGrantLease, error) {
	if path == "" || !serverNamePattern.MatchString(name) {
		return nil, configErr("store", "MCP OAuth store path is unavailable")
	}
	absolute, parent, info, err := privateOAuthStoreParent(path)
	if err != nil {
		return nil, err
	}
	unlock, valid, err := lockOAuthStore(ctx, absolute+"."+name+".lock")
	if err != nil {
		return nil, err
	}
	return &oauthGrantLease{absolute, parent, info, valid, unlock}, nil
}

// saveOAuthGrantLocked writes the store while the caller holds the per-server
// grant lease. The whole-store lease is held only for the short read/merge/write.
func saveOAuthGrantLocked(ctx context.Context, lease *oauthGrantLease, name string, grant oauthGrant, attempt *oauthLoginAttempt) error {
	absolute, parent, parentInfo := lease.path, lease.parent, lease.parentInfo
	if !validOAuthGrantRecord(grant, grant.ServerURL) {
		return configErr("store", "invalid MCP OAuth grant")
	}
	unlock, valid, err := lockOAuthStore(ctx, absolute+".lock")
	if err != nil {
		return err
	}
	defer unlock()
	if !lease.valid() || !valid() {
		return configErr("lock", "MCP OAuth store lock changed")
	}
	before, err := readEditTarget(absolute, true)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return configErr("store", "cannot read the MCP OAuth store")
	}
	defer secretmem.Wipe(before.data)
	store := oauthStore{Version: oauthStoreVersion, Servers: make(map[string]oauthGrant)}
	if before.info != nil {
		if err := checkOAuthStoreTarget(absolute, before.info); err != nil {
			return err
		}
		if len(before.data) > maxOAuthStoreSize || decodeOAuthStore(before.data, &store) != nil || store.Version != oauthStoreVersion || store.Servers == nil {
			return configErr("store", "MCP OAuth store is invalid")
		}
	}
	store.Servers[name] = grant
	output, err := json.Marshal(store)
	if err != nil || len(output) > maxOAuthStoreSize {
		secretmem.Wipe(output)
		return configErr("store", "MCP OAuth store exceeds its size limit")
	}
	defer secretmem.Wipe(output)
	if err := ctx.Err(); err != nil {
		return err
	}
	replace := os.Rename
	if attempt != nil {
		replace = func(temporary, target string) error { return attempt.replace(ctx, temporary, target) }
	}
	storeValid := func() bool {
		current, err := os.Lstat(parent)
		return err == nil && os.SameFile(parentInfo, current) && checkOAuthStoreDirectory(parent, current) == nil && valid() && lease.valid()
	}
	if err := writeEditedConfigWithStage(absolute, parent, parentInfo, before, output, storeValid, func(file *os.File, info os.FileInfo, prepare bool) error {
		if prepare {
			return prepareOAuthStoreStage(file)
		}
		return verifyOAuthStoreStage(file, info)
	}, replace); err != nil {
		return err
	}
	return nil
}

func deleteOAuthGrant(ctx context.Context, path, name string, server Server) (*oauthGrant, error) {
	lease, err := acquireOAuthGrant(ctx, path, name)
	if err != nil {
		return nil, err
	}
	defer lease.unlock()
	absolute, parent, parentInfo := lease.path, lease.parent, lease.parentInfo
	unlock, valid, err := lockOAuthStore(ctx, absolute+".lock")
	if err != nil {
		return nil, err
	}
	defer unlock()
	if !lease.valid() || !valid() {
		return nil, configErr("lock", "MCP OAuth store lock changed")
	}
	before, err := readEditTarget(absolute, true)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, configErr("store", "cannot read the MCP OAuth store")
	}
	defer secretmem.Wipe(before.data)
	if before.info == nil {
		return nil, nil
	}
	if err := checkOAuthStoreTarget(absolute, before.info); err != nil {
		return nil, err
	}
	var store oauthStore
	if len(before.data) > maxOAuthStoreSize || decodeOAuthStore(before.data, &store) != nil || store.Version != oauthStoreVersion || store.Servers == nil {
		return nil, configErr("store", "MCP OAuth store is invalid")
	}
	grant, ok := store.Servers[name]
	if !ok {
		return nil, nil
	}
	if grant.ServerURL != server.URL || !validOAuthGrantRecord(grant, server.URL) || !oauthGrantMatchesIdentity(grant, server) {
		return nil, configErr("changed", "MCP OAuth grant belongs to a different server definition")
	}
	delete(store.Servers, name)
	output, err := json.Marshal(store)
	if err != nil || len(output) > maxOAuthStoreSize {
		secretmem.Wipe(output)
		return nil, configErr("store", "MCP OAuth store exceeds its size limit")
	}
	defer secretmem.Wipe(output)
	storeValid := func() bool {
		current, err := os.Lstat(parent)
		return err == nil && os.SameFile(parentInfo, current) && checkOAuthStoreDirectory(parent, current) == nil && valid() && lease.valid()
	}
	if err := writeEditedConfigWithStage(absolute, parent, parentInfo, before, output, storeValid, func(file *os.File, info os.FileInfo, prepare bool) error {
		if prepare {
			return prepareOAuthStoreStage(file)
		}
		return verifyOAuthStoreStage(file, info)
	}, os.Rename); err != nil {
		return nil, err
	}
	return &grant, nil
}

const (
	LogoutRevocationNotNeeded     = "not-needed"
	LogoutRevocationUnavailable   = "unavailable"
	LogoutRevocationAccepted      = "accepted"
	LogoutRevocationFailed        = "failed"
	LogoutRevocationNoCredentials = "credentials-unavailable"
)

func revokeOAuthGrant(ctx context.Context, grant oauthGrant, server Server, opts Options) string {
	if grant.RevocationURL == "" {
		return LogoutRevocationUnavailable
	}
	token := grant.Token.RefreshToken
	hint := "refresh_token"
	if token == "" {
		token = grant.Token.AccessToken
		hint = "access_token"
	}
	form := url.Values{"token": {token}, "token_type_hint": {hint}}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, grant.RevocationURL, nil)
	if err != nil {
		return LogoutRevocationFailed
	}
	client := oauthBackendClient(oauthPolicyForResource(server.URL), opts)
	defer client.CloseIdleConnections()
	if transport, ok := client.Transport.(*oauthBackendTransport); ok {
		transport.allowPost(grant.RevocationURL)
	}
	secret := grant.ClientSecret
	if grant.Preregistered && grant.ConfiguredSecretHash != "" {
		resolved, err := resolveValue(ctx, server.OAuth.ClientSecret, false, false)
		if err != nil || configuredSecretHash(resolved) != grant.ConfiguredSecretHash {
			return LogoutRevocationNoCredentials
		}
		secret = resolved
	}
	if secret != "" {
		methods := grant.RevocationAuthMethods
		useParams := containsString(methods, "client_secret_post") || len(methods) == 0 && grant.AuthStyle == oauth2.AuthStyleInParams
		useBasic := containsString(methods, "client_secret_basic") || len(methods) == 0 && grant.AuthStyle == oauth2.AuthStyleInHeader
		switch {
		case useParams && !useBasic:
			form.Set("client_id", grant.ClientID)
			form.Set("client_secret", secret)
		case useBasic && !useParams:
			request.SetBasicAuth(url.QueryEscape(grant.ClientID), url.QueryEscape(secret))
		default:
			return LogoutRevocationFailed
		}
	} else {
		form.Set("client_id", grant.ClientID)
	}
	encoded := form.Encode()
	request.Body = io.NopCloser(strings.NewReader(encoded))
	request.ContentLength = int64(len(encoded))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := client.Do(request)
	if err != nil {
		return LogoutRevocationFailed
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	if response.StatusCode == http.StatusOK {
		return LogoutRevocationAccepted
	}
	return LogoutRevocationFailed
}

func decodeOAuthStore(data []byte, store *oauthStore) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(store); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("trailing MCP OAuth store data")
	}
	return nil
}

type storedOAuthHandler struct {
	source oauth2.TokenSource
	conn   *connection
}

func (h *storedOAuthHandler) TokenSource(context.Context) (oauth2.TokenSource, error) {
	return h.source, nil
}
func (h *storedOAuthHandler) Authorize(_ context.Context, _ *http.Request, response *http.Response) error {
	if response != nil && response.Body != nil {
		_ = response.Body.Close()
	}
	h.conn.latchClass("login-required")
	return configErr("login-required", "MCP server requires an explicit OAuth login")
}

// storedOAuthTokenSource reads the saved grant for each request. A valid
// bearer token is returned without network I/O. An expired token is refreshed
// once under the per-server grant lease, then saved before the token is used.
type storedOAuthTokenSource struct {
	server   Server
	conn     *connection
	authPath string
}

func (s *storedOAuthTokenSource) Token() (*oauth2.Token, error) {
	grant, err := readOAuthGrant(s.authPath, s.server.Name, s.server.URL)
	if err != nil {
		return nil, err
	}
	if grant == nil || !oauthGrantMatchesPolicy(*grant, s.server) {
		return nil, s.loginRequired("MCP OAuth grant is missing for this server")
	}
	token := grant.token()
	if token.Valid() {
		return token, nil
	}
	if token.RefreshToken == "" {
		return nil, s.loginRequired("MCP OAuth grant expired and cannot be refreshed")
	}
	return s.refresh()
}

// Another process may have rotated or removed the grant after the first
// read. Only the record read under the lease may authorize a refresh.
func (s *storedOAuthTokenSource) refresh() (*oauth2.Token, error) {
	if s.conn == nil || s.conn.ctx.Err() != nil {
		return nil, context.Canceled
	}
	ctx, cancel := context.WithTimeout(s.conn.ctx, 20*time.Second)
	defer cancel()
	lease, err := acquireOAuthGrant(ctx, s.authPath, s.server.Name)
	if err != nil {
		return nil, err
	}
	defer lease.unlock()
	if !lease.valid() {
		return nil, configErr("lock", "MCP OAuth grant lock changed")
	}
	grant, err := readOAuthGrant(s.authPath, s.server.Name, s.server.URL)
	if err != nil {
		return nil, err
	}
	if grant == nil || !oauthGrantMatchesPolicy(*grant, s.server) {
		return nil, s.loginRequired("MCP OAuth grant is missing for this server")
	}
	token := grant.token()
	if token.Valid() {
		return token, nil
	}
	if token.RefreshToken == "" {
		return nil, s.loginRequired("MCP OAuth grant expired and cannot be refreshed")
	}
	refreshed, err := refreshOAuthGrant(ctx, *grant, s.server, s.conn.manager.opts)
	if err != nil {
		if ErrorClass(err) == "login-required" {
			return nil, s.loginRequired("MCP OAuth refresh was rejected; sign in again")
		}
		return nil, err
	}
	if err := saveOAuthGrantLocked(ctx, lease, s.server.Name, refreshed, nil); err != nil {
		return nil, configErr("store", "MCP OAuth refresh could not be saved; a new login may be required")
	}
	return refreshed.token(), nil
}

func (s *storedOAuthTokenSource) loginRequired(message string) error {
	if s.conn != nil {
		s.conn.latchClass("login-required")
		s.conn.manager.markLoginRequired(s.conn)
	}
	return configErr("login-required", "%s", message)
}

func refreshOAuthGrant(ctx context.Context, grant oauthGrant, server Server, opts Options) (oauthGrant, error) {
	policy := oauthPolicyForResource(server.URL)
	client := oauthBackendClient(policy, opts)
	defer client.CloseIdleConnections()
	if transport, ok := client.Transport.(*oauthBackendTransport); ok {
		transport.allowPost(grant.TokenURL)
	}
	ctx = context.WithValue(ctx, oauth2.HTTPClient, client)
	secret := grant.ClientSecret
	if grant.Preregistered {
		secret = server.OAuth.ClientSecret
	}
	config := &oauth2.Config{
		ClientID: grant.ClientID, ClientSecret: secret,
		Endpoint:    oauth2.Endpoint{AuthURL: grant.AuthorizationURL, TokenURL: grant.TokenURL, AuthStyle: grant.AuthStyle},
		RedirectURL: grant.RedirectURL, Scopes: grant.RequestedScopes,
	}
	token, err := config.TokenSource(ctx, grant.token()).Token()
	if err != nil {
		return oauthGrant{}, classifyOAuthRefreshError(ctx, err)
	}
	if !token.Valid() {
		return oauthGrant{}, configErr("oauth", "MCP OAuth refresh returned no usable bearer token")
	}
	updated := grant
	updated.Token.AccessToken = token.AccessToken
	if token.RefreshToken != "" {
		updated.Token.RefreshToken = token.RefreshToken
	}
	if token.TokenType != "" {
		updated.Token.TokenType = token.TokenType
	}
	updated.Token.Expiry = token.Expiry
	if value, ok := token.Extra("scope").(string); ok && value != "" {
		updated.Token.Scope = value
	}
	updated.GrantedScopes = strings.Fields(updated.Token.Scope)
	if !strings.EqualFold(updated.Token.TokenType, "Bearer") {
		return oauthGrant{}, configErr("oauth", "MCP OAuth refresh returned an unsupported token type")
	}
	return updated, nil
}

func classifyOAuthRefreshError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return configErr("timeout", "MCP OAuth refresh timed out")
		}
		return ctx.Err()
	}
	var retrieveErr *oauth2.RetrieveError
	if errors.As(err, &retrieveErr) {
		if retrieveErr.ErrorCode == "invalid_grant" {
			return configErr("login-required", "MCP OAuth refresh was rejected; sign in again")
		}
		if retrieveErr.Response != nil {
			switch {
			case retrieveErr.Response.StatusCode == http.StatusTooManyRequests:
				return configErr("rate-limit", "MCP OAuth refresh was rate limited")
			case retrieveErr.Response.StatusCode >= 500:
				return configErr("server", "MCP OAuth refresh failed at the authorization server")
			}
		}
		return configErr("oauth", "MCP OAuth refresh was rejected")
	}
	return configErr("oauth", "MCP OAuth refresh failed")
}

type explicitOAuthHandler struct {
	delegate *sdkauth.AuthorizationCodeHandler
	attempt  *oauthLoginAttempt
	server   Server
	conn     *connection
}

func (h *explicitOAuthHandler) TokenSource(ctx context.Context) (oauth2.TokenSource, error) {
	return h.delegate.TokenSource(ctx)
}
func (h *explicitOAuthHandler) Authorize(ctx context.Context, request *http.Request, response *http.Response) error {
	deny := func(class string) error {
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
		h.conn.latchClass(class)
		return configErr(class, "MCP OAuth authorization was refused")
	}
	if ctx.Err() != nil {
		return deny("cancelled")
	}
	if !h.attempt.current() || request == nil || response == nil || request.URL == nil || request.URL.String() != h.server.URL || oauthSetupRequest(ctx) != h.attempt || !h.attempt.permit.CompareAndSwap(true, false) {
		return deny("login-required")
	}
	if !validOAuthChallenge(response) {
		return deny("login-required")
	}
	discovery, err := validateOAuthDiscovery(ctx, h.server, response.Header.Values("WWW-Authenticate"), h.attempt.backend)
	if err != nil {
		return deny("oauth")
	}
	h.attempt.mu.Lock()
	h.attempt.discovery = *discovery
	h.attempt.selectedIssuer, h.attempt.selectedResource = discovery.issuer, discovery.resource
	h.attempt.mu.Unlock()
	if err := h.delegate.Authorize(ctx, request, response); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// SDK errors can contain token endpoint bodies or callback parameters.
		return deny("oauth")
	}
	return nil
}

func sameOAuthAuthorizationEndpoint(raw, expected string) bool {
	request, requestErr := url.Parse(raw)
	endpoint, endpointErr := url.Parse(expected)
	if requestErr != nil || endpointErr != nil || request.Scheme != endpoint.Scheme || request.Host != endpoint.Host || request.EscapedPath() != endpoint.EscapedPath() {
		return false
	}
	requestQuery, endpointQuery := request.Query(), endpoint.Query()
	for name, values := range endpointQuery {
		if !slices.Equal(requestQuery[name], values) {
			return false
		}
		requestQuery.Del(name)
	}
	for name := range requestQuery {
		switch name {
		case "response_type", "client_id", "redirect_uri", "state", "code_challenge", "code_challenge_method", "resource", "scope":
		default:
			return false
		}
	}
	return true
}

func validOAuthChallenge(response *http.Response) bool {
	if response.StatusCode != http.StatusUnauthorized && response.StatusCode != http.StatusForbidden {
		return false
	}
	challenges, err := oauthex.ParseWWWAuthenticate(response.Header.Values("WWW-Authenticate"))
	if err != nil {
		return false
	}
	for _, challenge := range challenges {
		if !strings.EqualFold(challenge.Scheme, "bearer") {
			continue
		}
		if response.StatusCode == http.StatusUnauthorized {
			return true
		}

		if response.StatusCode == http.StatusForbidden && challenge.Params["error"] == "insufficient_scope" {
			return true
		}
	}
	return false
}

func newOAuthHandler(server Server, conn *connection, attempt *oauthLoginAttempt, authPath string) (sdkauth.OAuthHandler, error) {
	policy := oauthPolicyForResource(server.URL)
	if attempt == nil {
		grant, err := readOAuthGrant(authPath, server.Name, server.URL)
		if err != nil {
			conn.latchClass(ErrorClass(err))
			return nil, err
		}
		if grant == nil || !oauthGrantMatchesPolicy(*grant, server) {
			conn.latchClass("login-required")
			return nil, configErr("login-required", "MCP OAuth grant is missing for this server")
		}
		return &storedOAuthHandler{source: &storedOAuthTokenSource{server: server, conn: conn, authPath: authPath}, conn: conn}, nil
	}
	client := oauthBackendClient(policy, conn.manager.opts)
	attempt.backend = client
	config := &sdkauth.AuthorizationCodeHandlerConfig{
		RedirectURL:         attempt.callbackURL,
		RequestRefreshToken: server.OAuth == nil || server.OAuth.Scopes == nil,
		Client:              client,
		AuthorizationCodeFetcher: func(ctx context.Context, args *sdkauth.AuthorizationArgs) (*sdkauth.AuthorizationResult, error) {
			parsed, err := url.Parse(args.URL)
			if err != nil || !validOAuthEndpoint(args.URL, policy) || !sameOAuthAuthorizationEndpoint(args.URL, attempt.discovery.authorizationEndpoint) || len(args.URL) > 16<<10 {
				return nil, configErr("oauth", "authorization endpoint is not permitted")
			}
			if _, err := checkedOAuthAddresses(ctx, parsed.Hostname(), policy, conn.manager.opts); err != nil {
				return nil, configErr("oauth", "authorization endpoint address is not permitted")
			}
			redirect := parsed.Query().Get("redirect_uri")
			state := parsed.Query().Get("state")
			if redirect != attempt.callbackURL || state == "" {
				return nil, configErr("oauth", "authorization request is invalid")
			}
			attempt.mu.Lock()
			attempt.expectedState = state
			attempt.mu.Unlock()
			if attempt.interaction == nil {
				return nil, configErr("login-required", "OAuth login interaction is unavailable")
			}
			result, err := attempt.interaction(ctx, args.URL, attempt.callback, attempt.parseManualRedirect)
			if err != nil {
				return nil, err
			}
			if result == nil {
				return nil, configErr("login-required", "OAuth login returned no callback")
			}
			return &sdkauth.AuthorizationResult{Code: result.Code, State: result.State, Iss: result.Issuer}, nil
		},
		NewTokenSource: func(_ context.Context, oauthConfig *oauth2.Config, token *oauth2.Token) (oauth2.TokenSource, error) {
			attempt.mu.Lock()
			defer attempt.mu.Unlock()
			if !attempt.current() {
				return nil, configErr("cancelled", "MCP OAuth login is no longer current")
			}
			if !token.Valid() || !strings.EqualFold(token.TokenType, "Bearer") || attempt.selectedIssuer == "" || attempt.selectedResource == "" ||
				oauthConfig.Endpoint.AuthURL != attempt.discovery.authorizationEndpoint || oauthConfig.Endpoint.TokenURL != attempt.discovery.tokenEndpoint {
				return nil, configErr("oauth", "OAuth server returned no usable bearer grant")
			}
			scope, _ := token.Extra("scope").(string)
			requested := append([]string(nil), oauthConfig.Scopes...)
			if server.OAuth.Scopes != nil {
				// The SDK builds a set; its iteration order is not user policy.
				requested = slices.Clone(server.OAuth.Scopes)
			}
			secret := oauthConfig.ClientSecret
			if server.OAuth.ClientID != "" {
				secret = ""
			}
			attempt.pending = &oauthGrant{
				ServerURL: server.URL, Issuer: attempt.selectedIssuer, Resource: attempt.selectedResource,
				ClientID: oauthConfig.ClientID, ClientSecret: secret,
				Preregistered: server.OAuth.ClientID != "", ConfiguredPort: server.OAuth.RedirectPort,
				ConfiguredIssuer: server.OAuth.Issuer, ConfiguredSecretHash: configuredSecretHash(server.OAuth.ClientSecret),
				TokenURL: oauthConfig.Endpoint.TokenURL, AuthorizationURL: attempt.discovery.authorizationEndpoint,
				RegistrationURL: attempt.discovery.registrationEndpoint, RevocationURL: attempt.discovery.revocationEndpoint,
				TokenAuthMethods:      append([]string(nil), attempt.discovery.tokenAuthMethods...),
				RevocationAuthMethods: append([]string(nil), attempt.discovery.revocationAuthMethods...),
				AuthStyle:             oauthConfig.Endpoint.AuthStyle,
				RedirectURL:           oauthConfig.RedirectURL, RequestedScopes: requested,
				ScopesConfigured: server.OAuth != nil && server.OAuth.Scopes != nil,
				GrantedScopes:    strings.Fields(scope),
				Token:            oauthTokenRecord{AccessToken: token.AccessToken, RefreshToken: token.RefreshToken, TokenType: token.TokenType, Expiry: token.Expiry, Scope: scope},
			}
			return &loginTokenSource{pending: token, stored: storedOAuthTokenSource{server: server, conn: conn, authPath: authPath}}, nil
		},
	}
	if server.OAuth != nil && server.OAuth.ClientID != "" {
		preregistered := &oauthex.ClientCredentials{ClientID: server.OAuth.ClientID, Issuer: oauthIssuerPin(server)}
		if server.OAuth.ClientSecret != "" {
			preregistered.ClientSecretAuth = &oauthex.ClientSecretAuth{ClientSecret: server.OAuth.ClientSecret}
		}
		config.PreregisteredClient = preregistered
	} else {
		config.DynamicClientRegistrationConfig = &sdkauth.DynamicClientRegistrationConfig{Metadata: &oauthex.ClientRegistrationMetadata{
			RedirectURIs: []string{attempt.callbackURL}, TokenEndpointAuthMethod: "none",
			GrantTypes: []string{"authorization_code", "refresh_token"}, ResponseTypes: []string{"code"}, ClientName: "psi",
		}}
	}
	if server.OAuth != nil && server.OAuth.Scopes != nil {
		scopes := append([]string{}, server.OAuth.Scopes...)
		config.ScopeFilter = func([]string) []string { return scopes }
	}
	handler, err := sdkauth.NewAuthorizationCodeHandler(config)
	if err != nil {
		return nil, configErr("oauth", "cannot initialize OAuth authorization")
	}
	return &explicitOAuthHandler{delegate: handler, attempt: attempt, server: server, conn: conn}, nil
}

// During the handshake the grant is not on disk. After the commit, every
// request must observe logout and refresh just like a restarted connection.
type loginTokenSource struct {
	pending *oauth2.Token
	stored  storedOAuthTokenSource
}

func (s *loginTokenSource) Token() (*oauth2.Token, error) {
	if s.stored.conn.setupOAuthAttempt() != nil {
		return s.pending, nil
	}
	return s.stored.Token()
}

func configuredSecretHash(secret string) string {
	if secret == "" {
		return ""
	}
	// Bind reuse to the configured credential without storing a reusable copy.
	return fmt.Sprintf("%x", sha256.Sum256([]byte(secret)))
}

func oauthGrantMatchesPolicy(grant oauthGrant, server Server) bool {
	return oauthGrantMatchesPolicyMode(grant, server, true)
}

func oauthGrantMatchesIdentity(grant oauthGrant, server Server) bool {
	return oauthGrantMatchesPolicyMode(grant, server, false)
}

func oauthGrantMatchesPolicyMode(grant oauthGrant, server Server, compareSecret bool) bool {
	if grant.ServerURL != server.URL || server.OAuth == nil || grant.Preregistered != (server.OAuth.ClientID != "") || grant.ConfiguredPort != server.OAuth.RedirectPort || grant.ConfiguredIssuer != server.OAuth.Issuer {
		return false
	}
	if pin := oauthIssuerPin(server); pin != "" && grant.Issuer != pin {
		return false
	}
	if server.OAuth.ClientID != "" {
		if grant.ClientID != server.OAuth.ClientID {
			return false
		}
		if compareSecret && grant.ConfiguredSecretHash != configuredSecretHash(server.OAuth.ClientSecret) {
			return false
		}
	} else if server.OAuth.ClientSecret != "" {
		return false
	}
	if (server.OAuth.Scopes == nil) == grant.ScopesConfigured {
		return false
	}
	if server.OAuth.Scopes != nil && !slices.Equal(grant.RequestedScopes, server.OAuth.Scopes) {
		return false
	}
	redirect, err := url.Parse(grant.RedirectURL)
	redirectHost := server.OAuth.RedirectHost
	if redirectHost == "" {
		redirectHost = "127.0.0.1"
	}
	if err != nil || redirect.Hostname() != redirectHost {
		return false
	}
	if server.OAuth.RedirectPort != 0 && redirect.Port() != fmt.Sprintf("%d", server.OAuth.RedirectPort) {
		return false
	}
	return true
}

func oauthIssuerPin(server Server) string {
	if server.OAuth == nil {
		return ""
	}
	if server.OAuth.Issuer != "" {
		return server.OAuth.Issuer
	}
	if server.OAuth.ClientID != "" {
		return resourceOrigin(server.URL)
	}
	return ""
}

func validateOAuthDiscovery(ctx context.Context, server Server, challenges []string, client *http.Client) (*oauthDiscovery, error) {
	parsedChallenges, err := oauthex.ParseWWWAuthenticate(challenges)
	if err != nil || client == nil {
		return nil, errors.New("invalid OAuth challenge")
	}
	policy := oauthPolicyForResource(server.URL)
	metadataURL := ""
	for _, challenge := range parsedChallenges {
		if strings.EqualFold(challenge.Scheme, "bearer") && challenge.Params["resource_metadata"] != "" {
			metadataURL = challenge.Params["resource_metadata"]
			break
		}
	}
	candidates, err := protectedResourceCandidates(server.URL, metadataURL)
	if err != nil {
		return nil, errors.New("invalid protected-resource metadata URL")
	}
	cache, _ := client.Transport.(*oauthBackendTransport)
	var selected *oauthex.ProtectedResourceMetadata
	for _, candidate := range candidates {
		if !validOAuthEndpoint(candidate.url, policy) || !validOAuthEndpoint(candidate.resource, policy) {
			return nil, errors.New("protected-resource metadata destination is not permitted")
		}
		prm, fetchErr := oauthex.GetProtectedResourceMetadata(ctx, candidate.url, candidate.resource, client)
		if fetchErr != nil {
			if cache != nil && cache.status(candidate.url) == http.StatusNotFound {
				continue
			}
			return nil, errors.New("protected-resource metadata was rejected")
		}
		if prm == nil || len(prm.AuthorizationServers) != 1 || !validOAuthEndpoint(prm.AuthorizationServers[0], policy) {
			return nil, errors.New("protected-resource metadata was rejected")
		}
		selected = prm
		break
	}
	if selected == nil {
		return nil, errors.New("protected-resource metadata was not found")
	}
	issuer := selected.AuthorizationServers[0]
	metadata, err := sdkauth.GetAuthServerMetadata(ctx, issuer, client)
	if err != nil || metadata == nil || metadata.Issuer != issuer || !containsString(metadata.CodeChallengeMethodsSupported, "S256") ||
		metadata.AuthorizationEndpoint == "" || metadata.TokenEndpoint == "" {
		return nil, errors.New("authorization-server metadata was rejected")
	}
	if pin := oauthIssuerPin(server); pin != "" && metadata.Issuer != pin {
		return nil, errors.New("authorization-server issuer does not match the configured pin")
	}
	if server.OAuth != nil && server.OAuth.ClientID != "" && !preregisteredAuthMethodsAllowed(server.OAuth.ClientSecret != "", metadata.TokenEndpointAuthMethodsSupported) {
		return nil, errors.New("preregistered client authentication method is not supported")
	}
	requiresRegistration := server.OAuth == nil || server.OAuth.ClientID == ""
	if requiresRegistration && metadata.RegistrationEndpoint == "" {
		return nil, errors.New("authorization server has no registration endpoint")
	}
	for _, endpoint := range []string{metadata.AuthorizationEndpoint, metadata.TokenEndpoint} {
		if !validOAuthEndpoint(endpoint, policy) {
			return nil, errors.New("authorization endpoint is not permitted")
		}
	}
	if metadata.RegistrationEndpoint != "" && !validOAuthEndpoint(metadata.RegistrationEndpoint, policy) {
		return nil, errors.New("registration endpoint is not permitted")
	}
	if metadata.RevocationEndpoint != "" && !validOAuthEndpoint(metadata.RevocationEndpoint, policy) {
		return nil, errors.New("revocation endpoint is not permitted")
	}
	if cache != nil {
		cache.allowPost(metadata.TokenEndpoint)
		if requiresRegistration {
			cache.allowPost(metadata.RegistrationEndpoint)
		}
		cache.discoveryComplete()
	}
	return &oauthDiscovery{
		issuer: issuer, resource: selected.Resource, authorizationEndpoint: metadata.AuthorizationEndpoint,
		tokenEndpoint: metadata.TokenEndpoint, registrationEndpoint: metadata.RegistrationEndpoint,
		revocationEndpoint:    metadata.RevocationEndpoint,
		tokenAuthMethods:      append([]string(nil), metadata.TokenEndpointAuthMethodsSupported...),
		revocationAuthMethods: append([]string(nil), metadata.RevocationEndpointAuthMethodsSupported...),
	}, nil
}

func preregisteredAuthMethodsAllowed(hasSecret bool, methods []string) bool {
	if hasSecret {
		return containsString(methods, "client_secret_post") || containsString(methods, "client_secret_basic")
	}
	return containsString(methods, "none") || containsString(methods, "client_secret_post")
}

func resourceOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.Path, u.RawPath, u.RawQuery, u.Fragment, u.User = "", "", "", "", nil
	return u.String()
}

type oauthPRMCandidate struct {
	url      string
	resource string
}

func protectedResourceCandidates(resourceURL, challengeURL string) ([]oauthPRMCandidate, error) {
	resource, err := url.Parse(resourceURL)
	if err != nil {
		return nil, err
	}
	candidates := make([]oauthPRMCandidate, 0, 3)
	add := func(metadataURL, resourceID string) {
		for _, candidate := range candidates {
			if candidate.url == metadataURL && candidate.resource == resourceID {
				return
			}
		}
		candidates = append(candidates, oauthPRMCandidate{url: metadataURL, resource: resourceID})
	}
	if challengeURL != "" {
		add(challengeURL, resourceURL)
	}
	pathMetadata := *resource
	pathMetadata.Path = "/.well-known/oauth-protected-resource/" + strings.TrimLeft(resource.Path, "/")
	pathMetadata.RawPath = ""
	add(pathMetadata.String(), resourceURL)
	rootMetadata := *resource
	rootMetadata.Path, rootMetadata.RawPath = "/.well-known/oauth-protected-resource", ""
	rootResource := *resource
	rootResource.Path, rootResource.RawPath = "", ""
	add(rootMetadata.String(), rootResource.String())
	return candidates, nil
}

type oauthMetadataResponse struct {
	status int
	header http.Header
	body   []byte
}

type oauthBackendTransport struct {
	base           http.RoundTripper
	mu             sync.Mutex
	cache          map[string]oauthMetadataResponse
	posts          map[string]int
	metadataFrozen bool
	policy         oauthNetworkPolicy
}

func (t *oauthBackendTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if !validOAuthEndpoint(request.URL.String(), t.policy) {
		return nil, errors.New("OAuth request destination is not permitted")
	}
	if request.Method == http.MethodGet {
		t.mu.Lock()
		cached, ok := t.cache[request.URL.String()]
		frozen := t.metadataFrozen
		t.mu.Unlock()
		if ok {
			return &http.Response{StatusCode: cached.status, Status: http.StatusText(cached.status), Header: cached.header.Clone(), Body: io.NopCloser(bytes.NewReader(cached.body)), ContentLength: int64(len(cached.body)), Request: request}, nil
		}
		if frozen {
			return nil, errors.New("OAuth discovery was not validated")
		}
	} else {
		t.mu.Lock()
		key := request.URL.String()
		allowed := request.Method == http.MethodPost && t.posts[key] > 0
		if allowed {
			t.posts[key]-- // do not retry an ambiguous exchange or registration
		}
		t.mu.Unlock()
		if !allowed {
			return nil, errors.New("OAuth request destination was not validated")
		}
	}
	response, err := t.base.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	if response.Body == nil {
		return response, nil
	}
	if request.Method != http.MethodGet {
		response.Body = &boundedReadCloser{body: response.Body, remaining: maxOAuthStoreSize}
		return response, nil
	}
	body, err := readBounded(response.Body, maxOAuthStoreSize)
	_ = response.Body.Close()
	if err != nil {
		secretmem.Wipe(body)
		return nil, err
	}
	entry := oauthMetadataResponse{status: response.StatusCode, header: response.Header.Clone(), body: body}
	t.mu.Lock()
	if t.cache == nil {
		t.cache = make(map[string]oauthMetadataResponse)
	}
	if previous, exists := t.cache[request.URL.String()]; exists {
		secretmem.Wipe(previous.body)
	}
	t.cache[request.URL.String()] = entry
	t.mu.Unlock()
	response.Body = io.NopCloser(bytes.NewReader(body))
	response.ContentLength = int64(len(body))
	return response, nil
}

func (t *oauthBackendTransport) status(rawURL string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cache[rawURL].status
}

func (t *oauthBackendTransport) allowPost(rawURL string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.posts == nil {
		t.posts = make(map[string]int)
	}
	t.posts[rawURL]++
}

func (t *oauthBackendTransport) discoveryComplete() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.metadataFrozen = true
}

func (t *oauthBackendTransport) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

func (t *oauthBackendTransport) clear() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for key, response := range t.cache {
		secretmem.Wipe(response.body)
		delete(t.cache, key)
	}
}

type oauthNetworkPolicy int

const (
	oauthLoopback oauthNetworkPolicy = iota
	oauthPublic
)

func oauthPolicyForResource(raw string) oauthNetworkPolicy {
	if isLoopbackURL(raw) {
		return oauthLoopback
	}
	return oauthPublic
}

func validOAuthEndpoint(raw string, policy oauthNetworkPolicy) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	if policy == oauthLoopback {
		return isLoopbackURL(raw)
	}
	return u.Scheme == "https" && !isLoopbackHost(u.Hostname())
}

func oauthGuardedTransport(policy oauthNetworkPolicy, opts Options) *http.Transport {
	return &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			ips, err := checkedOAuthAddresses(ctx, host, policy, opts)
			if err != nil {
				return nil, err
			}
			dial := opts.dial
			if dial == nil {
				dial = (&net.Dialer{Timeout: 5 * time.Second}).DialContext
			}
			// Reserve part of the shared deadline for the remaining checked
			// addresses. A silent first address must not starve the next one.
			deadline, _ := ctx.Deadline()
			for i, ip := range ips {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				budget := time.Until(deadline) / time.Duration(len(ips)-i)
				attempt, stop := context.WithTimeout(ctx, budget)
				var conn net.Conn
				conn, err = dial(attempt, network, net.JoinHostPort(ip.IP.String(), port))
				stop()
				if err == nil {
					return conn, nil
				}
			}
			return nil, err
		},
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: opts.roots},
		TLSHandshakeTimeout:    5 * time.Second,
		ResponseHeaderTimeout:  10 * time.Second,
		MaxResponseHeaderBytes: 1 << 20,
		IdleConnTimeout:        90 * time.Second,
		ForceAttemptHTTP2:      true,
	}
}

func oauthBackendClient(policy oauthNetworkPolicy, opts Options) *http.Client {
	transport := &oauthBackendTransport{base: oauthGuardedTransport(policy, opts), policy: policy}
	return &http.Client{Transport: transport, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("OAuth redirects are not supported") }}
}

func resolveOAuthHost(ctx context.Context, host string, opts Options) ([]net.IPAddr, error) {
	if opts.resolve != nil {
		return opts.resolve(ctx, host)
	}
	return net.DefaultResolver.LookupIPAddr(ctx, host)
}

func oauthIPAllowed(ip net.IP, policy oauthNetworkPolicy) bool {
	if policy == oauthLoopback {
		return ip.IsLoopback()
	}
	addr, ok := netip.AddrFromSlice(ip)
	return ok && webaccess.IsPublicAddress(addr)
}

func checkedOAuthAddresses(ctx context.Context, host string, policy oauthNetworkPolicy, opts Options) ([]net.IPAddr, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ips, err := resolveOAuthHost(ctx, host, opts)
	if err != nil || len(ips) == 0 {
		return nil, errors.New("OAuth endpoint did not resolve")
	}
	for _, ip := range ips {
		if !oauthIPAllowed(ip.IP, policy) {
			return nil, errors.New("OAuth endpoint address is not permitted")
		}
	}
	return ips, nil
}

func isLoopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	return isLoopbackHost(u.Hostname())
}

func isLoopbackHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return host == "localhost"
}

func savePendingOAuthGrant(ctx context.Context, attempt *oauthLoginAttempt, lease *oauthGrantLease) error {
	if !attempt.current() {
		return context.Canceled
	}
	attempt.mu.Lock()
	grant := attempt.pending
	attempt.mu.Unlock()
	if grant == nil {
		return configErr("oauth", "OAuth login did not produce a grant")
	}
	return saveOAuthGrantLocked(ctx, lease, attempt.server.Name, *grant, attempt)
}
