package main

import (
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard"
)

// ownerGraceWindow is how long a login the hub's list dropped still counts as
// an owner for PR protection, so one short heartbeat cannot hand a person's PR
// to the hive (hivecommons/hive#25018). Sign-in and chat keep using the list
// as delivered; only the PR check gets this grace.
const ownerGraceWindow = 30 * time.Minute

// ownerGrace remembers, for one window, the logins that left
// dashboard.authorized_users, so the owner check can keep protecting a
// person's PR across a heartbeat whose list came back short.
type ownerGrace struct {
	mu      sync.Mutex
	removed map[string]time.Time // lower-cased login -> when it left the list
}

// hiveOwnerGrace is the process-wide grace state: fed by the heartbeat's
// AuthorizedUsersCallback before it replaces the list, and read by
// dashboardOwnerLogin on every owner check.
var hiveOwnerGrace = &ownerGrace{}

// ownerGraceClock is the clock the owner check reads; a var so tests can pass
// their own time in.
var ownerGraceClock = time.Now

// noteChange records the logins in oldLogins that are not in newLogins, and
// forgets the ones newLogins has (and any entry older than the window, so the
// map stays small).
func (g *ownerGrace) noteChange(oldLogins, newLogins []string, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.removed == nil {
		g.removed = make(map[string]time.Time)
	}
	oldSet := lowerLoginSet(oldLogins)
	newSet := lowerLoginSet(newLogins)
	for login, at := range g.removed {
		if newSet[login] || now.Sub(at) >= ownerGraceWindow {
			delete(g.removed, login)
		}
	}
	for login := range oldSet {
		if !newSet[login] {
			g.removed[login] = now
		}
	}
}

// recent reports whether login left the list less than ownerGraceWindow ago.
func (g *ownerGrace) recent(login string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	at, ok := g.removed[strings.ToLower(strings.TrimSpace(login))]
	return ok && now.Sub(at) < ownerGraceWindow
}

// lowerLoginSet collects the lower-cased, trimmed logins of the given entries.
func lowerLoginSet(logins []string) map[string]bool {
	set := make(map[string]bool, len(logins))
	for _, login := range logins {
		if login = strings.ToLower(strings.TrimSpace(login)); login != "" {
			set[login] = true
		}
	}
	return set
}

// authorizedUserLogins takes the login of each dashboard.authorized_users
// entry ("login" or "login:role").
func authorizedUserLogins(entries []string) []string {
	logins := make([]string, 0, len(entries))
	for _, entry := range entries {
		if name, _ := dashboard.AuthorizedUserEntry(entry); name != "" {
			logins = append(logins, name)
		}
	}
	return logins
}

// authorizedUsersDelta returns the logins the new list added and the old list
// lost, for the heartbeat's "authorized users updated" log line
// (hivecommons/hive#25018): counts alone cannot say who changed. Order follows
// the entries; duplicates collapse to the first spelling seen.
func authorizedUsersDelta(oldEntries, newEntries []string) (added, removed []string) {
	oldSet := lowerLoginSet(authorizedUserLogins(oldEntries))
	newSet := lowerLoginSet(authorizedUserLogins(newEntries))
	seenAdded := map[string]bool{}
	for _, login := range authorizedUserLogins(newEntries) {
		key := strings.ToLower(strings.TrimSpace(login))
		if oldSet[key] || seenAdded[key] {
			continue
		}
		seenAdded[key] = true
		added = append(added, login)
	}
	seenRemoved := map[string]bool{}
	for _, login := range authorizedUserLogins(oldEntries) {
		key := strings.ToLower(strings.TrimSpace(login))
		if newSet[key] || seenRemoved[key] {
			continue
		}
		seenRemoved[key] = true
		removed = append(removed, login)
	}
	return added, removed
}
