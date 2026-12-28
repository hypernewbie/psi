package mcp

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/tools"
)

const (
	serverStateDisabled     = "disabled"
	serverStateConnecting   = "connecting"
	serverStateReady        = "ready"
	serverStateReconnecting = "reconnecting"
	serverStateFailed       = "failed"
	serverStateClosing      = "closing"

	maxSetupWorkers    = 4
	maxCallsPerServer  = 4
	maxCallsPerManager = 8
	maxReconnects      = 2
	maxDiscoveryTries  = 3 // initial attempt plus two retries
	maxConfigWarnings  = 20
)

// Input is the immutable policy for one reload generation.
type Input struct {
	UserPath             string
	AuthPath             string
	ProjectPath          string
	ProjectTrusted       bool
	AllowProjectCommands bool
	Cwd                  string
	ReadAvailable        bool
	OAuthTimeouts        config.MCPOAuthTimeouts
}

// Options configures one manager.
type Options struct {
	Input
	Version string
	// SetupBudget caps one server's initial setup when it is shorter than the
	// configured timeout. Zero uses the configured timeout. The one-shot
	// `psi mcp list` health check sets it so a slow server cannot hold the
	// command indefinitely.
	SetupBudget time.Duration
	// ProjectDisabled lists server names disabled by this project's user-local
	// preference. NewManager copies the map.
	ProjectDisabled map[string]bool
	// roots optionally supplies test-only trusted roots; production uses system roots.
	roots *x509.CertPool
	// now and sleep are test seams for retry policy. Production leaves them nil.
	now   func() time.Time
	sleep func(context.Context, time.Duration) bool
	// resolve and dial are test seams for the guarded OAuth network path.
	resolve func(context.Context, string) ([]net.IPAddr, error)
	dial    func(context.Context, string, string) (net.Conn, error)
}

// ServerStatus is the safe status shown by /mcp.
type ServerStatus struct {
	Name      string
	Transport string
	State     string
	// Auth reports the OAuth state without exposing URLs, scopes, or tokens.
	// It is "ready" for an authorized ready server, "login-required" when
	// that is the failure cause, and empty otherwise.
	Auth           string
	Discovered     int
	Exposed        int
	Deferred       int
	Hidden         int
	ErrorClass     string
	ErrorDetail    string
	RefreshWarning string
	// Source identifies the scope of the effective definition: user or project.
	Source          string
	EnabledSource   string
	ConfigEnabled   bool
	ProjectDisabled bool
	// NotificationsUnavailable reports a standalone listener that the server
	// rejected or answered with a non-SSE response.
	NotificationsUnavailable bool
}

// StateUntrusted marks a display-only definition with no live tool counts,
// regardless of the project's enabled flag.
const StateUntrusted = "untrusted"

func (s *Server) status(state string) ServerStatus {
	if !serverActive(*s) && state != StateUntrusted {
		state = serverStateDisabled
	}
	return ServerStatus{
		Name: s.Name, Source: s.Source, Transport: string(s.Transport), State: state,
		ConfigEnabled: s.Enabled, EnabledSource: s.EnabledSource, ProjectDisabled: s.ProjectDisabled,
	}
}

// Snapshot is an immutable per-request view of declarations and routes.
type Snapshot struct {
	Revision uint64
	// ConfigLoaded is true after the first accepted config read, including
	// when that read failed or produced no servers.
	ConfigLoaded bool
	Servers      []ServerStatus
	Tools        []Tool
	ReloadError  string
	ReloadDetail string
	Warnings     []string
}

// ToolSummary is one raw tool entry for a bounded server detail view.
type ToolSummary struct {
	Name     string
	Exposure Exposure
}

// ServerDetail carries one server's published status with a bounded catalog
// prefix for the server action menu. It is never stored in a snapshot.
type ServerDetail struct {
	Status    ServerStatus
	Tools     []ToolSummary
	Remaining int
	Epoch     uint64
	CanRetry  bool
}

const maxServerDetailTools = 100

// Find returns the declared route for a model tool name.
func (s *Snapshot) Find(name string) (Tool, bool) {
	if s == nil {
		return Tool{}, false
	}
	for _, tool := range s.Tools {
		if tool.Name == name {
			return tool, true
		}
	}
	return Tool{}, false
}

// Definitions converts the snapshot's declarations for a provider request.
func (s *Snapshot) Definitions() []provider.ToolDef {
	if s == nil || len(s.Tools) == 0 {
		return nil
	}
	defs := make([]provider.ToolDef, 0, len(s.Tools))
	for _, tool := range s.Tools {
		defs = append(defs, provider.ToolDef{Name: tool.Name, Description: tool.Description, Schema: tool.ToolDefSchema(), MCPServer: tool.Server})
	}
	return defs
}

type serverState struct {
	cfg                 Server
	status              string
	errClass            string
	epoch               uint64
	conn                *connection
	catalog             []Tool
	setupCancel         context.CancelFunc
	loginCancel         context.CancelFunc
	loginDone           chan struct{}
	logoutActive        bool
	setupActive         bool
	resolved            Server
	resolvedValid       bool
	reconnects          int
	refreshWarning      string
	errDetail           string
	listenerUnavailable bool
}

type connection struct {
	manager  *Manager
	server   string
	epoch    uint64
	session  *sdk.ClientSession
	ctx      context.Context
	cancel   context.CancelFunc
	permits  chan struct{}
	listCh   chan struct{}
	lastList time.Time
	catalog  []Tool

	oauthTimeouts        config.MCPOAuthTimeouts // captured at connection setup
	mu                   sync.Mutex
	oauthAttempt         *oauthLoginAttempt
	tokens               map[string]*callState
	errClass             atomic.Value
	closed               atomic.Bool
	closing              atomic.Bool
	retired              atomic.Bool
	sessionEnded         atomic.Bool
	transient            atomic.Bool
	listenerUnavailable  atomic.Bool
	setupDisarm          func() bool
	closeIdleConnections func()
	retryMu              sync.Mutex
	retryDelay           time.Duration
	retryStop            bool
	listenerChecked      chan struct{}
	listenerOnce         sync.Once
}

type callState struct {
	token        string
	timeout      time.Duration
	timer        *time.Timer
	mu           sync.Mutex
	retired      bool
	hasProgress  bool
	lastProgress float64
	idle         atomic.Bool
}

func (c *callState) advanceProgress(progress float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// MCP progress must advance for the same token. Repeated and out-of-order
	// notifications do not keep a stalled call alive.
	if c.retired || (c.hasProgress && progress <= c.lastProgress) {
		return
	}
	c.hasProgress = true
	c.lastProgress = progress
	if c.timer != nil {
		c.timer.Reset(c.timeout)
	}
}

func (c *callState) retire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.retired = true
	if c.timer != nil {
		c.timer.Stop()
	}
}

type reloadRequest struct {
	generation uint64
	input      Input
	// management marks a scoped file edit: unchanged siblings keep their
	// routes instead of re-running setup or interpolation.
	management bool
}

type reloadResolution struct {
	resolved Server
	err      error
}

// Manager owns SDK sessions, subprocesses, and background work. Every public
// read returns an immutable snapshot; nothing waits for a server.
type Manager struct {
	opts Options

	ctx    context.Context
	cancel context.CancelFunc

	mu         sync.Mutex
	servers    map[string]*serverState
	order      []string
	generation uint64
	lastEpoch  uint64
	// Keep a full reload pending through coalescing, even after the worker
	// has dequeued it. An edit still supplies the newest input.
	fullReloadPending    bool
	reloadErr            string
	reloadDetail         string
	warnings             []string
	input                Input
	appliedOAuthTimeouts config.MCPOAuthTimeouts
	// projectDisabled is manager-owned and read only under mu.
	projectDisabled map[string]bool
	started         bool
	stopped         bool
	configLoaded    bool
	stopOnce        sync.Once

	snapshot       atomic.Pointer[Snapshot]
	snapshotChange chan struct{}
	reloads        chan reloadRequest
	setupSlot      chan struct{}
	callSlot       chan struct{}
	callSeq        atomic.Uint64
	pending        int
	idle           *sync.Cond
}

