// SPDX-License-Identifier: Apache-2.0

// Package gateway is the daemon half of the LLM gateway's server-side control
// plane (design 023): it reports governed spend to rysh-server, leases a slice
// of an org-wide allowance and enforces locally against that slice, and pulls
// central policy.
//
// THE ONE RULE THIS PACKAGE EXISTS TO OBEY
// ----------------------------------------
// The hot path never leaves the process. A per-request WAN call would put
// provider-latency-scale delay in front of every LLM request and turn a network
// blip into what looks like a provider outage (023 §4.2/G4). So:
//
//   - Allow() reads local numbers only. No I/O, no locks held across a call, no
//     blocking. Ever.
//   - Everything that talks to the network — usage flushes, lease renewals,
//     policy polls — runs on this package's own goroutine, off the request path.
//
// INERT BY DEFAULT
// ----------------
// Nothing here does anything unless BOTH `upstream.enabled` and the explicit
// `upstream.governance` opt-in are set. Enabled() is checked at every entry
// point, and TestLedgerClient_DisabledMakesNoNetworkCalls holds the line.
package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nats-io/nats.go"
	sharedmsg "github.com/rysh-ai/rysh-cli-shared/msg"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/limits"
	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// Flush thresholds (design 023 §4.4): every 10 s or 256 metered calls,
// whichever comes first, and on shutdown.
const (
	FlushInterval  = 10 * time.Second
	FlushMaxCalls  = 256
	httpTimeout    = 5 * time.Second
	policyPollFreq = 60 * time.Second
)

// Partition modes (design 023 §4.3).
const (
	PartitionLocal  = "local"  // fall back to the machine-local ceiling (default)
	PartitionStrict = "strict" // refuse
	PartitionOpen   = "open"   // allow
)

// rollupKey is the (tenant, day) the server table is keyed on.
// maxLabel bounds an agent/task label sent to the server (TC; client text).
const maxLabel = 64

