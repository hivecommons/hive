package github

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/atomicfile"
)

// The record of contributor-relay PRs that may be stack prerequisites
// (hivecommons/hive#22903, part of #22840).
//
// Active stacking (governor.stacked_prs.mode dependent or family) builds a
// new layer only on a PR that is the hive's own. Until #22903 that meant an
// App-authored PR, because the HiveAttributed body trailer is also carried by
// a PR a person opened by hand and can be edited by anyone with write access.
// A contributor-relay task's PR is opened on the contributor's own
// credentials, so on a relay-heavy hive almost no PR could be a stack's
// bottom layer.
//
// This record is the trust source for those PRs, in the same shape as the
// forge relay's record of the change requests it opened (#20826): the hub
// writes an entry only after it verified a task's reported PR against GitHub
// at task_complete (VerifyReportedPR: the PR exists, its base repo is the
// task's repo, its author is the contributor the task was assigned to) and
// the PR is open and from a branch in the repository itself, never a fork.
// Each entry names the repo, the PR number, its head branch and its author,
// and a PR counts as the relay's only when all four still match: a later
// change of head, a fork, or another author's PR with the same number never
// does. Agents never write this file: only the hub process does, 0600, and a
// file that is not a regular file owned by the hub's own user, that others
// can write, or that does not parse is not trusted at all (the record then
// trusts nothing and refuses new entries, so the evidence is kept).
//
// A plain person's PR never gets an entry, so the person's-PR rules
// (#20634 / #20635) are unchanged for it.

// RelayStackRecordPathEnvVar overrides where the record lives.
const RelayStackRecordPathEnvVar = "HIVE_RELAY_STACK_RECORD_PATH"

// RelayStackRecordDefaultPath keeps the record with the hub's other
// contributor ledgers on the /data volume, so it survives pod rolls.
const RelayStackRecordDefaultPath = "/data/contributors/relay-built-prs.json"

// relayStackRecordMax bounds the record; the oldest entries go first.
const relayStackRecordMax = 5000

// relayStackRecordMaxBytes caps the record read.
const relayStackRecordMaxBytes = 4 << 20

// relayStackOthersWrite is the group and other write bits; a record with
// either set is not trusted.
const relayStackOthersWrite = 0o022

// RelayBuiltPR is one contributor-relay PR the hub verified.
type RelayBuiltPR struct {
	// Repo is the PR's base repository, "owner/name".
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	// Head is the PR's head branch, in Repo.
	Head string `json:"head"`
	// Login is the contributor the task was assigned to: the PR's author.
	Login string `json:"login"`
	// Issue is the issue the task was dispatched for (informational).
	Issue int       `json:"issue,omitempty"`
	At    time.Time `json:"at"`
}

func (e RelayBuiltPR) complete() bool {
	return strings.Contains(strings.TrimSpace(e.Repo), "/") && e.Number > 0 &&
		strings.TrimSpace(e.Head) != "" && strings.TrimSpace(e.Login) != ""
}

// RelayStackRecord is the durable record. Build it with NewRelayStackRecord;
// a nil record trusts nothing.
type RelayStackRecord struct {
	mu      sync.Mutex
	path    string
	loaded  bool
	broken  error
	entries []RelayBuiltPR
}

// NewRelayStackRecord returns the record kept at path ("" keeps it in
// memory only, for tests).
func NewRelayStackRecord(path string) *RelayStackRecord {
	return &RelayStackRecord{path: strings.TrimSpace(path)}
}

// RelayStackRecordPath is the configured path of the record.
func RelayStackRecordPath() string {
	if p := strings.TrimSpace(os.Getenv(RelayStackRecordPathEnvVar)); p != "" {
		return p
	}
	return RelayStackRecordDefaultPath
}

