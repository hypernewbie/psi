package pibridge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	mrand "math/rand/v2"
	"net"
	"os"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/hypernewbie/psi/internal/attachments"
	pibridgepb "github.com/hypernewbie/psi/internal/pibridge/pb"
)

// Environment keys provided by Phi at spawn time. They are read once and
// cleared so child processes never inherit the token.
const (
	envEndpoint       = "PHI_PI_BRIDGE_ENDPOINT"
	envPaneID         = "PHI_PI_BRIDGE_PANE_ID"
	envProcessID      = "PHI_PI_BRIDGE_PROCESS_ID"
	envToken          = "PHI_PI_BRIDGE_TOKEN"
	envAttachmentRoot = "PHI_PI_ATTACHMENT_ROOT"

	metadataToken   = "phi-pi-token"
	metadataPane    = "phi-pi-pane"
	metadataProcess = "phi-pi-process"
)

const (
	protocolVersion = 1
	capLifecycle    = "pi.lifecycle.v1"
	capState        = "pi.state.v2"
	capModels       = "pi.models.v1"
	capThinking     = "pi.thinking.v1"
	capHistory      = "pi.history.v1"
	capContext      = "pi.context.v1"
	capSkills       = "pi.skills.v1"
	capTranscript   = "pi.transcript-search.v2"
	capCompact      = "pi.compact.v1"
	capCompactV2    = "pi.compact.v2"
	capReload       = "pi.reload.v1"
	capSyncboard    = "pi.syncboard.v1"
	capAttachments  = "pi.attachments.v3"
	capFastMode     = "psi.fast-mode.v1"

	// attachDeadline must stay below Phi's own 5s hello deadline: that status
	// is terminal, so the local timeout has to fire first for the retry to
	// happen at all. It bounds the first write and the Accepted wait together.
	attachDeadline = 4 * time.Second
	minBackoff     = 250 * time.Millisecond
	maxBackoff     = 5 * time.Second

	// writeDeadline bounds one blocked stream write. A local stall is a
	// transport fault, not Phi's terminal verdict, so the stream is dropped
	// and reconnected instead of stopping the bridge.
	writeDeadline = 5 * time.Second

	// pendingLimit bounds lifecycle edges queued while no stream is up.
	pendingLimit = 128
	// recvQueue bounds messages buffered between the reader and the owner.
	recvQueue = 16
	// requestQueue bounds capability requests waiting for the host loop. A
	// full queue refuses that request; it never blocks the stream.
	requestQueue = 16
)

// baseCapabilities is advertised by every bridge client. Attachments are added
// per client only when Phi's handoff root opens safely; a capability is listed
// only once its handler answers every host path.
var baseCapabilities = []string{capLifecycle, capState, capModels, capThinking, capHistory, capContext, capSkills, capTranscript, capCompact, capCompactV2, capSyncboard, capReload, capFastMode}

var (
	errAcceptTimeout = errors.New("pibridge: attach not accepted")
	errProtocol      = errors.New("pibridge: protocol error")
	errNotReady      = errors.New("pibridge: session identity not ready")
	errRegeneration  = errors.New("pibridge: runtime generation changed")
	errWriteTimeout  = errors.New("pibridge: stream write blocked")
)

// Outcome is the logical run outcome at settlement.
type Outcome uint8

const (
	OutcomeUnspecified Outcome = iota
	OutcomeCompleted
	OutcomeError
	OutcomeAborted
)

func (o Outcome) proto() pibridgepb.RunOutcome {
	switch o {
	case OutcomeCompleted:
		return pibridgepb.RunOutcome_RUN_OUTCOME_COMPLETED
	case OutcomeError:
		return pibridgepb.RunOutcome_RUN_OUTCOME_ERROR
	case OutcomeAborted:
		return pibridgepb.RunOutcome_RUN_OUTCOME_ABORTED
	default:
		return pibridgepb.RunOutcome_RUN_OUTCOME_UNSPECIFIED
	}
}