// NewManager creates a manager. Call Start to schedule configuration loading.
func NewManager(opts Options) *Manager {
	opts.OAuthTimeouts = opts.OAuthTimeouts.WithDefaults()
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		opts:            opts,
		ctx:             ctx,
		cancel:          cancel,
		servers:         map[string]*serverState{},
		input:           opts.Input,
		projectDisabled: make(map[string]bool, len(opts.ProjectDisabled)),
		snapshotChange:  make(chan struct{}, 1),
		reloads:         make(chan reloadRequest, 1),
		setupSlot:       make(chan struct{}, maxSetupWorkers),
		callSlot:        make(chan struct{}, maxCallsPerManager),
	}
	for name, disabled := range opts.ProjectDisabled {
		m.projectDisabled[name] = disabled
	}
	m.opts.ProjectDisabled = nil
	m.snapshot.Store(&Snapshot{})
	m.idle = sync.NewCond(&m.mu)
	if m.opts.now == nil {
		m.opts.now = time.Now
	}
	if m.opts.sleep == nil {
		m.opts.sleep = sleepContext
	}
	return m
}

// Start begins the background reload worker and schedules initial setup.
func (m *Manager) Start() {
	m.mu.Lock()
	if m.started || m.stopped {
		m.mu.Unlock()
		return
	}
	m.started = true
	m.enqueueReloadLocked(false)
	m.pending++
	go m.reloadLoop()
	m.mu.Unlock()
}

func (m *Manager) reloadLoop() {
	defer m.workerDone()
	for {
		select {
		case req := <-m.reloads:
			m.applyReload(req)
		case <-m.ctx.Done():
			return
		}
	}
}

func (m *Manager) enqueueReloadLocked(management bool) {
	m.generation++
	m.fullReloadPending = m.fullReloadPending || !management
	// Producers hold m.mu. The worker only drains the one-slot queue, so
	// nothing can refill it between dropping the old request and sending.
	select {
	case <-m.reloads:
	default:
	}
	m.reloads <- reloadRequest{generation: m.generation, input: m.input, management: !m.fullReloadPending}
}

// PrepareLogin loads only this manager's user configuration and installs one
// OAuth target without starting a background setup, other servers, or project
// entries. It is used by the standalone CLI before Manager.Login.
func (m *Manager) PrepareLogin(name string) error {
	return m.prepareTarget(name, true)
}

// PrepareLogout loads only user configuration and installs one OAuth target
// so a matching grant can be removed without starting a connection or a
// browser. Disabled entries are allowed.
func (m *Manager) PrepareLogout(name string) error {
	return m.prepareTarget(name, false)
}

