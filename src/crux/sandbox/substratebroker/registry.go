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

// GenericRefusal is what the actor is told when a Writer error carries no
// public reason. The cause goes to hive's log only: a Writer runs git and
// GitHub calls with hive's credentials, and their output is not the actor's
// to read.
const GenericRefusal = "the write was refused; the reason is in hive's log"

// PublicError is a Writer error whose Reason, written by hive, may be shown
// to the actor. Err is logged only.
type PublicError struct {
	Reason string
	Err    error
}

func (e *PublicError) Error() string {
	if e.Err == nil {
		return e.Reason
	}
	return e.Reason + ": " + e.Err.Error()
}

func (e *PublicError) Unwrap() error { return e.Err }

// Refusal returns a PublicError wrapping ErrWriteRefused and cause.
func Refusal(reason string, cause error) error {
	return &PublicError{Reason: reason, Err: errors.Join(ErrWriteRefused, cause)}
}

// PublicReason returns the reason err may show the actor: a PublicError's
// Reason, or GenericRefusal.
func PublicReason(err error) string {
	var pe *PublicError
	if errors.As(err, &pe) && strings.TrimSpace(pe.Reason) != "" {
		return pe.Reason
	}
	return GenericRefusal
}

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
	if strings.Contains(k.Atespace, "/") || strings.Contains(k.Name, "/") {
		return errors.New("substrate broker: kick atespace and name must not contain /")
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
	kicks map[actorKey]*liveKick
}

type actorKey struct{ atespace, name string }

type liveKick struct {
	Kick
	// ctx ends when the kick is released; every write runs under it, so an
	// actor cannot hold the kick open by stalling a request.
	ctx    context.Context
	cancel context.CancelFunc
	// ops is read-held by every request in flight; release takes it for
	// writing, so the kick does not end (and hive does not pull the
	// workspace back) under a write.
	ops   sync.RWMutex
	ended bool
	// write is a one-slot semaphore: one push or PR at a time, and a queued
	// request gives up when its context ends.
	write chan struct{}
}

func registryKey(atespace, name string) actorKey { return actorKey{atespace, name} }

// lockWrite takes the kick's write slot or fails when ctx ends.
func (lk *liveKick) lockWrite(ctx context.Context) error {
	select {
	case lk.write <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (lk *liveKick) unlockWrite() { <-lk.write }

// Register makes k live until the returned release is called. release
// cancels writes in flight and waits for them to return, then refuses every
// later request; it is safe to call
// more than once. Registering a second kick for the same actor is refused.
func (r *Registry) Register(k Kick) (release func(), err error) {
	if err := k.validate(); err != nil {
		return nil, err
	}
	key := registryKey(k.Atespace, k.Name)
	r.mu.Lock()
	if r.kicks == nil {
		r.kicks = map[actorKey]*liveKick{}
	}
	if _, dup := r.kicks[key]; dup {
		r.mu.Unlock()
		return nil, fmt.Errorf("substrate broker: actor %s/%s already has a live kick", k.Atespace, k.Name)
	}
	ctx, cancel := context.WithCancel(context.Background())
	lk := &liveKick{Kick: k, ctx: ctx, cancel: cancel, write: make(chan struct{}, 1)}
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
			// Cancel writes in flight first, then wait for them to return.
			lk.cancel()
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