// Snapshot is the identity the host publishes. The client owns the runtime
// id, the running state, and the snapshot revision.
type Snapshot struct {
	Generation uint64
	SessionID  string
	LeafID     string
	Provider   string
	Model      string
	Thinking   string

	// Fast mode state: ServiceTier carries the stored session setting ("fast"
	// or "") so a toggle stays accurate across model switches;
	// ServiceTierApplies reports whether the active model takes the tier.
	ServiceTier           string
	ServiceTierApplies    bool
	HasServiceTierApplies bool

	// Context telemetry is a point-in-time estimate. Presence is explicit:
	// an absent token count is unknown, never zero. A known window stays
	// present while the tokens are still unknown.
	ContextTokens    float64
	HasContextTokens bool
	ContextWindow    float64
	HasContextWindow bool

	// Compact readiness is copied host state. Absence means unavailable,
	// never idle.
	Compact    CompactReadiness
	HasCompact bool

	// Reload readiness is copied host state. Absence means unavailable,
	// never idle.
	Reload    ReloadReadiness
	HasReload bool

	// Attachment readiness is copied host state. Absence means the capability
	// is unavailable, never idle.
	Attachment    AttachmentReadiness
	HasAttachment bool
}

// AttachmentReadiness is one sampled view of attachment admission state.
// Image availability is present only when the live model is known.
type AttachmentReadiness struct {
	Idle              bool
	HasPending        bool
	CompactionActive  bool
	BridgePending     bool
	ImageAvailable    bool
	HasImageAvailable bool
}

// CompactReadiness is one sampled view of compaction admission state.
type CompactReadiness struct {
	Idle       bool
	HasPending bool
	Active     bool
	Pending    bool
}

type edge struct {
	seq     uint64
	runID   uint64
	settled bool
	outcome pibridgepb.RunOutcome
}

type fastDowngrade struct {
	seq   uint64
	runID uint64
}

// Client publishes one pane's lifecycle and state to Phi. Every exported
// method is nil-receiver safe.
type Client struct {
	endpoint  string
	paneID    string
	processID string
	token     string
	runtimeID string

	startMu sync.Mutex
	started bool
	cancel  context.CancelFunc
	done    chan struct{}

	mu                    sync.Mutex
	snap                  Snapshot
	rev                   uint64
	dirty                 bool
	running               bool
	runID                 uint64
	jrn                   journal
	pending               []edge
	fastDowngradeSeq      uint64
	pendingFastDowngrades []fastDowngrade
	wake                  chan struct{}
	// requests carries capability requests to the host loop. It exists for
	// the lifetime of the client so a host select arm never sees it appear.
	requests chan Request

	// offered is this client's immutable Hello capability list. The handoff
	// root is retained only while the capability is offered.
	offered []string
	root    *attachments.Root

	// caps is the last negotiated set. It is only valid on a live
	// stream: the run loop clears it when the stream dies.
	capsMu sync.RWMutex
	caps   map[string]bool
	// sbSeq allocates reverse-direction call ids; sbWaiters correlates
	// responses; sbQueue holds calls the next flush writes.
	sbMu      sync.Mutex
	sbSeq     uint64
	sbWaiters map[string]chan sbDelivery
	sbQueue   []sbQueued
}

