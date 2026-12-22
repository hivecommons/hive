package rotation

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/atomicfile"
	"github.com/hivecommons/hive/pkg/config"
)

// Contributor quota reading publisher (kubestellar/hive#6967).
//
// This is the missing link between the Go-side rotation probers (which
// normalize provider usage into LimitWindows) and the JS contributor quota
// guard in bin/contributor-relay.js (which reads a JSON reading from a file and
// makes the pre-acceptance admission decision). Nothing wrote that file before
// this: every default install ran with the guard's `unprovisioned` admit state
// because no source was ever populated. This publisher populates it.
//
// Three properties are load-bearing and each has a mutation test:
//
//  1. A FAILED probe never publishes a healthy reading. failOpen() marks a
//     failed measurement as Available:true so rotation keeps choosing the
//     provider, but publishing that as a quota reading would be a fail-open
//     disaster — the guard would admit work while blind. A probe error maps to
//     state "unknown", which the relay HOLDS on. This is the single most
//     important correctness property here (kubestellar/hive#6909, #6951).
//
//  2. Writes are ATOMIC (temp file + rename). The relay treats a torn read as
//     "unknown" and holds, but detection is a safety net, not a licence to tear
//     — a torn read costs a full retry interval. rename() within one directory
//     is atomic, so a reader sees the old file or the new one, never a partial.
//     Same discipline as bin/lib/quota-pool-store.js (kubestellar/hive#6953).
//
//  3. The reading is keyed by the local quota POOL (backend + account), not by
//     the writing process, so it lands exactly where the relay for that pool
//     reads it — the cross-process keying #6833 criterion 7 asks for. The key
//     derivation matches derivePoolKey() in quota-pool-store.js byte for byte.
//
// This file publishes DATA only. It deliberately makes no admission decision in
// Go: src/pkg/contributorquota was removed in #6955 to make the JS relay the
// single authority, and a test fails if it reappears.

// contributorGuardProviders is the set of rotation providers whose normalized
// windowed readings the contributor quota guard understands: the subscription
// backends with an adapter (Codex/#6964, Claude/#6965, Agy/#6966,
// Copilot/#6980). Metered providers like DeepSeek report a credit balance,
// not reset windows, so they are not published as quota readings.
var contributorGuardProviders = map[string]bool{
	"anthropic": true,
	"openai":    true,
	"google":    true,
	"aws-kiro":  true,
	"github":    true,
}

// contributorGuardDefaultBackends maps each guard-supported provider to the
// hive backend names that front it in the default rotation set. It exists for
// the PUBLISH-ONLY manager (kubestellar/hive#6987): when provider rotation is
// disabled there is no operator-authored Providers map to read Backends from,
// yet the publisher still needs to know which pool-keyed files to write. The
// flattened backend set MUST equal QUOTA_GUARD_SUPPORTED_BACKENDS in
// bin/contributor-relay.js ({claude, codex, agy, gemini, kiro, copilot}) — a backend
// listed there but absent here gets no reading and stays on the unprovisioned
// admit; a backend here but not there writes files nothing reads. A parity
// test pins the set.
//
// Pi is intentionally absent: its provider/model selection and credentials
// belong to Pi, not the Claude Code or Codex CLI readers. Even a rotation
// configuration that lists pi must not publish another CLI's quota to its pool.
var contributorGuardDefaultBackends = map[string][]string{
	"anthropic": {"claude"},
	"openai":    {"codex"},
	"google":    {"agy", "gemini"},
	"aws-kiro":  {"kiro"},
	"github":    {"copilot"},
}

// contributorReadingFileSuffix names the per-pool reading file inside the pool
// directory. It shares the directory with quota-pool-store.js's override,
// status and reservation files but uses its own suffix so they never collide.
const contributorReadingFileSuffix = ".reading.json"

// contributorPublisherMarkerSuffix names the per-pool publisher PRESENCE
// marker (kubestellar/hive#6987, condition (b) in src/docs/contributor-relay.md).
// A fresh marker is a publisher's positive declaration "I feed this pool", which
// is what lets the relay distinguish "a publisher is expected here but has not
// written a reading yet" (HOLD) from "nothing will ever write here" (the
// non-stranding unprovisioned admit) — before this, both presented identically
// as a missing reading file. The relay judges freshness by the file's mtime
// (refreshed on every publish cycle), so a torn or unparsable marker can never
// strand a host: the JSON body is operator-facing detail only.
const contributorPublisherMarkerSuffix = ".publisher.json"

