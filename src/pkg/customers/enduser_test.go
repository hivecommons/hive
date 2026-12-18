package customers

import (
	"path/filepath"
	"testing"
)

// newEndUserStore opens a store for the end-user tests.
func newEndUserStore(t *testing.T) *Service {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "customers"), nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return NewService(store, nil, nil)
}

func addGitHubPerson(t *testing.T, svc *Service, name, login string) Person {
	t.Helper()
	p, err := svc.Store().Add(name, []Identity{{Kind: KindGitHub, Value: login}}, "owner")
	if err != nil {
		t.Fatalf("Add %s: %v", login, err)
	}
	return p
}

// IsEndUser answers from the `end-user` tag alone: a manual tag turns it on,
// clearing the tag turns it off, and a person with no tag is not one.
func TestIsEndUserReadsTheTag(t *testing.T) {
	svc := newEndUserStore(t)
	p := addGitHubPerson(t, svc, "Ada", "ada")

	if svc.IsEndUser("ada") {
		t.Fatal("a person with no end-user tag must not read as an end user")
	}
	if _, err := svc.Store().SetTag(p.ID, TagEndUser, true, "owner"); err != nil {
		t.Fatalf("SetTag: %v", err)
	}
	if !svc.IsEndUser("ada") {
		t.Fatal("a manually tagged person must read as an end user")
	}
	// The "@" a mention carries is not part of the login.
	if !svc.IsEndUser("@ada") {
		t.Fatal("a leading @ must resolve the same login")
	}
	if _, err := svc.Store().SetTag(p.ID, TagEndUser, false, "owner"); err != nil {
		t.Fatalf("SetTag off: %v", err)
	}
	if svc.IsEndUser("ada") {
		t.Fatal("a cleared tag must stop the mark")
	}
}

// The sweep's own rule is the auto source of the tag: a person whose work is
// reporting an issue earns `end-user`.
func TestIsEndUserFromTheAutomaticRule(t *testing.T) {
	svc := newEndUserStore(t)
	p := addGitHubPerson(t, svc, "Ada", "ada")
	changed, err := svc.Store().ApplyAutoTags(p.ID, map[string]string{TagEndUser: RuleReportedIssue})
	if err != nil || !changed {
		t.Fatalf("ApplyAutoTags = (%v, %v)", changed, err)
	}
	if !svc.IsEndUser("ada") {
		t.Fatal("the reported-an-issue rule must earn the end-user mark")
	}
}

// An unknown login claims nothing, and a bot or app login is never an end
// user even when the store was fed a profile with that identity.
func TestIsEndUserUnknownAndBotLogins(t *testing.T) {
	svc := newEndUserStore(t)
	if svc.IsEndUser("stranger") {
		t.Fatal("an unknown login must not read as an end user")
	}
	if svc.IsEndUser("") {
		t.Fatal("an empty login must not read as an end user")
	}
	bot := addGitHubPerson(t, svc, "Some App", "some-app[bot]")
	if _, err := svc.Store().SetTag(bot.ID, TagEndUser, true, "owner"); err != nil {
		t.Fatalf("SetTag: %v", err)
	}
	if svc.IsEndUser("some-app[bot]") {
		t.Fatal("a bot login must never read as an end user")
	}
}

// Forgetting the person removes the mark on the next resolution: the store's
// tombstone refuses to find them again.
func TestIsEndUserGoneAfterForget(t *testing.T) {
	svc := newEndUserStore(t)
	p := addGitHubPerson(t, svc, "Ada", "ada")
	if _, err := svc.Store().SetTag(p.ID, TagEndUser, true, "owner"); err != nil {
		t.Fatalf("SetTag: %v", err)
	}
	if _, err := svc.Forget(Viewer{User: "owner", Full: true, Owner: true}, p.ID); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	if svc.IsEndUser("ada") {
		t.Fatal("a forgotten person must stop reading as an end user")
	}
}

// A merge moves the identity to the surviving profile, whose tags are the
// answer.
func TestIsEndUserFollowsAMerge(t *testing.T) {
	svc := newEndUserStore(t)
	dst := addGitHubPerson(t, svc, "Ada", "ada")
	src := addGitHubPerson(t, svc, "A. Lovelace", "alovelace")
	if _, err := svc.Store().SetTag(dst.ID, TagEndUser, true, "owner"); err != nil {
		t.Fatalf("SetTag: %v", err)
	}
	if _, err := svc.Store().Merge(dst.ID, src.ID, "owner"); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if !svc.IsEndUser("alovelace") {
		t.Fatal("the merged-away login must resolve through the surviving person")
	}
}
