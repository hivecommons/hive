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
	"strings"
	"time"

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
)

// PlanFileSettleAfter is how long a plan file must have been unmodified before
// the ingest reads it. The architect's write is not known to be atomic, and a
// file caught mid-write parses as a shorter (or empty) plan; waiting until the
// mtime has stopped moving means the writer has finished (hivecommons/hive#25168).
// The prompt also asks for a temp-file-and-rename write, which makes the
// window moot for a compliant architect.
const PlanFileSettleAfter = 30 * time.Second

// errPlanFileSettling is returned by readPlanFile for a file modified less than
// PlanFileSettleAfter ago; the ingest leaves it for a later cycle.
var errPlanFileSettling = errors.New("plan file still being written")

// planFileNow is the clock the settle check reads; tests override it.
var planFileNow = time.Now

// PlanFilePrompt is the plan-file path as the architect is told it: relative
// to its BD_DIR, which is the directory of the store that holds the epic.
func PlanFilePrompt(epicID string) string {
	return planFilePromptPrefix + epicID + planFileExt
}

// PlanFilePath is where IngestPendingPlans looks for epicID's plan in store.
// It returns "" when the store has no directory.
func PlanFilePath(store *beads.Store, epicID string) string {
	dir := store.Dir()
	if dir == "" || epicID == "" {
		return ""
	}
	return filepath.Join(dir, PlanFileDirName, epicID+planFileExt)
}

// PlanIngestResult summarizes one IngestPendingPlans pass. Each slice holds
// epic IDs.
type PlanIngestResult struct {
	// Ingested epics had a plan file that produced children this pass.
	Ingested []string
	// AlreadyDecomposed epics were still marked pending but already had
	// children (a CLI run whose marker clear failed); the marker is cleared and
	// no children are added.
	AlreadyDecomposed []string
	// Rejected epics had a plan file that could not be turned into children.
	// The reason is recorded on the epic and the file is moved aside so the
	// next cycle does not retry it; the re-kick throttle and attempt cap decide
	// what happens next.
	Rejected []string
}

// IngestPendingPlans materializes every pending epic in store whose plan file
// exists and has settled (unmodified for PlanFileSettleAfter). It is
// idempotent: an epic is only ingested while decompose_pending is set and it
// has no children, and a successful ingest clears the marker, so running it
// again on the same epic adds nothing. The pending check and the switch out of
// pending happen atomically inside DecomposeFromOutput (ClaimDecompose), so a
// `bd decompose` racing this pass for the same epic leaves exactly one child
// set. Epics still in the design gate are skipped. opts is passed to
// DecomposeFromOutput.
func IngestPendingPlans(store *beads.Store, opts Options) PlanIngestResult {
	var res PlanIngestResult
	if store == nil || store.Dir() == "" {
		return res
	}

	// Create the plan directory so the architect (another UID in the shared
	// node group) can write into it and the daemon can move ingested files
	// aside. Same mode and setgid rule as the store directory itself. It is
	// created even when nothing is pending yet: the eval cycle ingests before
	// it mints and kicks, so a store's first kick must find it in place.
	planDir := filepath.Join(store.Dir(), PlanFileDirName)
	if err := os.MkdirAll(planDir, 0o770); err == nil {
		_ = os.Chmod(planDir, 0o770|os.ModeSetgid)
	}

	var pending, staleClaims []string
	hasChildren := map[string]bool{}
	now := decomposeNow()
	// ReadEach holds the read lock: collect IDs only, act after it returns.
	store.ReadEach(beads.ListFilter{}, func(b *beads.Bead) {
		if parent := b.Meta(MetaParentEpic); parent != "" && b.Meta(MetaOriginBead) == "" {
			hasChildren[parent] = true
		}
		if b.Type != beads.TypeEpic || DesignGated(b) {
			return
		}
		switch {
		case DecomposePending(b):
			pending = append(pending, b.ID)
		case decomposeClaimStale(b.Meta(MetaDecomposePending), now):
			staleClaims = append(staleClaims, b.ID)
		}
	})
	// An abandoned claim goes back to plain pending first, so this pass (and
	// the label trigger and stuck view) see the epic again.
	for _, id := range staleClaims {
		if ok, err := ReclaimStaleDecomposeClaim(store, id); err == nil && ok {
			pending = append(pending, id)
		}
	}

	if len(pending) == 0 {
		return res
	}

	for _, id := range pending {
		path := PlanFilePath(store, id)
		output, err := readPlanFile(path)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errPlanFileSettling) {
			continue
		}
		epic, getErr := store.Get(id)
		if getErr != nil {
			continue
		}
		if hasChildren[id] {
			_ = ClearDecomposePending(store, id)
			_ = os.Rename(path, path+planIngestedSuffix)
			res.AlreadyDecomposed = append(res.AlreadyDecomposed, id)
			continue
		}
		if err == nil {
			_, err = DecomposeFromOutput(store, epic, output, opts)
		}
		if errors.Is(err, ErrDecomposeNotPending) || errors.Is(err, ErrAlreadyDecomposed) {
			// Another writer (a `bd decompose` run) got there between the
			// snapshot above and the claim. Its children are the plan; keep
			// the file for audit rather than rejecting it.
			_ = os.Rename(path, path+planIngestedSuffix)
			res.AlreadyDecomposed = append(res.AlreadyDecomposed, id)
			continue
		}
		if err != nil {
			reason := fmt.Sprintf("plan file %s rejected: %v", filepath.Base(path), err)
			_ = store.SetMetadata(id, MetaDecomposeFailedReason, reason)
			_ = os.Rename(path, path+planRejectedSuffix)
			res.Rejected = append(res.Rejected, id)
			continue
		}
		_ = os.Rename(path, path+planIngestedSuffix)
		res.Ingested = append(res.Ingested, id)
	}
	return res
}

// readPlanFile reads a plan file, refusing anything but a regular file (a
// symlink could otherwise point the daemon at a file the architect cannot
// read itself), anything larger than maxPlanFileBytes, and (with
// errPlanFileSettling) anything modified within PlanFileSettleAfter.
func readPlanFile(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("not a regular file")
	}
	if planFileNow().Sub(info.ModTime()) < PlanFileSettleAfter {
		return "", errPlanFileSettling
	}
	if info.Size() > maxPlanFileBytes {
		return "", fmt.Errorf("larger than %d bytes", maxPlanFileBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxPlanFileBytes))
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(string(data)) == "" {
		return "", fmt.Errorf("empty plan")
	}
	return string(data), nil
}