// FromEnv builds a client when Phi provisioned this process. It returns nil
// when the environment is absent, partial, or not an endpoint Phi created:
// a Unix socket path, or a local phi-pi- named pipe on Windows.
// All five keys are cleared before returning; the attachment root is retained
// only when it opens safely.
func FromEnv(initial Snapshot) *Client {
	endpoint := os.Getenv(envEndpoint)
	paneID := os.Getenv(envPaneID)
	processID := os.Getenv(envProcessID)
	token := os.Getenv(envToken)
	attachmentRoot := os.Getenv(envAttachmentRoot)
	for _, key := range []string{envEndpoint, envPaneID, envProcessID, envToken, envAttachmentRoot} {
		_ = os.Unsetenv(key)
	}
	if endpoint == "" || paneID == "" || processID == "" || token == "" {
		return nil
	}
	// Only endpoints Phi itself creates are legitimate, so a stray value can
	// never send the token off-host.
	if _, _, ok := parseEndpoint(endpoint); !ok {
		return nil
	}
	c := &Client{
		endpoint:  endpoint,
		paneID:    paneID,
		processID: processID,
		token:     token,
		runtimeID: newRuntimeID(),
		snap:      initial,
		wake:      make(chan struct{}, 1),
		requests:  make(chan Request, requestQueue),
		offered:   append([]string(nil), baseCapabilities...),
	}
	if attachmentRoot != "" {
		if root, err := attachments.Open(attachmentRoot); err == nil {
			c.root = root
			c.offered = append(c.offered, capAttachments)
		}
	}
	return c
}

func newRuntimeID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())
	}
	return hex.EncodeToString(buf[:])
}

// Start launches the only goroutine. It is safe to call once; later calls
// do nothing. Call Close to stop it.
func (c *Client) Start() {
	if c == nil {
		return
	}
	c.startMu.Lock()
	defer c.startMu.Unlock()
	if c.started {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.started = true
	c.cancel = cancel
	c.done = make(chan struct{})
	go c.run(ctx)
}

// Close cancels the stream and waits for the goroutine, then releases the
// handoff root. It is idempotent and safe when Start was never called.
func (c *Client) Close() {
	if c == nil {
		return
	}
	c.startMu.Lock()
	cancel, done := c.cancel, c.done
	c.startMu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	c.startMu.Lock()
	root := c.root
	c.root = nil
	c.startMu.Unlock()
	if root != nil {
		_ = root.Close()
	}
}

// AttachmentRoot is the retained handoff directory, nil when the capability
// was not offered. A late call after Close returns nil.
func (c *Client) AttachmentRoot() *attachments.Root {
	if c == nil {
		return nil
	}
	c.startMu.Lock()
	defer c.startMu.Unlock()
	return c.root
}

// AttachmentsAvailable reports whether this client offered the capability.
func (c *Client) AttachmentsAvailable() bool {
	if c == nil {
		return false
	}
	c.startMu.Lock()
	defer c.startMu.Unlock()
	return c.root != nil
}

// Sync publishes identity changes. Unchanged snapshots are dropped here so
// the host may call it every frame.
func (c *Client) Sync(s Snapshot) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.snap == s {
		c.mu.Unlock()
		return
	}
	if s.Generation != c.snap.Generation {
		// A new generation is a new runtime on Phi's side: it resets its
		// journal, so ours starts clean too. Queued edges belong to the
		// old runtime and must not land on the new stream, where their
		// sequences would be ahead of the fresh journal.
		c.jrn.reset()
		c.running = false
		c.pending = nil
		c.fastDowngradeSeq = 0
		c.pendingFastDowngrades = nil
		c.runtimeID = newRuntimeID()
	}
	c.snap = s
	c.rev++
	c.dirty = true
	c.mu.Unlock()
	c.poke()
}

// RunStarted opens a logical run. A second call before settlement keeps the
// current run id: retries and queued continuations belong to the same run.
func (c *Client) RunStarted() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if !c.running {
		c.running = true
		c.runID++
		rec := c.jrn.open(c.runID)
		c.pushEdge(edge{seq: rec.EventSequence, runID: c.runID})
		c.rev++
		c.dirty = true
	}
	c.mu.Unlock()
	c.poke()
}

// RunSettled closes the logical run. It is ignored when no run is open or
// when the run already settled.
func (c *Client) RunSettled(outcome Outcome) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.running {
		c.running = false
		rec := c.jrn.settle(c.runID, outcome.proto())
		c.pushEdge(edge{seq: rec.EventSequence, runID: c.runID, settled: true, outcome: outcome.proto()})
		c.rev++
		c.dirty = true
	}
	c.mu.Unlock()
	c.poke()
}

