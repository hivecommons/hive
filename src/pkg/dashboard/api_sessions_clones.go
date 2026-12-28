package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// The clone ledger (hivecommons/hive#26983): every session this hive ever
// started, by the workspace repository it opened in ("" for none).
//
// All sessions run with one shared group, so a session of any repository, or
// of none, can write the refs of every clone, the local default branch
// included. An owner's session may then start from, or merge, what another
// person's session wrote there, and nothing on disk shows it afterwards. A
// publish may therefore use the Workflows token tier only while the ledger
// shows no session on the whole hive but hive owners'. Session records cannot
// show it, because they go with the session; an entry here is never removed.
const (
	sessionClonesFileName      = "session-clones.json"
	sessionClonesCorruptSuffix = ".corrupt-"
	// sessionClonesLostStoreID stands for the sessions of a sessions store
	// that could not be read.
	sessionClonesLostStoreID = "unreadable-sessions-store"
)

// sessionCloneHistory is what the ledger knows of one repository's clone.
type sessionCloneHistory struct {
	// Complete is true when the ledger was there before the clone was: the
	// clone did not exist when a session was first recorded. Otherwise
	// sessions nobody recorded may have used it, and it stays off the tier.
	Complete bool `json:"complete"`
	// Sessions maps each session id to whether a hive owner alone could use
	// it: created by a verified owner and never shared.
	Sessions map[string]bool `json:"sessions"`
}

type sessionCloneLedger struct {
	mu     sync.Mutex
	path   string
	clones map[string]*sessionCloneHistory
	// loadErr is why an existing ledger could not be read; it was then moved
	// aside and the ledger starts empty, which leaves every existing clone
	// with an incomplete history. Set once, at open.
	loadErr error
	// stuck is set when the unreadable ledger could not be moved aside.
	// Nothing is then recorded or granted, so it is never overwritten.
	stuck error
}

func openSessionCloneLedger(dir string) *sessionCloneLedger {
	l := &sessionCloneLedger{path: filepath.Join(dir, sessionClonesFileName), clones: map[string]*sessionCloneHistory{}}
	data, err := os.ReadFile(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return l
	}
	clones := map[string]*sessionCloneHistory{}
	if err == nil {
		err = json.Unmarshal(data, &clones)
	}
	if err != nil {
		l.loadErr = fmt.Errorf("reading the session clone ledger: %w", err)
		if mvErr := os.Rename(l.path, fmt.Sprintf("%s%s%d", l.path, sessionClonesCorruptSuffix, time.Now().Unix())); mvErr != nil {
			l.stuck = fmt.Errorf("%w; moving it aside: %w", l.loadErr, mvErr)
		}
		return l
	}
	for repo, h := range clones {
		if h == nil {
			continue
		}
		if h.Sessions == nil {
			h.Sessions = map[string]bool{}
		}
		l.clones[repo] = h
	}
	return l
}

// adopt records every session of the store the ledger does not know, as one
// that is not an owner's alone: it is from before the ledger, or from a release
// without it that ran in between, and may still be running or be resumed. It
// is held even when it cannot be saved; the next open adopts it again.
func (l *sessionCloneLedger) adopt(repoByID map[string]string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stuck != nil {
		return nil // grants nothing anyway, and is reported by loadErr
	}
	known := map[string]bool{}
	for _, h := range l.clones {
		for id := range h.Sessions {
			known[id] = true
		}
	}
	added := false
	for id, repo := range repoByID {
		if known[id] {
			continue
		}
		h := l.clones[repo]
		if h == nil {
			h = &sessionCloneHistory{Sessions: map[string]bool{}}
			l.clones[repo] = h
		}
		h.Sessions[id] = false
		added = true
	}
	if !added {
		return nil
	}
	return l.saveLocked()
}

// add records that session id opens in repo's clone. ownerAlone says a hive
// owner alone can use the session; cloneAbsent, that the clone is not on disk
// yet. A session already recorded keeps what was recorded. The caller must not
// start the session when this fails.
func (l *sessionCloneLedger) add(repo, id string, ownerAlone, cloneAbsent bool) error {
	return l.change(repo, func(h *sessionCloneHistory) {
		h.Complete = h.Complete || cloneAbsent
		if _, known := h.Sessions[id]; !known {
			h.Sessions[id] = ownerAlone
		}
	})
}

// share records that every read-write user can use session id from now on.
func (l *sessionCloneLedger) share(repo, id string) error {
	return l.change(repo, func(h *sessionCloneHistory) { h.Sessions[id] = false })
}

// usedByNonOwner records that someone who is not a verified hive owner used
// session id: it is no longer an owner's alone, and never is again, the same
// way a share is. A session the ledger does not know, or already records as
// not an owner's alone, is left alone: no write, no error.
func (l *sessionCloneLedger) usedByNonOwner(repo, id string) error {
	l.mu.Lock()
	ownerAlone := l.clones[repo] != nil && l.clones[repo].Sessions[id]
	l.mu.Unlock()
	if !ownerAlone {
		return nil
	}
	return l.change(repo, func(h *sessionCloneHistory) { h.Sessions[id] = false })
}

// change applies fn to a copy of repo's history and keeps it only once it is
// saved. A session without a workspace repository is recorded too: it can
// write every clone.
func (l *sessionCloneLedger) change(repo string, fn func(*sessionCloneHistory)) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stuck != nil {
		return l.stuck
	}
	before := l.clones[repo]
	next := &sessionCloneHistory{Sessions: map[string]bool{}}
	if before != nil {
		next.Complete = before.Complete
		for id, ownerAlone := range before.Sessions {
			next.Sessions[id] = ownerAlone
		}
	}
	fn(next)
	l.clones[repo] = next
	if err := l.saveLocked(); err != nil {
		if before == nil {
			delete(l.clones, repo)
		} else {
			l.clones[repo] = before
		}
		return fmt.Errorf("saving the session clone ledger: %w", err)
	}
	return nil
}

// ownersOnly reports whether the ledger shows that session id, which opened in
// repo's clone, and every other session on this hive were a hive owner's alone.
// A clone it does not know, or whose history is incomplete, is refused.
func (l *sessionCloneLedger) ownersOnly(repo, id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	h := l.clones[repo]
	if repo == "" || h == nil || !h.Complete || !h.Sessions[id] {
		return false
	}
	for _, other := range l.clones {
		for _, ownerAlone := range other.Sessions {
			if !ownerAlone {
				return false
			}
		}
	}
	return true
}

// saveLocked writes the ledger atomically. Callers hold l.mu.
func (l *sessionCloneLedger) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(l.path), sessionsStoreDirMode); err != nil {
		return err
	}
	data, err := json.MarshalIndent(l.clones, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(l.path), ".session-clones-*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(sessionsStoreFileMode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), l.path)
}

// sessionCloneAbsent reports whether repo's shared clone is certainly not on
// disk yet, so the next session is the first to use it.
func sessionCloneAbsent(rt SessionRuntime, repo string) bool {
	dir := rt.WorkspaceDir(repo)
	if dir == "" {
		return false
	}
	_, err := os.Lstat(dir)
	return errors.Is(err, os.ErrNotExist)
}