// contributorPublisherMarker is the marker's informational body. The relay
// deliberately does not parse it (mtime is the freshness signal); it exists so
// an operator inspecting the pool directory can see who declared the pool —
// and, since hivecommons/hive#26033, whether that publisher's writes are
// landing.
type contributorPublisherMarker struct {
	PID         int    `json:"pid"`
	RefreshedAt string `json:"refreshed_at"`
	IntervalMS  int64  `json:"interval_ms"`
	// Self-health (hivecommons/hive#26033): the publish-write path used to
	// discard its errors, so a publisher whose pool directory stopped accepting
	// writes emitted no signal of its own while the startup banner still said
	// "quota protection active". These fields make the marker an
	// operator-readable health record: write/error counts and the last success
	// advance while writes land, and last_error names the most recent failure.
	// The relay still ignores the body — mtime stays the freshness signal.
	LastSuccessAt string `json:"last_success_at,omitempty"`
	Writes        int64  `json:"writes"`
	Errors        int64  `json:"errors"`
	LastError     string `json:"last_error,omitempty"`
}

// contributorPublishHealth is a snapshot of the publisher's own write
// outcomes since the manager was built (hivecommons/hive#26033). It exists so
// an operator — or the relay's own diagnostics — can tell "publisher alive and
// landing writes" from "publisher running but writing nothing" without a
// metrics platform: see recordPublishOutcome and the marker body above.
type contributorPublishHealth struct {
	// LastSuccessAt is when a publish write (reading or marker) last landed.
	LastSuccessAt time.Time
	// Writes and Errors count publish-write attempts that landed or failed.
	Writes int64
	Errors int64
	// LastError is the bounded text of the most recent failed write; empty
	// again once a write lands.
	LastError string
}

const (
	// contributorPublishLogGap is the minimum time between two WARN lines for
	// one publish target, so a hot external feed driving SetHeadroom cannot
	// flood the log while a sustained fault still logs at least once per gap
	// (the five-minute poll loop can never outrun it). Mirrors the log-gap
	// throttle in crux/relaystats (hivecommons/hive#26033).
	contributorPublishLogGap = 10 * time.Second
	// contributorPublishMaxErrLen bounds the error text kept in the health
	// snapshot and the log line, so a wrapped atomicfile error naming long
	// temp paths cannot bloat either.
	contributorPublishMaxErrLen = 240
)

// contributorPoolDirName is the per-install subdirectory, under the user config
// dir's "hive" tree, where the reading is published when no explicit
// HIVE_CONTRIBUTOR_QUOTA_POOL_DIR is set (kubestellar/hive#6987). It lives
// beside the hivectl session cache (src/pkg/hivectl/session.go) so all
// per-install hive state shares one predictable root.
const contributorPoolDirName = "contributor-quota"

// DefaultContributorPoolDir is the pool directory the publisher writes into, and
// the relay reads from, when the operator has NOT set
// HIVE_CONTRIBUTOR_QUOTA_POOL_DIR. It makes publishing default-on for supported
// backends (kubestellar/hive#6987 / #6967 criterion 1): a default install gets a
// reading with no hand-set env var.
//
// The location follows the existing per-install precedent in this repo
// (DefaultSessionStore in src/pkg/hivectl/session.go): $XDG_CONFIG_HOME is
// honoured EXPLICITLY first — Go's os.UserConfigDir ignores it on darwin, and a
// variable that redirects the path on Linux but silently not on a Mac would make
// the location impossible to reason about and every test that redirects it flaky
// by platform — then the platform user config dir, joined with "hive" and the
// pool subdirectory. bin/contributor-relay.js derives the identical path in
// defaultContributorPoolDir(); the two MUST agree or the publisher writes where
// the relay never reads. An unresolvable config dir returns "", which leaves
// publishing off and the relay on its unprovisioned/admit default — never a hold
// with no route, the fleet-wide stop #6951's ruling guards against.
func DefaultContributorPoolDir() string {
	dir := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME"))
	if dir == "" {
		d, err := os.UserConfigDir()
		if err != nil {
			return ""
		}
		dir = d
	}
	return filepath.Join(dir, "hive", contributorPoolDirName)
}