func (m *Manager) prepareTarget(name string, requireEnabled bool) error {
	if !serverNamePattern.MatchString(name) {
		return configErr("config", "invalid MCP server name")
	}
	cfg, err := LoadConfig(m.input.UserPath, "", false)
	if err != nil {
		return err
	}
	var server *Server
	for i := range cfg.Servers {
		if cfg.Servers[i].Name == name {
			server = &cfg.Servers[i]
			break
		}
	}
	if server == nil {
		return configErr("missing", "MCP OAuth server is not configured in user scope")
	}
	if server.Source != "user" || server.OAuth == nil || (requireEnabled && !server.Enabled) {
		return configErr("permission", "MCP OAuth login is not permitted for this server")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.started || m.stopped {
		return configErr("busy", "MCP manager is already running")
	}
	if len(m.servers) != 0 {
		return configErr("busy", "MCP manager already has a login target")
	}
	if requireEnabled && m.projectDisabled[name] {
		return configErr("permission", "MCP server is disabled for this project")
	}
	state := &serverState{cfg: *server, status: serverStateFailed, errClass: "login-required", epoch: m.nextEpochLocked()}
	if !server.Enabled {
		state.status = serverStateDisabled
		state.errClass = ""
	}
	m.servers[name] = state
	m.order = []string{name}
	m.publishLocked()
	return nil
}

func (m *Manager) Login(parent context.Context, name string, interaction OAuthInteraction) error {
	if parent == nil {
		parent = context.Background()
	}
	if interaction == nil {
		return configErr("login-required", "OAuth login interaction is unavailable")
	}
	m.mu.Lock()
	state := m.servers[name]
	if m.stopped || state == nil || state.cfg.Source != "user" || state.cfg.OAuth == nil || !state.cfg.Enabled || !m.policyAllows(state.cfg) {
		m.mu.Unlock()
		return configErr("permission", "MCP OAuth login is not permitted for this server")
	}
	if state.cfg.ProjectDisabled {
		m.mu.Unlock()
		return configErr("permission", "MCP server is disabled for this project")
	}
	if state.loginDone != nil || state.setupActive || state.logoutActive {
		m.mu.Unlock()
		return configErr("busy", "MCP OAuth login is already in progress")
	}
	server, input := state.cfg, m.input
	m.withdrawLocked(state, "")
	state.status, state.errClass = serverStateConnecting, ""
	epoch := state.epoch
	ctx, cancel := context.WithCancel(parent)
	stopManager := context.AfterFunc(m.ctx, cancel)
	done := make(chan struct{})
	state.loginCancel = cancel
	state.loginDone = done
	state.setupActive = true
	m.pending++
	m.publishLocked()
	m.mu.Unlock()

	defer m.workerDone()
	defer func() {
		stopManager()
		cancel()
		m.mu.Lock()
		// Withdrawal can advance the epoch before the login worker stops.
		// Clear its ownership without altering any replacement setup.
		if state.epoch == epoch {
			state.setupActive = false
		}
		state.loginCancel = nil
		state.loginDone = nil
		close(done)
		m.mu.Unlock()
	}()

	// Hold the server lease across consent and publication. Otherwise logout
	// in another process can remove a grant that this login later recreates.
	timeouts := input.OAuthTimeouts
	lease, err := acquireOAuthGrant(ctx, input.AuthPath, name, timeouts.StoreLock)
	if err != nil {
		m.setupFailed(state, epoch, err)
		return err
	}
	defer lease.unlock()
	attempt, err := newOAuthLoginAttempt(m, server, epoch, input.AuthPath, interaction)
	if err != nil {
		m.setupFailed(state, epoch, err)
		return err
	}
	defer attempt.close(timeouts.CallbackShutdown)
	// The consent UI sets the parent deadline. Do not apply the ordinary
	// setup timeout to a human authorization attempt.
	resolved, err := Resolve(ctx, server, input.AllowProjectCommands)
	if err != nil {
		// Resolve can quote header and environment names. The standalone
		// login prints this error directly, unlike a status snapshot.
		if ctx.Err() != nil {
			err = ctx.Err()
		} else {
			class := ErrorClass(err)
			err = configErr(class, "MCP OAuth configuration failed (%s)", class)
		}
		m.setupFailed(state, epoch, err)
		return err
	}
	m.mu.Lock()
	if m.stopped || m.servers[name] != state || state.epoch != epoch {
		m.mu.Unlock()
		return context.Canceled
	}
	if err := ctx.Err(); err != nil {
		m.mu.Unlock()
		m.setupFailed(state, epoch, err)
		return err
	}
	state.resolved, state.resolvedValid = resolved, true
	m.mu.Unlock()

	_, conn, err := m.connect(ctx, state, epoch, resolved, input, attempt)
	if err != nil {
		// SDK handshake errors can contain server-controlled bodies and URLs.
		if ctx.Err() != nil {
			err = ctx.Err()
		} else if ErrorClass(err) == "oauth-denied" {
			err = configErr("oauth-denied", "%s", errOAuthAuthorizationDenied)
		} else {
			class := ErrorClass(err)
			err = configErr(class, "MCP OAuth login failed (%s)", class)
		}
		m.setupFailed(state, epoch, err)
		return err
	}
	if err := ctx.Err(); err != nil {
		conn.closeAsync()
		m.setupFailed(state, epoch, err)
		return err
	}
	attempt.permit.Store(false)
	if err := savePendingOAuthGrant(ctx, attempt, lease); err != nil {
		conn.closeAsync()
		m.setupFailed(state, epoch, err)
		return err
	}
	conn.disarmOAuthAttempt()
	m.publishConnection(ctx, state, epoch, conn)
	m.mu.Lock()
	published := state.conn == conn && state.status == serverStateReady
	m.mu.Unlock()
	if !published {
		return configErr("login-required", "MCP OAuth grant saved, but the server did not become ready")
	}
	return nil
}

// LogoutStatus reports local removal and the bounded RFC 7009 outcome.
type LogoutStatus struct {
	Removed    bool
	Revocation string
}

// Logout removes the local grant for one user OAuth server, then attempts
// revocation only when the saved metadata advertised an endpoint. A disabled
// or disconnected entry still permits local removal. The grant lease and the
// short whole-store lease serialize this with refresh and login writers.
func (m *Manager) Logout(ctx context.Context, name string) (LogoutStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	state := m.servers[name]
	if m.stopped || state == nil || state.cfg.Source != "user" || state.cfg.OAuth == nil {
		m.mu.Unlock()
		return LogoutStatus{}, configErr("permission", "MCP OAuth logout is not permitted for this server")
	}
	if state.logoutActive {
		m.mu.Unlock()
		return LogoutStatus{}, configErr("busy", "MCP OAuth logout is already in progress")
	}
	server, input := state.cfg, m.input
	timeouts := input.OAuthTimeouts
	done := state.loginDone
	state.logoutActive = true
	defer func() {
		m.mu.Lock()
		if m.servers[name] == state {
			state.logoutActive = false
		}
		m.mu.Unlock()
	}()
	m.withdrawLocked(state, "")
	epoch := state.epoch
	state.status = serverStateFailed
	state.errClass = ""
	if !serverActive(server) {
		state.status = serverStateDisabled
	}
	m.publishLocked()
	m.mu.Unlock()
	if done != nil {
		waitCtx, cancel := context.WithTimeout(ctx, timeouts.Cleanup)
		defer cancel()
		select {
		case <-done:
		case <-waitCtx.Done():
			return LogoutStatus{}, fmt.Errorf("MCP sign-in has not stopped; logout did not remove the grant: %w", waitCtx.Err())
		}
	}
	grant, err := deleteOAuthGrant(ctx, input.AuthPath, name, server, timeouts.StoreLock)
	if err != nil {
		return LogoutStatus{}, err
	}
	// Local removal is final even if remote revocation later fails. A
	// replacement definition must not inherit this logout's status.
	m.mu.Lock()
	if !m.stopped && m.servers[name] == state && state.epoch == epoch && serverActive(state.cfg) {
		state.errClass = "login-required"
		m.publishLocked()
	}
	m.mu.Unlock()
	if grant == nil {
		return LogoutStatus{Revocation: LogoutRevocationNotNeeded}, nil
	}
	opts := m.opts
	opts.Input = input
	return LogoutStatus{Removed: true, Revocation: revokeOAuthGrant(ctx, *grant, server, opts)}, nil
}

// Reload schedules a fresh config read. It never waits for I/O.
func (m *Manager) Reload(input Input) {
	m.reload(input, false)
}

// ReloadManagement applies a scoped MCP file edit. Unchanged siblings keep
// their connections and retry budgets unless a full reload is already pending.
func (m *Manager) ReloadManagement(input Input) {
	m.reload(input, true)
}

// ReloadAfterRemoval retires the removed definition before reading either scope.
// A malformed sibling file must not keep that definition alive. A valid reload
// can still discover a same-name definition from the other scope. The live
// preference is discarded only when disk cleanup succeeded; a differing live
// source is left for the accepted config to reconcile.
func (m *Manager) ReloadAfterRemoval(input Input, scope, name string, preferenceCleared bool) {
	input.OAuthTimeouts = input.OAuthTimeouts.WithDefaults()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped {
		return
	}
	m.setReloadInputLocked(input)
	if preferenceCleared {
		delete(m.projectDisabled, name)
	}
	if state := m.servers[name]; state != nil && state.cfg.Source == scope {
		m.withdrawLocked(state, "")
		delete(m.servers, name)
		m.order = slices.DeleteFunc(m.order, func(candidate string) bool { return candidate == name })
		m.publishLocked()
	}
	m.enqueueReloadLocked(true)
}

func (m *Manager) reload(input Input, management bool) {
	input.OAuthTimeouts = input.OAuthTimeouts.WithDefaults()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped {
		return
	}
	m.setReloadInputLocked(input)
	m.enqueueReloadLocked(management)
}

func (m *Manager) setReloadInputLocked(input Input) {
	storeChanged := m.input.AuthPath != input.AuthPath
	m.input = input
	for _, state := range m.servers {
		// A token source captures its store path. Retire it before the
		// config read, even if that read fails or another reload supersedes it.
		oldStore := storeChanged && state.cfg.OAuth != nil && serverActive(state.cfg)
		if state.loginCancel == nil && !oldStore {
			continue
		}
		m.withdrawLocked(state, "")
		state.status = serverStateConnecting
		state.errClass = ""
	}
	if storeChanged {
		m.publishLocked()
	}
}

func (m *Manager) applyReload(req reloadRequest) {
	cfg, err := LoadConfig(req.input.UserPath, req.input.ProjectPath, req.input.ProjectTrusted)
	var resolutions map[string]reloadResolution
	if err == nil && !req.management {
		resolutions = m.prepareReloadResolutions(cfg, req.input)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if req.generation != m.generation || m.stopped {
		return
	}
	m.fullReloadPending = false
	if err != nil {
		m.reloadErr = ErrorClass(err)
		m.reloadDetail = safeMCPConfigDetail(err)
		m.applyPolicyLossLocked(req.input)
		// A successful reload schedules setup for retired OAuth connections.
		// With no new config, these servers have no worker to finish connecting.
		for _, state := range m.servers {
			if state.cfg.OAuth != nil && state.status == serverStateConnecting && !state.setupActive {
				state.status = serverStateFailed
				state.errClass = "cancelled"
			}
		}
	} else {
		m.reloadErr = ""
		m.reloadDetail = ""
		m.warnings = append(m.warnings[:0], cfg.Warnings...)
		m.acceptConfigLockedMode(cfg, req.input, resolutions, req.management)
	}
	m.configLoaded = true
	m.publishLocked()
}

// Recheck environment references on unchanged connections. Commands stay
// in setup so an explicit reload runs them exactly once.
func (m *Manager) prepareReloadResolutions(cfg *Config, input Input) map[string]reloadResolution {
	m.mu.Lock()
	previous := make(map[string]Server, len(cfg.Servers))
	for _, server := range cfg.Servers {
		state := m.servers[server.Name]
		if state == nil || !serverActive(state.cfg) || !server.Enabled || m.projectDisabled[server.Name] {
			continue
		}
		previous[server.Name] = state.cfg
	}
	m.mu.Unlock()
	resolutions := make(map[string]reloadResolution)
	for _, server := range cfg.Servers {
		old, ok := previous[server.Name]
		if !ok || !sameConnectionConfig(old, server) {
			continue
		}
		if serverUsesCommand(server) || !serverNeedsInterpolation(server) {
			continue
		}
		ctx, cancel := context.WithTimeout(m.ctx, server.Timeout)
		resolved, err := Resolve(ctx, server, input.AllowProjectCommands)
		cancel()
		resolutions[server.Name] = reloadResolution{resolved: resolved, err: err}
	}
	return resolutions
}

func serverNeedsInterpolation(server Server) bool {
	for _, value := range server.Env {
		if variablePattern.MatchString(value) {
			return true
		}
	}
	for _, value := range server.Headers {
		if variablePattern.MatchString(value) {
			return true
		}
	}
	return server.OAuth != nil && variablePattern.MatchString(server.OAuth.ClientSecret)
}

func resolvedValuesEqual(a, b Server) bool {
	if !maps.Equal(a.Env, b.Env) || !maps.Equal(a.Headers, b.Headers) {
		return false
	}
	if a.OAuth == nil || b.OAuth == nil {
		return a.OAuth == nil && b.OAuth == nil
	}
	return a.OAuth.ClientSecret == b.OAuth.ClientSecret
}

// applyPolicyLossLocked withdraws connections that the current policy can no
// longer permit, even when the config file itself is malformed.
func (m *Manager) applyPolicyLossLocked(input Input) {
	for _, state := range m.servers {
		loss := false
		if !input.ProjectTrusted && state.cfg.Source == "project" {
			loss = true
		}
		if !input.AllowProjectCommands && state.cfg.ProjectCommand {
			loss = true
		}
		if !loss {
			continue
		}
		m.withdrawLocked(state, "permission")
	}
}

func (m *Manager) acceptConfigLocked(cfg *Config, input Input, resolutions map[string]reloadResolution) {
	m.acceptConfigLockedMode(cfg, input, resolutions, false)
}

func (m *Manager) acceptConfigLockedMode(cfg *Config, input Input, resolutions map[string]reloadResolution, management bool) {
	timeouts := input.OAuthTimeouts
	timeoutsChanged := timeouts != m.appliedOAuthTimeouts
	m.appliedOAuthTimeouts = timeouts
	newServers := make(map[string]*serverState, len(cfg.Servers))
	newOrder := make([]string, 0, len(cfg.Servers))
	for _, server := range cfg.Servers {
		// Apply the current preference before any branch so a disabled entry
		// never inherits a connection, catalog or setup.
		server.ProjectDisabled = m.projectDisabled[server.Name]
		newOrder = append(newOrder, server.Name)
		old := m.servers[server.Name]
		if old == nil {
			state := &serverState{cfg: server, status: serverStateConnecting, epoch: m.nextEpochLocked()}
			if !serverActive(server) {
				state.status = serverStateDisabled
			}
			newServers[server.Name] = state
			continue
		}
		if !serverActive(server) {
			previous := old.cfg
			m.withdrawLocked(old, "")
			old.cfg = server
			old.reconnects = 0
			old.status = serverStateDisabled
			old.errClass = ""
			old.errDetail = ""
			old.refreshWarning = ""
			old.listenerUnavailable = false
			// Keep a warm resolution across an unrelated management edit, but
			// discard it after a full reload, a changed definition or
			// enabledness, or a policy that no longer permits the server.
			if !management || !sameConnectionConfig(previous, server) || previous.Enabled != server.Enabled || !policyAllowsInput(input, server) {
				old.resolved = Server{}
				old.resolvedValid = false
			}
			newServers[server.Name] = old
			continue
		}
		hasCommand := serverUsesCommand(server)
		changed := !sameConnectionConfig(old.cfg, server) || ((hasCommand || old.status == serverStateFailed) && !management) ||
			(timeoutsChanged && server.OAuth != nil) ||
			(!input.ProjectTrusted && old.cfg.Source == "project") ||
			(!input.AllowProjectCommands && old.cfg.ProjectCommand)
		if changed {
			m.withdrawLocked(old, "")
			old.cfg = server
			old.catalog = nil
			old.reconnects = 0
			old.resolvedValid = false
			old.status = serverStateConnecting
			old.errClass = ""
			old.errDetail = ""
			old.refreshWarning = ""
			old.listenerUnavailable = false
			newServers[server.Name] = old
			continue
		}
		if resolution, ok := resolutions[server.Name]; ok {
			if resolution.err != nil {
				m.withdrawLocked(old, "")
				old.cfg = server
				old.catalog = nil
				old.resolvedValid = false
				old.resolved = Server{}
				old.status = serverStateFailed
				old.errClass = ErrorClass(resolution.err)
				old.errDetail = safeMCPConfigDetail(resolution.err)
				old.refreshWarning = ""
				old.listenerUnavailable = false
				newServers[server.Name] = old
				continue
			}
			if !old.resolvedValid || !resolvedValuesEqual(old.resolved, resolution.resolved) {
				m.withdrawLocked(old, "")
				old.cfg = server
				old.catalog = nil
				old.reconnects = 0
				old.resolved = resolution.resolved
				old.resolvedValid = true
				old.status = serverStateConnecting
				old.errClass = ""
				old.errDetail = ""
				old.refreshWarning = ""
				old.listenerUnavailable = false
				newServers[server.Name] = old
				continue
			}
			old.resolved = resolution.resolved
		}
		// Keep the connection epoch and callbacks while applying new exposure.
		// Only a full reload replenishes the automatic reconnect budget.
		old.cfg = server
		if !management {
			old.reconnects = 0
		}
		old.catalog = recomputeExposure(old.catalog, server)
		if old.conn != nil {
			old.conn.catalog = old.catalog
		}
		if old.status == serverStateDisabled {
			old.status = serverStateConnecting
			old.errDetail = ""
		}
		newServers[server.Name] = old
	}
	for name, state := range m.servers {
		if _, keep := newServers[name]; keep {
			continue
		}
		m.withdrawLocked(state, "")
	}
	m.servers = newServers
	m.order = newOrder
	for _, name := range m.order {
		state := m.servers[name]
		if state.conn == nil && serverActive(state.cfg) && state.status == serverStateConnecting && !state.setupActive {
			m.scheduleSetupLocked(state)
		}
	}
}

// serverActive reports whether config and the project preference both allow
// the server to run. Policy checks stay separate.
func serverActive(server Server) bool { return server.Enabled && !server.ProjectDisabled }

func serverUsesCommand(server Server) bool {
	for _, value := range server.Env {
		if isCommand(value) {
			return true
		}
	}
	for _, value := range server.Headers {
		if isCommand(value) {
			return true
		}
	}
	return server.OAuth != nil && isCommand(server.OAuth.ClientSecret)
}

func recomputeExposure(catalog []Tool, server Server) []Tool {
	if catalog == nil {
		return nil
	}
	out := make([]Tool, len(catalog))
	for i, tool := range catalog {
		out[i] = tool
		out[i].Exposure = effectiveExposure(server, tool.RawName)
	}
	return out
}

// Exposure and call timeouts can change without replacing a connection.
// Keep connection-defining fields separate: env and headers are not interchangeable.
func sameConnectionConfig(a, b Server) bool {
	return a.Transport == b.Transport && a.Command == b.Command && slices.Equal(a.Args, b.Args) &&
		a.Cwd == b.Cwd && a.URL == b.URL && sameOAuthConfig(a.OAuth, b.OAuth) && maps.Equal(a.Env, b.Env) && maps.Equal(a.Headers, b.Headers) &&
		a.Source == b.Source && a.ProjectCommand == b.ProjectCommand
}

func (m *Manager) scheduleSetupLocked(state *serverState) {
	if m.stopped || state.setupActive {
		return
	}
	state.setupActive = true
	epoch := state.epoch
	ctx, cancel := context.WithCancel(m.ctx)
	state.setupCancel = cancel
	m.pending++
	go func() {
		defer m.workerDone()
		defer cancel()
		defer func() {
			m.mu.Lock()
			if m.servers[state.cfg.Name] == state && state.epoch == epoch {
				state.setupActive = false
			}
			m.mu.Unlock()
		}()
		select {
		case m.setupSlot <- struct{}{}:
			defer func() { <-m.setupSlot }()
		case <-ctx.Done():
			return
		}
		m.runSetup(state, epoch, ctx)
	}()
}

func (m *Manager) runSetup(state *serverState, epoch uint64, parent context.Context) {
	m.mu.Lock()
	input, server, allowed := m.setupGateLocked(state, epoch)
	resolved, resolvedValid := state.resolved, state.resolvedValid
	m.mu.Unlock()
	if !allowed {
		return
	}
	ctx, cancel := setupContext(parent, server.Timeout, m.opts.SetupBudget)
	defer cancel()
	if !resolvedValid {
		var err error
		resolved, err = Resolve(ctx, server, input.AllowProjectCommands)
		if err != nil {
			m.setupFailed(state, epoch, err)
			return
		}
		m.mu.Lock()
		_, _, stillCurrent := m.setupGateLocked(state, epoch)
		if stillCurrent {
			state.resolved = resolved
			state.resolvedValid = true
		}
		m.mu.Unlock()
		if !stillCurrent {
			return
		}
	}
	var conn *connection
	var err error
	for attempt := 0; attempt < maxDiscoveryTries; attempt++ {
		input, ok := m.setupGate(state, epoch)
		if !ok {
			return
		}
		_, conn, err = m.connect(ctx, state, epoch, resolved, input, nil)
		if err == nil {
			break
		}
		if !m.waitDiscoveryRetry(ctx, conn, attempt, err) {
			break
		}
	}
	if err != nil {
		m.setupFailed(state, epoch, err)
		return
	}
	m.publishConnection(ctx, state, epoch, conn)
}

func setupContext(parent context.Context, configuredTimeout, setupBudget time.Duration) (context.Context, context.CancelFunc) {
	if setupBudget > 0 && configuredTimeout > setupBudget {
		configuredTimeout = setupBudget
	}
	return context.WithTimeout(parent, configuredTimeout)
}

// setupGateLocked permits work only for the current active epoch. If its
// policy now denies setup, it withdraws the target and publishes the reason.
func (m *Manager) setupGateLocked(state *serverState, epoch uint64) (Input, Server, bool) {
	if m.stopped || m.servers[state.cfg.Name] != state || state.epoch != epoch || !serverActive(state.cfg) {
		return Input{}, Server{}, false
	}
	if !policyAllowsInput(m.input, state.cfg) {
		m.withdrawLocked(state, "permission")
		m.publishLocked()
		return Input{}, Server{}, false
	}
	return m.input, state.cfg, true
}

func (m *Manager) setupGate(state *serverState, epoch uint64) (Input, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	input, _, allowed := m.setupGateLocked(state, epoch)
	return input, allowed
}

func (m *Manager) waitDiscoveryRetry(ctx context.Context, conn *connection, attempt int, err error) bool {
	if attempt+1 >= maxDiscoveryTries || ctx.Err() != nil || !retryableSetup(err) {
		return false
	}
	delay := discoveryBackoff(attempt + 1)
	if conn != nil {
		advice, ok := conn.retryAdvice()
		if !ok {
			return false
		}
		delay = max(delay, advice)
	}
	// Do not spend the rest of the budget sleeping for a retry we cannot make.
	if deadline, ok := ctx.Deadline(); ok && delay >= time.Until(deadline) {
		return false
	}
	return m.opts.sleep(ctx, delay)
}

func discoveryBackoff(attempt int) time.Duration {
	if attempt <= 1 {
		return 250 * time.Millisecond
	}
	return time.Second
}

func sleepContext(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func (m *Manager) connect(ctx context.Context, state *serverState, epoch uint64, server Server, input Input, attempt *oauthLoginAttempt) (*sdk.ClientSession, *connection, error) {
	connCtx, cancel := context.WithCancel(context.Background())
	conn := &connection{
		manager:         m,
		server:          server.Name,
		epoch:           epoch,
		ctx:             connCtx,
		cancel:          cancel,
		permits:         make(chan struct{}, maxCallsPerServer),
		listCh:          make(chan struct{}, 1),
		tokens:          map[string]*callState{},
		listenerChecked: make(chan struct{}),
		oauthAttempt:    attempt,
		oauthTimeouts:   input.OAuthTimeouts,
	}
	conn.errClass.Store("")
	if !policyAllowsInput(input, server) {
		conn.cancel()
		return nil, conn, configErr("permission", "MCP server is no longer permitted")
	}
	client := sdk.NewClient(&sdk.Implementation{Name: "psi", Version: m.opts.Version}, &sdk.ClientOptions{
		Capabilities:   &sdk.ClientCapabilities{},
		MultiRoundTrip: &sdk.MultiRoundTripOptions{Disabled: true},
		ToolListChangedHandler: func(context.Context, *sdk.ToolListChangedRequest) {
			conn.signalListChanged()
		},
		ProgressNotificationHandler: func(_ context.Context, req *sdk.ProgressNotificationClientRequest) {
			if req != nil && req.Params != nil {
				conn.noteProgress(req.Params.ProgressToken, req.Params.Progress)
			}
		},
	})
	client.AddSendingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			if attempt := conn.setupOAuthAttempt(); attempt != nil && (method == "initialize" || method == "tools/list") {
				ctx = withOAuthSetupRequest(ctx, attempt)
			}
			if obs := requestObservationFrom(ctx); obs != nil && obs.method == method {
				ctx = withOutboundObservation(ctx, obs)
			}
			return next(ctx, method, req)
		}
	})
	var transport sdk.Transport
	if server.Transport == TransportHTTP {
		transport = m.newHTTPTransport(server, conn, attempt, input.AuthPath)
	} else {
		transport = newStdioTransport(server, input.Cwd)
	}
	conn.clearRetryAdvice()
	var disarm func() bool
	if server.Transport == TransportHTTP {
		// The SDK detaches its standalone GET from the setup context. Keep
		// the setup budget armed until publication disarms it.
		disarm = context.AfterFunc(ctx, conn.cancel)
	}
	var session *sdk.ClientSession
	keepSession := false
	defer func() {
		if keepSession {
			return
		}
		if disarm != nil {
			disarm()
		}
		// The SDK waits for in-flight handlers before closing the transport.
		// Cancel replies and listeners first; the bounded DELETE can still run.
		conn.cancel()
		if session != nil {
			_ = session.Close()
		}
		if conn.closeIdleConnections != nil {
			conn.closeIdleConnections()
		}
	}()
	session, err := client.Connect(ctx, transport, &sdk.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	if err != nil {
		if class := conn.latchedClass(); class != "" {
			err = configErr(class, "MCP connection failed: %s", class)
		} else if conn.transient.Load() {
			err = &transientError{err: err}
		}
		return nil, conn, err
	}
	if class := conn.terminalClass(); class != "" {
		return nil, conn, configErr(class, "MCP connection failed: %s", class)
	}
	init := session.InitializeResult()
	if init != nil && protocolTooNew(init.ProtocolVersion) {
		return nil, conn, configErr("unsupported", "server selected an unsupported protocol version")
	}
	conn.clearRetryAdvice()
	raw, err := listAllTools(ctx, session)
	if err != nil {
		if class := conn.latchedClass(); class != "" {
			err = configErr(class, "MCP discovery failed: %s", class)
		} else if conn.transient.Load() {
			err = &transientError{err: err}
		}
		return nil, conn, err
	}
	if server.Transport == TransportHTTP {
		select {
		case <-conn.listenerChecked:
		case <-ctx.Done():
			return nil, conn, ctx.Err()
		}
	}
	if class := conn.terminalClass(); class != "" {
		return nil, conn, configErr(class, "MCP discovery failed: %s", class)
	}
	catalog, err := buildCatalog(server, epoch, raw)
	if err != nil {
		return nil, conn, err
	}
	m.mu.Lock()
	if m.stopped || m.servers[state.cfg.Name] != state || state.epoch != epoch {
		m.mu.Unlock()
		return nil, conn, context.Canceled
	}
	conn.lastList = m.opts.now()
	m.mu.Unlock()
	conn.session = session
	conn.catalog = catalog
	conn.setupDisarm = disarm
	keepSession = true
	return session, conn, nil
}

func protocolTooNew(version string) bool {
	return version >= "2026-07-28"
}

func listAllTools(ctx context.Context, session *sdk.ClientSession) ([]*sdk.Tool, error) {
	var tools []*sdk.Tool
	var total int
	cursor := ""
	seen := map[string]bool{}
	for page := 0; page < maxCatalogPages; page++ {
		result, err := session.ListTools(ctx, &sdk.ListToolsParams{Cursor: cursor})
		if err != nil {
			return nil, err
		}
		if result == nil {
			return nil, configErr("catalog", "empty tools/list result")
		}
		for _, tool := range result.Tools {
			if tool == nil {
				continue
			}
			data, err := json.Marshal(tool)
			if err != nil {
				return nil, configErr("catalog", "tool declaration could not be encoded")
			}
			total += len(data)
			if total > maxCatalogBytes {
				return nil, errLimit("tool catalog")
			}
			tools = append(tools, tool)
		}
		if result.NextCursor == "" {
			return tools, nil
		}
		if seen[result.NextCursor] {
			return nil, configErr("catalog", "tools/list repeated a cursor")
		}
		seen[result.NextCursor] = true
		cursor = result.NextCursor
	}
	return nil, errLimit("tool catalog pages")
}

func policyAllowsInput(input Input, server Server) bool {
	return (input.ProjectTrusted || server.Source != "project") &&
		(input.AllowProjectCommands || !server.ProjectCommand)
}

func (m *Manager) policyAllows(server Server) bool {
	return policyAllowsInput(m.input, server)
}

func (m *Manager) publishConnection(setupCtx context.Context, state *serverState, epoch uint64, conn *connection) {
	m.mu.Lock()
	if m.stopped || m.servers[state.cfg.Name] != state || state.epoch != epoch || !serverActive(state.cfg) {
		conn.closeAsyncLocked()
		m.mu.Unlock()
		return
	}
	if !m.policyAllows(state.cfg) {
		// A newer reload can restore trust before the revoking config loads.
		// Retire this setup now so that reload can start a replacement.
		m.withdrawLocked(state, "permission")
		conn.closeAsyncLocked()
		m.publishLocked()
		m.mu.Unlock()
		return
	}
	if conn.setupDisarm != nil {
		conn.setupDisarm()
		conn.setupDisarm = nil
	}
	// The setup budget can expire between the last HTTP response and publication.
	if err := setupCtx.Err(); err != nil {
		conn.closeAsyncLocked()
		m.mu.Unlock()
		m.setupFailed(state, epoch, err)
		return
	}
	if state.conn != nil && state.conn != conn {
		state.conn.closeAsyncLocked()
	}
	state.conn = conn
	state.setupActive = false
	state.status = serverStateReady
	state.errClass = ""
	state.errDetail = ""
	state.refreshWarning = ""
	// Setup may predate an exposure-only reload that preserves this epoch.
	conn.catalog = recomputeExposure(conn.catalog, state.cfg)
	state.catalog = conn.catalog
	state.listenerUnavailable = conn.listenerUnavailable.Load()
	m.pending += 2
	m.publishLocked()
	m.mu.Unlock()
	go func() {
		defer m.workerDone()
		conn.runListChanges()
	}()
	go func() {
		defer m.workerDone()
		conn.watch()
	}()
}

func (m *Manager) setupFailed(state *serverState, epoch uint64, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped || m.servers[state.cfg.Name] != state || state.epoch != epoch || state.conn != nil {
		return
	}
	state.catalog = nil
	state.refreshWarning = ""
	state.listenerUnavailable = false
	// A caller observing the final status may immediately start a login.
	state.setupActive = false
	state.status = serverStateFailed
	state.errClass = ErrorClass(err)
	if state.errClass == "" {
		state.errClass = "error"
	}
	state.errDetail = safeMCPConfigDetail(err)
	m.publishLocked()
}

func sameOAuthConfig(a, b *OAuthConfig) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.ClientID == b.ClientID && a.ClientSecret == b.ClientSecret && a.Issuer == b.Issuer &&
		slices.Equal(a.Scopes, b.Scopes) && (a.Scopes == nil) == (b.Scopes == nil) &&
		a.RedirectHost == b.RedirectHost && a.RedirectPort == b.RedirectPort
}

