package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"time"

	"github.com/hypernewbie/psi/internal/lockfile"
	"github.com/hypernewbie/psi/internal/secretmem"
	"github.com/hypernewbie/psi/internal/webaccess"
	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
)

const (
	oauthStoreVersion     = 1
	maxOAuthStoreSize     = 1 << 20
	oauthRequestTimeout   = 15 * time.Second
	oauthDialTimeout      = 5 * time.Second
	oauthStoreLockTimeout = 5 * time.Second
	oauthCleanupTimeout   = 5 * time.Second
	oauthCallbackShutdown = time.Second
)

// OAuthResult is the neutral callback result exposed to the app. It keeps the
// MCP SDK out of non-MCP packages.
type OAuthResult struct {
	Code   string
	State  string
	Issuer string
	denied bool
}

var errOAuthAuthorizationDenied = errors.New("MCP OAuth authorization did not succeed")

// OAuthInteraction is called only by Manager.Login after the user starts a
// login. It receives the authorization URL and the loopback callback events.
type OAuthInteraction func(context.Context, string, <-chan OAuthResult) (*OAuthResult, error)

type oauthLoginAttempt struct {
	manager     *Manager
	server      Server
	epoch       uint64
	authPath    string
	interaction OAuthInteraction
	listener    net.Listener
	httpServer  *http.Server
	callbackURL string
	callback    chan OAuthResult
	backend     *http.Client
	delegate    *sdkauth.AuthorizationCodeHandler // Set before the transport starts using the attempt.

	mu               sync.Mutex
	expectedState    string
	callbackReceived bool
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
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, configErr("oauth", "cannot start the OAuth callback listener")
	}

	attempt := &oauthLoginAttempt{
		manager: manager, server: server, epoch: epoch, authPath: authPath, interaction: interaction,
		listener: listener, callback: make(chan OAuthResult, 1),
		callbackURL: "http://" + listener.Addr().String() + "/callback",
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", attempt.handleCallback)
	attempt.httpServer = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 16 << 10}
	go func() { _ = attempt.httpServer.Serve(listener) }()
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

func (a *oauthLoginAttempt) replace(ctx context.Context, temporary, target string, replace func(string, string) error) error {
	m := a.manager
	m.mu.Lock()
	commit := ctx.Err() == nil && m.currentOAuthLoginLocked(a)
	m.mu.Unlock()
	if !commit {
		return configErr("cancelled", "MCP OAuth login is no longer current")
	}
	// Once authorized, finish the replacement under the store leases. Do
	// not hold the manager mutex: logout must be able to cancel and wait
	// for this login even if the filesystem stalls. Cancellation cannot
	// roll back a committed write, but a stale epoch cannot publish tools.
	return replace(temporary, target)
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
		ctx, cancel := context.WithTimeout(context.Background(), oauthCallbackShutdown)
		err := a.httpServer.Shutdown(ctx)
		cancel()
		if err != nil {
			_ = a.httpServer.Close()
		}
	}
	if a.listener != nil {
		_ = a.listener.Close()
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
		if ErrorClass(err) == "busy" {
			http.Error(w, "OAuth callback already received.", http.StatusConflict)
		} else {
			http.Error(w, "Invalid OAuth callback.", http.StatusBadRequest)
		}
		return
	}
	// Only one terminal result can claim the attempt. The channel has room
	// for that result even if the interaction has already stopped waiting.
	a.callback <- *result
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if result.denied {
		_, _ = io.WriteString(w, "Authorization did not succeed. You can close this window.")
	} else {
		_, _ = io.WriteString(w, "Authorization received. You can close this window.")
	}
}