// ContributorLimitWindow is one normalized window in the reading the relay
// consumes. Field names match exactly what readContributorQuotaReading() /
// evaluateContributorQuota() parse in bin/contributor-relay.js: pct_remaining,
// kind, id, and a numeric reset_epoch (milliseconds) the guard reads first for
// until-reset override matching, with resets_at kept as a human-readable RFC3339
// mirror.
type ContributorLimitWindow struct {
	ID           string `json:"id,omitempty"`
	Kind         string `json:"kind"`
	PctRemaining int    `json:"pct_remaining"`
	ResetEpoch   int64  `json:"reset_epoch,omitempty"`
	ResetsAt     string `json:"resets_at,omitempty"`
}

// ContributorReading is the JSON document bin/contributor-relay.js reads. The
// state vocabulary is the relay's: "available" carries evaluatable windows,
// "unknown" makes the guard HOLD (used for a failed measurement — never a
// fabricated healthy reading).
type ContributorReading struct {
	State string `json:"state"`
	// CapturedAt records when the probe result was observed, in the same RFC3339
	// UTC format used by per-window resets_at. Older publishers omitted it, so it
	// stays optional on the wire and consumers must tolerate it missing.
	CapturedAt string `json:"captured_at,omitempty"`
	// Cause categorizes an "unknown" state so an operator — and the relay, if it
	// ever consumes it — can tell a DEAD ADAPTER (one that parsed nothing a real
	// payload contains, kubestellar/hive#6986) from a host with no credentials
	// and from a CLI that is not installed. Without this, all three publish an
	// identical `unknown` and a silently-broken adapter is invisible: it looks
	// exactly like "no credentials on this host". Empty for an available
	// reading; a new optional field, so the relay ignores it until it opts in.
	Cause  string                   `json:"cause,omitempty"`
	Error  string                   `json:"error,omitempty"`
	Limits []ContributorLimitWindow `json:"limits"`
	// ResetCreditsAvailable is the provider-stated rate-limit reset credit count
	// (kubestellar/hive#10596), fresh as of captured_at. Absent means unknown,
	// which is distinct from an explicit 0; consumers must not treat absence as
	// evidence a reset exists.
	ResetCreditsAvailable *int `json:"reset_credits_available,omitempty"`
	// AuthMode is "api_key" for a metered API-key login with no subscription
	// windows (hivecommons/hive#19932). The relay admits such a reading and
	// says the work spends metered API credits. Absent for every other reading.
	AuthMode string `json:"auth_mode,omitempty"`
}

// HeadroomToContributorReading normalizes a probed Headroom into the reading the
// relay consumes.
//
// A failed probe (ProbeErr != nil) becomes state "unknown" with NO windows,
// regardless of the Available flag failOpen() set — publishing "plenty of
// headroom" off a measurement that failed is the fail-open bug this guard
// exists to prevent. A successful probe becomes state "available" with its
// normalized windows carried through verbatim.
func HeadroomToContributorReading(h Headroom) ContributorReading {
	capturedAt := time.Now().UTC().Format(time.RFC3339)
	if !h.CapturedAt.IsZero() {
		capturedAt = h.CapturedAt.UTC().Format(time.RFC3339)
	}
	if h.ProbeErr != nil && h.ProbeErrCause == ProbeCauseAPIKeyLogin {
		// A metered API-key login has no windows to protect
		// (hivecommons/hive#19932). Publishing `unknown` held it forever with
		// a banner that read as exhausted quota. Publish an available reading
		// with no windows, marked so the relay says the work spends metered
		// API credits. Only this positively detected cause takes the path;
		// every other failure still holds.
		return ContributorReading{State: "available", CapturedAt: capturedAt, Cause: string(h.ProbeErrCause), AuthMode: AuthModeAPIKey, Limits: []ContributorLimitWindow{}}
	}
	if h.ProbeErr != nil {
		// Carry WHY the measurement failed so a dead adapter stays visible as a
		// different condition than "no credentials"/"not installed"
		// (kubestellar/hive#6986). An uncategorized failure defaults to the
		// generic probe_failed rather than claiming a cause it does not know.
		cause := h.ProbeErrCause
		if cause == ProbeCauseUnspecified {
			cause = ProbeCauseProbeFailed
		}
		if h.Stale && len(h.Limits) > 0 {
			r := ContributorReading{State: "available", CapturedAt: capturedAt, Cause: string(cause), Error: h.ProbeError(), Limits: contributorLimitWindows(h.Limits), ResetCreditsAvailable: h.ResetCreditsAvailable}
			return r
		}
		return ContributorReading{State: "unknown", CapturedAt: capturedAt, Cause: string(cause), Error: h.ProbeError(), Limits: []ContributorLimitWindow{}}
	}
	return ContributorReading{State: "available", CapturedAt: capturedAt, Limits: contributorLimitWindows(h.Limits), ResetCreditsAvailable: h.ResetCreditsAvailable}
}

