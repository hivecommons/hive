package github

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The relay stack record (hivecommons/hive#22903) trusts a contributor-relay
// PR as a stack prerequisite only when repo, number, head branch and author
// all match a verified entry, never a fork, and nothing at all from a record
// the hub did not write.

func relayBuilt() RelayBuiltPR {
	return RelayBuiltPR{Repo: "acme/widgets", Number: 500, Head: "alice/fix-41", Login: "alice", Issue: 41, At: time.Now()}
}

func relayBuiltPullRequest() PullRequest {
	return PullRequest{Repo: "acme/widgets", Number: 500, State: PRStateOpen, Author: "alice",
		HeadRef: "alice/fix-41", HeadRepo: "acme/widgets"}
}

func TestRelayStackRecord_OwnsOnlyExactEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay-built-prs.json")
	r := NewRelayStackRecord(path)
	if r.OwnsPR(relayBuiltPullRequest()) {
		t.Fatal("an empty record owns nothing")
	}
	if err := r.Remember(relayBuilt()); err != nil {
		t.Fatalf("Remember: %v", err)
	}
	if !r.OwnsPR(relayBuiltPullRequest()) {
		t.Fatal("the recorded PR must be owned")
	}
	if !r.Owns("widgets", 500, "refs/heads/alice/fix-41", "Alice") {
		t.Fatal("bare repo spelling, qualified ref and login case must match")
	}
	for name, mutate := range map[string]func(*PullRequest){
		"other head":   func(p *PullRequest) { p.HeadRef = "alice/other" },
		"other author": func(p *PullRequest) { p.Author = "mallory" },
		"other number": func(p *PullRequest) { p.Number = 501 },
		"other repo":   func(p *PullRequest) { p.Repo = "acme/gadgets"; p.HeadRepo = "acme/gadgets" },
		"fork":         func(p *PullRequest) { p.FromFork = true },
		"fork head":    func(p *PullRequest) { p.HeadRepo = "alice/widgets" },
		"closed":       func(p *PullRequest) { p.State = "closed" },
	} {
		pr := relayBuiltPullRequest()
		mutate(&pr)
		if r.OwnsPR(pr) {
			t.Errorf("%s: must not be owned", name)
		}
	}
	// A reload from disk answers the same.
	if !NewRelayStackRecord(path).OwnsPR(relayBuiltPullRequest()) {
		t.Fatal("the record must survive a restart")
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("record mode = %v (%v), want 0600", info.Mode().Perm(), err)
	}
}

func TestRelayStackRecord_RefusesIncompleteEntry(t *testing.T) {
	r := NewRelayStackRecord("")
	for _, e := range []RelayBuiltPR{
		{Repo: "widgets", Number: 1, Head: "b", Login: "a"},
		{Repo: "acme/widgets", Head: "b", Login: "a"},
		{Repo: "acme/widgets", Number: 1, Login: "a"},
		{Repo: "acme/widgets", Number: 1, Head: "b"},
	} {
		if err := r.Remember(e); err == nil {
			t.Errorf("incomplete entry %+v was recorded", e)
		}
	}
}

func TestRelayStackRecord_UntrustedFileTrustsNothing(t *testing.T) {
	for name, setup := range map[string]func(string) error{
		"world writable": func(p string) error {
			if err := os.WriteFile(p, []byte(`[{"repo":"acme/widgets","number":500,"head":"alice/fix-41","login":"alice"}]`), 0o600); err != nil {
				return err
			}
			return os.Chmod(p, 0o666)
		},
		"corrupt": func(p string) error { return os.WriteFile(p, []byte("{not json"), 0o600) },
	} {
		path := filepath.Join(t.TempDir(), "relay-built-prs.json")
		if err := setup(path); err != nil {
			t.Fatalf("%s: setup: %v", name, err)
		}
		r := NewRelayStackRecord(path)
		if r.OwnsPR(relayBuiltPullRequest()) {
			t.Errorf("%s: an untrusted record must own nothing", name)
		}
		if r.Err() == nil {
			t.Errorf("%s: Err must say why the record is not trusted", name)
		}
		if err := r.Remember(relayBuilt()); err == nil {
			t.Errorf("%s: an untrusted record must refuse new entries", name)
		}
	}
}

func TestRelayStackRecord_StackPrereqOwned(t *testing.T) {
	var none *RelayStackRecord
	app := PullRequest{Repo: "acme/widgets", Number: 9, HeadRef: "hive/x", AppAuthored: true}
	if !none.StackPrereqOwned(app) {
		t.Fatal("an App-authored PR is always the hive's own")
	}
	app.FromFork = true
	if none.StackPrereqOwned(app) {
		t.Fatal("a fork is never a prerequisite")
	}
	if none.StackPrereqOwned(relayBuiltPullRequest()) {
		t.Fatal("without a record a person's PR is not the hive's")
	}
}
