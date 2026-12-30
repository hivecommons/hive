package retro

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/natefinch/lumberjack.v2"
)

// Knowledge-advisor decision store (hivecommons/hive#17211). The ranking
// decorator writes one compact record per decision; the retro lane reads them
// back through AdvisorDecisionReader, joined on the kick's primed issue refs.
// Prompt history records deliveries only, so holdout decisions would never
// reach the lane through it.
const (
	// AdvisorDecisionsPath is the JSONL file on the spoke's PVC, rotated
	// alongside it like prompt-history.jsonl.
	AdvisorDecisionsPath = "/data/knowledge-advisor-decisions.jsonl"

	// A record is ~250 bytes, and every decision is recorded, not only the
	// paid model calls (hivecommons/hive#28619): a busy hive writes ~1,500 a
	// day, so the 5 MiB active file holds about two weeks and the backups
	// about two months in total. loadFromDisk reads the backups as well, up
	// to the ring cap below, so a restart keeps that window instead of only
	// the active file's slice of it.
	advisorDecisionsMaxSizeMB  = 5
	advisorDecisionsMaxBackups = 3
	advisorDecisionsMaxAgeDays = 90

	// advisorDecisionsRingCap is how many records are held in memory for the
	// lane's reads: about two weeks at the busy-hive rate above.
	advisorDecisionsRingCap = 20000
)

// AdvisorDecisionRecord is one persisted advisor decision. It deliberately has
// no reason, prompt or pane text field: only what the arm comparison needs.
type AdvisorDecisionRecord struct {
	Timestamp string   `json:"ts"`
	Agent     string   `json:"agent"`
	Kick      string   `json:"kick"`
	Refs      []string `json:"refs,omitempty"`
	Mode      string   `json:"mode"`
	Arm       string   `json:"arm"`
	Outcome   string   `json:"outcome"`
	Slug      string   `json:"slug,omitempty"`
	// Cost and latency of the model call, when one was made. Older records
	// and decisions that never reached the model carry none (hivecommons/hive#18897).
	LatencyMS        int64 `json:"latency_ms,omitempty"`
	PromptTokens     int   `json:"prompt_tokens,omitempty"`
	CompletionTokens int   `json:"completion_tokens,omitempty"`
	// Verdict is the model call's verdict (pick, null, error, over-budget,
	// ...), which a held-out decision's outcome hides. Budget names the
	// exhausted budget on an over-budget verdict. ErrorClass and ErrorReason
	// say why an error verdict got no answer: a coarse class and a redacted,
	// bounded reason (HTTP status, provider error code, scrubbed message).
	// None of them carries key material or prompt text; older records carry
	// none (hivecommons/hive#17054 evidence pass 2).
	Verdict     string `json:"verdict,omitempty"`
	Budget      string `json:"budget,omitempty"`
	ErrorClass  string `json:"error_class,omitempty"`
	ErrorReason string `json:"error_reason,omitempty"`
}

// AdvisorVerdictRateLimited is the model-call verdict on a decision whose
// call the endpoint answered 429. It is the same string as the outcome
// constant (hivecommons/hive#18151): a rate-limited decision is counted but
// assigns no arm.
const AdvisorVerdictRateLimited = AdvisorOutcomeRateLimited

// AdvisorDecisionArm is the arm a decision belongs to: holdout when the kick
// was held out, shadow in shadow mode, deliver otherwise.
func AdvisorDecisionArm(mode, outcome string) string {
	if outcome == "held-out" {
		return AdvisorArmHoldout
	}
	return armOfMode(mode)
}

// AdvisorDecisionStore is a durable, bounded store of advisor decisions. It
// implements AdvisorDecisionReader.
type AdvisorDecisionStore struct {
	mu     sync.Mutex
	writer *lumberjack.Logger
	ring   []AdvisorDecisionRecord
}

// OpenAdvisorDecisionStore opens the store at AdvisorDecisionsPath when the
// PVC is mounted and is purely in-memory otherwise, mirroring prompt history.
func OpenAdvisorDecisionStore() *AdvisorDecisionStore {
	if _, err := os.Stat("/data"); err == nil {
		return NewAdvisorDecisionStore(AdvisorDecisionsPath)
	}
	return NewAdvisorDecisionStore("")
}

// NewAdvisorDecisionStore opens a store backed by path; an empty path keeps it
// in memory only.
func NewAdvisorDecisionStore(path string) *AdvisorDecisionStore {
	s := &AdvisorDecisionStore{}
	if path != "" {
		s.writer = &lumberjack.Logger{
			Filename:   path,
			MaxSize:    advisorDecisionsMaxSizeMB,
			MaxBackups: advisorDecisionsMaxBackups,
			MaxAge:     advisorDecisionsMaxAgeDays,
			Compress:   true,
		}
		s.loadFromDisk(path)
	}
	return s
}