// FastModeDowngraded reports that the provider served a Fast-mode request at
// the standard tier. Each call allocates a monotonic per-generation sequence so
// Phi surfaces the warning once; peers that did not negotiate psi.fast-mode.v1
// never receive the frame.
func (c *Client) FastModeDowngraded() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.fastDowngradeSeq++
	if len(c.pendingFastDowngrades) == pendingLimit {
		c.pendingFastDowngrades = c.pendingFastDowngrades[1:]
	}
	c.pendingFastDowngrades = append(c.pendingFastDowngrades, fastDowngrade{
		seq:   c.fastDowngradeSeq,
		runID: c.runID,
	})
	c.mu.Unlock()
	c.poke()
}

func (c *Client) pushEdge(e edge) {
	if len(c.pending) == pendingLimit {
		c.pending = c.pending[1:]
	}
	c.pending = append(c.pending, e)
}

func (c *Client) poke() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *Client) run(ctx context.Context) {
	defer close(c.done)
	backoff := minBackoff
	for {
		served, err := c.runOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if served {
			backoff = minBackoff
		}
		if errors.Is(err, errRegeneration) {
			continue
		}
		if !retryable(err) {
			return
		}
		if !sleep(ctx, jitter(backoff)) {
			return
		}
		if backoff < maxBackoff {
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// jitter returns d plus up to 20 percent, never less.
func jitter(d time.Duration) time.Duration {
	return d + time.Duration(mrand.Int64N(int64(d)/5+1))
}

func retryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errProtocol) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, errAcceptTimeout) || errors.Is(err, errNotReady) || errors.Is(err, errWriteTimeout) {
		return true
	}
	switch status.Code(err) {
	case codes.Unavailable, codes.ResourceExhausted, codes.Internal, codes.Unknown:
		return true
	}
	return false
}

