package planning

// Daemon-side plan ingest (hivecommons/hive#25156). The request half of
// decomposition (RequestDecompose / RequestDecomposeThrottled) has always run in
// the daemon, but the ingest half only ran when the architect model obeyed the
// prompt and executed `bd decompose` itself. If it wrote the plan and stopped,
// the epic sat in decompose_pending until the attempt cap failed it.
//
// The prompt now names a fixed plan file under the store the epic lives in
// (BD_DIR/plans/<epic>.plan). IngestPendingPlans runs on the eval cycle, finds
// that file for every pending epic, and materializes the children through the
// same DecomposeFromOutput the CLI uses. The CLI keeps working: an epic it has
// already decomposed is no longer pending, so the ingest leaves it alone.

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/hivecommons/hive/pkg/beads"
)

// PlanFileDirName is the subdirectory of a bead store's directory where the
// architect writes plan files for the daemon to ingest.
const PlanFileDirName = "plans"

const (
	planFileExt          = ".plan"
	planIngestedSuffix   = ".ingested"
	planRejectedSuffix   = ".rejected"
	maxPlanFileBytes     = 1 << 20
	planFilePromptPrefix = "$BD_DIR/" + PlanFileDirName + "/"
	// maxPlanFileIDLen bounds the epic ID that may name a plan file; bead IDs
	// are 12 characters, so anything near this came from outside the store.
	maxPlanFileIDLen = 128
	// planDirPerm is the mode of plans/ (setgid is added on top): the daemon
	// and the architect share the store's node group, nobody else reads plans.
	planDirPerm = 0o770
)

// PlanFileSettleAfter is how long a plan file must have been unmodified before
// the ingest reads it. The architect's write is not known to be atomic, and a
// file caught mid-write parses as a shorter (or empty) plan; waiting until the
// mtime has stopped moving means the writer has finished (hivecommons/hive#25168).
// The prompt also asks for a temp-file-and-rename write, which makes the
// window moot for a compliant architect.
const PlanFileSettleAfter = 30 * time.Second

// PlanFileFutureSkewTolerance bounds how far ahead of the daemon's clock a plan
// file's mtime may be and still count as "just written". A writer on a
// slightly skewed clock settles PlanFileSettleAfter after its mtime, as usual;
// a file dated further ahead than this cannot be aged by the daemon's clock at
// all and would otherwise never settle, so it is read as if it had settled.
const PlanFileFutureSkewTolerance = 5 * time.Minute

// errPlanFileSettling is returned by planDir.readPlan for a file modified less than
// PlanFileSettleAfter ago; the ingest leaves it for a later cycle.
var errPlanFileSettling = errors.New("plan file still being written")

// planFileSettlingError carries how far the file is from settling so the
// deferral names the wait (and a skewed clock) instead of hiding it.
type planFileSettlingError struct{ age time.Duration }

func (e *planFileSettlingError) Error() string {
	if e.age < 0 {
		return fmt.Sprintf("plan file mtime is %s ahead of the daemon clock; waiting for it to settle", (-e.age).Round(time.Second))
	}
	return fmt.Sprintf("plan file modified %s ago; waiting %s for it to settle", e.age.Round(time.Second), PlanFileSettleAfter)
}

func (e *planFileSettlingError) Is(target error) bool { return target == errPlanFileSettling }

// errPlanFileInvalid wraps every planDir.readPlan error that is the file's own
// fault (not a regular file, too large, empty). Those reject the plan; any
// other read error (EIO, EACCES) leaves it for a later pass.
var errPlanFileInvalid = errors.New("invalid plan file")

// PlanFilePrompt is the plan-file path as the architect is told it: relative
// to its BD_DIR, which is the directory of the store that holds the epic.
func PlanFilePrompt(epicID string) string {
	return planFilePromptPrefix + epicID + planFileExt
}

// PlanFilePath is where IngestPendingPlans looks for epicID's plan in store.
// It returns "" when the store has no directory or epicID cannot name a file
// inside plans/ (see planFileName).
func PlanFilePath(store *beads.Store, epicID string) string {
	dir := store.Dir()
	name := planFileName(epicID)
	if dir == "" || name == "" {
		return ""
	}
	return filepath.Join(dir, PlanFileDirName, name)
}