func contributorLimitWindows(windows []LimitWindow) []ContributorLimitWindow {
	limits := make([]ContributorLimitWindow, 0, len(windows))
	for _, w := range windows {
		lw := ContributorLimitWindow{
			ID:           w.ID,
			Kind:         w.Kind,
			PctRemaining: w.PctRemaining,
		}
		if !w.ResetAt.IsZero() {
			lw.ResetEpoch = w.ResetAt.UnixMilli()
			lw.ResetsAt = w.ResetAt.UTC().Format(time.RFC3339)
		}
		limits = append(limits, lw)
	}
	return limits
}

// deriveContributorPoolKey turns backend + account identity into the same
// opaque 16-hex key derivePoolKey() produces in bin/lib/quota-pool-store.js:
// sha256("<backend-lowercased-trimmed>\x00<account-trimmed>") truncated to 16
// hex chars. Keeping the two implementations identical is what lets the relay
// for a pool find the file the publisher wrote for it. A backend-list parity
// style test pins the shared vectors.
func deriveContributorPoolKey(backend, account string) string {
	material := fmt.Sprintf("%s\x00%s", strings.ToLower(strings.TrimSpace(backend)), strings.TrimSpace(account))
	sum := sha256.Sum256([]byte(material))
	return hex.EncodeToString(sum[:])[:16]
}

// ContributorReadingPath is the absolute path of the reading file for a pool,
// inside dir. The relay computes the identical path from the same inputs.
func ContributorReadingPath(dir, backend, account string) string {
	return filepath.Join(dir, deriveContributorPoolKey(backend, account)+contributorReadingFileSuffix)
}

// ContributorPublisherMarkerPath is the absolute path of the presence marker
// for a pool, inside dir. quotaDefaultPublisherMarkerFile() in
// bin/contributor-relay.js computes the identical path from the same inputs.
func ContributorPublisherMarkerPath(dir, backend, account string) string {
	return filepath.Join(dir, deriveContributorPoolKey(backend, account)+contributorPublisherMarkerSuffix)
}

// writeContributorPublisherMarker refreshes the presence marker at path. The
// atomic write updates the mtime, which is the relay's freshness signal. The
// body carries the publisher's self-health snapshot (hivecommons/hive#26033)
// so an operator reading the pool directory can see whether writes are
// landing; the relay still ignores the body.
func writeContributorPublisherMarker(path string, health contributorPublishHealth) error {
	marker := contributorPublisherMarker{
		PID:         os.Getpid(),
		RefreshedAt: time.Now().UTC().Format(time.RFC3339),
		IntervalMS:  pollInterval.Milliseconds(),
		Writes:      health.Writes,
		Errors:      health.Errors,
		LastError:   health.LastError,
	}
	if !health.LastSuccessAt.IsZero() {
		marker.LastSuccessAt = health.LastSuccessAt.UTC().Format(time.RFC3339)
	}
	data, err := json.Marshal(marker)
	if err != nil {
		return err
	}
	return publishContributorFileAtomic(path, data)
}