func (a *oauthLoginAttempt) authorizationResult(query url.Values) (*OAuthResult, error) {
	for _, key := range []string{"code", "state", "iss", "error"} {
		if len(query[key]) > 1 {
			return nil, configErr("oauth", "OAuth callback has duplicate parameters")
		}
	}
	code, state, issuer := query.Get("code"), query.Get("state"), query.Get("iss")
	denied := query.Has("error")
	if denied == query.Has("code") || (denied && query.Get("error") == "") || (!denied && code == "") {
		return nil, configErr("oauth", "OAuth callback must contain one code or error")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if state == "" || state != a.expectedState {
		return nil, configErr("oauth", "OAuth callback state is invalid")
	}
	// Match the SDK's issuer policy for both success and error responses.
	if a.discovery.issuerRequired != query.Has("iss") || (query.Has("iss") && (issuer == "" || issuer != a.discovery.issuer)) {
		return nil, configErr("oauth", "OAuth callback issuer is invalid")
	}
	if a.callbackReceived {
		return nil, configErr("busy", "OAuth callback already received")
	}
	a.callbackReceived = true
	return &OAuthResult{Code: code, State: state, Issuer: issuer, denied: denied}, nil
}

func (a *oauthLoginAttempt) callbackHost() string {
	parsed, err := url.Parse(a.callbackURL)
	if err != nil {
		return ""
	}
	return parsed.Host
}

type oauthDiscovery struct {
	issuer, resource, authorizationEndpoint, tokenEndpoint, registrationEndpoint string
	issuerRequired                                                               bool
}

type oauthTokenRecord struct {
	AccessToken string    `json:"access_token"`
	TokenType   string    `json:"token_type,omitempty"`
	Expiry      time.Time `json:"expiry,omitempty"`
	Scope       string    `json:"scope,omitempty"`
}

type oauthGrant struct {
	ServerURL        string `json:"server_url"`
	Issuer           string `json:"issuer"`
	Resource         string `json:"resource"`
	ClientID         string `json:"client_id"`
	TokenURL         string `json:"token_url"`
	AuthorizationURL string `json:"authorization_url,omitempty"`
	RegistrationURL  string `json:"registration_url,omitempty"`
	// Accept these fields from earlier development builds, but do not write them.
	TokenAuthMethods []string         `json:"token_auth_methods,omitempty"`
	GrantedScopes    []string         `json:"granted_scopes,omitempty"`
	RedirectURL      string           `json:"redirect_url"`
	RequestedScopes  []string         `json:"requested_scopes"`
	Token            oauthTokenRecord `json:"token"`
}

type oauthStore struct {
	Version int                   `json:"version"`
	Servers map[string]oauthGrant `json:"servers"`
}

func (g oauthGrant) token() *oauth2.Token {
	return &oauth2.Token{AccessToken: g.Token.AccessToken, TokenType: g.Token.TokenType, Expiry: g.Token.Expiry}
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
	file, info, err := OpenManagementFile(path)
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
	store, target, err := readOAuthStore(absolute)
	if err != nil {
		return nil, err
	}
	defer secretmem.Wipe(target.data)
	grant, ok := store.Servers[name]
	if !ok || !validOAuthGrantRecord(grant, serverURL) {
		return nil, nil
	}
	return &grant, nil
}

// readOAuthStore returns an empty store for a missing file. On success the
// caller owns target.data, including when it only needs the decoded store.
func readOAuthStore(path string) (oauthStore, configEditTarget, error) {
	target, err := readEditTarget(path, true)
	if err != nil {
		return oauthStore{}, configEditTarget{}, configErr("store", "cannot read the MCP OAuth store")
	}
	if target.info == nil {
		return oauthStore{Version: oauthStoreVersion, Servers: make(map[string]oauthGrant)}, target, nil
	}
	if err := checkOAuthStoreTarget(path, target.info); err != nil {
		secretmem.Wipe(target.data)
		return oauthStore{}, configEditTarget{}, err
	}
	store, err := decodeOAuthStore(target.data)
	if err != nil {
		secretmem.Wipe(target.data)
		return oauthStore{}, configEditTarget{}, err
	}
	return store, target, nil
}

func validOAuthGrantRecord(grant oauthGrant, serverURL string) bool {
	policy := oauthPolicyForResource(serverURL)
	if grant.ServerURL != serverURL || !validOAuthResource(serverURL, grant.Resource) || grant.ClientID == "" ||
		!validOAuthEndpoint(grant.Issuer, policy) || !validOAuthEndpoint(grant.AuthorizationURL, policy) ||
		!validOAuthEndpoint(grant.TokenURL, policy) ||
		(grant.RegistrationURL != "" && !validOAuthEndpoint(grant.RegistrationURL, policy)) ||
		!validLoopbackCallback(grant.RedirectURL) || grant.Token.AccessToken == "" || !strings.EqualFold(grant.Token.TokenType, "Bearer") {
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
	u, err := validateEndpoint(raw)
	return err == nil && u.Scheme == "http" && u.Hostname() == "127.0.0.1" && u.Port() != "" &&
		u.EscapedPath() == "/callback" && u.RawQuery == "" && !u.ForceQuery
}

type oauthGrantLease struct {
	path, parent string
	parentInfo   os.FileInfo
	valid        func() bool
	unlock       func()
	lockWait     time.Duration
}

func lockOAuthStore(ctx context.Context, path string, wait time.Duration) (func(), func() bool, error) {
	unlock, valid, err := lockfile.Acquire(ctx, path, lockfile.Options{Wait: wait})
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

func acquireOAuthGrant(ctx context.Context, path, name string, lockWait time.Duration) (*oauthGrantLease, error) {
	if path == "" || !serverNamePattern.MatchString(name) {
		return nil, configErr("store", "MCP OAuth store path is unavailable")
	}
	absolute, parent, info, err := privateOAuthStoreParent(path)
	if err != nil {
		return nil, err
	}
	unlock, valid, err := lockOAuthStore(ctx, absolute+"."+name+".lock", lockWait)
	if err != nil {
		return nil, err
	}
	return &oauthGrantLease{path: absolute, parent: parent, parentInfo: info, valid: valid, unlock: unlock, lockWait: lockWait}, nil
}

// saveOAuthGrantLocked writes the store while the caller holds the per-server
// grant lease. The whole-store lease is held only for the short read/merge/write.
func saveOAuthGrantLocked(ctx context.Context, lease *oauthGrantLease, name string, grant oauthGrant, attempt *oauthLoginAttempt) error {
	if !validOAuthGrantRecord(grant, grant.ServerURL) {
		return configErr("store", "invalid MCP OAuth grant")
	}
	replace := os.Rename
	if attempt != nil {
		replace = func(temporary, target string) error {
			// Discovery and the store lock can outlast a short-lived token.
			// Do not displace the old grant if the new one is already unusable.
			if !grant.token().Valid() {
				return configErr("login-required", "MCP OAuth grant expired; sign in again")
			}
			return attempt.replace(ctx, temporary, target, os.Rename)
		}
	}
	return editOAuthStore(ctx, lease, replace, func(grants map[string]oauthGrant) (bool, error) {
		grants[name] = grant
		return true, nil
	})
}

// editOAuthStore holds the whole-store lease only for the read, edit, and
// write. A false result from edit leaves the existing file untouched.
func editOAuthStore(ctx context.Context, lease *oauthGrantLease, replace func(string, string) error, edit func(map[string]oauthGrant) (bool, error)) error {
	absolute, parent, parentInfo := lease.path, lease.parent, lease.parentInfo
	unlock, valid, err := lockOAuthStore(ctx, absolute+".lock", lease.lockWait)
	if err != nil {
		return err
	}
	defer unlock()
	if !lease.valid() || !valid() {
		return configErr("lock", "MCP OAuth store lock changed")
	}
	store, before, err := readOAuthStore(absolute)
	if err != nil {
		return err
	}
	defer secretmem.Wipe(before.data)
	changed, err := edit(store.Servers)
	if err != nil || !changed {
		return err
	}
	output, err := json.Marshal(store)
	if err != nil || len(output) > maxOAuthStoreSize {
		secretmem.Wipe(output)
		return configErr("store", "MCP OAuth store exceeds its size limit")
	}
	defer secretmem.Wipe(output)
	if err := ctx.Err(); err != nil {
		return err
	}
	storeValid := func() bool {
		current, err := os.Lstat(parent)
		return err == nil && os.SameFile(parentInfo, current) && checkOAuthStoreDirectory(parent, current) == nil && valid() && lease.valid()
	}
	return writeEditedConfigWithStage(absolute, parent, parentInfo, before, output, storeValid, func(file *os.File, info os.FileInfo, prepare bool) error {
		if prepare {
			return prepareOAuthStoreStage(file)
		}
		return verifyOAuthStoreStage(file, info)
	}, replace)
}

func deleteOAuthGrant(ctx context.Context, path, name string, server Server, lockWait time.Duration) (*oauthGrant, error) {
	lease, err := acquireOAuthGrant(ctx, path, name, lockWait)
	if err != nil {
		return nil, err
	}
	defer lease.unlock()
	var removed *oauthGrant
	err = editOAuthStore(ctx, lease, os.Rename, func(grants map[string]oauthGrant) (bool, error) {
		grant, ok := grants[name]
		if !ok {
			return false, nil
		}
		if !validOAuthGrantRecord(grant, server.URL) {
			return false, configErr("changed", "MCP OAuth grant belongs to a different server definition")
		}
		delete(grants, name)
		removed = &grant
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	return removed, nil
}

func decodeOAuthStore(data []byte) (oauthStore, error) {
	invalid := func() (oauthStore, error) {
		return oauthStore{}, configErr("store", "MCP OAuth store is invalid")
	}
	if len(data) > maxOAuthStoreSize {
		return invalid()
	}
	// Check decoded keys before the struct decoder can merge duplicate
	// records. Like the struct decode, this makes temporary string copies.
	root, err := parseJSON(data)
	if err != nil || root.kind != jsonObject || hasDuplicateJSONValue(root) {
		return invalid()
	}
	for _, field := range root.members {
		switch field.key {
		case "version":
		case "servers":
			for _, entry := range field.value.members {
				if !canonicalOAuthRecordFields(entry.value) {
					return invalid()
				}
			}
		default:
			return invalid()
		}
	}
	var store oauthStore
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&store); err != nil || store.Version != oauthStoreVersion || store.Servers == nil {
		return invalid()
	}
	for name, grant := range store.Servers {
		grant.TokenAuthMethods = nil
		grant.GrantedScopes = nil
		store.Servers[name] = grant
	}
	return store, nil
}

// Server names are case-sensitive map keys. Within a record, accept only
// lowercase ASCII field names so encoding/json cannot match a second spelling
// of the same struct field. DisallowUnknownFields checks the schema itself.
func canonicalOAuthRecordFields(record *jsonValue) bool {
	for _, field := range record.members {
		if strings.Trim(field.key, "abcdefghijklmnopqrstuvwxyz_") != "" || !canonicalOAuthRecordFields(field.value) {
			return false
		}
	}
	return true
}

// storedOAuthTokenSource reads the saved grant for each request so that a
// running process notices logout in another process.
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
	if grant == nil {
		return nil, s.loginRequired("MCP OAuth grant is missing for this server")
	}
	token := grant.token()
	if !token.Valid() {
		return nil, s.loginRequired("MCP OAuth grant expired; sign in again")
	}
	return token, nil
}

func (s *storedOAuthTokenSource) loginRequired(message string) error {
	if s.conn != nil {
		s.conn.latchClass("login-required")
		s.conn.manager.markLoginRequired(s.conn)
	}
	return configErr("login-required", "%s", message)
}

// oauthHandler keeps only the stored-grant path after setup. The SDK retains
// this handler for the session, so keep the delegate and its pending token on
// the short-lived attempt instead.
type oauthHandler struct {
	stored storedOAuthTokenSource
}

func (h *oauthHandler) TokenSource(ctx context.Context) (oauth2.TokenSource, error) {
	if attempt := h.stored.conn.setupOAuthAttempt(); attempt != nil {
		return attempt.delegate.TokenSource(ctx)
	}
	return &h.stored, nil
}

func (h *oauthHandler) Authorize(ctx context.Context, request *http.Request, response *http.Response) error {
	conn := h.stored.conn
	attempt := conn.setupOAuthAttempt()
	if attempt == nil || response == nil || !validOAuthChallenge(response) {
		// Return an error so the SDK never replays the request. The HTTP
		// transport owns connection and per-call status for this rejection.
		if response != nil {
			if response.Body != nil {
				_ = response.Body.Close()
			}
			if oauthResponseClass(response.StatusCode, response.Header.Values("WWW-Authenticate"), "auth") == "login-required" {
				return configErr("login-required", "MCP server requires an explicit OAuth login")
			}
		}
		return configErr("auth", "MCP server denied the request")
	}
	deny := func(class string) error {
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
		conn.latchClass(class)
		return configErr(class, "MCP OAuth authorization was refused")
	}
	if ctx.Err() != nil {
		return deny("cancelled")
	}
	if !attempt.current() || request == nil || request.URL == nil || request.URL.String() != attempt.server.URL || oauthSetupRequest(ctx) != attempt || !attempt.permit.CompareAndSwap(true, false) {
		return deny("login-required")
	}
	// Discovery uses only the challenge headers. The SDK drains the body on
	// return, which would let a slow response hold up a completed exchange.
	if response.Body != nil {
		_ = response.Body.Close()
	}
	challenge := *response
	challenge.Body = http.NoBody
	response = &challenge
	discovery, err := validateOAuthDiscovery(ctx, attempt.server, response.Header.Values("WWW-Authenticate"), attempt.backend)
	if err != nil {
		return deny("oauth")
	}
	attempt.mu.Lock()
	attempt.discovery = *discovery
	attempt.mu.Unlock()
	if err := attempt.delegate.Authorize(ctx, request, response); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, errOAuthAuthorizationDenied) {
			return deny("oauth-denied")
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
	values := response.Header.Values("WWW-Authenticate")
	switch response.StatusCode {
	case http.StatusUnauthorized:
		return hasBearerChallenge(values, "")
	case http.StatusForbidden:
		return hasBearerChallenge(values, "insufficient_scope")
	default:
		return false
	}
}

// An empty requiredError accepts any Bearer challenge.
func hasBearerChallenge(values []string, requiredError string) bool {
	challenges, err := oauthex.ParseWWWAuthenticate(values)
	if err != nil {
		return false
	}
	for _, challenge := range challenges {
		if strings.EqualFold(challenge.Scheme, "bearer") && (requiredError == "" || challenge.Params["error"] == requiredError) {
			return true
		}
	}
	return false
}

func newOAuthHandler(server Server, conn *connection, attempt *oauthLoginAttempt, authPath string) (sdkauth.OAuthHandler, error) {
	handler := &oauthHandler{stored: storedOAuthTokenSource{server: server, conn: conn, authPath: authPath}}
	if attempt == nil {
		grant, err := readOAuthGrant(authPath, server.Name, server.URL)
		if err != nil {
			conn.latchClass(ErrorClass(err))
			return nil, err
		}
		if grant == nil {
			conn.latchClass("login-required")
			return nil, configErr("login-required", "MCP OAuth grant is missing for this server")
		}
		return handler, nil
	}
	policy := oauthPolicyForResource(server.URL)
	opts := conn.manager.opts
	client, backend := oauthBackendClient(policy, opts)
	attempt.backend = client
	config := &sdkauth.AuthorizationCodeHandlerConfig{
		RedirectURL: attempt.callbackURL,
		Client:      client,
		AuthorizationCodeFetcher: func(ctx context.Context, args *sdkauth.AuthorizationArgs) (*sdkauth.AuthorizationResult, error) {
			parsed, err := url.Parse(args.URL)
			if err != nil || !validOAuthEndpoint(args.URL, policy) || !sameOAuthAuthorizationEndpoint(args.URL, attempt.discovery.authorizationEndpoint) || len(args.URL) > 16<<10 {
				return nil, configErr("oauth", "authorization endpoint is not permitted")
			}
			addressCtx, cancel := context.WithTimeout(ctx, oauthDialTimeout)
			_, err = checkedOAuthAddresses(addressCtx, parsed.Hostname(), policy, opts)
			cancel()
			if err != nil {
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
			result, err := attempt.interaction(ctx, args.URL, attempt.callback)
			if err != nil {
				return nil, err
			}
			if result == nil {
				return nil, configErr("login-required", "OAuth login returned no callback")
			}
			if result.denied {
				return nil, errOAuthAuthorizationDenied
			}
			// Registration and exchange can share a URL. Only authorize the
			// second POST after consent, never as a retry of registration.
			backend.allowPost(attempt.discovery.tokenEndpoint)
			return &sdkauth.AuthorizationResult{Code: result.Code, State: result.State, Iss: result.Issuer}, nil
		},
		NewTokenSource: func(_ context.Context, oauthConfig *oauth2.Config, token *oauth2.Token) (oauth2.TokenSource, error) {
			attempt.mu.Lock()
			defer attempt.mu.Unlock()
			if !attempt.current() {
				return nil, configErr("cancelled", "MCP OAuth login is no longer current")
			}
			if !token.Valid() || !strings.EqualFold(token.TokenType, "Bearer") || attempt.discovery.issuer == "" || attempt.discovery.resource == "" ||
				oauthConfig.Endpoint.AuthURL != attempt.discovery.authorizationEndpoint || oauthConfig.Endpoint.TokenURL != attempt.discovery.tokenEndpoint {
				return nil, configErr("oauth", "OAuth server returned no usable bearer grant")
			}
			scope, _ := token.Extra("scope").(string)
			attempt.pending = &oauthGrant{
				ServerURL: server.URL, Issuer: attempt.discovery.issuer, Resource: attempt.discovery.resource,
				ClientID: oauthConfig.ClientID, TokenURL: oauthConfig.Endpoint.TokenURL,
				AuthorizationURL: attempt.discovery.authorizationEndpoint, RegistrationURL: attempt.discovery.registrationEndpoint,
				RedirectURL: oauthConfig.RedirectURL, RequestedScopes: oauthConfig.Scopes,
				Token: oauthTokenRecord{AccessToken: token.AccessToken, TokenType: token.TokenType, Expiry: token.Expiry, Scope: scope},
			}
			return &loginTokenSource{pending: token, stored: handler.stored}, nil
		},
	}
	config.DynamicClientRegistrationConfig = &sdkauth.DynamicClientRegistrationConfig{Metadata: &oauthex.ClientRegistrationMetadata{
		RedirectURIs: []string{attempt.callbackURL}, TokenEndpointAuthMethod: "none",
		GrantTypes: []string{"authorization_code"}, ResponseTypes: []string{"code"}, ClientName: "psi",
	}}
	delegate, err := sdkauth.NewAuthorizationCodeHandler(config)
	if err != nil {
		return nil, configErr("oauth", "cannot initialize OAuth authorization")
	}
	attempt.delegate = delegate
	return handler, nil
}

// During the handshake the grant is not on disk. After the commit, every
// request must observe logout just like a restarted connection.
type loginTokenSource struct {
	pending *oauth2.Token
	stored  storedOAuthTokenSource
}

func (s *loginTokenSource) Token() (*oauth2.Token, error) {
	if s.stored.conn.setupOAuthAttempt() != nil {
		if !s.pending.Valid() {
			return nil, s.stored.loginRequired("MCP OAuth grant expired; sign in again")
		}
		return s.pending, nil
	}
	return s.stored.Token()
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
	if metadata.RegistrationEndpoint == "" {
		return nil, errors.New("authorization server has no registration endpoint")
	}
	for _, endpoint := range []string{metadata.AuthorizationEndpoint, metadata.TokenEndpoint} {
		if !validOAuthEndpoint(endpoint, policy) {
			return nil, errors.New("authorization endpoint is not permitted")
		}
	}
	if !validOAuthEndpoint(metadata.RegistrationEndpoint, policy) {
		return nil, errors.New("registration endpoint is not permitted")
	}
	if cache != nil {
		cache.allowPost(metadata.RegistrationEndpoint)
	}
	return &oauthDiscovery{
		issuer: issuer, resource: selected.Resource, authorizationEndpoint: metadata.AuthorizationEndpoint,
		tokenEndpoint: metadata.TokenEndpoint, registrationEndpoint: metadata.RegistrationEndpoint,
		issuerRequired: metadata.AuthorizationResponseIssParameterSupported,
	}, nil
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
	postURL        string
	metadataFrozen bool
	policy         oauthNetworkPolicy
}

func (t *oauthBackendTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	// When we answer locally, the underlying transport cannot close the body.
	closeRequestBody := func() {
		if request.Body != nil {
			_ = request.Body.Close()
		}
	}
	if !validOAuthEndpoint(request.URL.String(), t.policy) {
		closeRequestBody()
		return nil, errors.New("OAuth request destination is not permitted")
	}
	if request.Method == http.MethodGet {
		t.mu.Lock()
		cached, ok := t.cache[request.URL.String()]
		frozen := t.metadataFrozen
		t.mu.Unlock()
		if ok || frozen {
			closeRequestBody()
		}
		if ok {
			return &http.Response{StatusCode: cached.status, Status: http.StatusText(cached.status), Header: cached.header.Clone(), Body: io.NopCloser(bytes.NewReader(cached.body)), ContentLength: int64(len(cached.body)), Request: request}, nil
		}
		if frozen {
			return nil, errors.New("OAuth discovery was not validated")
		}
	} else {
		t.mu.Lock()
		allowed := request.Method == http.MethodPost && t.postURL == request.URL.String()
		if allowed {
			// Consume permission before sending: a lost response is ambiguous.
			t.postURL = ""
		}
		t.mu.Unlock()
		if !allowed {
			closeRequestBody()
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
	defer response.Body.Close()
	var body []byte
	// A 404 selects the next discovery URL. Cache the status for the SDK,
	// but do not wait for an error page that can stall or end early.
	if response.StatusCode != http.StatusNotFound {
		body, err = readBounded(response.Body, maxOAuthStoreSize)
		if err != nil {
			return nil, err
		}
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

// Compare metadata URLs in the form used by http.NewRequest. For example,
// url.Parse lowercases the scheme without changing the path or query identity.
func oauthRequestURL(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return parsed.String()
}

func (t *oauthBackendTransport) status(rawURL string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cache[oauthRequestURL(rawURL)].status
}

func (t *oauthBackendTransport) allowPost(rawURL string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.postURL = oauthRequestURL(rawURL)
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
	if validOAuthEndpoint(raw, oauthLoopback) {
		return oauthLoopback
	}
	return oauthPublic
}

func validOAuthEndpoint(raw string, policy oauthNetworkPolicy) bool {
	u, err := validateEndpoint(raw)
	if err != nil {
		return false
	}
	if policy == oauthLoopback {
		return isLoopbackHost(u.Hostname())
	}
	return u.Scheme == "https" && !isLoopbackHost(u.Hostname())
}

func oauthGuardedTransport(policy oauthNetworkPolicy, opts Options) *http.Transport {
	transport := baseHTTPTransport(opts.roots)
	dialBudget := oauthDialTimeout
	dial := opts.dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext // The attempt context owns the deadline.
	}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(ctx, dialBudget)
		defer cancel()
		ips, err := checkedOAuthAddresses(ctx, host, policy, opts)
		if err != nil {
			return nil, err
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
	}
	return transport
}

func oauthBackendClient(policy oauthNetworkPolicy, opts Options) (*http.Client, *oauthBackendTransport) {
	transport := &oauthBackendTransport{base: oauthGuardedTransport(policy, opts), policy: policy}
	client := &http.Client{
		Transport: transport,
		Timeout:   oauthRequestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("OAuth redirects are not supported")
		},
	}
	return client, transport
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
	ips, err := resolveOAuthHost(ctx, host, opts)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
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
