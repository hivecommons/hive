package dashboard

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"syscall"
	"time"

	"github.com/hivecommons/hive/pkg/adjudication"
	"github.com/hivecommons/hive/pkg/atomicfile"
	"github.com/hivecommons/hive/pkg/filelock"
)

// ── durable claim ledger (hivecommons/hive#25906) ──────────────────────────
//
// The claim registry used to be a heap map under sync.Once, so nothing shared
// it across processes or restarts: a GET served after a restart (or by a
// sibling process) reported claimed_by "-" while the claim POST answered
// held, and idle workers re-skipped a phantom holder every poll. The store is
// now backed by one small JSON ledger in the contributors data directory —
// an atomic-rename ledger like the hub's other clanker ledgers
// (clanker_mode_entries.go, contribute_ledgers.go), with one addition they do
// not have: a cross-process flock. It is loaded when the store is first built
// (lazily, on first use of the role-work surface, and only when the
// contributors data directory exists), re-read under the file lock before
// every claim, renew and release, and rewritten atomically after each one, so
// the record and the refusal can no longer disagree.

// clankerLaneClaimsFileName is the durable claim ledger's name under the
// contributors data directory.
const clankerLaneClaimsFileName = "clanker-lane-claims.json"

// clankerLaneClaimsPath overrides the ledger file in tests; "" means the
// contributors data directory.
//
// clankerLaneClaimsPathMu guards it because the path is resolved from a
// background goroutine too: the hub's cleanup loop sweeps lane claims
// (sweepLaneClaims → clankerLaneClaims → clankerLaneClaimsLedgerPath), and a
// server whose loop is still running while the NEXT test swaps the override
// is a concurrent reader an unguarded read/write pair races under -race
// (hivecommons/hive#25961). Reads go through clankerLaneClaimsPathOverride,
// writes through setClankerLaneClaimsPathOverride.
var (
	clankerLaneClaimsPathMu sync.Mutex
	clankerLaneClaimsPath   = ""
)

// clankerLaneClaimsPathOverride returns the test override for the durable
// claim ledger's file, "" when the contributors data directory decides.
func clankerLaneClaimsPathOverride() string {
	clankerLaneClaimsPathMu.Lock()
	defer clankerLaneClaimsPathMu.Unlock()
	return clankerLaneClaimsPath
}

// setClankerLaneClaimsPathOverride points the durable claim ledger at path in
// a test ("" restores the contributors-data-directory reading).
func setClankerLaneClaimsPathOverride(path string) {
	clankerLaneClaimsPathMu.Lock()
	defer clankerLaneClaimsPathMu.Unlock()
	clankerLaneClaimsPath = path
}

// clankerLaneClaimLedgerVersion is the persisted schema version.
const clankerLaneClaimLedgerVersion = 1

// clankerLaneClaimLedgerFile is the durable ledger's on-disk shape: the live
// claims, the post-push settlements and the release audit.
type clankerLaneClaimLedgerFile struct {
	Version  int                              `json:"version"`
	Claims   []clankerLaneClaim               `json:"claims,omitempty"`
	Settled  map[string]clankerLaneSettlement `json:"settled,omitempty"`
	Releases []clankerLaneReleaseRecord       `json:"releases,omitempty"`
	// NoProgress is additive (hivecommons/hive#25999): a ledger written
	// before it simply has none.
	NoProgress map[string]clankerLaneNoProgress `json:"no_progress,omitempty"`
	// NoWork are the nothing-to-push outcomes recorded on pull request heads
	// (clanker_lane_no_work.go), so a restart does not re-offer them.
	NoWork map[string]clankerLaneNoWork `json:"no_work,omitempty"`
	// BaseOffers bounds the base merge offers per pull request and day
	// (clanker_lane_base_moved.go).
	BaseOffers map[string][]time.Time `json:"base_offers,omitempty"`
	// Rulings are the adjudication verdicts recorded on pull request heads
	// (clanker_adjudication_ruling.go), so a restart does not re-offer them.
	Rulings map[string]clankerLaneRuling `json:"rulings,omitempty"`
	// Recommendations are the adjudicator's recommendations on items that
	// ask a person (clanker_adjudication_recommendation.go), kept with the
	// rulings so a restart keeps them.
	Recommendations map[string]adjudication.Record `json:"recommendations,omitempty"`
	// DeadHolders is the per-item dead-holder history (attempts and the
	// backoff's not_before), so a restart or a sibling process applies the
	// same backoff to an item that keeps losing its holder.
	DeadHolders map[string]clankerLaneDeadHolder `json:"dead_holders,omitempty"`
}

