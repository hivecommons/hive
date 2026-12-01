package substratebroker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
)

// ErrNotLive means no live kick matches the token's actor: there is none
// under that atespace and name, its UID differs (a recreated actor), or the
// kick has ended.
var ErrNotLive = errors.New("substrate broker: no live kick for this actor")

// ErrWriteRefused wraps every refusal by a kick's Writer (push disabled, a
// review-only kick, a gate that failed).
var ErrWriteRefused = errors.New("substrate broker: write refused")

// PushResult is what a relayed push reports back to the actor.
type PushResult struct {
	Branch string `json:"branch"`
	SHA    string `json:"sha"`
}

// PRRequest is the pull request the actor asks hive to open for the kick's
// branch. Repo and branch are the kick's own; only the text comes from the
// actor.
type PRRequest struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// PRResult is the opened (or already open) pull request.
type PRResult struct {
	Number         int    `json:"number"`
	URL            string `json:"url"`
	AlreadyExisted bool   `json:"already_existed,omitempty"`
}

// Writer performs a kick's GitHub writes with hive's own credentials, through
// the same gates the post-kick push uses. The broker calls it only for a
// verified actor that is this kick's, on the kick's repo and branch, while
// the kick is live; the Writer does its own gating on top.
type Writer interface {
	// Push publishes the kick's branch from a git bundle the actor made.
	Push(ctx context.Context, bundle io.Reader) (PushResult, error)
	// OpenPR opens the kick's pull request from its pushed branch.
	OpenPR(ctx context.Context, req PRRequest) (PRResult, error)
}

// Kick is one running kick the broker may write for: the actor hive created
// for it (atespace, name and the UID Substrate gave that incarnation), the
// repository and branch the kick may write to, and its Writer.
type Kick struct {
	Atespace string
	Name     string
	UID      string
	// Repo is "owner/name".
	Repo   string
	Branch string
	Writer Writer
}

func (k Kick) validate() error {
	for field, v := range map[string]string{"atespace": k.Atespace, "name": k.Name, "uid": k.UID, "repo": k.Repo, "branch": k.Branch} {
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("substrate broker: kick %s is required", field)
		}
	}
	if !strings.Contains(k.Repo, "/") {
		return fmt.Errorf("substrate broker: kick repo %q is not owner/name", k.Repo)
	}
	if k.Writer == nil {
		return errors.New("substrate broker: kick writer is required")
	}
	return nil
}

// Registry holds the live kicks. The zero value is ready to use.
type Registry struct {
	mu    sync.Mutex
	kicks map[string]*liveKick
}

type liveKick struct {
	Kick
	// ops is read-held by every request in flight; release takes it for
	// writing, so the kick does not end (and hive does not pull the
	// workspace back) under a write.
	ops   sync.RWMutex
	ended bool
	// write serialises the kick's writes: one push or PR at a time.
	write sync.Mutex
}

func registryKey(atespace, name string) string { return atespace + "/" + name }

// Register makes k live until the returned release is called. release waits
// for requests in flight, then refuses every later one; it is safe to call
// more than once. Registering a second kick for the same actor is refused.
func (r *Registry) Register(k Kick) (release func(), err error) {
	if err := k.validate(); err != nil {
		return nil, err
	}
	key := registryKey(k.Atespace, k.Name)
	r.mu.Lock()
	if r.kicks == nil {
		r.kicks = map[string]*liveKick{}
	}
	if _, dup := r.kicks[key]; dup {
		r.mu.Unlock()
		return nil, fmt.Errorf("substrate broker: actor %s already has a live kick", key)
	}
	lk := &liveKick{Kick: k}
	r.kicks[key] = lk
	r.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			if r.kicks[key] == lk {
				delete(r.kicks, key)
			}
			r.mu.Unlock()
			lk.ops.Lock()
			lk.ended = true
			lk.ops.Unlock()
		})
	}, nil
}

// acquire returns the live kick that id names, read-holding it until done is
// called. The atespace, name and UID must all match.
func (r *Registry) acquire(id Identity) (*liveKick, func(), error) {
	r.mu.Lock()
	lk := r.kicks[registryKey(id.Atespace, id.Name)]
	r.mu.Unlock()
	if lk == nil {
		return nil, nil, fmt.Errorf("%w: %s/%s", ErrNotLive, id.Atespace, id.Name)
	}
	if lk.UID != id.UID {
		return nil, nil, fmt.Errorf("%w: %s/%s is a different incarnation (UID mismatch)", ErrNotLive, id.Atespace, id.Name)
	}
	lk.ops.RLock()
	if lk.ended {
		lk.ops.RUnlock()
		return nil, nil, fmt.Errorf("%w: %s/%s has ended", ErrNotLive, id.Atespace, id.Name)
	}
	return lk, lk.ops.RUnlock, nil
}

// Live reports how many kicks are registered, for status and tests.
func (r *Registry) Live() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.kicks)
}