// Allocate epochs across the manager so a removed server's routes stay stale
// even if another server is later added under the same name.
func (m *Manager) nextEpochLocked() uint64 {
	m.lastEpoch++
	return m.lastEpoch
}

func (m *Manager) withdrawLocked(state *serverState, reason string) {
	state.epoch = m.nextEpochLocked()
	if state.loginCancel != nil {
		state.loginCancel()
		state.loginCancel = nil
	}
	if state.setupCancel != nil {
		state.setupCancel()
		state.setupCancel = nil
	}
	state.setupActive = false
	if state.conn != nil {
		conn := state.conn
		state.conn = nil
		conn.closing.Store(true)
		conn.catalog = nil
		if conn.setupDisarm != nil {
			conn.setupDisarm()
			conn.setupDisarm = nil
		}
		conn.closeAsyncLocked()
	}
	state.catalog = nil
	state.refreshWarning = ""
	state.listenerUnavailable = false
	state.errDetail = ""
	if reason == "permission" {
		state.resolved = Server{}
		state.resolvedValid = false
		if serverActive(state.cfg) {
			state.status = serverStateFailed
			state.errClass = "permission"
		}
	}
}

func (m *Manager) markLoginRequired(conn *connection) {
	m.mu.Lock()
	state := m.servers[conn.server]
	if state == nil || state.conn != conn || conn.closing.Load() || conn.retired.Load() {
		m.mu.Unlock()
		return
	}
	m.withdrawLocked(state, "")
	state.status = serverStateFailed
	state.errClass = "login-required"
	m.publishLocked()
	m.mu.Unlock()
}

