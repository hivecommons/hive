package claims

import (
	"strings"
	"time"
)

// handedBackRetention is how long an ended person's claim is remembered. An
// assignment older than that would have to be made again to count.
const handedBackRetention = 90 * 24 * time.Hour

// HandedBack is a person's claim that ended: by hand from the dashboard, by the
// no-evidence rule, or because its time ran out (expireLocked).
type HandedBack struct {
	Holder string    `json:"holder"`
	At     time.Time `json:"at"`
	// Drafts are the person's idle draft pull requests on the issue when the
	// claim ended, and Idle how long they had to be idle
	// (governor.claims.idle_draft_release_s).
	Drafts []int         `json:"drafts,omitempty"`
	Idle   time.Duration `json:"idle,omitempty"`
}

// NoteIdleDrafts adds to the remembered end of a person's claim the idle drafts
// it was ended for.
func (l *Ledger) NoteIdleDrafts(c Claim, drafts []int, idle time.Duration) {
	if l == nil || len(drafts) == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	h, ok := l.handedBack[c.Key()]
	if !ok || !strings.EqualFold(h.Holder, c.Holder) {
		return
	}
	h.Drafts, h.Idle = append([]int(nil), drafts...), idle
	l.handedBack[c.Key()] = h
	_ = l.saveLocked()
}

// IdleDraftRelease is the last person's claim on repo#issue that ended for an
// idle draft. ok is false when none did, or when a person holds the issue now.
func (l *Ledger) IdleDraftRelease(repo string, issue int) (h HandedBack, ok bool) {
	if l == nil {
		return HandedBack{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	key := Key(strings.TrimSpace(repo), issue)
	if c, held := l.claims[key]; held && c.Kind == KindHuman && !c.Expired(l.now()) {
		return HandedBack{}, false
	}
	h, ok = l.handedBack[key]
	return h, ok && len(h.Drafts) > 0
}

// NoteHandedBack records that the person's claim c was ended by hand. The issue
// usually still carries the assignment the claim was read from, and without this
// the next worker's claim check read it as a claim again.
func (l *Ledger) NoteHandedBack(c Claim) {
	l.NoteHandedBackAt(c, time.Time{})
}

// NoteHandedBackAt is NoteHandedBack for a release decided on what the issue
// showed at at: only a signal made before at is withdrawn. The no-evidence
// rule passes the moment before it last read the issue, so a `/claim` the
// person posts while the release is under way is a new claim and not one the
// release swallows. A zero or future at is now.
func (l *Ledger) NoteHandedBackAt(c Claim, at time.Time) {
	if l == nil || c.Kind != KindHuman {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if at.IsZero() || at.After(now) {
		at = now
	}
	for k, h := range l.handedBack {
		if now.Sub(h.At) > handedBackRetention {
			delete(l.handedBack, k)
		}
	}
	l.handedBack[c.Key()] = HandedBack{Holder: c.Holder, At: at}
	_ = l.saveLocked()
}

// PersonRuleStart returns when the no-evidence rule first judged a person's
// claim on this ledger, recording now (the caller's clock) the first time it
// is asked. The rule
// counts a person's claim from that moment where the claim is older: a hive
// that is upgraded to the rule, or has it switched on, gives every person's
// claim it already holds one whole window instead of releasing them all on the
// first pass for silence nobody was told would count. Persisted, so a restart
// does not start the windows again.
func (l *Ledger) PersonRuleStart(now time.Time) time.Time {
	if l == nil {
		return time.Time{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.personRuleSince.IsZero() {
		l.personRuleSince = now
		_ = l.saveLocked()
	}
	return l.personRuleSince
}

// PersonRuleStarted is PersonRuleStart without recording anything: zero while
// the rule has not judged a person's claim yet.
func (l *Ledger) PersonRuleStarted() time.Time {
	if l == nil {
		return time.Time{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.personRuleSince
}

// ClearPersonRuleStart forgets PersonRuleStart. Called while the rule is off,
// so switching it on again later is a new start.
func (l *Ledger) ClearPersonRuleStart() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.personRuleSince.IsZero() {
		return
	}
	l.personRuleSince = time.Time{}
	_ = l.saveLocked()
}

// HandedBackSince reports whether login's claim on repo#issue ended after the forge signal made at since. A newer signal counts as a new claim.
func (l *Ledger) HandedBackSince(repo string, issue int, login string, since time.Time) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	h, ok := l.handedBack[Key(strings.TrimSpace(repo), issue)]
	return ok && strings.EqualFold(h.Holder, strings.TrimSpace(login)) && h.At.After(since)
}
