package dashboard

import (
	"sync"
	"time"
)

// etagEvictionWindow keeps eviction baselines at least etagEvictionWindowSpan
// apart. The warning compares against the older baseline, so every probe in a
// window sees the same verdict regardless of how many pollers read it.
type etagEvictionWindow struct {
	mu         sync.Mutex
	cur, older int64
	curAt      time.Time
	hasOlder   bool
}

const etagEvictionWindowSpan = 5 * time.Minute

func (w *etagEvictionWindow) baseline(evictions int64, now time.Time) int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.curAt.IsZero() {
		w.cur, w.curAt = evictions, now
		return evictions
	}
	if now.Sub(w.curAt) >= etagEvictionWindowSpan {
		w.older, w.hasOlder = w.cur, true
		w.cur, w.curAt = evictions, now
	}
	if w.hasOlder {
		return w.older
	}
	return w.cur
}