func (m *Manager) connectionLost(conn *connection, err error) {
	m.mu.Lock()
	state := m.servers[conn.server]
	if m.stopped || state == nil || state.conn != conn || conn.closing.Load() || conn.retired.Load() {
		m.mu.Unlock()
		return
	}
	conn.retired.Store(true)
	state.conn = nil
	state.catalog = nil
	state.refreshWarning = ""
	state.listenerUnavailable = false
	state.errDetail = ""
	// The SDK can turn a body-limit failure into an opaque session error.
	// Only an explicit reload or Retry may retry a server that crossed the limit.
	limitExceeded := conn.latchedClass() == "limit"
	class := ErrorClass(err)
	if limitExceeded {
		class = "limit"
	} else if class == "" {
		class = "connection"
	}
	if limitExceeded || state.reconnects >= maxReconnects {
		state.status = serverStateFailed
		state.errClass = class
		m.publishLocked()
		m.mu.Unlock()
		conn.closeAsync()
		return
	}
	state.reconnects++
	state.epoch = m.nextEpochLocked()
	state.setupActive = false
	state.status = serverStateReconnecting
	state.errClass = class
	m.scheduleSetupLocked(state)
	m.publishLocked()
	m.mu.Unlock()
	conn.closeAsync()
}

func (c *connection) watch() {
	err := c.session.Wait()
	// Wait settles every pending SDK call. Preserve those results instead of
	// racing their consumers with cancellation during connection retirement.
	c.sessionEnded.Store(true)
	if c.closing.Load() || c.closed.Load() {
		return
	}
	c.manager.connectionLost(c, err)
}

