package main

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Durable record of the PRs the relay opened for a lane (#20638). PR
// ownership otherwise comes from the audit trail's agent_pr_created rows
// within auditPRAttributionWindow, so on a PAT hive (where the author login
// is a person's, not an App bot) a hive PR older than the window counted as a
// person's and the person's-PR guard refused lane writes to it. Every PR the
// owner cache sees in the window is appended here, and a PR the window no
// longer holds is answered from this record. Only rows auditPRAgentsOpened
// keeps are recorded (reused and duplicate PRs excluded), so a lane can never
// make a person's PR its own through this file. A PR body marker is not used:
// people and lanes can edit a body, so it cannot prove ownership.

const (
	// relayOpenedPRsPathEnvVar overrides where the record lives.
	relayOpenedPRsPathEnvVar = "HIVE_RELAY_OPENED_PRS_PATH"
	// relayOpenedPRsDefaultPath sits on the /data volume so the record
	// survives pod rolls.
	relayOpenedPRsDefaultPath = "/data/relay-opened-prs.jsonl"
)

// relayOpenedRow is one line of the record.
type relayOpenedRow struct {
	PR    string `json:"pr"` // "owner/repo#number"
	Agent string `json:"agent"`
}

// relayOpenedRecord is the append-only record. The zero value is unusable;
// build it with newRelayOpenedRecord.
type relayOpenedRecord struct {
	mu     sync.Mutex
	path   string
	loaded bool
	// fileMissing is set when the first load found no record on disk: the
	// rollout (or a lost volume). backfillDone guards the one full scan of
	// the audit trail that seeds the record in that case.
	fileMissing  bool
	backfillDone bool
	owners       map[string]string // lower-cased "owner/repo#number" -> agent, on file
	// unsaved holds PRs whose append failed: answered in memory, written
	// again on the next remember.
	unsaved map[string]string
}

func newRelayOpenedRecord(path string) *relayOpenedRecord {
	return &relayOpenedRecord{path: path, owners: map[string]string{}, unsaved: map[string]string{}}
}

var (
	relayOpenedRecordOnce   sync.Once
	relayOpenedRecordShared *relayOpenedRecord
)

// sharedRelayOpenedRecord is the one process-wide record the proxy's OwnPR
// seam and the relay-opened PR lookup both read and feed.
func sharedRelayOpenedRecord() *relayOpenedRecord {
	relayOpenedRecordOnce.Do(func() {
		path := strings.TrimSpace(os.Getenv(relayOpenedPRsPathEnvVar))
		if path == "" {
			path = relayOpenedPRsDefaultPath
		}
		relayOpenedRecordShared = newRelayOpenedRecord(path)
	})
	return relayOpenedRecordShared
}

// loadLocked reads the file once. A missing or unreadable file is an empty
// record (the audit window still answers); malformed lines are skipped.
func (r *relayOpenedRecord) loadLocked() {
	if r.loaded {
		return
	}
	r.loaded = true
	f, err := os.Open(filepath.Clean(r.path))
	if err != nil {
		r.fileMissing = os.IsNotExist(err)
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var row relayOpenedRow
		if json.Unmarshal(sc.Bytes(), &row) != nil {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(row.PR))
		agent := strings.TrimSpace(row.Agent)
		if key == "" || agent == "" {
			continue
		}
		r.owners[key] = agent
	}
}

// backfill seeds the record once per process, and only when no record file
// existed at load, from load(time.Time{}): the whole audit trail rather than
// the window, so relay-opened PRs already past the audit window when the
// record is first rolled out are kept too. load must return only
// auditPRAgentsOpened rows (reused and duplicate PRs excluded).
func (r *relayOpenedRecord) backfill(load func(since time.Time) map[string]string) {
	if r == nil || load == nil {
		return
	}
	r.mu.Lock()
	r.loadLocked()
	run := r.fileMissing && !r.backfillDone
	r.backfillDone = true
	r.mu.Unlock()
	if !run {
		return
	}
	r.remember(load(time.Time{}))
}

// remember appends every PR in owners the record does not hold yet. A write
// failure keeps the PR in memory, so this process still answers for it, and
// the next remember (the next audit-window load) writes it again.
func (r *relayOpenedRecord) remember(owners map[string]string) {
	if r == nil || len(owners) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loadLocked()
	var lines []byte
	added := map[string]string{}
	for pr, agent := range owners {
		key := strings.ToLower(strings.TrimSpace(pr))
		agent = strings.TrimSpace(agent)
		if key == "" || agent == "" {
			continue
		}
		if _, ok := r.owners[key]; ok {
			continue
		}
		line, err := json.Marshal(relayOpenedRow{PR: pr, Agent: agent})
		if err != nil {
			continue
		}
		lines = append(append(lines, line...), '\n')
		added[key] = agent
	}
	if len(added) == 0 {
		return
	}
	if err := r.appendLines(lines); err != nil {
		for key, agent := range added {
			r.unsaved[key] = agent
		}
		return
	}
	for key, agent := range added {
		r.owners[key] = agent
		delete(r.unsaved, key)
	}
}

func (r *relayOpenedRecord) appendLines(lines []byte) error {
	if err := os.MkdirAll(filepath.Dir(r.path), 0o750); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Clean(r.path), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(lines); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// owner returns the agent the record credits with opening pr
// ("owner/repo#number"), case-insensitively.
func (r *relayOpenedRecord) owner(pr string) (string, bool) {
	if r == nil {
		return "", false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loadLocked()
	key := strings.ToLower(strings.TrimSpace(pr))
	if agent, ok := r.owners[key]; ok && agent != "" {
		return agent, true
	}
	agent, ok := r.unsaved[key]
	return agent, ok && agent != ""
}