// setLedgerPath points the store at its durable ledger file and loads
// whatever it holds. An empty path keeps the store in memory only. Callers
// hold st.mu (or have exclusive access while building).
func (st *clankerLaneClaimStore) setLedgerPath(path string) {
	if st == nil || st.path == path {
		return
	}
	st.path = path
	st.refreshLocked()
}

// refreshLocked re-reads the durable ledger, replacing the in-memory claims,
// settlements and release log with the file's. A missing file is an empty
// ledger; an unreadable or unparseable one leaves the in-memory state exactly
// as it was — the next successful persist rewrites it — so a torn write can
// never silently drop live holders. Callers hold st.mu.
func (st *clankerLaneClaimStore) refreshLocked() {
	if st == nil || st.path == "" {
		return
	}
	fi, err := os.Stat(st.path)
	if err != nil {
		st.rememberStatLocked(nil)
		return
	}
	st.readLedgerLocked(fi)
}

// refreshIfChangedLocked re-reads the ledger only when its file changed since
// the last read, so the per-item record reads of one lane page do not re-read
// the file per item. The claim, renew and release paths always refresh under
// the ledger lock instead, so the takeover decision never depends on this
// cache. Callers hold st.mu.
func (st *clankerLaneClaimStore) refreshIfChangedLocked() {
	if st == nil || st.path == "" {
		return
	}
	fi, err := os.Stat(st.path)
	if err != nil {
		return
	}
	if st.loadedSize >= 0 && fi.Size() == st.loadedSize && fi.ModTime().Equal(st.loadedModTime) {
		return
	}
	st.readLedgerLocked(fi)
}

// readLedgerLocked reads the ledger file and replaces the in-memory state
// with it; an unreadable or unparseable file leaves the state untouched.
// Callers hold st.mu.
func (st *clankerLaneClaimStore) readLedgerLocked(fi os.FileInfo) {
	st.rememberStatLocked(fi)
	data, err := os.ReadFile(st.path)
	if err != nil {
		return
	}
	var file clankerLaneClaimLedgerFile
	if err := json.Unmarshal(data, &file); err != nil {
		return
	}
	claims := make(map[string]clankerLaneClaim, len(file.Claims))
	for _, c := range file.Claims {
		key := c.ClaimKey
		if key == "" {
			key = clankerLaneClaimKey(c.Role, c.Repo, c.Number)
		}
		claims[key] = c
	}
	settled := file.Settled
	if settled == nil {
		settled = map[string]clankerLaneSettlement{}
	}
	deadHolders := file.DeadHolders
	if deadHolders == nil {
		deadHolders = map[string]clankerLaneDeadHolder{}
	}
	st.claims = claims
	st.settled = settled
	st.deadHolders = deadHolders
	st.releaseLog = append([]clankerLaneReleaseRecord(nil), file.Releases...)
	st.noProgress = file.NoProgress
	st.noWork = file.NoWork
	st.baseOffers = file.BaseOffers
	st.rulings = file.Rulings
	st.recommendations = file.Recommendations
	st.publishNoWorkLocked()
}

// rememberStatLocked records the ledger file's stat after a read. fi nil
// means unknown: the next refreshIfChangedLocked re-reads unconditionally.
// Callers hold st.mu.
func (st *clankerLaneClaimStore) rememberStatLocked(fi os.FileInfo) {
	if fi == nil {
		st.loadedModTime = time.Time{}
		st.loadedSize = -1
		return
	}
	st.loadedModTime = fi.ModTime()
	st.loadedSize = fi.Size()
}