// cutLabel cuts on a rune boundary at no more than maxLabel bytes (the
// server also cleans labels; a split rune there was refused before it did).
func cutLabel(s string) string {
	if len(s) <= maxLabel {
		return s
	}
	cut := maxLabel
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// rollupKey: one rollup per tenant, day and CF labels (agent, task, seat:
// TC's cost per agent, task and member).
type rollupKey struct {
	tenant string
	date   string
	agent  string
	task   string
	seat   string
}

// lease is one outstanding grant for a scope.
type lease struct {
	granted   int64 // tokens the server handed out
	spent     int64 // tokens consumed against this grant
	expires   time.Time
	remaining int64 // the scope's remaining allowance as of the grant, for sizing
	ceiling   int64 // 0 ⇒ unlimited
	// exhausted marks a scope the SERVER said is out of budget (granted 0).
	// That is a decision, not a partition, so it is not softened by the
	// partition mode.
	exhausted bool
	// spentSinceLease accumulates spend to reconcile on the next lease call
	// (023 §4.2: the renewal round trip carries it, so reconciliation costs no
	// extra request).
	spentSince int64
	renewing   bool
	// everGranted distinguishes "we have talked to the server about this scope"
	// from "we never have" — the first start / offline row of §4.3's matrix.
	everGranted bool

	// The workspace spend cap as of the last reply (root-order-044 #8), and
	// which limit refused when exhausted. Zero values: no cap / old server.
	refusal     string
	capMicroUSD int64
	capSpentUSD int64
	capPeriod   string
}

// LedgerClient owns all four flows in design 023 §4.1.
type LedgerClient struct {
	cfg      config.UpstreamConfig
	daemonID string
	pub      *msg.NATSPublisher

	// httpDo, publish and now are injectable so tests need neither a server, a
	// broker, nor a sleep.
	httpDo  func(*http.Request) (*http.Response, error)
	publish func(*sharedmsg.MsgGatewayUsageBatch) error
	now     func() time.Time

	mu      sync.Mutex
	pending map[rollupKey]*sharedmsg.GatewayUsageRollup
	calls   int64
	// unreportedMicroUSD is priced spend not yet carried on a lease call. The
	// spend cap is workspace-wide, so this is one counter, not one per scope.
	unreportedMicroUSD int64
	seq                int64
	upPub              *msg.NATSPublisher // GW-FWD: the upstream connection's publisher
	upConn             *nats.Conn         // and the connection, closed by Stop
	seqFile            string             // the last seq sent, kept across restarts ("" = none)
	leases             map[string]*lease

	// policy is the last-known-good central document (023 §4.7).
	policyETag string
	policyBody []byte
	policyAt   time.Time

	// policyHook, when set, is called with the body of a CHANGED central
	// policy document. It runs on this package's goroutine, so the callback
	// must not touch actor state directly — it is expected to hand the work to
	// the owning actor's mailbox.
	policyHook func([]byte)
	// policyApplied is the central policy version this daemon last applied
	// ("v<n>") or "failed"; sent on each policy pull (SC-E8 design §2.2 item 4).
	policyApplied string

	// T-1 usage history (ledger_history.go): the day-totals builder, the
	// admin's setting as last read, whether a full window went out since it
	// turned on, and the days queued for the next batch.
	historySource func(days int) []sharedmsg.GatewayModelDay
	historyOn     bool
	historySent   bool
	pendingDays   []sharedmsg.GatewayModelDay
	limitsSource  func() []sharedmsg.GatewayLimitReading // T3-6
	pendingLimits []sharedmsg.GatewayLimitReading
	machineKey    string
	// TEAM-INSIGHTS (ledger_insights.go): pane-active seconds per day and
	// merged-PR URL hashes, under the same switch as the days.
	activitySource  func(days int) []sharedmsg.GatewayActivityDay
	pendingActivity []sharedmsg.GatewayActivityDay
	pendingPRs      []sharedmsg.GatewayMergedPR
	// insightsDo is the manager page's upstream read (ledger_insights_fetch.go):
	// no redirects, no proxy from the environment.
	insightsDo func(*http.Request) (*http.Response, error)

	stop chan struct{}
	done chan struct{}
}

// SetPolicyHook installs the change callback. Call before Start.
func (c *LedgerClient) SetPolicyHook(fn func([]byte)) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.policyHook = fn
	c.mu.Unlock()
}

// New builds a client. It is safe to construct one even when governance is
// off — every method is a no-op then, which keeps the call sites free of
// conditionals.
func New(cfg config.UpstreamConfig, daemonID string, pub *msg.NATSPublisher) *LedgerClient {
	c := &LedgerClient{
		cfg:        cfg,
		daemonID:   daemonID,
		pub:        pub,
		httpDo:     keyHTTPClient().Do,
		insightsDo: insightsHTTPClient().Do,
		now:        time.Now,
		pending:    map[rollupKey]*sharedmsg.GatewayUsageRollup{},
		leases:     map[string]*lease{},
		stop:       make(chan struct{}),
		done:       make(chan struct{}),
	}
	c.publish = func(b *sharedmsg.MsgGatewayUsageBatch) error {
		c.mu.Lock()
		up := c.upPub
		c.mu.Unlock()
		if up == nil {
			return errNoPublisher
		}
		// GW-FWD: the server consumes batches from the upstream connection,
		// where the proxy's client ACL allows only "ws.<workspace-uuid>." —
		// so the subject is unprefixed, and a plain PUB (no headers).
		return up.Send(UpstreamUsageSubject(b.WorkspaceID), b)
	}
	return c
}

// UpstreamUsageSubject is the subject a batch is published on over the
// upstream connection: ws.<workspace-uuid>.gateway.usage, without the local
// session prefix (GW-FWD; server-core's contract).
func UpstreamUsageSubject(workspaceID string) string {
	return "ws." + workspaceID + ".gateway.usage"
}