// planFileName is epicID's plan file name inside plans/, or "" when epicID is
// not a plain ID. Bead IDs are not validated when a store is loaded, so an ID
// carrying a path separator or other bytes would otherwise let a planted bead
// point the daemon's read and rename outside plans/.
func planFileName(epicID string) string {
	if epicID == "" || len(epicID) > maxPlanFileIDLen || epicID == "." || epicID == ".." {
		return ""
	}
	for _, r := range epicID {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
		default:
			return ""
		}
	}
	return epicID + planFileExt
}

// PlanIngestDeferral is a pending epic the pass could not act on and left as
// it was, with the reason.
type PlanIngestDeferral struct {
	EpicID string
	Reason string
}

// PlanIngestRejection is a pending epic whose plan file was refused, with the
// reason that was recorded on the epic as decompose_failed_reason.
type PlanIngestRejection struct {
	EpicID string
	Reason string
}

// PlanIngestResult summarizes one IngestPendingPlans pass.
type PlanIngestResult struct {
	// Ingested lists the epics whose plan file produced children this pass.
	Ingested []string
	// AlreadyDecomposed lists epics that were still marked pending but already
	// had children (a CLI run whose marker clear failed), or that another
	// writer finished decomposing during this pass; the marker is cleared and
	// no children are added. No plan file is needed for this.
	AlreadyDecomposed []string
	// Rejected lists epics whose plan file could not be turned into children
	// because of the plan itself (no tasks, too many tasks, not a regular
	// file, too large). The reason is recorded on the epic and the file is
	// moved aside so the next cycle does not retry it; the re-kick throttle
	// and attempt cap decide what happens next.
	Rejected []PlanIngestRejection
	// Deferred lists pending epics the pass left untouched for a later pass,
	// with the reason: the plan file is still settling, another writer holds
	// the materialization claim right now, a store write failed (disk full,
	// read-only beads.json), the plan file or the epic could not be read, or
	// the epic ID cannot name a plan file at all. The plan is not blamed and
	// no plan file need have been read. An epic with no plan file yet is not
	// listed: that is the normal state between kick and plan.
	Deferred []PlanIngestDeferral
	// DirErr is set when the plans/ directory could not be created or opened
	// safely (a symlink or non-directory in its place, or a mode the daemon
	// could not enforce); nothing is ingested from the store this pass.
	// Without it an operator would only see the attempt cap's "no plan
	// arrived" and blame the model.
	DirErr error
}