// clankerLaneClaimLockWait bounds how long a mutation waits for the ledger's
// file lock: a peer that holds it while stuck (a stopped process, a hung NFS
// lock daemon) must not wedge claim, renew, release and every lane read that
// shares st.mu.
var clankerLaneClaimLockWait = 2 * time.Second

// lockLedgerLocked takes the ledger's cross-process file lock and re-reads
// the file under it, so a mutation sees every claim another process took and
// the read-modify-persist step is serialized against every other writer. The
// returned func releases the lock; nil means the store has no ledger file or
// the lock could not be taken within clankerLaneClaimLockWait. While the lock
// is not held persistLocked writes NOTHING: a mutation then runs on the state
// already held and stays process-local (the claim TTL still bounds every
// holder), because writing a stale view would erase peers' live claims from
// the shared file. Callers hold st.mu.
func (st *clankerLaneClaimStore) lockLedgerLocked() func() {
	if st == nil || st.path == "" {
		return nil
	}
	lockPath := st.path + ".lock"
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		slog.Warn("lane claim ledger lock unavailable; claim stays process-local", "path", lockPath, "error", err)
		return nil
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		slog.Warn("lane claim ledger lock unavailable; claim stays process-local", "path", lockPath, "error", err)
		return nil
	}
	if err := filelock.LockExclusive(f, clankerLaneClaimLockWait); err != nil {
		_ = f.Close()
		if errors.Is(err, filelock.ErrBusy) {
			slog.Warn("lane claim ledger lock timed out; claim stays process-local", "path", lockPath, "wait", clankerLaneClaimLockWait)
		} else {
			slog.Warn("lane claim ledger lock failed; claim stays process-local", "path", lockPath, "error", err)
		}
		return nil
	}
	st.lockHeld = true
	st.refreshLocked()
	return func() {
		st.lockHeld = false
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
}

// persistLocked writes the ledger atomically: temp file in the same
// directory, rename over the old one (pkg/atomicfile: unique temp name,
// fsync). It writes only while the ledger lock is held. Best-effort, like the server's other
// durable state: a failed write leaves the in-memory state authoritative for
// this process, and the claim TTL still bounds every holder. Lapsed
// settlements are dropped here so the file cannot grow without a writer to
// clean it. Callers hold st.mu (and, on a mutation, the ledger lock).
func (st *clankerLaneClaimStore) persistLocked() {
	if st == nil || st.path == "" || !st.lockHeld {
		return
	}
	claims := make([]clankerLaneClaim, 0, len(st.claims))
	for _, c := range st.claims {
		claims = append(claims, c)
	}
	sort.Slice(claims, func(i, j int) bool { return claims[i].ClaimKey < claims[j].ClaimKey })
	settled := st.settled
	if len(settled) > 0 {
		now := st.now()
		settled = make(map[string]clankerLaneSettlement, len(st.settled))
		for k, s := range st.settled {
			if now.Before(s.Until) {
				settled[k] = s
			}
		}
	}
	// A dead-holder count nobody added to for the forget window is dropped
	// here, like a lapsed settlement.
	for k, rec := range st.deadHolders {
		if st.now().Sub(rec.At) >= clankerLaneDeadHolderForget {
			delete(st.deadHolders, k)
		}
	}
	data, err := json.MarshalIndent(clankerLaneClaimLedgerFile{
		Version:  clankerLaneClaimLedgerVersion,
		Claims:   claims,
		Settled:  settled,
		Releases: st.releaseLog,
		// No-progress records past retention are dropped on write.
		NoProgress:      st.livingNoProgressLocked(st.now()),
		NoWork:          st.noWork,
		BaseOffers:      st.baseOffers,
		Rulings:         st.rulings,
		Recommendations: st.recommendations,
		DeadHolders:     st.deadHolders,
	}, "", "  ")
	if err != nil {
		slog.Error("lane claim ledger marshal failed", "error", err)
		return
	}
	if err := os.MkdirAll(filepath.Dir(st.path), 0o755); err != nil {
		slog.Error("lane claim ledger write failed", "path", st.path, "error", err)
		return
	}
	if err := atomicfile.WriteFile(st.path, data, 0o600); err != nil {
		slog.Error("lane claim ledger write failed", "path", st.path, "error", err)
	}
}