// refreshContributorPublisherMarker writes one pool's presence marker, counting
// the marker's own write in the body it lands (hivecommons/hive#26033): a
// marker body is only ever observable when its write landed, so counting that
// write in the serialized snapshot up front can never over-report. On success
// recordPublishOutcome advances the stored count to match the body exactly; on
// failure the optimistic body never reaches disk, the stored count stays put
// and the failure is counted instead. Everything else in the snapshot is the
// health as of the last write that did land.
func (m *Manager) refreshContributorPublisherMarker(backend, path string) error {
	snap := m.contributorHealth()
	snap.Writes++ // this marker's own write, observable only if it lands
	err := writeContributorPublisherMarker(path, snap)
	m.recordPublishOutcome(backend, "marker", err)
	return err
}

// announceContributorPublisher writes a presence marker for every pool this
// manager's guard-supported providers feed. Called once when the probe loop
// starts, BEFORE the first probe completes, so the relay holds through the
// startup "publisher expected, reading not written yet" window instead of
// admitting blind (kubestellar/hive#6987, condition (b)). A provider whose CLI
// turns out to be not installed has its markers removed by the first publish
// cycle (see publishContributorReading), so the announce-time marker can hold
// a never-provisioned pool for at most one probe.
func (m *Manager) announceContributorPublisher() {
	m.mu.RLock()
	dir := m.contributorPublishDir
	account := m.contributorPublishAccount
	m.mu.RUnlock()
	if dir == "" {
		return
	}
	for provider, pc := range m.cfg.Providers {
		if !contributorGuardProviders[provider] {
			continue
		}
		for _, backend := range pc.Backends {
			if strings.TrimSpace(backend) == "" || strings.EqualFold(strings.TrimSpace(backend), "pi") {
				continue
			}
			m.refreshContributorPublisherMarker(backend, ContributorPublisherMarkerPath(dir, backend, account))
		}
	}
}

// publishContributorReadingAtomic writes r to path via a unique temp sibling
// then rename, so a concurrent relay read never observes a partial file. The
// temp file is same-directory to keep the rename on one filesystem.
func publishContributorReadingAtomic(path string, r ContributorReading) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return publishContributorFileAtomic(path, data)
}

// publishContributorFileAtomic writes data to path via a unique temp sibling
// then rename (shared by the reading and the presence marker).
func publishContributorFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicfile.WriteFile(path, data, 0o600)
}

// EnableContributorReadingPublish turns on publishing to dir, keyed by account
// (which may be empty — then the pool keys off the backend name alone, matching
// the relay's default). Called from the spoke wiring when the operator sets the
// pool directory. Empty dir leaves publishing off.
func (m *Manager) EnableContributorReadingPublish(dir, account string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.contributorPublishDir = dir
	m.contributorPublishAccount = account
}

// NewContributorReadingPublisher builds a PUBLISH-ONLY Manager
// (kubestellar/hive#6987, condition (a) in src/docs/contributor-relay.md): it
// probes the guard-supported subscription providers and publishes normalized
// readings into dir, but is never handed to the rotation decision paths — the
// caller keeps it off the rotation wiring, so enabling the publisher does not
// enable provider failover. This removes the publisher's dependency on
// `governor.rotation.enabled` (default false, opt-in per RFC #3958), which was
// the concrete reason a supported backend did not imply a live publisher.
//
// It differs from a rotation Manager in one deliberate way: a probe that fails
// because the CLI is NOT INSTALLED publishes nothing (see
// publishContributorReading). Under rotation the operator explicitly named the
// provider, so an unknown/not_installed reading is signal; on a default
// install it would flip a host that never had the backend from the
// unprovisioned admit to a permanent hold — the fleet-wide stop #6951's ruling
// exists to prevent.
//
// Empty dir returns a manager that publishes nothing (same contract as
// EnableContributorReadingPublish).
func NewContributorReadingPublisher(dir, account string) *Manager {
	providers := make(map[string]config.ProviderRotationConfig, len(contributorGuardDefaultBackends))
	for provider, backends := range contributorGuardDefaultBackends {
		// The default hive publisher has no Copilot allowance and uses a
		// display-only source below, outside the contributor quota pools.
		if provider == copilotDisplayProvider {
			continue
		}
		providers[provider] = config.ProviderRotationConfig{
			Class:    ClassSubscription,
			Backends: append([]string(nil), backends...),
		}
	}
	m := NewManager(config.RotationConfig{Providers: providers})
	// A Copilot reading for the owner's usage gauge, with no configured
	// contributor backend pool to publish to.
	m.probers = append(m.probers, newCopilotDisplaySource(m.cfg.EffectiveThreshold()))
	m.contributorPublishDir = dir
	m.contributorPublishAccount = account
	m.contributorPublishSkipNotInstalled = true
	return m
}