// runOnce dials, performs the Hello handshake, and serves until the stream
// ends. It never sleeps; the caller owns backoff. served reports whether Phi
// accepted this attempt, so a fresh failure after a healthy stream starts
// again from the minimum delay.
func (c *Client) runOnce(parent context.Context) (served bool, err error) {
	hello, gen, runtimeID, ok := c.hello()
	if !ok {
		return false, errNotReady
	}
	// The target string is opaque once a custom dialer owns the transport:
	// passthrough keeps it honest while dialEndpoint routes the provisioned
	// endpoint to a Unix socket or, on Windows, a local named pipe.
	conn, err := grpc.NewClient("passthrough:///bridge",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return dialEndpoint(ctx, c.endpoint)
		}))
	if err != nil {
		return false, err
	}
	defer conn.Close()

	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx,
		metadataToken, c.token,
		metadataPane, c.paneID,
		metadataProcess, c.processID,
	)
	stream, err := pibridgepb.NewIntegrationClient(conn).Connect(ctx)
	if err != nil {
		return false, err
	}
	deadline := time.Now().Add(attachDeadline)
	if err := sendHello(ctx, cancel, stream, hello, writeBudget(deadline)); err != nil {
		return false, err
	}

	msgs := make(chan *pibridgepb.PhiToPi, recvQueue)
	recvErr := make(chan error, 1)
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			msg, err := stream.Recv()
			if err != nil {
				select {
				case recvErr <- err:
				default:
				}
				return
			}
			select {
			case msgs <- msg:
			case <-done:
				return
			case <-ctx.Done():
				return
			}
		}
	}()

	caps, err := c.awaitAccepted(ctx, msgs, recvErr, gen, runtimeID, deadline)
	if err != nil {
		return false, err
	}
	served = true
	// The negotiated set dies with this stream: waiters queued on it fail
	// instead of leaking onto the next handshake.
	c.setCaps(caps)
	defer c.dropCaps()
	c.dropReplayed(hello.GetHello().GetJournalLastSequence())
	if err := c.flush(stream, gen); err != nil {
		return served, err
	}
	// Replies are bounded here, never on the host loop: Phi may stop reading
	// while the host still has work to answer.
	out := newOutbox()
	defer out.close()
	for {
		select {
		case <-ctx.Done():
			return served, ctx.Err()
		case err := <-recvErr:
			return served, err
		case msg := <-msgs:
			if !c.validEnvelope(msg, gen) {
				return served, fmt.Errorf("%w: message identity does not match this stream", errProtocol)
			}
			if payload, ok := msg.Payload.(*pibridgepb.PhiToPi_ProtocolError); ok {
				return served, fmt.Errorf("%w: %s", errProtocol, payload.ProtocolError.GetSafeMessage())
			}
			if res, ok := msg.Payload.(*pibridgepb.PhiToPi_SyncboardResponse); ok {
				c.resolveSyncboard(res.SyncboardResponse)
				continue
			}
			req, ok := c.dispatch(msg, ctx, out, gen)
			if !ok {
				continue
			}
			if !caps[capabilityOf(req.kind)] {
				req.ReplyUnavailable()
				continue
			}
			if req.kind == RequestCompact {
				req.compactV2 = caps[capCompactV2]
				switch {
				case len(req.compactInstructions) > maxCompactInstructionBytes:
					req.ReplyCompact(CompactRefused, "unavailable")
					continue
				case req.compactV2 && req.compactRunID == nil:
					// A v2 compact must carry the run id from the same
					// snapshot; absence is unavailable, never bare compact.
					req.ReplyCompact(CompactRefused, "unavailable")
					continue
				case !req.compactV2 && (req.compactInstructions != "" || req.compactRunID != nil):
					// Never let a v1 peer silently ignore v2 fields.
					req.ReplyCompact(CompactRefused, "unavailable")
					continue
				}
			}
			select {
			case c.requests <- req:
			default:
				req.ReplyUnavailable()
			}
		case frame := <-out.ch:
			out.sent(frame)
			// Lifecycle edges go first: optional replies must never delay
			// a settlement or evict a journal record.
			if err := c.flush(stream, gen); err != nil {
				return served, err
			}
			if err := sendFrame(ctx, cancel, stream, frame, writeBudget(time.Time{})); err != nil {
				return served, err
			}
		case <-c.wake:
			if err := c.flush(stream, gen); err != nil {
				return served, err
			}
		}
	}
}

// sendFrame writes one message under a local deadline. A blocked write
// cancels the stream context, which unblocks the sender; the buffered result
// channel means that goroutine cannot outlive the stream's own error.
func sendFrame(ctx context.Context, cancel context.CancelFunc, stream pibridgepb.Integration_ConnectClient, msg *pibridgepb.PiToPhi, wait time.Duration) error {
	if wait <= 0 {
		return errWriteTimeout
	}
	errc := make(chan error, 1)
	go func() { errc <- stream.Send(msg) }()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		cancel()
		return errWriteTimeout
	}
}

// sendHello writes the Hello frame. A stream that ends during the write
// reports io.EOF, and the status that ended it comes from the next read.
// Without that status, a rejection looks like a transport failure and the
// client keeps reconnecting to a peer that will reject it again.
func sendHello(ctx context.Context, cancel context.CancelFunc, stream pibridgepb.Integration_ConnectClient, hello *pibridgepb.PiToPhi, wait time.Duration) error {
	err := sendFrame(ctx, cancel, stream, hello, wait)
	if err == nil || !errors.Is(err, io.EOF) {
		return err
	}
	if statusErr := streamStatus(ctx, stream); statusErr != nil {
		return statusErr
	}
	return err
}

