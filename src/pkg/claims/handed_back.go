package claims

import (
	"strings"
	"time"
)

// handedBackRetention is how long an ended person's claim is remembered. An
// assignment older than that would have to be made again to count.
const handedBackRetention = 90 * 24 * time.Hour

// HandedBack is a person's claim that was ended by hand from the dashboard.
type HandedBack struct {
	Holder string    `json:"holder"`
	At     time.Time `json:"at"`
}

// NoteHandedBack records that the person's claim c was ended by hand. The issue
// usually still carries the assignment the claim was read from, and without this
// the next worker's claim check read it as a claim again.
func (l *Ledger) NoteHandedBack(c Claim) {
	if l == nil || c.Kind != KindHuman {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for k, h := range l.handedBack {
		if now.Sub(h.At) > handedBackRetention {
			delete(l.handedBack, k)
		}
	}
	l.handedBack[c.Key()] = HandedBack{Holder: c.Holder, At: now}
	_ = l.saveLocked()
}

// HandedBackSince reports whether login's claim on repo#issue was ended by hand
// after the forge signal made at since. A newer signal counts as a new claim.
func (l *Ledger) HandedBackSince(repo string, issue int, login string, since time.Time) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	h, ok := l.handedBack[Key(strings.TrimSpace(repo), issue)]
	return ok && strings.EqualFold(h.Holder, strings.TrimSpace(login)) && h.At.After(since)
}