// SetUpstream gives the client the upstream (server) connection its batches
// go out on, and the client owns it from then on: Stop closes it after the
// last flush (a connection that arrives after Stop is closed at once). Until
// it is set, a flush keeps its batch pending.
func (c *LedgerClient) SetUpstream(nc *nats.Conn) {
	if c == nil || nc == nil {
		return
	}
	select {
	case <-c.stop:
		nc.Close()
		return
	default:
	}
	c.mu.Lock()
	c.upPub = msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	c.upConn = nc
	c.mu.Unlock()
}

// SetSeqFile names the file that keeps this daemon's last sent seq across
// restarts (the rysh dir's gateway/seq-<daemon id>).
func (c *LedgerClient) SetSeqFile(path string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.seqFile = path
	c.mu.Unlock()
}

// SeqFileName is a daemon id made safe as a file name.
func SeqFileName(id string) string {
	var b strings.Builder
	for _, r := range id {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// readSeq is the stored high-water mark (0 when there is none).
func readSeq(path string) int64 {
	if path == "" {
		return 0
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// writeSeq stores seq as the high-water mark (temp file + rename, mode 0600).
func writeSeq(path string, seq int64) {
	if path == "" {
		return
	}
	if err := privfile.MkdirAllOwnerOnly(filepath.Dir(path)); err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strconv.FormatInt(seq, 10)+"\n"), 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

// Stopped is closed once Stop has been called (the dialler's cue to give up).
func (c *LedgerClient) Stopped() <-chan struct{} { return c.stop }

// pendingCount is how many rollups wait for the next flush.
func (c *LedgerClient) pendingCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pending)
}

// errNoPublisher keeps a batch pending rather than dropping it when the daemon
// has no upstream connection yet — the same path a publish failure takes.
var errNoPublisher = errors.New("gateway: no upstream connection yet")

// Enabled reports whether the control plane is active. Both switches must be
// on AND the connection details must be present: a half-configured upstream
// must not produce a client that fails a request per flush.
func (c *LedgerClient) Enabled() bool {
	if c == nil || !c.cfg.Enabled || !c.cfg.Governance {
		return false
	}
	return c.cfg.URL != "" && c.cfg.APIKey != "" && c.cfg.Workspace != ""
}

// partitionMode is the configured degradation, defaulting to local. An
// unrecognised value reads as local rather than as open: a typo in a config
// file must never be the thing that lifts a ceiling.
func (c *LedgerClient) partitionMode() string {
	switch strings.ToLower(strings.TrimSpace(c.cfg.GovernanceOnPartition)) {
	case PartitionStrict:
		return PartitionStrict
	case PartitionOpen:
		return PartitionOpen
	default:
		return PartitionLocal
	}
}

// Start runs the background loop: usage flushes, lease renewals, policy polls.
// It returns immediately, and is a no-op when governance is off.
func (c *LedgerClient) Start() {
	if !c.Enabled() {
		close(c.done)
		return
	}
	go func() {
		// Pull once immediately: waiting a full poll interval would leave a
		// daemon running under no central policy for the first minute of its
		// life, which is exactly when a fresh machine most needs one.
		c.PullPolicy(context.Background())
	}()
	go c.loop()
}

// Stop flushes what is pending and shuts the loop down. Safe to call twice.
func (c *LedgerClient) Stop() {
	if c == nil {
		return
	}
	select {
	case <-c.stop:
		return // already stopping
	default:
		close(c.stop)
	}
	<-c.done
	c.mu.Lock()
	up := c.upConn
	c.upConn, c.upPub = nil, nil
	c.mu.Unlock()
	if up != nil {
		up.Close()
	}
}

func (c *LedgerClient) loop() {
	defer close(c.done)
	flush := time.NewTicker(FlushInterval)
	defer flush.Stop()
	poll := time.NewTicker(policyPollFreq)
	defer poll.Stop()
	history := time.NewTicker(HistoryInterval)
	defer history.Stop()
	for {
		select {
		case <-c.stop:
			// A daemon shutting down still owes the server its last numbers.
			c.Flush()
			return
		case <-flush.C:
			c.Flush()
		case <-poll.C:
			c.PullPolicy(context.Background())
		case <-history.C:
			if c.PullHistorySetting(context.Background()) {
				c.QueueHistory()
				c.Flush()
			}
		}
	}
}

// ---- S1: usage reporting -------------------------------------------------

// Record accumulates one metered call. It is called from the usage path, so it
// does nothing but arithmetic under a short lock.
//
// The daemon keeps its own rollups regardless (023 §4.4): `##cost` stays a
// local, offline-capable view and this is a second, additive observer — never
// a replacement, and never a second source of truth for the local ledger.
func (c *LedgerClient) Record(rec msg.MsgUsageRecord) {
	if !c.Enabled() {
		return
	}
	ts := rec.TS
	if ts.IsZero() {
		ts = c.now()
	}
	key := rollupKey{tenant: rec.Tenant, date: ts.UTC().Format("2006-01-02"), agent: cutLabel(rec.AgentName), task: cutLabel(rec.Task)}
	if msg.ValidUsageSeat(rec.Seat) {
		key.seat = rec.Seat
	}

	c.mu.Lock()
	r, ok := c.pending[key]
	if !ok {
		r = &sharedmsg.GatewayUsageRollup{Tenant: key.tenant, UsageDate: key.date, Agent: key.agent, Task: key.task, Seat: key.seat}
		c.pending[key] = r
	}
	r.InTokens += int64(rec.InTokens)
	r.OutTokens += int64(rec.OutTokens)
	r.CacheRead += int64(rec.CacheRead)
	r.CacheWrite += int64(rec.CacheWrite)
	r.CostMicroUSD += rec.CostMicroUSD
	r.Calls++
	if rec.RequestedModel != "" { // ROUTE: a call a routing rule sent elsewhere
		r.RoutedCalls++
		if rec.RoutedSavingMicroUSD > 0 {
			r.RoutedSavingMicroUSD += rec.RoutedSavingMicroUSD
		}
	}
	c.calls++
	if rec.CostMicroUSD > 0 {
		c.unreportedMicroUSD += rec.CostMicroUSD
	}
	due := c.calls >= FlushMaxCalls
	c.mu.Unlock()

	if due {
		// Off the caller's goroutine: Record sits on the usage path, and a
		// publish is not something the metering path should ever wait on.
		go c.Flush()
	}
}

// Flush publishes the pending rollups as one batch.
//
// On a publish failure the rollups are put BACK and the sequence number is not
// consumed, so nothing is lost and the retry is byte-identical — which is
// exactly what the server's (daemon_id, seq) seen-set is built to absorb.
func (c *LedgerClient) Flush() {
	if !c.Enabled() {
		return
	}
	c.mu.Lock()
	if len(c.pending) == 0 && len(c.pendingDays) == 0 && len(c.pendingLimits) == 0 &&
		len(c.pendingActivity) == 0 && len(c.pendingPRs) == 0 {
		c.mu.Unlock()
		return
	}
	rollups := make([]sharedmsg.GatewayUsageRollup, 0, len(c.pending))
	for _, r := range c.pending {
		rollups = append(rollups, *r)
	}
	if c.seq == 0 {
		// Seeded from the clock (ms * 1000) and kept above the last seq this
		// daemon id sent (its high-water mark, in case the clock stepped
		// back), so a restarted daemon never repeats one and the server's
		// (daemon_id, seq) seen-set never drops a batch as a replay.
		c.seq = c.now().UnixMilli() * 1000
		if hw := readSeq(c.seqFile); hw >= c.seq {
			c.seq = hw
		}
	}
	c.seq++
	seq := c.seq
	pending := c.pending
	c.pending = map[rollupKey]*sharedmsg.GatewayUsageRollup{}
	c.calls = 0
	days, limits := c.pendingDays, c.pendingLimits
	c.pendingDays, c.pendingLimits = nil, nil
	activity, prs := c.pendingActivity, c.takeMergedPRs()
	c.pendingActivity = nil
	machine := ""
	if len(days) > 0 || len(limits) > 0 || len(activity) > 0 {
		machine = c.machineKey
	}
	c.mu.Unlock()

	batch := &sharedmsg.MsgGatewayUsageBatch{
		DaemonID: c.daemonID, Seq: seq, WorkspaceID: c.cfg.Workspace,
		Rollups: rollups, ModelDays: days, MachineKey: machine, Limits: limits,
		ActivityDays: activity, MergedPRs: prs, SentAt: c.now(),
	}
	err := c.publish(batch)
	if err == nil {
		writeSeq(c.seqFile, seq)
		if len(days) > 0 {
			c.mu.Lock()
			c.historySent = true
			c.mu.Unlock()
		}
	}
	if err != nil {
		slog.Warn("gateway: usage batch publish failed, keeping it for the next flush",
			"seq", seq, "err", err)
		c.mu.Lock()
		for k, r := range pending {
			if cur, ok := c.pending[k]; ok {
				cur.InTokens += r.InTokens
				cur.OutTokens += r.OutTokens
				cur.CacheRead += r.CacheRead
				cur.CacheWrite += r.CacheWrite
				cur.CostMicroUSD += r.CostMicroUSD
				cur.Calls += r.Calls
				cur.RoutedCalls += r.RoutedCalls
				cur.RoutedSavingMicroUSD += r.RoutedSavingMicroUSD
				continue
			}
			c.pending[k] = r
		}
		if c.pendingDays == nil && c.historyOn {
			c.pendingDays = days // absolute totals: unless newer ones were queued, these go next
		}
		if c.pendingLimits == nil && c.historyOn {
			c.pendingLimits = limits // newest readings: the same rule
		}
		if c.pendingActivity == nil && c.historyOn {
			c.pendingActivity = activity // day totals: the same rule
		}
		if c.historyOn {
			c.pendingPRs = append(prs, c.pendingPRs...) // events: put back first, never dropped silently
		}
		c.seq-- // the batch never went out; do not burn the sequence number
		c.mu.Unlock()
	}
}

// ---- S2: leases ----------------------------------------------------------

// Verdicts explain why Allow answered as it did — for the log line, and for
// tests that must tell "out of budget" apart from "partitioned". Plain strings
// so LedgerClient satisfies proxy.LeaseGate without an adapter.
const (
	VerdictNoGovernance = "no_governance" // feature off
	VerdictLeased       = "leased"        // spending inside a valid lease
	VerdictExhausted    = "exhausted"     // the SERVER says the scope is out of budget
	VerdictLeaseSpent   = "lease_spent"   // local slice used up, renewal not back yet
	VerdictPartition    = "partition"     // no usable lease; partition mode decided
	// VerdictSpendCap: the SERVER says the workspace's USD spend cap is used up
	// (root-order-044 #8). Same value as the wire's refusal reason.
	VerdictSpendCap = sharedmsg.GatewayRefusalSpendCap
)

// Allow reports whether a tenant may spend right now.
//
// IN-PROCESS AND NON-BLOCKING, ALWAYS. It reads a local number and may kick a
// renewal off on another goroutine; it never waits for one. This is the
// property design 023 §7's first risk row is about.
func (c *LedgerClient) Allow(tenant string) (bool, string) {
	if !c.Enabled() {
		return true, VerdictNoGovernance
	}
	scope := sharedmsg.TenantScope(tenant)
	now := c.now()

	c.mu.Lock()
	l, ok := c.leases[scope]
	if !ok {
		l = &lease{}
		c.leases[scope] = l
	}
	valid := ok && l.everGranted && now.Before(l.expires)
	remaining := l.granted - l.spent
	exhausted := l.exhausted
	refusal := l.refusal
	needRenew := c.needsRenewLocked(l, now)
	c.mu.Unlock()

	if needRenew {
		go c.renew(scope)
	}

	switch {
	case exhausted && refusal == sharedmsg.GatewayRefusalSpendCap:
		return false, VerdictSpendCap
	case exhausted:
		// The server answered "0". Not a partition — a decision.
		return false, VerdictExhausted
	case valid && remaining > 0:
		return true, VerdictLeased
	case valid:
		// Lease still in date but spent out; the renewal above will extend it.
		return false, VerdictLeaseSpent
	default:
		// No lease, or an expired one: §4.3's partition row. `local` — the
		// default — means the machine-local ceiling (which the caller has
		// already applied) governs, so this returns allow.
		return c.partitionMode() != PartitionStrict, VerdictPartition
	}
}

// Spend records tokens against the current lease. Pure arithmetic; the renewal
// it may trigger happens on the next Allow.
func (c *LedgerClient) Spend(tenant string, tokens int64) {
	if !c.Enabled() || tokens <= 0 {
		return
	}
	scope := sharedmsg.TenantScope(tenant)
	c.mu.Lock()
	l, ok := c.leases[scope]
	if !ok {
		l = &lease{}
		c.leases[scope] = l
	}
	l.spent += tokens
	l.spentSince += tokens
	c.mu.Unlock()
}

// needsRenewLocked implements 023 §4.2's renewal trigger: at 20% of the lease
// remaining, or 60 s before expiry, whichever comes first. Also true when there
// is no lease at all, which is how the first one is acquired.
func (c *LedgerClient) needsRenewLocked(l *lease, now time.Time) bool {
	if l.renewing {
		return false
	}
	if l.exhausted {
		// Ask again once per lease TTL (root-order-044 #8): a raised cap or a
		// new period must reach a running daemon. Allow keeps refusing until a
		// grant comes back, so this never opens anything by itself.
		return !now.Before(l.expires)
	}
	if !l.everGranted || now.After(l.expires) {
		return true
	}
	if remaining := l.granted - l.spent; l.granted > 0 &&
		float64(remaining) <= float64(l.granted)*sharedmsg.GatewayLeaseRenewFraction {
		return true
	}
	return now.Add(sharedmsg.GatewayLeaseRenewBefore).After(l.expires)
}

// wantTokens is the ask: 10% of what the scope has left, floored and ceilinged
// (023 §4.2). The floor stops a nearly-exhausted ceiling from degrading into
// one lease call per request; the ceiling is what bounds the whole model's
// worst-case overspend.
func wantTokens(remaining int64) int64 {
	want := int64(float64(remaining) * sharedmsg.GatewayLeaseWantFraction)
	if want < sharedmsg.GatewayLeaseMinTokens {
		want = sharedmsg.GatewayLeaseMinTokens
	}
	if want > sharedmsg.GatewayLeaseMaxTokens {
		want = sharedmsg.GatewayLeaseMaxTokens
	}
	return want
}

// renew acquires or extends the lease for one scope. Runs off the request path.
func (c *LedgerClient) renew(scope string) {
	c.mu.Lock()
	l, ok := c.leases[scope]
	if !ok || l.renewing {
		c.mu.Unlock()
		return
	}
	l.renewing = true
	spentSince := l.spentSince
	remaining := l.remaining
	spentUSD := c.unreportedMicroUSD
	c.mu.Unlock()

	reply, err := c.acquireLease(context.Background(), scope, wantTokens(remaining), spentSince, spentUSD)

	c.mu.Lock()
	defer c.mu.Unlock()
	l.renewing = false
	if err != nil {
		// Leave the existing lease exactly as it is: §4.3's "unreachable, lease
		// valid" row is that spending CONTINUES against the slice already held.
		slog.Warn("gateway: lease renewal failed, spending against the existing lease",
			"scope", scope, "err", err)
		return
	}
	// Deduct exactly what was reported, never zero the counter: a request that
	// metered WHILE the renewal was in flight adds to spentSince, and blanking
	// it would silently forgive that spend — the ceiling would then leak by a
	// little on every renewal, which over a day is not a little.
	l.spentSince -= spentSince
	if l.spentSince < 0 {
		l.spentSince = 0
	}
	// Same rule for money: deduct what was reported, keep what arrived since.
	c.unreportedMicroUSD -= spentUSD
	if c.unreportedMicroUSD < 0 {
		c.unreportedMicroUSD = 0
	}
	l.everGranted = true
	l.remaining = reply.RemainingToday
	l.ceiling = reply.CeilingTokens
	l.refusal = reply.Refusal
	l.capMicroUSD, l.capSpentUSD, l.capPeriod = reply.SpendCapMicroUSD, reply.SpentPeriodMicroUSD, reply.SpendCapPeriod
	if reply.GrantedTokens <= 0 {
		l.exhausted = true
		// When to ask again (needsRenewLocked). An old server always sends an
		// expiry; if one does not, wait a TTL rather than ask per request.
		l.expires = reply.ExpiresAt
		if !l.expires.After(c.now()) {
			l.expires = c.now().Add(sharedmsg.GatewayLeaseTTL)
		}
		// spentSince is deliberately left carrying: the next successful lease
		// call reconciles it.
		l.granted, l.spent = 0, 0
		slog.Warn("gateway: scope is out of budget upstream", "scope", scope,
			"ceiling", reply.CeilingTokens, "refusal", reply.Refusal)
		return
	}
	l.exhausted = false
	l.refusal = ""
	l.granted = reply.GrantedTokens
	// The new slice starts already drawn down by whatever was spent but not yet
	// reconciled, so in-flight spend is charged once — here — rather than
	// disappearing between two grants.
	l.spent = l.spentSince
	l.expires = reply.ExpiresAt
}

// acquireLease is the HTTP round trip (023 §4.2). HTTP, not a NATS publish,
// because it needs a synchronous answer and a real error — a lost publish would
// silently become "no lease".
func (c *LedgerClient) acquireLease(
	ctx context.Context, scope string, want, spentSince, spentSinceMicroUSD int64,
) (sharedmsg.GatewayLeaseReply, error) {
	var out sharedmsg.GatewayLeaseReply
	if err := localonly.Check("gateway"); err != nil {
		return out, err
	}
	body, err := json.Marshal(sharedmsg.GatewayLeaseRequest{
		Scope: scope, WantTokens: want, DaemonID: c.daemonID, SpentSince: spentSince,
		SpentSinceMicroUSD: spentSinceMicroUSD,
	})
	if err != nil {
		return out, err
	}
	url := strings.TrimRight(c.cfg.URL, "/") +
		"/api/workspaces/" + c.cfg.Workspace + "/gateway/lease"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	c.authorize(req)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpDo(req)
	if err != nil {
		return out, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusPaymentRequired {
		if line, ok := limits.RefusalLine(c.cfg.URL, raw); ok {
			return out, &limits.PlanRefusal{Line: "lease: " + line}
		}
	}
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("lease: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("lease: decode: %w", err)
	}
	return out, nil
}

// authorize applies the workspace API key. No new authentication story: the key
// is already workspace-scoped and the server's EnforceKeyScope already refuses
// a key operating outside its own workspace (023 §4.1).
func (c *LedgerClient) authorize(req *http.Request) {
	req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	req.Header.Set("X-API-Key", c.cfg.APIKey)
}

// ---- S3: policy distribution ---------------------------------------------

// PullPolicy fetches the central policy document, using If-None-Match so an
// unchanged document costs a 304 (023 §4.7).
//
// It returns the body when it CHANGED, nil otherwise. An unreachable server or
// an error response leaves the last-known-good document in place: an expired
// cache must not become an escape hatch around a policy (013's fail-closed rule
// applies to a central document exactly as it does to a local one).
func (c *LedgerClient) PullPolicy(ctx context.Context) []byte {
	if err := localonly.Check("gateway"); err != nil {
		return nil
	}
	if !c.Enabled() {
		return nil
	}
	url := strings.TrimRight(c.cfg.URL, "/") +
		"/api/workspaces/" + c.cfg.Workspace + "/policy"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil
	}
	c.authorize(req)
	c.mu.Lock()
	etag := c.policyETag
	c.mu.Unlock()
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	// SC-E8 item 4: tell the server which version this daemon applied. Only a
	// server-minted id (the server writes the caller's own row, bound to its
	// key) and only a version token.
	c.mu.Lock()
	applied := c.policyApplied
	c.mu.Unlock()
	if applied != "" && daemonIDRe.MatchString(c.daemonID) {
		req.Header.Set("X-Rysh-Daemon-Id", c.daemonID)
		req.Header.Set("X-Rysh-Policy-Applied", applied)
	}

	resp, err := c.httpDo(req)
	if err != nil {
		slog.Warn("gateway: policy pull failed, keeping the last known good document", "err", err)
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotModified {
		c.mu.Lock()
		c.policyAt = c.now()
		c.mu.Unlock()
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		slog.Warn("gateway: policy pull returned an error, keeping the last known good document",
			"status", resp.StatusCode)
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil
	}
	c.mu.Lock()
	c.policyETag = resp.Header.Get("ETag")
	c.policyBody = body
	c.policyAt = c.now()
	hook := c.policyHook
	c.mu.Unlock()
	if hook != nil {
		hook(body)
	}
	return body
}

// policyAppliedTag is what SetPolicyApplied accepts.
var policyAppliedTag = regexp.MustCompile(`^(v[0-9]{1,9}|failed)$`)

// SetPolicyApplied records the central policy version this daemon applied
// ("v<n>"), or "failed" when its last load failed; the next pull reports it.
// Anything else is ignored, so a header can never carry more than a token.
func (c *LedgerClient) SetPolicyApplied(v string) {
	if c == nil || !policyAppliedTag.MatchString(v) {
		return
	}
	c.mu.Lock()
	c.policyApplied = v
	c.mu.Unlock()
}

// policyVersionTag is the server's ETag shape for a policy document,
// "v<version>-<len>" (rysh-server gateway_service.go), weak or not.
var policyVersionTag = regexp.MustCompile(`^(?:W/)?"(v[0-9]+)(?:-[0-9]+)?"$`)

// PolicyVersion is the version of the last central document ("v7"), from the
// server's ETag; "" before a pull or for an ETag of another shape (SC-E8: the
// session line names it).
func (c *LedgerClient) PolicyVersion() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	etag := c.policyETag
	c.mu.Unlock()
	if m := policyVersionTag.FindStringSubmatch(etag); m != nil {
		return m[1]
	}
	return ""
}

// Policy returns the last-known-good central document and when it was
// refreshed. Empty when none has ever been fetched.
func (c *LedgerClient) Policy() ([]byte, time.Time) {
	if c == nil {
		return nil, time.Time{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.policyBody, c.policyAt
}

// ---- introspection -------------------------------------------------------

// LeaseState is a snapshot for `##proxy status` / tests. Values only, no
// pointers into the client's state.
type LeaseState struct {
	Scope     string
	Granted   int64
	Spent     int64
	Expires   time.Time
	Ceiling   int64
	Remaining int64
	Exhausted bool
	Refusal   string
}

// Leases snapshots every scope the daemon holds a lease for.
func (c *LedgerClient) Leases() []LeaseState {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]LeaseState, 0, len(c.leases))
	for scope, l := range c.leases {
		out = append(out, LeaseState{
			Scope: scope, Granted: l.granted, Spent: l.spent, Expires: l.expires,
			Ceiling: l.ceiling, Remaining: l.remaining, Exhausted: l.exhausted,
			Refusal: l.refusal,
		})
	}
	return out
}

// SpendCap reports the workspace spend cap as of the last lease reply for the
// tenant's scope (root-order-044 #8). active is false when the server has not
// reported a cap (none set, no reply yet, or an old server). The spent figure
// is rysh's estimate from its price table, not a provider invoice.
func (c *LedgerClient) SpendCap(tenant string) (sharedmsg.GatewaySpendCap, bool) {
	if c == nil || !c.Enabled() {
		return sharedmsg.GatewaySpendCap{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	l, ok := c.leases[sharedmsg.TenantScope(tenant)]
	if !ok || l.capMicroUSD <= 0 {
		return sharedmsg.GatewaySpendCap{}, false
	}
	return sharedmsg.GatewaySpendCap{
		Period: l.capPeriod, CapMicroUSD: l.capMicroUSD, SpentMicroUSD: l.capSpentUSD,
	}, true
}