// streamStatus reads the status that ended the stream. The read is bounded
// by the stream context, so a stream that is still open does not hold the
// caller.
func streamStatus(ctx context.Context, stream pibridgepb.Integration_ConnectClient) error {
	errc := make(chan error, 1)
	go func() {
		_, err := stream.Recv()
		errc <- err
	}()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// writeBudget caps one write by the remaining attach budget, so the first
// Hello write and the Accepted wait together stay inside attachDeadline.
func writeBudget(deadline time.Time) time.Duration {
	if deadline.IsZero() {
		return writeDeadline
	}
	remaining := time.Until(deadline)
	if remaining < writeDeadline {
		return remaining
	}
	return writeDeadline
}

// validEnvelope rejects a message that does not belong to this stream. A
// mismatch is a protocol fault, never a request for another pane.
func (c *Client) validEnvelope(msg *pibridgepb.PhiToPi, gen uint64) bool {
	return msg.GetPaneId() == c.paneID &&
		msg.GetProcessId() == c.processID &&
		msg.GetRuntimeGeneration() == gen
}

func capabilityOf(kind string) string {
	switch kind {
	case RequestModels, RequestSetModel:
		return capModels
	case RequestThinking, RequestSetThinking:
		return capThinking
	case RequestHistory:
		return capHistory
	case RequestSkills, RequestInvokeSkill:
		return capSkills
	case RequestTranscript:
		return capTranscript
	case RequestCompact:
		return capCompact
	case RequestReload:
		return capReload
	case RequestState:
		return capState
	case RequestAttachment:
		return capAttachments
	case RequestSetFastMode:
		return capFastMode
	}
	return ""
}

// awaitAccepted checks the handshake against what this attempt offered. Phi
// may accept a subset of the offered capabilities, but it cannot accept a
// different runtime or a capability we never offered.
func (c *Client) awaitAccepted(ctx context.Context, msgs <-chan *pibridgepb.PhiToPi, recvErr <-chan error, gen uint64, runtimeID string, deadline time.Time) (map[string]bool, error) {
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	offered := map[string]bool{}
	for _, name := range c.offered {
		offered[name] = true
	}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return nil, errAcceptTimeout
		case err := <-recvErr:
			return nil, err
		case msg := <-msgs:
			switch payload := msg.Payload.(type) {
			case *pibridgepb.PhiToPi_Accepted:
				accepted := payload.Accepted
				if accepted.GetProtocolVersion() != protocolVersion ||
					accepted.GetRuntimeId() != runtimeID ||
					accepted.GetRuntimeGeneration() != gen ||
					msg.GetPaneId() != c.paneID ||
					msg.GetProcessId() != c.processID {
					return nil, fmt.Errorf("%w: unexpected accepted identity", errProtocol)
				}
				caps := map[string]bool{}
				for _, name := range accepted.GetCapabilities() {
					if offered[name] {
						caps[name] = true
					}
				}
				return caps, nil
			case *pibridgepb.PhiToPi_ProtocolError:
				return nil, fmt.Errorf("%w: %s", errProtocol, payload.ProtocolError.GetSafeMessage())
			}
		}
	}
}

// hello builds the attach message and the identity it binds.
func (c *Client) hello() (*pibridgepb.PiToPhi, uint64, string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.snap.SessionID == "" {
		return nil, 0, "", false
	}
	gen := c.snap.Generation
	runtimeID := c.runtimeID
	snap := c.snapshotLocked("")
	first, last := c.jrn.bounds()
	hello := &pibridgepb.Hello{
		ProtocolVersion:      protocolVersion,
		SessionId:            c.snap.SessionID,
		RuntimeId:            runtimeID,
		Capabilities:         append([]string(nil), c.offered...),
		CurrentState:         snap,
		JournalFirstSequence: first,
		JournalLastSequence:  last,
	}
	return &pibridgepb.PiToPhi{
		PaneId:            c.paneID,
		ProcessId:         c.processID,
		RuntimeGeneration: gen,
		Payload:           &pibridgepb.PiToPhi_Hello{Hello: hello},
	}, gen, runtimeID, true
}