// publishContributorReading writes h as a normalized reading to every
// guard-supported backend that this provider fronts, so the relay for each such
// pool finds its file. No-op when publishing is disabled or the provider is not
// one the guard understands. Best-effort: a publish error is counted, carried
// in the marker's self-health and logged at WARN (throttled, see
// recordPublishOutcome) rather than allowed to disrupt the rotation loop — the
// relay's own missing/torn-file HOLD remains the safety net if a write does not
// land (hivecommons/hive#26033: before this, a persistent write failure was
// discarded outright, so a publisher writing nothing produced no signal of its
// own).
func (m *Manager) publishContributorReading(h Headroom) {
	dir := m.contributorPublishDir
	if dir == "" || !contributorGuardProviders[h.Provider] {
		return
	}
	// Publish-only mode (kubestellar/hive#6987): a CLI that is not on PATH
	// cannot run — or spend quota — on this host, so its pool must keep
	// presenting as unprovisioned (no file ⇒ the relay's existing default
	// handling) rather than acquire a published `unknown`, which the relay
	// HOLDS on. Skipping is not a fail-open: nothing is written, so the relay
	// evaluates exactly what it would have before this publisher existed.
	// Under operator-configured rotation this skip is NOT applied — there the
	// provider was named explicitly and unknown/not_installed is real signal.
	//
	// The announce-time presence marker (condition (b)) is REMOVED here for
	// the same reason: it declared "a reading is coming", the probe has now
	// established none ever will, and leaving it would hold the pool until the
	// marker went stale instead of restoring the unprovisioned admit.
	if m.contributorPublishSkipNotInstalled && h.ProbeErr != nil && h.ProbeErrCause == ProbeCauseNotInstalled {
		account := m.contributorPublishAccount
		for _, backend := range m.cfg.Providers[h.Provider].Backends {
			if strings.TrimSpace(backend) == "" || strings.EqualFold(strings.TrimSpace(backend), "pi") {
				continue
			}
			_ = os.Remove(ContributorPublisherMarkerPath(dir, backend, account))
		}
		return
	}
	account := m.contributorPublishAccount
	reading := HeadroomToContributorReading(h)
	backends := m.cfg.Providers[h.Provider].Backends
	for _, backend := range backends {
		if strings.TrimSpace(backend) == "" || strings.EqualFold(strings.TrimSpace(backend), "pi") {
			continue
		}
		path := ContributorReadingPath(dir, backend, account)
		m.recordPublishOutcome(backend, "reading", publishContributorReadingAtomic(path, reading))
		// Refresh the presence marker with every reading so its mtime stays
		// fresh for as long as the publisher is alive (kubestellar/hive#6987,
		// condition (b)); a dead publisher's marker goes stale and the relay
		// falls back to the non-stranding unprovisioned admit. The marker body
		// carries this cycle's health, so the reading write's outcome above is
		// already counted in what lands here — as is the marker's own write
		// (see refreshContributorPublisherMarker).
		m.refreshContributorPublisherMarker(backend, ContributorPublisherMarkerPath(dir, backend, account))
	}
}

// contributorHealth returns the publisher's self-health snapshot. Guarded by
// contributorPublishMu, NOT the manager's mu: publishContributorReading also
// runs under mu.Lock via SetHeadroom, and an RWMutex is not reentrant.
func (m *Manager) contributorHealth() contributorPublishHealth {
	m.contributorPublishMu.Lock()
	defer m.contributorPublishMu.Unlock()
	return m.contributorPublishHealth
}

