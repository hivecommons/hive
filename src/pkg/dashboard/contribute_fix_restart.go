package dashboard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/atomicfile"
	"github.com/hivecommons/hive/pkg/fixqueue"
)

// Running fix tasks across a hub restart.
//
// The fix queue lives in memory, so a new hub does not know the fix tasks the
// old one handed out. Each running task therefore has one small file beside
// task-leases.json. When a relay reports on a fix task the new hub does not
// know, the hub reads that file and books the task again. One file per task,
// because the old and the new hub run side by side for some seconds and would
// overwrite each other's copy of a shared file.

// fixRecordMaxAge is how old the file of a task no hub settled may get.
const fixRecordMaxAge = time.Hour

// fixTaskIDPattern is the form of a scheduler dispatch id. The id in a relay's
// message becomes a file name, so nothing else is looked up.
var fixTaskIDPattern = regexp.MustCompile(`^fix-[0-9a-z]+-[0-9]+$`)

// fixTaskRecord is one running fix task on disk.
type fixTaskRecord struct {
	ID     string          `json:"id"`
	Holder string          `json:"holder"`
	Mode   fixqueue.Mode   `json:"mode"`
	At     time.Time       `json:"at"`
	Items  []fixqueue.Item `json:"items"`
	// Session is the relay's session label. With Holder it names the relay
	// again after it reconnects.
	Session string `json:"session,omitempty"`
	// Lent says the hive lent a push key for the task. The key itself is
	// never written.
	Lent     bool   `json:"lent,omitempty"`
	Tier     string `json:"tier,omitempty"`
	Head     string `json:"head,omitempty"`
	HeadRepo string `json:"head_repo,omitempty"`
	HeadRef  string `json:"head_ref,omitempty"`
}

func (h *ContributeWSHub) fixRecordDir() string {
	return filepath.Join(filepath.Dir(h.taskLeasesPath()), "fix-tasks")
}

func (h *ContributeWSHub) fixRecordPath(taskID string) string {
	return filepath.Join(h.fixRecordDir(), taskID+".json")
}

// recordFixTask writes d, just handed to holder's relay session, to disk. A
// failed write is logged only: the task then does not survive a restart, as
// before.
func (h *ContributeWSHub) recordFixTask(holder, session string, d *fixqueue.Dispatch) {
	if !h.persistTaskLedgers || holder == "" || !fixTaskIDPattern.MatchString(d.ID) {
		return
	}
	rec := fixTaskRecord{ID: d.ID, Holder: holder, Session: session, Mode: d.Mode, At: d.At, Items: d.Items}
	if k := h.fixPushKeyOf(d.ID); k != nil {
		rec.Lent, rec.Tier, rec.Head, rec.HeadRepo, rec.HeadRef = true, k.tier, k.head, k.headRepo, k.headRef
	}
	data, err := json.Marshal(rec)
	if err == nil {
		err = os.MkdirAll(h.fixRecordDir(), 0o755)
	}
	if err == nil {
		err = atomicfile.WriteFile(h.fixRecordPath(d.ID), data, 0o600)
	}
	if err != nil {
		h.logger.Warn("[contribute-ws] fix-pr task not written to disk; a restart will drop it", "task", d.ID, "error", err)
		return
	}
	h.noteFixRecord(d.ID)
}

// noteFixRecord remembers that this hub booked taskID.
func (h *ContributeWSHub) noteFixRecord(taskID string) {
	h.fixRecordsMu.Lock()
	defer h.fixRecordsMu.Unlock()
	if h.fixRecords == nil {
		h.fixRecords = map[string]bool{}
	}
	h.fixRecords[taskID] = true
}

// restoreFixTask books fix task taskID again for c's contributor when an
// earlier hub handed it to them and this hub has never booked it. It reports
// whether it did. It works for leaseHandoverWindow after boot, and refuses a
// PR somebody else has taken since.
func (h *ContributeWSHub) restoreFixTask(c *ContributorConnection, taskID string) bool {
	if c == nil || c.profile == nil || !h.persistTaskLedgers || !fixTaskIDPattern.MatchString(taskID) {
		return false
	}
	h.leaseMu.Lock()
	handover := h.inLeaseHandover(time.Now())
	h.leaseMu.Unlock()
	h.fixRecordsMu.Lock()
	known := h.fixRecords[taskID]
	h.fixRecordsMu.Unlock()
	if !handover || known {
		return false
	}
	data, err := os.ReadFile(h.fixRecordPath(taskID))
	if err != nil {
		return false
	}
	var rec fixTaskRecord
	if json.Unmarshal(data, &rec) != nil || rec.ID != taskID || !strings.EqualFold(rec.Holder, c.profile.GitHubUsername) {
		return false
	}
	// One PR, one fixer: a lane worker may have claimed it since the restart.
	unlockFixers, free := h.lockFixersForDispatch(rec.Items, fixerAsker{relay: c, taskID: taskID})
	defer unlockFixers()
	d := fixqueue.Dispatch{ID: rec.ID, Holder: rec.Holder, Mode: rec.Mode, At: rec.At, Items: rec.Items}
	if !free || !h.fixQueue().Restore(d, c.connID, fixqueue.DefaultLeaseTTL) {
		return false
	}
	h.noteFixRecord(taskID)
	for _, it := range rec.Items {
		h.rememberFixOwner(rec.Holder, it.Key())
	}
	if rec.Lent && len(rec.Items) == 1 {
		h.fixPushKeysMu.Lock()
		if h.fixPushKeys == nil {
			h.fixPushKeys = map[string]*fixPushKey{}
		}
		h.fixPushKeys[taskID] = &fixPushKey{
			login: rec.Holder, repo: h.canonicalRepoKey(rec.Items[0].Repo), number: rec.Items[0].Number, tier: rec.Tier,
			head: rec.Head, headRepo: rec.HeadRepo, headRef: rec.HeadRef,
		}
		h.fixPushKeysMu.Unlock()
	}
	h.logger.Info("[contribute-ws] fix-pr task taken over from the hub before the restart", "username", rec.Holder, "task", taskID, "prs", len(rec.Items))
	return true
}