func (c *Client) snapshotLocked(requestID string) *pibridgepb.StateSnapshot {
	state := pibridgepb.LogicalState_LOGICAL_STATE_IDLE
	if c.running {
		state = pibridgepb.LogicalState_LOGICAL_STATE_RUNNING
	}
	snap := &pibridgepb.StateSnapshot{
		State:         state,
		SessionId:     c.snap.SessionID,
		LeafId:        c.snap.LeafID,
		Journal:       c.jrn.snapshot(),
		JournalGap:    c.jrn.gap,
		StateRevision: c.rev,
		ThinkingLevel: c.snap.Thinking,
		RequestId:     requestID,
		ServiceTier:   c.snap.ServiceTier,
	}
	if c.snap.HasServiceTierApplies {
		snap.ServiceTierApplies = proto.Bool(c.snap.ServiceTierApplies)
	}
	if c.snap.Provider != "" || c.snap.Model != "" {
		snap.Model = &pibridgepb.ModelSnapshot{Provider: c.snap.Provider, Model: c.snap.Model}
	}
	if c.snap.HasContextTokens {
		if c.snap.HasContextWindow {
			snap.ContextUsage = &pibridgepb.ContextUsageSnapshot{
				Tokens:        proto.Float64(c.snap.ContextTokens),
				ContextWindow: proto.Float64(c.snap.ContextWindow),
			}
			if c.snap.ContextWindow > 0 {
				snap.ContextUsage.Percent = proto.Float64(100 * c.snap.ContextTokens / c.snap.ContextWindow)
			}
		} else {
			snap.ContextUsage = &pibridgepb.ContextUsageSnapshot{Tokens: proto.Float64(c.snap.ContextTokens)}
		}
	} else if c.snap.HasContextWindow {
		snap.ContextUsage = &pibridgepb.ContextUsageSnapshot{ContextWindow: proto.Float64(c.snap.ContextWindow)}
	}
	if c.snap.HasCompact {
		snap.CompactReadiness = &pibridgepb.CompactReadiness{
			Idle:               c.snap.Compact.Idle,
			HasPendingMessages: c.snap.Compact.HasPending,
			CompactionActive:   c.snap.Compact.Active,
			BridgePending:      c.snap.Compact.Pending,
		}
	}
	if c.snap.HasReload {
		ready := &pibridgepb.ReloadReadiness{
			Idle:               c.snap.Reload.Idle,
			HasPendingMessages: c.snap.Reload.HasPending,
			CompactionActive:   c.snap.Reload.CompactActive,
			CompactPending:     c.snap.Reload.CompactPending,
			ReloadPending:      c.snap.Reload.ReloadPending,
		}
		if c.snap.Reload.HasRunID {
			ready.RunId = proto.Uint64(c.snap.Reload.RunID)
		}
		if c.snap.Reload.HasContextRev {
			ready.ContextRevision = proto.Uint64(c.snap.Reload.ContextRev)
		}
		if c.snap.Reload.HasHighWater {
			ready.HighWater = proto.Uint64(c.snap.Reload.HighWater)
		}
		snap.ReloadReadiness = ready
	}
	if c.snap.HasAttachment {
		ready := &pibridgepb.AttachmentReadiness{
			Idle:               c.snap.Attachment.Idle,
			HasPendingMessages: c.snap.Attachment.HasPending,
			CompactionActive:   c.snap.Attachment.CompactionActive,
			BridgePending:      c.snap.Attachment.BridgePending,
		}
		if c.snap.Attachment.HasImageAvailable {
			ready.ImageAvailable = proto.Bool(c.snap.Attachment.ImageAvailable)
		}
		snap.AttachmentReadiness = ready
	}
	return snap
}

// RunID returns the current logical run counter. It is nil-receiver safe
// and reports zero before the first run.
func (c *Client) RunID() uint64 {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.runID
}

func (c *Client) stateMessage(requestID string, gen uint64) *pibridgepb.PiToPhi {
	c.mu.Lock()
	snap := c.snapshotLocked(requestID)
	c.mu.Unlock()
	return &pibridgepb.PiToPhi{
		PaneId:            c.paneID,
		ProcessId:         c.processID,
		RuntimeGeneration: gen,
		Payload:           &pibridgepb.PiToPhi_StateSnapshot{StateSnapshot: snap},
	}
}