// IngestPendingPlans materializes every pending epic in store whose plan file
// exists and has settled (unmodified for PlanFileSettleAfter). It is
// idempotent: an epic is only ingested while decompose_pending is set and it
// has no children, and a successful ingest clears the marker, so running it
// again on the same epic adds nothing. The pending check and the switch out of
// pending happen atomically inside the claim taken by decomposeFromOutput,
// against the refreshed store rather than this pass's snapshot, so a
// `bd decompose` racing this pass for the same epic leaves exactly one child
// set. A materialization that fails part-way rolls its children back before
// the claim is released, so the next pass retries the whole plan instead of
// mistaking the fragment for a decomposition; a writer that died mid-way
// leaves a stale claim, and its fragment is rolled back the same way when the
// claim is reclaimed. Epics still in the design gate
// are skipped. opts is passed to DecomposeFromOutput.
//
// plans/ sits in an agent-writable store directory, so every file operation
// goes through one O_NOFOLLOW directory descriptor: a symlink planted as
// plans/ or as a plan file is refused, and the inode that is checked is the
// one that is read.
func IngestPendingPlans(store *beads.Store, opts Options) PlanIngestResult {
	var res PlanIngestResult
	if store == nil || store.Dir() == "" {
		return res
	}

	// Create the plan directory so the architect (another UID in the shared
	// node group) can write into it and the daemon can move ingested files
	// aside. It is created even when nothing is pending yet: the eval cycle
	// ingests before it mints and kicks, so a store's first kick must find it
	// in place.
	dir, err := openPlanDir(filepath.Join(store.Dir(), PlanFileDirName))
	res.DirErr = err
	if dir == nil {
		return res
	}
	defer dir.Close()

	var pending []string
	staleClaims := map[string]string{} // epic ID -> its abandoned claim value
	hasChildren := map[string]bool{}
	now := decomposeNow()
	// ReadEach holds the read lock: collect IDs only, act after it returns.
	store.ReadEach(beads.ListFilter{}, func(b *beads.Bead) {
		if parent := planChildEpic(b); parent != "" {
			hasChildren[parent] = true
		}
		if b.Type != beads.TypeEpic || DesignGated(b) {
			return
		}
		switch {
		case DecomposePending(b):
			pending = append(pending, b.ID)
		case decomposeClaimStale(b.Meta(MetaDecomposePending), now):
			staleClaims[b.ID] = b.Meta(MetaDecomposePending)
		}
	})
	// An abandoned claim goes back to plain pending first, so this pass (and
	// the label trigger and stuck view) see the epic again. Its writer died
	// before MarkDecomposed (which clears the claim and stamps decomposed_at
	// in one write), so any child it created is a fragment of the plan, not
	// the plan: ReclaimStaleDecomposeClaim rolls those back while it holds the
	// claim, so the whole plan is materialized again rather than the fragment
	// being adopted as the decomposition. A writer that takes over the stale
	// claim before this pass (decomposeFromOutput) runs the same takeover, so
	// neither path adopts it. A rollback that cannot be persisted leaves the
	// abandoned claim in place for the next pass, and says so.
	for _, id := range sortedKeys(staleClaims) {
		ok, err := ReclaimStaleDecomposeClaim(store, id)
		if err != nil {
			res.Deferred = append(res.Deferred, PlanIngestDeferral{EpicID: id, Reason: "reclaiming abandoned claim: " + err.Error()})
			continue
		}
		if !ok {
			continue
		}
		if hasChildren[id] {
			hasChildren[id] = hasPlanChildren(store, id)
		}
		pending = append(pending, id)
	}

	for _, id := range pending {
		name := planFileName(id)
		if name == "" {
			// BuildPrompt sends such an epic to `bd decompose` instead; say
			// so every pass rather than letting the attempt cap report "no
			// plan arrived" for a file that could never have been read.
			res.Deferred = append(res.Deferred, PlanIngestDeferral{EpicID: id, Reason: "epic ID cannot name a plan file under plans/; only `bd decompose` can materialize it"})
			continue
		}
		// Children already exist (a CLI run whose marker clear failed): the
		// repair is clearing the marker, which needs no plan file.
		if hasChildren[id] {
			res.alreadyDecomposed(store, dir, id, name, true)
			continue
		}
		output, err := dir.readPlan(name, now)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if errors.Is(err, errPlanFileSettling) {
			// Visible, so a plan held back by a skewed clock is not
			// mistaken for one that never arrived.
			res.Deferred = append(res.Deferred, PlanIngestDeferral{EpicID: id, Reason: err.Error()})
			continue
		}
		if err != nil && !errors.Is(err, errPlanFileInvalid) {
			res.Deferred = append(res.Deferred, PlanIngestDeferral{EpicID: id, Reason: "reading plan file: " + err.Error()})
			continue
		}
		epic, getErr := store.Get(id)
		if getErr != nil {
			res.Deferred = append(res.Deferred, PlanIngestDeferral{EpicID: id, Reason: "reading epic: " + getErr.Error()})
			continue
		}
		if err == nil {
			// The claim is required: the pending check happens against the
			// refreshed store inside the claim, not against the snapshot
			// taken above, so a writer that finished in between is seen.
			_, err = decomposeFromOutput(store, epic, output, opts, true)
		}
		switch {
		case err == nil:
			_ = dir.rename(name, name+planIngestedSuffix)
			res.Ingested = append(res.Ingested, id)
		case errors.Is(err, ErrAlreadyDecomposed):
			// The claim found children the snapshot missed: same repair as
			// the hasChildren case above.
			res.alreadyDecomposed(store, dir, id, name, true)
		case errors.Is(err, ErrDecomposeNotPending):
			// Another writer (a `bd decompose` run) got there between the
			// snapshot above and the claim. Only when it has finished (the
			// marker is gone and decomposed_at is stamped) are its children
			// the plan. While its claim is live it may still fail and hand
			// the epic back to pending, so the file stays for that case; a
			// request withdrawn in the window leaves the file too.
			fresh, gerr := store.Get(id)
			if gerr == nil && fresh.Meta(MetaDecomposePending) == "" && Decomposed(fresh) {
				res.alreadyDecomposed(store, dir, id, name, false)
				continue
			}
			reason := "another writer is materializing this epic"
			if gerr == nil && fresh.Meta(MetaDecomposePending) == "" {
				reason = "epic is no longer requested for decomposition"
			}
			res.Deferred = append(res.Deferred, PlanIngestDeferral{EpicID: id, Reason: reason})
		case errors.Is(err, errPlanFileInvalid), errors.Is(err, ErrPlanNoTasks), errors.Is(err, ErrPlanTooManyTasks):
			reason := fmt.Sprintf("plan file %s rejected: %v", name, err)
			// Record the reason before moving the file aside: the file is the
			// only other copy of what went wrong. When the move fails the file
			// stays for the next pass, so skip a reason write that would only
			// rewrite the same value every cycle. The rejection is reported
			// (and audited) when its reason is first recorded or when the
			// file is moved aside, so a failed move neither hides it nor
			// re-audits it every cycle.
			recorded := false
			if epic.Meta(MetaDecomposeFailedReason) != reason {
				if serr := store.SetMetadata(id, MetaDecomposeFailedReason, reason); serr != nil {
					res.Deferred = append(res.Deferred, PlanIngestDeferral{EpicID: id, Reason: "recording rejection: " + serr.Error()})
					continue
				}
				recorded = true
			}
			rerr := dir.rename(name, name+planRejectedSuffix)
			if recorded || rerr == nil {
				res.Rejected = append(res.Rejected, PlanIngestRejection{EpicID: id, Reason: reason})
			}
			if rerr != nil {
				res.Deferred = append(res.Deferred, PlanIngestDeferral{EpicID: id, Reason: "moving rejected plan aside: " + rerr.Error()})
			}
		case errors.Is(err, errMarkDecomposedFailed):
			// The children exist but the marker write failed: keep the
			// file, so a restart that reclaims the claim and rolls the
			// children back can rebuild them from it.
			res.Deferred = append(res.Deferred, PlanIngestDeferral{EpicID: id, Reason: err.Error()})
		default:
			// A store write failed part-way (DecomposeFromOutput rolled back
			// the children it had built and released its claim): the plan is
			// not at fault, so it stays for the next pass.
			res.Deferred = append(res.Deferred, PlanIngestDeferral{EpicID: id, Reason: err.Error()})
		}
	}
	return res
}