// earlierHubFixTasks returns the fix tasks an earlier hub handed out that this
// hub has not booked, and until when they are kept for their relays. For
// leaseHandoverWindow after boot those relays may still report on them
// (restoreFixTask), so nobody else is handed one of their PRs. Nil after that.
// The files are read again once the last read is older than reuse.
func (h *ContributeWSHub) earlierHubFixTasks(now time.Time, reuse time.Duration) (tasks []fixTaskRecord, until time.Time) {
	if !h.persistTaskLedgers || h.fixHandoverOver.Load() {
		return nil, time.Time{}
	}
	h.leaseMu.Lock()
	loaded, handover := h.leasesLoadedAt, h.inLeaseHandover(now)
	h.leaseMu.Unlock()
	if !handover {
		if !loaded.IsZero() && time.Since(loaded) > leaseHandoverWindow {
			// It does not come back: later calls need no lease lock.
			h.fixHandoverOver.Store(true)
		}
		return nil, time.Time{}
	}
	h.fixRecordsMu.Lock()
	onDisk, fresh := h.fixRecordsRead, reuse > 0 && time.Since(h.fixRecordsReadAt) < reuse
	h.fixRecordsMu.Unlock()
	if !fresh {
		onDisk = h.readFixTaskRecords()
	}
	h.fixRecordsMu.Lock()
	defer h.fixRecordsMu.Unlock()
	if !fresh {
		h.fixRecordsRead, h.fixRecordsReadAt = onDisk, time.Now()
	}
	for _, rec := range onDisk {
		if !h.fixRecords[rec.ID] {
			tasks = append(tasks, rec)
		}
	}
	return tasks, loaded.Add(leaseHandoverWindow)
}

// readFixTaskRecords reads every fix task file that can be read.
func (h *ContributeWSHub) readFixTaskRecords() []fixTaskRecord {
	entries, err := os.ReadDir(h.fixRecordDir())
	if err != nil {
		return nil
	}
	var out []fixTaskRecord
	for _, e := range entries {
		id, isRecord := strings.CutSuffix(e.Name(), ".json")
		if !isRecord || !fixTaskIDPattern.MatchString(id) {
			continue
		}
		data, err := os.ReadFile(h.fixRecordPath(id))
		var rec fixTaskRecord
		if err == nil && json.Unmarshal(data, &rec) == nil && rec.ID == id {
			out = append(out, rec)
		}
	}
	return out
}

// recordedFixPRs returns the keys of the PRs of earlierHubFixTasks. ready is
// the relay asking for work, or nil. A non-nil ready says it runs nothing, so
// its own tasks are not kept from it; a nil ready exempts nobody.
func (h *ContributeWSHub) recordedFixPRs(ready *ContributorConnection, now time.Time) map[string]bool {
	held := map[string]bool{}
	tasks, _ := h.earlierHubFixTasks(now, 0)
	for _, rec := range tasks {
		if ready.isRecordedHolder(rec) {
			continue
		}
		for _, it := range rec.Items {
			held[it.Key()] = true
		}
	}
	return held
}

// withoutRecordedFixes drops from takeable the queued PRs of recordedFixPRs.
// They stay queued and are offered again once the window is over.
func (h *ContributeWSHub) withoutRecordedFixes(ready *ContributorConnection, takeable map[string]fixTake) map[string]fixTake {
	if len(takeable) == 0 {
		return takeable
	}
	for key := range h.recordedFixPRs(ready, time.Now()) {
		delete(takeable, key)
	}
	return takeable
}

// dropEndedFixRecords removes the files of the fix tasks this hub booked that
// are no longer in flight, and files nobody claimed within fixRecordMaxAge.
func (h *ContributeWSHub) dropEndedFixRecords(sched *fixqueue.Scheduler, now time.Time) {
	if !h.persistTaskLedgers {
		return
	}
	// The booked ids are read before the in-flight set: a task booked in
	// between is then in neither or in both.
	h.fixRecordsMu.Lock()
	booked := make([]string, 0, len(h.fixRecords))
	for id := range h.fixRecords {
		booked = append(booked, id)
	}
	h.fixRecordsMu.Unlock()
	inFlight := map[string]bool{}
	for _, d := range sched.InFlight("") {
		inFlight[d.ID] = true
	}
	for _, id := range booked {
		if inFlight[id] {
			continue
		}
		if err := os.Remove(h.fixRecordPath(id)); err != nil && !os.IsNotExist(err) {
			continue
		}
		h.fixRecordsMu.Lock()
		delete(h.fixRecords, id)
		h.fixRecordsMu.Unlock()
	}
	h.leaseMu.Lock()
	handover := h.inLeaseHandover(now)
	h.leaseMu.Unlock()
	if handover {
		return
	}
	entries, err := os.ReadDir(h.fixRecordDir())
	if err != nil {
		return
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || inFlight[strings.TrimSuffix(e.Name(), ".json")] || now.Sub(info.ModTime()) < fixRecordMaxAge {
			continue
		}
		_ = os.Remove(filepath.Join(h.fixRecordDir(), e.Name()))
	}
}