// recordPublishOutcome counts one publish-write attempt. A landed write
// advances the success timestamp and clears the remembered error; a failed
// write is counted, its bounded text remembered in the health snapshot the
// next marker write carries, and logged at WARN — throttled per backend and
// write kind so a retry loop cannot flood the log while a sustained fault
// keeps logging (the crux/relaystats log-gap pattern, #26033). It never
// returns an error and never disrupts the caller: publishing stays
// best-effort, only no longer silent.
func (m *Manager) recordPublishOutcome(backend, kind string, err error) {
	if err == nil {
		m.contributorPublishMu.Lock()
		m.contributorPublishHealth.Writes++
		m.contributorPublishHealth.LastSuccessAt = m.clock()
		m.contributorPublishHealth.LastError = ""
		m.contributorPublishMu.Unlock()
		return
	}
	msg := err.Error()
	if len(msg) > contributorPublishMaxErrLen {
		msg = msg[:contributorPublishMaxErrLen]
	}
	now := m.clock()
	m.contributorPublishMu.Lock()
	m.contributorPublishHealth.Errors++
	m.contributorPublishHealth.LastError = msg
	if m.contributorPublishWarnAt == nil {
		m.contributorPublishWarnAt = make(map[string]time.Time)
	}
	key := backend + "\x00" + kind
	last, seen := m.contributorPublishWarnAt[key]
	if seen && now.Sub(last) < contributorPublishLogGap {
		m.contributorPublishMu.Unlock()
		return
	}
	m.contributorPublishWarnAt[key] = now
	m.contributorPublishMu.Unlock()
	slog.Warn("contributor quota publish write failed", "backend", backend, "write", kind, "error", msg)
}

// ContributorGuardBackendProvider names the rotation provider that fronts a
// contributor backend, and reports whether the contributor quota guard
// supports that backend at all (hivecommons/hive#10299). It reads the same
// contributorGuardDefaultBackends map the publish-only manager publishes from,
// so "supported" means exactly "a reading can be produced for this backend" —
// a standalone contributor on an unsupported backend is told so at startup
// instead of waiting for a reading that can never arrive.
func ContributorGuardBackendProvider(backend string) (string, bool) {
	backend = strings.ToLower(strings.TrimSpace(backend))
	for provider, backends := range contributorGuardDefaultBackends {
		for _, b := range backends {
			if b == backend {
				return provider, true
			}
		}
	}
	return "", false
}

// NewContributorBackendReadingPublisher is NewContributorReadingPublisher
// scoped to the single provider that fronts backend (hivecommons/hive#10299,
// standalone contributor mode). A standalone contributor runs ONE backend with
// ONE set of credentials, so probing every guard-supported provider would spawn
// CLIs the contributor never signed into; the scoped manager probes only the
// provider whose CLI the contributor actually runs. Everything else — the
// atomic pool-keyed publish, the presence marker, the "a failed probe never
// publishes a healthy reading" rule and the not-installed skip — is the shared
// publish-only behaviour, so the standalone path and the server path write
// byte-identical readings.
//
// ok is false for a backend the guard does not support; the caller reports that
// as an explicit unsupported-backend state rather than starting a publisher
// that would never write.
func NewContributorBackendReadingPublisher(dir, account, backend string) (*Manager, bool) {
	provider, ok := ContributorGuardBackendProvider(backend)
	if !ok {
		return nil, false
	}
	m := NewManager(config.RotationConfig{Providers: map[string]config.ProviderRotationConfig{
		provider: {
			Class:    ClassSubscription,
			Backends: append([]string(nil), contributorGuardDefaultBackends[provider]...),
		},
	}})
	// No hive process refreshes a standalone contributor's Claude login, and
	// the relay will not run the CLI while the reading is unknown, so the
	// probe itself redeems an expired access token (hivecommons/hive#23391).
	for i, source := range m.probers {
		if cp, ok := source.(ClaudeProber); ok {
			cp.RefreshExpired = true
			m.probers[i] = cp
		}
	}
	m.contributorPublishDir = dir
	m.contributorPublishAccount = account
	m.contributorPublishSkipNotInstalled = true
	return m, true
}
