package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/hivecommons/hive/crux/sandbox/substrateapi"
)

// Actor ledger (hivecommons/hive#26155): the Control API has no ListActors,
// so a hive process cannot ask Substrate which actors an earlier process left
// behind (a crash mid-kick, or a snapshot_on_idle snapshot nobody can resume
// any more because the retained-actor record is in memory only). The
// launcher therefore writes every actor it creates — and its per-kick
// template, which shares the actor's name — to a small JSON file and removes
// the entry once it deletes them. The first kick a process runs deletes
// whatever the file still lists from before the process started.
//
// The ledger assumes one hive process per file: a second process sharing it
// would delete the first one's live actors at its own startup.

// substrateLedgerEntry names one actor (and its template) hive created.
type substrateLedgerEntry struct {
	Atespace string `json:"atespace"`
	Name     string `json:"name"`
}

type substrateLedger struct {
	path string

	mu      sync.Mutex
	entries []substrateLedgerEntry
	// leftover is what the file listed when it was opened: the earlier
	// process's actors, reclaimed once.
	leftover  []substrateLedgerEntry
	reclaimed bool
}

var (
	substrateLedgersMu sync.Mutex
	substrateLedgers   = map[string]*substrateLedger{}
)

// substrateLedgerFor returns the process's ledger for path, reading the
// file on first use; nil when path is empty (reclamation disabled). A file
// that cannot be read or parsed is treated as empty rather than failing the
// kick; the next write replaces it.
func substrateLedgerFor(path string, log *slog.Logger) *substrateLedger {
	if path == "" {
		return nil
	}
	substrateLedgersMu.Lock()
	defer substrateLedgersMu.Unlock()
	if l, ok := substrateLedgers[path]; ok {
		return l
	}
	l := &substrateLedger{path: path}
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &l.leftover); err != nil {
			log.Warn("substrate: ignoring unreadable actor ledger", "path", path, "error", err)
			l.leftover = nil
		}
	case !errors.Is(err, os.ErrNotExist):
		log.Warn("substrate: reading actor ledger", "path", path, "error", err)
	}
	l.entries = append([]substrateLedgerEntry(nil), l.leftover...)
	substrateLedgers[path] = l
	return l
}

func (l *substrateLedger) save() error {
	data, err := json.Marshal(l.entries)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return err
	}
	tmp := l.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, l.path)
}

// add records ref before the actor is created, so a crash between the
// create and the record cannot orphan it.
func (l *substrateLedger) add(ref *substrateapi.ObjectRef, log *slog.Logger) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	e := substrateLedgerEntry{Atespace: ref.GetAtespace(), Name: ref.GetName()}
	for _, x := range l.entries {
		if x == e {
			return
		}
	}
	l.entries = append(l.entries, e)
	if err := l.save(); err != nil {
		log.Warn("substrate: writing actor ledger", "path", l.path, "error", err)
	}
}

// remove drops ref once its actor and template are deleted.
func (l *substrateLedger) remove(ref *substrateapi.ObjectRef, log *slog.Logger) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	e := substrateLedgerEntry{Atespace: ref.GetAtespace(), Name: ref.GetName()}
	kept := l.entries[:0]
	for _, x := range l.entries {
		if x != e {
			kept = append(kept, x)
		}
	}
	if len(kept) == len(l.entries) {
		return
	}
	l.entries = kept
	if err := l.save(); err != nil {
		log.Warn("substrate: writing actor ledger", "path", l.path, "error", err)
	}
}

// reclaim deletes, once per process, the actors and templates an earlier
// process left in the ledger. An entry Substrate no longer knows (NotFound)
// counts as deleted; any other failure keeps it for the next start.
func (l *substrateLedger) reclaim(ctx context.Context, control substrateControl, log *slog.Logger) {
	if l == nil {
		return
	}
	l.mu.Lock()
	if l.reclaimed {
		l.mu.Unlock()
		return
	}
	l.reclaimed = true
	leftover := l.leftover
	l.leftover = nil
	l.mu.Unlock()

	for _, e := range leftover {
		ref := &substrateapi.ObjectRef{Atespace: e.Atespace, Name: e.Name}
		rctx, cancel := context.WithTimeout(ctx, substrateRequestWait)
		aerr := control.DeleteActor(rctx, ref)
		terr := control.DeleteActorTemplate(rctx, ref)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if substrateGone(aerr) && substrateGone(terr) {
			log.Info("substrate: reclaimed actor left by an earlier hive process", "actor", e.Name, "atespace", e.Atespace)
			l.remove(ref, log)
			continue
		}
		log.Warn("substrate: reclaiming actor left by an earlier hive process",
			"actor", e.Name, "atespace", e.Atespace, "error", fmt.Sprint(errors.Join(aerr, terr)))
	}
}

func substrateGone(err error) bool {
	return err == nil || status.Code(err) == codes.NotFound
}
