package claims

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// ---- persistence ----

type persisted struct {
	Version int     `json:"version"`
	Claims  []Claim `json:"claims"`
	// Attempts and Escalated carry the #10527 escalation history; both are
	// absent from files written before it, which load as no history.
	Attempts  map[string][]Attempt `json:"attempts,omitempty"`
	Escalated map[string]time.Time `json:"escalated,omitempty"`
	// Listed carries the kick listings (#10527).
	Listed []Listing `json:"listed,omitempty"`
	// Trail carries the per-issue actor trail (trail.go).
	Trail map[string][]TrailEntry `json:"trail,omitempty"`
	// HandedBack carries the person's claims an owner ended by hand.
	HandedBack map[string]HandedBack `json:"handed_back,omitempty"`
	// PersonRuleSince is when the no-evidence rule first judged a person's
	// claim (PersonRuleStart); absent while it never has, or is off.
	PersonRuleSince *time.Time `json:"person_rule_since,omitempty"`
}

const persistVersion = 1

func (l *Ledger) load() error {
	if l.path == "" {
		return nil
	}
	data, err := os.ReadFile(l.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var p persisted
	if err := json.Unmarshal(data, &p); err != nil {
		return fmt.Errorf("claims: parse %s: %w", l.path, err)
	}
	for _, c := range p.Claims {
		if c.Repo == "" || c.Issue <= 0 || !c.Kind.Valid() {
			continue
		}
		l.claims[c.Key()] = c
	}
	for k, list := range p.Attempts {
		for _, a := range list {
			if a.Holder != "" && !a.ClaimedAt.IsZero() {
				l.attempts[k] = append(l.attempts[k], a)
			}
		}
	}
	for k, since := range p.Escalated {
		l.escalated[k] = since
	}
	for _, li := range p.Listed {
		if li.Repo != "" && li.Issue > 0 && li.Holder != "" {
			l.listed[li.Key()] = li
		}
	}
	for k, list := range p.Trail {
		if k == "" {
			continue
		}
		for _, e := range list {
			if e.Stage != "" {
				l.trail[k] = append(l.trail[k], e)
			}
		}
	}
	for k, h := range p.HandedBack {
		l.handedBack[k] = h
	}
	if p.PersonRuleSince != nil {
		l.personRuleSince = *p.PersonRuleSince
	}
	return nil
}

// saveLocked writes atomically: temp file in the same directory, fsync,
// rename. A persist failure is returned but the in-memory state stands — a
// claim that did not reach disk is still a claim until the next save.
func (l *Ledger) saveLocked() error {
	if l.path == "" {
		return nil
	}
	p := persisted{Version: persistVersion, Claims: make([]Claim, 0, len(l.claims))}
	for _, c := range l.claims {
		p.Claims = append(p.Claims, c)
	}
	sort.Slice(p.Claims, func(i, j int) bool { return p.Claims[i].Key() < p.Claims[j].Key() })
	if len(l.attempts) > 0 {
		p.Attempts = l.attempts
	}
	if len(l.escalated) > 0 {
		p.Escalated = l.escalated
	}
	for _, li := range l.listed {
		p.Listed = append(p.Listed, li)
	}
	sort.Slice(p.Listed, func(i, j int) bool { return p.Listed[i].Key() < p.Listed[j].Key() })
	if len(l.trail) > 0 {
		p.Trail = l.trail
	}
	if len(l.handedBack) > 0 {
		p.HandedBack = l.handedBack
	}
	if !l.personRuleSince.IsZero() {
		since := l.personRuleSince
		p.PersonRuleSince = &since
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(l.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".issue-claims-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, l.path)
}