// loadFromDisk repopulates the ring from the active JSONL file and the rotated
// lumberjack backups beside it, oldest first, so a restart does not lose the
// decisions that already rotated out of the active file
// (hivecommons/hive#28619). Malformed lines such as a final line truncated by
// a kill mid-write are skipped, and the ring keeps only its cap of newest
// records.
func (s *AdvisorDecisionStore) loadFromDisk(path string) {
	for _, backup := range advisorDecisionBackups(path) {
		s.loadFile(backup)
	}
	s.loadFile(path)
	if len(s.ring) > advisorDecisionsRingCap {
		// Copy, as Record's trim does, so the dropped records' backing array
		// is not kept alive by the re-slice.
		s.ring = append(s.ring[:0:0], s.ring[len(s.ring)-advisorDecisionsRingCap:]...)
	}
}

// loadFile appends the records of one JSONL file to the ring, decompressing a
// rotated .gz backup. An unreadable file is skipped, as are malformed lines.
func (s *AdvisorDecisionStore) loadFile(path string) {
	data, err := readAdvisorDecisionFile(path)
	if err != nil {
		return
	}
	for _, line := range bytes.Split(data, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var rec AdvisorDecisionRecord
		if json.Unmarshal(line, &rec) != nil || rec.Agent == "" || rec.Kick == "" {
			continue
		}
		s.ring = append(s.ring, rec)
	}
}

// readAdvisorDecisionFile reads a plain or gzip-compressed JSONL file.
func readAdvisorDecisionFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if !strings.HasSuffix(path, ".gz") {
		return io.ReadAll(f)
	}
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer func() { _ = zr.Close() }()
	return io.ReadAll(zr)
}

// advisorDecisionBackupStamp is lumberjack's rotation timestamp layout: the
// suffix between the active file's base name and its extension in a backup's
// name. The store's logger leaves LocalTime unset, so lumberjack stamps UTC.
const advisorDecisionBackupStamp = "2006-01-02T15-04-05.000"

// advisorDecisionBackups lists the rotated backups of the active file at
// path, oldest first, as lumberjack names them: the base name, a rotation
// timestamp, the original extension and, once the async compression ran, a
// .gz suffix. A name whose timestamp does not parse is not a backup and is
// left alone. A backup present both plain and gzipped — lumberjack's
// async-compression window — is listed once, as its plain copy: the gzipped
// file may still be incomplete.
func advisorDecisionBackups(path string) []string {
	base := filepath.Base(path)
	ext := filepath.Ext(base)
	stem := base[:len(base)-len(ext)]
	// Lumberjack puts the rotation stamp between the stem and the extension
	// (<stem>-<stamp><ext>), so glob the stem: path+"-*" would only ever
	// match <path>-<stamp>, a shape lumberjack never writes.
	matches, err := filepath.Glob(filepath.Join(filepath.Dir(path), stem+"-*"))
	if err != nil {
		return nil
	}
	plain := map[string]bool{}
	for _, m := range matches {
		if !strings.HasSuffix(m, ".gz") {
			plain[m] = true
		}
	}
	prefix := stem + "-"
	type backup struct {
		stamp time.Time
		path  string
	}
	var out []backup
	for _, m := range matches {
		if strings.HasSuffix(m, ".gz") && plain[strings.TrimSuffix(m, ".gz")] {
			// Both shapes of the same backup exist: read the plain copy only.
			continue
		}
		name := strings.TrimSuffix(filepath.Base(m), ".gz")
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		stamp, err := time.ParseInLocation(advisorDecisionBackupStamp, strings.TrimSuffix(strings.TrimPrefix(name, prefix), ext), time.UTC)
		if err != nil {
			continue
		}
		out = append(out, backup{stamp: stamp, path: m})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].stamp.Equal(out[j].stamp) {
			return out[i].stamp.Before(out[j].stamp)
		}
		return out[i].path < out[j].path
	})
	paths := make([]string, len(out))
	for i, b := range out {
		paths[i] = b.path
	}
	return paths
}

// Record appends one decision. A missing timestamp or arm is filled in.
func (s *AdvisorDecisionStore) Record(rec AdvisorDecisionRecord) {
	if s == nil || rec.Agent == "" || rec.Kick == "" {
		return
	}
	if rec.Timestamp == "" {
		rec.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}
	if rec.Arm == "" {
		rec.Arm = AdvisorDecisionArm(rec.Mode, rec.Outcome)
	}
	rec.Refs = append([]string(nil), rec.Refs...)
	line, err := json.Marshal(rec)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ring = append(s.ring, rec)
	if len(s.ring) > advisorDecisionsRingCap {
		s.ring = append(s.ring[:0:0], s.ring[len(s.ring)-advisorDecisionsRingCap:]...)
	}
	if s.writer != nil {
		_, _ = s.writer.Write(append(line, '\n'))
	}
}

// AdvisorDecisions returns the decisions whose kick primed issueRef. Refs are
// normalized and matched symmetrically: an owner-less ref ("repo#N") on
// either side matches the qualified one (see AdvisorDecisionsForRefs).
func (s *AdvisorDecisionStore) AdvisorDecisions(issueRef string) []AdvisorDecision {
	return s.AdvisorDecisionsForRefs(issueRef)
}

// Close flushes and closes the backing file.
func (s *AdvisorDecisionStore) Close() error {
	if s == nil || s.writer == nil {
		return nil
	}
	return s.writer.Close()
}