func (c *connection) runListChanges() {
	for {
		select {
		case <-c.listCh:
			delay := time.Second - c.manager.opts.now().Sub(c.lastList)
			if delay > 0 {
				if !c.manager.opts.sleep(c.ctx, delay) {
					return
				}
			}
			_ = c.refreshCatalog()
		case <-c.ctx.Done():
			return
		}
	}
}

func (c *connection) signalListChanged() {
	select {
	case c.listCh <- struct{}{}:
	default:
	}
}

func (c *connection) refreshCatalog() error {
	// Failed refreshes also consume the notification rate-limit interval.
	c.lastList = c.manager.opts.now()
	ctx, cancel := context.WithTimeout(c.ctx, c.manager.serverTimeout(c.server))
	defer cancel()
	raw, err := c.listWithRetry(ctx)
	if err != nil {
		c.manager.markRefreshWarning(c, err)
		return err
	}
	c.manager.mu.Lock()
	state := c.manager.servers[c.server]
	if c.manager.stopped || state == nil || state.conn != c || c.retired.Load() || c.closing.Load() {
		c.manager.mu.Unlock()
		return context.Canceled
	}
	catalog, err := buildCatalog(state.cfg, c.epoch, raw)
	if err != nil {
		c.manager.mu.Unlock()
		c.manager.markRefreshWarning(c, err)
		return err
	}
	state.catalog = catalog
	c.catalog = catalog
	state.refreshWarning = ""
	c.manager.publishLocked()
	c.manager.mu.Unlock()
	return nil
}

func (c *connection) listWithRetry(ctx context.Context) ([]*sdk.Tool, error) {
	var err error
	for attempt := 0; attempt < maxDiscoveryTries; attempt++ {
		c.clearRetryAdvice()
		c.transient.Store(false)
		var tools []*sdk.Tool
		tools, err = listAllTools(ctx, c.session)
		if err == nil {
			return tools, nil
		}
		if c.latchedClass() == "limit" {
			return nil, errLimit("HTTP response body")
		}
		if c.transient.Load() {
			err = &transientError{err: err}
		}
		if !c.manager.waitDiscoveryRetry(ctx, c, attempt, err) {
			break
		}
	}
	return nil, err
}

func (m *Manager) markRefreshWarning(conn *connection, err error) {
	class := conn.latchedClass()
	m.mu.Lock()
	state := m.servers[conn.server]
	if state == nil || state.conn != conn {
		m.mu.Unlock()
		return
	}
	state.refreshWarning = ErrorClass(err)
	if state.refreshWarning == "" {
		state.refreshWarning = "refresh"
	}
	m.publishLocked()
	m.mu.Unlock()
	if class == "session-lost" {
		go m.connectionLost(conn, &ConfigError{Class: class, Message: "session lost"})
	}
}

func (m *Manager) serverTimeout(name string) time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	if state := m.servers[name]; state != nil {
		return state.cfg.Timeout
	}
	return 60 * time.Second
}

func (m *Manager) publishLocked() {
	snap := &Snapshot{Revision: m.generation, ConfigLoaded: m.configLoaded, ReloadError: m.reloadErr, ReloadDetail: m.reloadDetail}
	// Per-server naming cannot detect collisions across server/tool boundaries.
	// Withhold every ambiguous route rather than choosing a server by order.
	nameCounts := make(map[string]int)
	for _, state := range m.servers {
		if !serverActive(state.cfg) {
			continue
		}
		for _, tool := range state.catalog {
			if declared(tool) {
				nameCounts[tool.Name]++
			}
		}
	}
	if len(m.warnings) > 0 {
		warnings := m.warnings
		if len(warnings) > maxConfigWarnings {
			warnings = warnings[:maxConfigWarnings]
		}
		snap.Warnings = append([]string(nil), warnings...)
		if len(m.warnings) > maxConfigWarnings {
			snap.Warnings = append(snap.Warnings, fmt.Sprintf("%d more config warnings", len(m.warnings)-maxConfigWarnings))
		}
	}
	names := append([]string(nil), m.order...)
	for _, name := range names {
		state := m.servers[name]
		if state == nil {
			continue
		}
		status := state.cfg.status(state.status)
		if !serverActive(state.cfg) {
			snap.Servers = append(snap.Servers, status)
			continue
		}
		status.Discovered = len(state.catalog)
		status.ErrorClass = state.errClass
		status.ErrorDetail = state.errDetail
		status.RefreshWarning = state.refreshWarning
		status.NotificationsUnavailable = state.listenerUnavailable
		if state.cfg.OAuth != nil {
			switch {
			case status.State == serverStateReady:
				status.Auth = "ready"
			case status.State == serverStateFailed && status.ErrorClass == "login-required":
				status.Auth = "login-required"
			}
		}
		for _, tool := range state.catalog {
			if !declared(tool) {
				switch tool.Exposure {
				case ExposureDeferred:
					status.Deferred++
				case ExposureHidden:
					status.Hidden++
				}
				continue
			}
			if nameCounts[tool.Name] > 1 {
				status.ErrorClass = "tool-name-collision"
				continue
			}
			status.Exposed++
			snap.Tools = append(snap.Tools, tool)
		}
		snap.Servers = append(snap.Servers, status)
	}
	m.snapshot.Store(snap)
	// Coalesce notifications. The waiter reads the snapshot before blocking and
	// again after each notification, so one token can represent many updates.
	select {
	case m.snapshotChange <- struct{}{}:
	default:
	}
}

