package knowledge

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Failure-resolution memory (#24455). A human records the fix for a failure
// once; the next time a prompt carries the same failure signature the fix is
// surfaced to the agent. A record is advisory text until a human approves it:
// only approved records are ever returned to a prompt, so an unreviewed
// suggestion is never auto-applied.

// ResolutionsDir is the default directory of resolution records.
const ResolutionsDir = "/data/knowledge/resolutions"

const (
	// ResolutionPending is a recorded fix nobody has approved yet.
	ResolutionPending = "pending"
	// ResolutionApproved is a fix a named human approved for reuse.
	ResolutionApproved = "approved"

	// MaxResolutionFixBytes bounds one stored fix so a surfaced fix cannot
	// crowd out the step prompt it is added to.
	MaxResolutionFixBytes = 2048
	// MaxResolutionSignatureBytes bounds the normalized failure text kept
	// for matching.
	MaxResolutionSignatureBytes = 512
	// minSignatureLen refuses signatures so short they match unrelated text.
	minSignatureLen = 12

	resolutionIDLen    = 16
	resolutionHeader   = "## Known fixes for this failure"
	resolutionFileExt  = ".json"
	resolutionDirMode  = 0o750
	resolutionFileMode = 0o600
)

// ErrResolutionNotFound is returned when an id names no record.
var ErrResolutionNotFound = errors.New("resolution not found")

// Resolution is one recorded failure and its human fix.
type Resolution struct {
	// ID is the first 16 hex characters of the signature's SHA-256.
	ID string `json:"id"`
	// Signature is the normalized failure text matched against prompts.
	Signature string `json:"signature"`
	// Fix is the human-written resolution.
	Fix string `json:"fix"`
	// Status is ResolutionPending or ResolutionApproved.
	Status string `json:"status"`
	// Recorder is who recorded the fix; Approver who approved it.
	Recorder   string     `json:"recorder,omitempty"`
	Approver   string     `json:"approver,omitempty"`
	RecordedAt time.Time  `json:"recordedAt"`
	ApprovedAt *time.Time `json:"approvedAt,omitempty"`
	// Workflow and Step optionally say where the failure was seen.
	Workflow string `json:"workflow,omitempty"`
	Step     string `json:"step,omitempty"`
}

var (
	volatileRE   = regexp.MustCompile(`\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b|\b[0-9a-f]{12,}\b`)
	timestampRE  = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[t ]\d{2}:\d{2}:\d{2}(?:\.\d+)?z?`)
	numberRE     = regexp.MustCompile(`\d+`)
	whitespaceRE = regexp.MustCompile(`\s+`)
)

// normalizeUncapped lowercases text and masks UUIDs, long hex ids, timestamps
// and numbers, so a run id or a duration does not make two occurrences of one
// failure look different.
func normalizeUncapped(text string) string {
	s := strings.ToLower(text)
	s = timestampRE.ReplaceAllString(s, "<ts>")
	s = volatileRE.ReplaceAllString(s, "<id>")
	s = numberRE.ReplaceAllString(s, "<n>")
	return strings.TrimSpace(whitespaceRE.ReplaceAllString(s, " "))
}

// NormalizeFailure reduces failure text to a stable, capped signature.
func NormalizeFailure(text string) string {
	s := normalizeUncapped(text)
	if len(s) > MaxResolutionSignatureBytes {
		s = s[:MaxResolutionSignatureBytes]
	}
	return s
}

func resolutionID(signature string) string {
	sum := sha256.Sum256([]byte(signature))
	return hex.EncodeToString(sum[:])[:resolutionIDLen]
}

// ResolutionStore keeps one JSON file per record under dir. It is safe for
// concurrent use.
type ResolutionStore struct {
	dir string
	now func() time.Time
	mu  sync.Mutex
}

// NewResolutionStore returns a store rooted at dir.
func NewResolutionStore(dir string) *ResolutionStore {
	return &ResolutionStore{dir: dir, now: time.Now}
}

// Record stores a pending fix for the failure text. Recording a failure that
// already has a record replaces its fix and returns it to pending, so an edit
// always needs a fresh approval.
func (s *ResolutionStore) Record(failure, fix, recorder, workflow, step string) (Resolution, error) {
	sig := NormalizeFailure(failure)
	if len(sig) < minSignatureLen {
		return Resolution{}, fmt.Errorf("failure text is too short to match reliably (need at least %d characters after normalizing)", minSignatureLen)
	}
	fix = strings.TrimSpace(fix)
	if fix == "" {
		return Resolution{}, errors.New("fix is empty")
	}
	if len(fix) > MaxResolutionFixBytes {
		return Resolution{}, fmt.Errorf("fix is %d bytes, over the %d byte limit", len(fix), MaxResolutionFixBytes)
	}
	r := Resolution{
		ID: resolutionID(sig), Signature: sig, Fix: fix, Status: ResolutionPending,
		Recorder: strings.TrimSpace(recorder), RecordedAt: s.now().UTC(),
		Workflow: workflow, Step: step,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return r, s.writeLocked(r)
}

// Approve marks a record approved by a named human.
func (s *ResolutionStore) Approve(id, approver string) (Resolution, error) {
	approver = strings.TrimSpace(approver)
	if approver == "" {
		return Resolution{}, errors.New("approver is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.readLocked(id)
	if err != nil {
		return Resolution{}, err
	}
	at := s.now().UTC()
	r.Status, r.Approver, r.ApprovedAt = ResolutionApproved, approver, &at
	return r, s.writeLocked(r)
}

// List returns every record, newest first.
func (s *ResolutionStore) List() ([]Resolution, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []Resolution{}, nil
		}
		return nil, err
	}
	out := make([]Resolution, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), resolutionFileExt) {
			continue
		}
		r, err := s.readLocked(strings.TrimSuffix(e.Name(), resolutionFileExt))
		if err != nil {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RecordedAt.After(out[j].RecordedAt) })
	return out, nil
}

// Match returns the approved records whose signature occurs in text once
// normalized, newest first. Pending records never match.
func (s *ResolutionStore) Match(text string) []Resolution {
	if s == nil {
		return nil
	}
	full := normalizeUncapped(text)
	all, err := s.List()
	if err != nil {
		return nil
	}
	var out []Resolution
	for _, r := range all {
		if r.Status == ResolutionApproved && strings.Contains(full, r.Signature) {
			out = append(out, r)
		}
	}
	return out
}

// RenderResolutions renders matched fixes as a prompt section, dropping whole
// records that would not fit in maxBytes. It returns "" when none fit.
func RenderResolutions(rs []Resolution, maxBytes int) string {
	var b strings.Builder
	for _, r := range rs {
		line := fmt.Sprintf("- %s (approved by %s)\n", r.Fix, r.Approver)
		head := ""
		if b.Len() == 0 {
			head = resolutionHeader + "\n\n"
		}
		if b.Len()+len(head)+len(line) > maxBytes {
			continue
		}
		b.WriteString(head)
		b.WriteString(line)
	}
	return b.String()
}

func (s *ResolutionStore) path(id string) (string, error) {
	if len(id) != resolutionIDLen || strings.Trim(id, "0123456789abcdef") != "" {
		return "", ErrResolutionNotFound
	}
	return filepath.Join(s.dir, id+resolutionFileExt), nil
}

func (s *ResolutionStore) readLocked(id string) (Resolution, error) {
	p, err := s.path(id)
	if err != nil {
		return Resolution{}, err
	}
	raw, err := os.ReadFile(p) // #nosec G304 -- id is validated as 16 hex characters.
	if err != nil {
		if os.IsNotExist(err) {
			return Resolution{}, ErrResolutionNotFound
		}
		return Resolution{}, err
	}
	var r Resolution
	if err := json.Unmarshal(raw, &r); err != nil {
		return Resolution{}, err
	}
	return r, nil
}

func (s *ResolutionStore) writeLocked(r Resolution) error {
	if err := os.MkdirAll(s.dir, resolutionDirMode); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	p, err := s.path(r.ID)
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, resolutionFileMode); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