// alreadyDecomposed records an epic whose children already exist: with
// markDone it first clears the pending marker (stamping decomposed_at), and on
// a failed write it defers the epic instead. The plan file, if any, is moved
// aside as ingested: the children are the plan.
func (res *PlanIngestResult) alreadyDecomposed(store *beads.Store, dir *planDir, id, name string, markDone bool) {
	if markDone {
		if err := MarkDecomposed(store, id); err != nil {
			res.Deferred = append(res.Deferred, PlanIngestDeferral{EpicID: id, Reason: "clearing decompose_pending: " + err.Error()})
			return
		}
	}
	_ = dir.rename(name, name+planIngestedSuffix)
	res.AlreadyDecomposed = append(res.AlreadyDecomposed, id)
}

// rollbackAbandonedClaimChildren detaches and closes the plan children of
// epicID that were created at or after the abandoned claim (claimValue, a
// "claimed:<RFC3339>" value): the fragment a writer that died mid-way through
// materializeTasks left behind. Children that predate the claim were not
// built by that writer and are kept. An unparseable claim time rolls nothing
// back: without it the fragment cannot be told apart from older children. It
// returns every error persisting a rollback, joined (rollbackPlanChildren);
// callers go through rollbackAbandonedClaim, which undoes the takeover on
// any of them.
func rollbackAbandonedClaimChildren(store *beads.Store, epicID, claimValue string) error {
	claimedAt, err := time.Parse(time.RFC3339, strings.TrimPrefix(claimValue, decomposeClaimPrefix))
	if err != nil {
		return nil
	}
	fragment := &Result{}
	store.ReadEach(beads.ListFilter{}, func(b *beads.Bead) {
		if planChildEpic(b) == epicID && !b.CreatedAt.Before(claimedAt) {
			fragment.Children = append(fragment.Children, b)
		}
	})
	return rollbackFragment(store, epicID, fragment)
}