// retryLocked retires one eligible target's current epoch and schedules a
// fresh background setup without reading config files or waiting for I/O.
func (m *Manager) retryLocked(state *serverState, input Input) bool {
	if !serverActive(state.cfg) {
		return false
	}
	if !policyAllowsInput(input, state.cfg) || !policyAllowsInput(m.input, state.cfg) {
		return false
	}
	m.withdrawLocked(state, "")
	state.resolved = Server{}
	state.resolvedValid = false
	state.reconnects = 0
	state.errClass = ""
	state.errDetail = ""
	state.refreshWarning = ""
	state.listenerUnavailable = false
	state.status = serverStateConnecting
	m.scheduleSetupLocked(state)
	m.publishLocked()
	return true
}

// Retry schedules a fresh setup for one active server, including a healthy
// one. Caller and manager policy must both allow it; caller input never
// replaces manager policy.
func (m *Manager) Retry(name string, input Input) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped {
		return false
	}
	state := m.servers[name]
	if state == nil {
		return false
	}
	return m.retryLocked(state, input)
}

// RetryFailed is the picker retry. It requires the displayed failed epoch to
// still be current under the same lock before retiring it.
func (m *Manager) RetryFailed(name string, epoch uint64, input Input) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped {
		return false
	}
	state := m.servers[name]
	if state == nil || state.epoch != epoch || state.status != serverStateFailed {
		return false
	}
	return m.retryLocked(state, input)
}

// SetProjectDisabled applies this project's user-local disable preference to
// one server. It refuses stopped managers, unknown names, and config-disabled
// entries. It touches only the target and publishes before returning.
func (m *Manager) SetProjectDisabled(name string, disabled bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped {
		return false
	}
	state := m.servers[name]
	if state == nil || !state.cfg.Enabled {
		return false
	}
	if state.cfg.ProjectDisabled == disabled && m.projectDisabled[name] == disabled {
		return true
	}
	if disabled {
		m.projectDisabled[name] = true
		state.cfg.ProjectDisabled = true
		m.withdrawLocked(state, "")
		state.status = serverStateDisabled
		state.errClass = ""
		state.errDetail = ""
		state.refreshWarning = ""
		state.listenerUnavailable = false
		m.publishLocked()
		return true
	}
	delete(m.projectDisabled, name)
	state.cfg.ProjectDisabled = false
	state.reconnects = 0
	state.errClass = ""
	state.errDetail = ""
	state.refreshWarning = ""
	state.listenerUnavailable = false
	if !policyAllowsInput(m.input, state.cfg) {
		m.withdrawLocked(state, "permission")
		m.publishLocked()
		return true
	}
	state.status = serverStateConnecting
	m.scheduleSetupLocked(state)
	m.publishLocked()
	return true
}

// ServerDetail copies one server's status from the current publication and a
// bounded catalog prefix from the same locked state.
func (m *Manager) ServerDetail(name string) (ServerDetail, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	snapshot := m.snapshot.Load()
	if snapshot == nil {
		return ServerDetail{}, false
	}
	var status ServerStatus
	found := false
	for _, item := range snapshot.Servers {
		if item.Name == name {
			status = item
			found = true
			break
		}
	}
	if !found {
		return ServerDetail{}, false
	}
	detail := ServerDetail{Status: status}
	state := m.servers[name]
	if state == nil {
		return detail, true
	}
	detail.Epoch = state.epoch
	active := serverActive(state.cfg)
	if active && state.status == serverStateFailed && policyAllowsInput(m.input, state.cfg) {
		detail.CanRetry = true
	}
	if !active {
		return detail, true
	}
	catalog := state.catalog
	limit := min(len(catalog), maxServerDetailTools)
	if limit > 0 {
		detail.Tools = make([]ToolSummary, 0, limit)
		for _, tool := range catalog[:limit] {
			detail.Tools = append(detail.Tools, ToolSummary{Name: tool.RawName, Exposure: tool.Exposure})
		}
	}
	detail.Remaining = len(catalog) - limit
	return detail, true
}

// Snapshot returns the latest immutable view.
func (m *Manager) Snapshot() *Snapshot { return m.snapshot.Load() }

// WaitSettled waits for the first configuration read and for every declared
// server to reach a terminal state: ready, failed, or disabled. It returns the
// immutable snapshot that satisfied the check, or the latest snapshot with
// false when ctx ends, the manager stops, or the wait is interrupted. Call
// Start before WaitSettled. Only one caller may wait at a time because
// snapshot notifications are coalesced, not broadcast.
func (m *Manager) WaitSettled(ctx context.Context) (*Snapshot, bool) {
	for {
		snapshot := m.Snapshot()
		if ctx.Err() != nil || m.ctx.Err() != nil {
			return snapshot, false
		}
		if settledSnapshot(snapshot) {
			return snapshot, true
		}
		// Read the snapshot before blocking so a publish between the read and
		// the receive is observed on the next loop instead of being missed.
		select {
		case <-m.snapshotChange:
		case <-ctx.Done():
			return m.Snapshot(), false
		case <-m.ctx.Done():
			return m.Snapshot(), false
		}
	}
}

func settledSnapshot(snapshot *Snapshot) bool {
	if snapshot == nil || !snapshot.ConfigLoaded {
		return false
	}
	for _, server := range snapshot.Servers {
		switch server.State {
		case serverStateReady, serverStateFailed, serverStateDisabled:
		default:
			return false
		}
	}
	return true
}

// Stop unpublishes declarations and cancels all manager work without waiting.
func (m *Manager) Stop() {
	m.stopOnce.Do(func() {
		m.mu.Lock()
		m.stopped = true
		for _, state := range m.servers {
			if state.loginCancel != nil {
				state.loginCancel()
			}
			if state.setupCancel != nil {
				state.setupCancel()
			}
			if state.conn != nil {
				conn := state.conn
				state.conn = nil
				conn.closing.Store(true)
				conn.closeAsyncLocked()
			}
			state.catalog = nil
			state.status = serverStateClosing
		}
		m.snapshot.Store(&Snapshot{Revision: m.generation})
		m.mu.Unlock()
		m.cancel()
	})
}