func (r *RelayStackRecord) loadLocked() {
	if r.loaded {
		return
	}
	r.loaded = true
	if r.path == "" {
		return
	}
	b, fi, err := ReadOwnedFile(r.path, relayStackRecordMaxBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		r.broken = fmt.Errorf("%s is not a hub-owned record: %w", r.path, err)
		return
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&relayStackOthersWrite != 0 || FileInfoOwnerUID(fi) != os.Geteuid() {
		r.broken = fmt.Errorf("%s is not a hub-owned record", r.path)
		return
	}
	var entries []RelayBuiltPR
	if err := json.Unmarshal(b, &entries); err != nil {
		r.broken = fmt.Errorf("%s: %w", r.path, err)
		return
	}
	for _, e := range entries {
		if e.complete() {
			r.entries = append(r.entries, e)
		}
	}
}

// Remember adds e. An incomplete entry, or a record that could not be
// trusted at load, is refused with an error.
func (r *RelayStackRecord) Remember(e RelayBuiltPR) error {
	if r == nil {
		return errors.New("no relay stack record")
	}
	e.Repo = strings.TrimSpace(e.Repo)
	e.Head = strings.TrimPrefix(strings.TrimSpace(e.Head), "refs/heads/")
	e.Login = strings.TrimSpace(e.Login)
	if !e.complete() {
		return fmt.Errorf("incomplete relay PR record %+v", e)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loadLocked()
	if r.broken != nil {
		return r.broken
	}
	for _, have := range r.entries {
		if have.Number == e.Number && strings.EqualFold(have.Repo, e.Repo) && have.Head == e.Head && strings.EqualFold(have.Login, e.Login) {
			return nil
		}
	}
	next := append(append([]RelayBuiltPR(nil), r.entries...), e)
	if len(next) > relayStackRecordMax {
		next = next[len(next)-relayStackRecordMax:]
	}
	if r.path != "" {
		b, err := json.Marshal(next)
		if err != nil {
			return err
		}
		for len(b) > relayStackRecordMaxBytes && len(next) > 1 {
			next = next[len(next)/2:]
			if b, err = json.Marshal(next); err != nil {
				return err
			}
		}
		if err := os.MkdirAll(dirOf(r.path), 0o750); err != nil {
			return err
		}
		if err := atomicfile.WriteFile(r.path, b, 0o600); err != nil {
			return err
		}
	}
	r.entries = next
	return nil
}

func dirOf(path string) string {
	if i := strings.LastIndex(path, "/"); i > 0 {
		return path[:i]
	}
	return "."
}

// Owns reports whether the record names repo#number opened from head by
// login. Every field must match; repo spellings "name" and "owner/name"
// match each other.
func (r *RelayStackRecord) Owns(repo string, number int, head, login string) bool {
	head = strings.TrimPrefix(strings.TrimSpace(head), "refs/heads/")
	login = strings.TrimSpace(login)
	if r == nil || number <= 0 || head == "" || login == "" || strings.TrimSpace(repo) == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loadLocked()
	if r.broken != nil {
		return false
	}
	for _, e := range r.entries {
		if e.Number == number && e.Head == head && strings.EqualFold(e.Login, login) && repoRefsMatch(e.Repo, repo) {
			return true
		}
	}
	return false
}

// OwnsNumber reports whether the record names repo#number by login,
// whatever its head branch: for a closed PR read from the issue list, which
// carries no head (the re-target's reopen recovery, which also requires its
// own pending marker comment on the PR).
func (r *RelayStackRecord) OwnsNumber(repo string, number int, login string) bool {
	login = strings.TrimSpace(login)
	if r == nil || number <= 0 || login == "" || strings.TrimSpace(repo) == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loadLocked()
	if r.broken != nil {
		return false
	}
	for _, e := range r.entries {
		if e.Number == number && strings.EqualFold(e.Login, login) && repoRefsMatch(e.Repo, repo) {
			return true
		}
	}
	return false
}

// OwnsPR reports whether pr is a relay-built PR the record names: open,
// from a branch in its own repository (never a fork), with the recorded
// head branch and author.
func (r *RelayStackRecord) OwnsPR(pr PullRequest) bool {
	if r == nil || pr.FromFork || !pr.MergedAt.IsZero() || !pr.ClosedAt.IsZero() ||
		(pr.State != "" && !strings.EqualFold(pr.State, PRStateOpen)) {
		return false
	}
	if hr := strings.TrimSpace(pr.HeadRepo); hr != "" && !repoRefsMatch(hr, pr.Repo) {
		return false
	}
	return r.Owns(pr.Repo, pr.Number, pr.HeadRef, pr.Author)
}

// Err reports why the record is not trusted, nil when it is.
func (r *RelayStackRecord) Err() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loadLocked()
	return r.broken
}

// StackPrereqOwned reports whether pr is the hive's own for active stacking:
// App-authored, or a contributor-relay PR this record names (#22903). Both
// require a same-repo head branch; the caller's other guards still apply.
func (r *RelayStackRecord) StackPrereqOwned(pr PullRequest) bool {
	if pr.FromFork || strings.TrimSpace(pr.HeadRef) == "" {
		return false
	}
	return pr.AppAuthored || r.OwnsPR(pr)
}

// SetRelayStackRecord installs (or with nil, removes) the record the
// person's-PR base gate and the stack re-target read (#22903). Safe while
// the watchers run.
func (c *Client) SetRelayStackRecord(r *RelayStackRecord) {
	if c == nil {
		return
	}
	c.relayStack.Store(r)
}

// RelayStackRecord returns the installed record, nil when none is.
func (c *Client) RelayStackRecord() *RelayStackRecord {
	if c == nil {
		return nil
	}
	return c.relayStack.Load()
}