// rollbackFragment is rollbackPlanChildren for an abandoned claim's fragment.
// Tests replace it to stand in for a persist that fails, which cannot be
// provoked from outside the store without also failing the claim write.
var rollbackFragment = rollbackPlanChildren

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// planDir is an open, symlink-free handle on a store's plans/ directory.
type planDir struct {
	f *os.File
}

// openPlanDir creates path if missing and opens it with O_NOFOLLOW, so a
// symlink planted in its place (the store directory is agent-writable) is
// refused rather than followed. The permission fix-up runs on the descriptor:
// a path-based chmod would follow a symlink and re-permission whatever it
// points at. Mode and setgid match the store directory itself. Ownership is
// not checked (the daemon created the directory, and anyone who can plant a
// directory in the store can already write the store), but a directory whose
// mode cannot be enforced is refused: reading plans from a directory with
// permissions the daemon does not control would widen who can inject plan
// content, so the failure closes rather than opens.
func openPlanDir(path string) (*planDir, error) {
	// MkdirAll leaves an existing entry alone; whether it is a real
	// directory is decided by the O_NOFOLLOW open below.
	if err := os.MkdirAll(path, planDirPerm); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("planning: creating plan directory %s: %w", path, err)
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("planning: opening plan directory %s (a symlink or non-directory is refused): %w", path, err)
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("planning: stat plan directory %s: %w", path, err)
	}
	if want := os.ModeDir | os.ModeSetgid | planDirPerm; info.Mode()&(os.ModeDir|os.ModeSetgid|os.ModePerm) != want {
		if err := f.Chmod(os.ModeSetgid | planDirPerm); err != nil {
			f.Close()
			return nil, fmt.Errorf("planning: setting mode on plan directory %s (refusing to read plans from a directory whose mode the daemon cannot enforce): %w", path, err)
		}
	}
	return &planDir{f: f}, nil
}

func (d *planDir) Close() error { return d.f.Close() }

func (d *planDir) fd() int { return int(d.f.Fd()) }

// rename moves a plan file aside within plans/.
func (d *planDir) rename(from, to string) error {
	return unix.Renameat(d.fd(), from, d.fd(), to)
}

// readPlan reads plans/<name>. The file is opened O_NOFOLLOW|O_NONBLOCK and
// every check runs on the opened descriptor, so a symlink (which could point
// the daemon at a file the architect cannot read itself) or a FIFO is refused,
// and the size and settle checks apply to the inode actually read. O_NOFOLLOW
// does not see hard links, so a regular file with more than one link is
// refused too: the prompt's temp-file-and-rename write always leaves exactly
// one, and a second link could alias a file outside plans/. A file
// modified within PlanFileSettleAfter of now (or dated ahead of now by less
// than PlanFileFutureSkewTolerance) returns an error matching
// errPlanFileSettling that says how far off it is; one dated further ahead
// than that cannot be aged at all and is read as settled, since the prompt's
// temp-file-and-rename write makes the settle window a safety net only.
// Errors that are the file's own fault wrap errPlanFileInvalid.
func (d *planDir) readPlan(name string, now time.Time) (string, error) {
	fd, err := unix.Openat(d.fd(), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ELOOP) {
		return "", fmt.Errorf("%w: not a regular file", errPlanFileInvalid)
	}
	if err != nil {
		return "", &fs.PathError{Op: "open", Path: name, Err: err}
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: not a regular file", errPlanFileInvalid)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Nlink > 1 {
		return "", fmt.Errorf("%w: has %d hard links", errPlanFileInvalid, st.Nlink)
	}
	if age := now.Sub(info.ModTime()); age < PlanFileSettleAfter && age > -PlanFileFutureSkewTolerance {
		return "", &planFileSettlingError{age: age}
	}
	// Read one byte past the cap so a file that grew after the stat is
	// refused rather than silently truncated.
	data, err := io.ReadAll(io.LimitReader(f, maxPlanFileBytes+1))
	if err != nil {
		return "", err
	}
	if info.Size() > maxPlanFileBytes || len(data) > maxPlanFileBytes {
		return "", fmt.Errorf("%w: larger than %d bytes", errPlanFileInvalid, maxPlanFileBytes)
	}
	if strings.TrimSpace(string(data)) == "" {
		return "", fmt.Errorf("%w: empty plan", errPlanFileInvalid)
	}
	return string(data), nil
}