// StopAndWait bounds how long a one-shot caller waits for shutdown. If the
// deadline expires, the manager still owns its workers and continues cleanup.
func (m *Manager) StopAndWait(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.Stop()
		m.waitWorkers(ctx)
	}()
	select {
	case <-done:
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Wait observes all owned workers and process cleanup.
func (m *Manager) Wait() {
	m.waitWorkers(context.Background())
}

func (m *Manager) waitWorkers(ctx context.Context) {
	if ctx.Done() != nil {
		stop := context.AfterFunc(ctx, func() {
			m.mu.Lock()
			m.idle.Broadcast()
			m.mu.Unlock()
		})
		defer stop()
	}
	m.mu.Lock()
	for m.pending > 0 && ctx.Err() == nil {
		m.idle.Wait()
	}
	m.mu.Unlock()
}

func (m *Manager) workerDone() {
	m.mu.Lock()
	m.pending--
	if m.pending == 0 {
		m.idle.Broadcast()
	}
	m.mu.Unlock()
}

// Call runs one declared tool through its captured connection identity.
func (m *Manager) Call(ctx context.Context, tool Tool, inv tools.Invocation) tools.Result {
	language := inv.Language
	m.mu.Lock()
	state := m.servers[tool.Server]
	if m.stopped || state == nil || state.conn == nil || state.epoch != tool.Epoch || state.status != serverStateReady {
		m.mu.Unlock()
		return callError(language, "stale", tool)
	}
	if !m.policyAllows(state.cfg) {
		m.mu.Unlock()
		return callError(language, "permission", tool)
	}
	conn := state.conn
	live, ok := findCatalogTool(conn.catalog, tool.Name)
	_, published := m.snapshot.Load().Find(tool.Name)
	if !published || !ok || !declared(live) || live.RawName != tool.RawName {
		m.mu.Unlock()
		return callError(language, "stale", tool)
	}
	timeout := state.cfg.Timeout
	readAvailable := m.input.ReadAvailable
	m.mu.Unlock()
	return conn.call(ctx, live, inv, timeout, readAvailable)
}

func findCatalogTool(catalog []Tool, name string) (Tool, bool) {
	for _, tool := range catalog {
		if tool.Name == name {
			return tool, true
		}
	}
	return Tool{}, false
}

func callError(language, class string, tool Tool) tools.Result {
	return failedCallResult(resultText(language, "call.unavailable", tool.Server, tool.RawName, class))
}

func failedCallResult(text string) tools.Result {
	return tools.Result{IsError: true, Content: []tools.Block{{Type: "text", Text: text}}}
}

func (c *connection) call(parent context.Context, tool Tool, inv tools.Invocation, timeout time.Duration, readAvailable bool) tools.Result {
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	hard := timeout * 10
	callCtx, cancel := context.WithTimeout(parent, hard)
	defer cancel()
	stopConn := context.AfterFunc(c.ctx, func() {
		if !c.sessionEnded.Load() {
			cancel()
		}
	})
	defer stopConn()

	state := &callState{token: fmt.Sprintf("psi-%d-%d", c.epoch, c.manager.callSeq.Add(1)), timeout: timeout}
	state.timer = time.AfterFunc(timeout, func() {
		state.idle.Store(true)
		cancel()
	})
	defer state.retire()

	obs := newRequestObservation("tools/call")
	callCtx = withRequestObservation(callCtx, obs)
	defer obs.finish()

	if err := c.acquire(callCtx); err != nil {
		return c.admissionFailure(inv.Language, tool, parent)
	}
	defer c.release()
	if state.idle.Load() || callCtx.Err() != nil {
		return c.admissionFailure(inv.Language, tool, parent)
	}
	// Recheck the live route after admission so a queued call cannot reach a
	// replacement connection or a newly hidden tool.
	if !c.manager.routeLive(tool, c) {
		return callError(inv.Language, "stale", tool)
	}
	c.registerToken(state)
	defer c.retireToken(state)
	params := &sdk.CallToolParams{Name: tool.RawName, Arguments: inv.Arguments}
	params.SetProgressToken(state.token)
	result, err := c.session.CallTool(callCtx, params)
	if err != nil {
		return c.callFailure(inv.Language, tool, err, state, callCtx, parent)
	}
	return Convert(result, ConvertOptions{Server: tool.Server, Tool: tool.RawName, ReadAvailable: readAvailable, Language: inv.Language})
}

func (m *Manager) routeLive(tool Tool, conn *connection) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.servers[tool.Server]
	if m.stopped || state == nil || state.conn != conn || state.epoch != tool.Epoch ||
		state.status != serverStateReady || conn.retired.Load() || conn.closing.Load() || !m.policyAllows(state.cfg) {
		return false
	}
	live, ok := findCatalogTool(conn.catalog, tool.Name)
	_, published := m.snapshot.Load().Find(tool.Name)
	return published && ok && declared(live) && live.RawName == tool.RawName
}

// Admission can end because of the caller, a timeout, or connection withdrawal.
// None of these paths has sent a request to the server.
func (c *connection) admissionFailure(language string, tool Tool, parent context.Context) tools.Result {
	if errors.Is(parent.Err(), context.Canceled) {
		return failedCallResult(resultText(language, "call.cancelled", tool.Server, tool.RawName))
	}
	if parent.Err() == nil && c.ctx.Err() != nil {
		return callError(language, "stale", tool)
	}
	return failedCallResult(timeoutMessage(language, tool, resultText(language, "call.admission")))
}

func timeoutMessage(language string, tool Tool, phase string) string {
	return resultText(language, "call.timeout", tool.Server, tool.RawName, phase)
}

func (c *connection) callFailure(language string, tool Tool, err error, state *callState, ctx, parent context.Context) tools.Result {
	class := c.latchedClass()
	if obs := requestObservationFrom(ctx); obs != nil {
		class, _ = obs.snapshot()
	}
	if class == "session-lost" {
		go c.manager.connectionLost(c, &ConfigError{Class: class, Message: "session lost"})
	}
	if class != "" {
		text := resultText(language, "call.failed", tool.Server, tool.RawName, class)
		switch class {
		case "session-lost", "server", "timeout", "rate-limit", "limit":
			text += resultText(language, "call.uncertain")
		}
		return failedCallResult(text)
	}
	// Unlike an admission timeout, a timeout after dispatch does not
	// establish whether the server applied the operation.
	idle := state.idle.Load()
	if idle || errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		phase := resultText(language, "call.deadline")
		if idle {
			phase = resultText(language, "call.progress")
		}
		return failedCallResult(timeoutMessage(language, tool, phase) + resultText(language, "call.uncertain"))
	}
	// Connection loss also cancels ctx. Only cancellation of the calling
	// turn means the user or run cancelled this tool rather than losing it.
	if errors.Is(parent.Err(), context.Canceled) {
		return failedCallResult(resultText(language, "call.cancelled", tool.Server, tool.RawName))
	}
	return failedCallResult(resultText(language, "call.failed-detail", tool.Server, tool.RawName, safeErrorText(err)) + resultText(language, "call.uncertain"))
}

func safeErrorText(err error) string {
	if err == nil {
		return "unknown error"
	}
	var le *limitError
	if errors.As(err, &le) {
		return le.Error()
	}
	var ce *ConfigError
	if errors.As(err, &ce) {
		return ce.Error()
	}
	if errors.Is(err, sdk.ErrConnectionClosed) {
		return "connection closed"
	}
	return "request failed"
}

func (c *connection) acquire(ctx context.Context) error {
	select {
	case c.permits <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	case <-c.ctx.Done():
		return context.Canceled
	}
	select {
	case c.manager.callSlot <- struct{}{}:
		return nil
	case <-ctx.Done():
		<-c.permits
		return ctx.Err()
	case <-c.ctx.Done():
		<-c.permits
		return context.Canceled
	}
}

func (c *connection) release() {
	select {
	case <-c.manager.callSlot:
	default:
	}
	select {
	case <-c.permits:
	default:
	}
}

func (c *connection) registerToken(state *callState) {
	c.mu.Lock()
	c.tokens[state.token] = state
	c.mu.Unlock()
}

func (c *connection) retireToken(state *callState) {
	c.mu.Lock()
	delete(c.tokens, state.token)
	c.mu.Unlock()
	state.retire()
}

func (c *connection) noteProgress(token any, progress float64) {
	if math.IsNaN(progress) || math.IsInf(progress, 0) {
		return
	}
	key, ok := token.(string)
	if !ok {
		return
	}
	c.mu.Lock()
	state := c.tokens[key]
	c.mu.Unlock()
	if state != nil {
		state.advanceProgress(progress)
	}
}

func (c *connection) closeAsync() {
	c.manager.mu.Lock()
	c.closeAsyncLocked()
	c.manager.mu.Unlock()
}

func (c *connection) closeAsyncLocked() {
	if c.closed.Swap(true) {
		return
	}
	if c.setupDisarm != nil {
		c.setupDisarm()
		c.setupDisarm = nil
	}
	c.cancel()
	c.manager.pending++
	go func() {
		defer c.manager.workerDone()
		_ = c.session.Close()
		if c.closeIdleConnections != nil {
			c.closeIdleConnections()
		}
	}()
}

type transientError struct{ err error }

func (e *transientError) Error() string {
	return "transient MCP transport error"
}

func (e *transientError) Unwrap() error { return e.err }

func retryableSetup(err error) bool {
	if err == nil {
		return false
	}
	var transient *transientError
	if errors.As(err, &transient) {
		return true
	}
	var ce *ConfigError
	if errors.As(err, &ce) {
		switch ce.Class {
		case "timeout", "rate-limit", "server", "session-lost":
			return true
		default:
			return false
		}
	}
	var le *limitError
	if errors.As(err, &le) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return errors.Is(err, context.DeadlineExceeded)
	}
	if errors.Is(err, sdk.ErrConnectionClosed) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return netErr.Timeout() || netErr.Temporary()
	}
	var statusErr *StatusError
	if errors.As(err, &statusErr) {
		return statusErr.Retryable
	}
	return false
}

// String makes a snapshot safe to print in a diagnostic.
func (s *Snapshot) String() string {
	var b bytes.Buffer
	for _, server := range s.Servers {
		fmt.Fprintf(&b, "%s %s %s %d/%d\n", server.Name, server.Transport, server.State, server.Exposed, server.Discovered)
	}
	return b.String()
}