// dropReplayed discards queued edges the attach message already carried, so
// a reconnect publishes each sequence once. last is the bound in that Hello,
// not the current journal: an edge created while the stream attached is not
// in it and must still be sent. Older dropped edges stay queued; Phi ignores
// them by sequence.
func (c *Client) dropReplayed(last uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	i := 0
	for i < len(c.pending) && c.pending[i].seq <= last {
		i++
	}
	if i > 0 {
		c.pending = c.pending[i:]
	}
}

// flush sends queued edges, then the current snapshot when it changed. It
// stops early when the host's generation moved on.
func (c *Client) flush(stream pibridgepb.Integration_ConnectClient, gen uint64) error {
	for {
		c.mu.Lock()
		if len(c.pending) == 0 && len(c.pendingFastDowngrades) == 0 && !c.dirty {
			c.mu.Unlock()
			// Reverse-direction calls ride the same flush: with no edges
			// pending they go out at once instead of waiting for the
			// next snapshot change.
			queued := c.takeSyncboard()
			if len(queued) == 0 {
				return nil
			}
			for _, q := range queued {
				if err := stream.Send(c.syncboardMessage(q, gen)); err != nil {
					return err
				}
			}
			continue
		}
		edges := c.pending
		c.pending = nil
		downgrades := c.pendingFastDowngrades
		c.pendingFastDowngrades = nil
		rev := c.rev
		if c.snap.Generation != gen {
			// The generation moved under us: anything queued after Sync
			// belongs to the new generation, so restore it before reattaching.
			c.pending = append(edges, c.pending...)
			c.pendingFastDowngrades = append(downgrades, c.pendingFastDowngrades...)
			c.mu.Unlock()
			return errRegeneration
		}
		var snap *pibridgepb.StateSnapshot
		if c.dirty {
			snap = c.snapshotLocked("")
		}
		c.mu.Unlock()

		for _, e := range edges {
			if err := stream.Send(c.edgeMessage(e, gen)); err != nil {
				return err
			}
		}
		if snap != nil {
			if err := stream.Send(&pibridgepb.PiToPhi{
				PaneId:            c.paneID,
				ProcessId:         c.processID,
				RuntimeGeneration: gen,
				Payload:           &pibridgepb.PiToPhi_StateSnapshot{StateSnapshot: snap},
			}); err != nil {
				return err
			}
		}
		if len(downgrades) > 0 && c.Accepted(capFastMode) {
			for _, d := range downgrades {
				if err := stream.Send(&pibridgepb.PiToPhi{
					PaneId:            c.paneID,
					ProcessId:         c.processID,
					RuntimeGeneration: gen,
					Payload: &pibridgepb.PiToPhi_FastModeDowngraded{
						FastModeDowngraded: &pibridgepb.FastModeDowngraded{
							Sequence: d.seq,
							RunId:    d.runID,
						},
					},
				}); err != nil {
					return err
				}
			}
		}

		c.mu.Lock()
		if c.rev == rev {
			c.dirty = false
		}
		c.mu.Unlock()
	}
}

func (c *Client) edgeMessage(e edge, gen uint64) *pibridgepb.PiToPhi {
	msg := &pibridgepb.PiToPhi{
		PaneId:            c.paneID,
		ProcessId:         c.processID,
		RuntimeGeneration: gen,
	}
	if e.settled {
		msg.Payload = &pibridgepb.PiToPhi_AgentSettled{AgentSettled: &pibridgepb.AgentSettled{
			EventSequence: e.seq,
			RunId:         e.runID,
			Outcome:       e.outcome,
		}}
		return msg
	}
	msg.Payload = &pibridgepb.PiToPhi_AgentStarted{AgentStarted: &pibridgepb.AgentStarted{
		EventSequence: e.seq,
		RunId:         e.runID,
	}}
	return msg
}
