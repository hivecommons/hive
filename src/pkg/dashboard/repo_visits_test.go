package dashboard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/governor"
)

// The producer rotation flag (hivecommons/hive#28769): a managed repository
// no producer has visited within its expected rotation is flagged on its
// repo card. The invariant is the issue's rule seen over time — coverage
// (#29104) says a producer role is HANDED the repository, and this flag says
// a producer turn actually reached it. The incident behind the issue was two
// repositories covered on paper that no producer pass ever visited, with
// nothing reporting the difference; the honest negative matters as much as
// the flag, so a hive whose producers report nothing stays silent rather
// than flagging every repository.

// repoVisitsTestConfig is a hive managing three repositories under myorg
// with a producer (quality, a produces-class role the governor paces at 1h
// in idle mode) and a drainer (scanner, a resolves-class role). One hour
// per turn over three repositories makes a 3h expected rotation.
func repoVisitsTestConfig() *config.Config {
	cfg := &config.Config{}
	cfg.Project.Org = "myorg"
	cfg.Project.Repos = []string{"repo1", "repo2", "repo3"}
	cfg.Agents = map[string]config.AgentConfig{
		"quality": {Enabled: true},
		"scanner": {Enabled: true},
	}
	cfg.Governor = config.GovernorConfig{Modes: map[string]config.ModeConfig{
		config.IdleModeKey: {Cadences: map[string]config.Cadence{"quality": "1h"}},
	}}
	return cfg
}

func repoVisitsRow(t *testing.T, repos []FrontendRepo, repo string) FrontendRepo {
	t.Helper()
	for _, r := range repos {
		if r.Name == repo {
			return r
		}
	}
	t.Fatalf("repository %s not found in %d rows", repo, len(repos))
	return FrontendRepo{}
}

// The visit ledger keeps the newest visit per repository and survives a
// reload, the same guarantees the role turn ledger gives.
func TestRepoVisitStorePersistsAndKeepsNewest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "repo-visits.json")
	st := newRepoVisitStore(path)
	older := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	newer := time.Now().UTC().Add(-1 * time.Hour).Truncate(time.Second)
	st.note("myorg/repo1", "quality", "alice", "t1", older)
	st.note("myorg/repo1", "quality", "bob", "t2", newer)
	// A late report for an older turn does not move the visit back.
	st.note("myorg/repo1", "quality", "alice", "t1", older)
	if rec, ok := st.get("myorg/repo1"); !ok || !rec.LastAt.Equal(newer) || rec.By != "bob" {
		t.Fatalf("repo1 visit = %+v ok=%v, want the newest visit kept", rec, ok)
	}
	st.note("myorg/repo2", "quality", "alice", "t1", newer)

	reloaded := newRepoVisitStore(path)
	if got := len(reloaded.list()); got != 2 {
		t.Fatalf("reloaded ledger holds %d visits, want 2", got)
	}
	if rec, ok := reloaded.get("myorg/repo2"); !ok || rec.Repo != "myorg/repo2" {
		t.Fatalf("repo2 visit = %+v ok=%v, want it persisted", rec, ok)
	}
	// A corrupt ledger starts empty rather than failing the hive.
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := len(newRepoVisitStore(path).list()); got != 0 {
		t.Fatalf("corrupt ledger holds %d visits, want 0", got)
	}
}

// Only a producer-class role's turn reports record visits, and only the
// repositories it can vouch for: the focus repository and the owner/repo of
// the items it named. A drainer's turn records nothing, and a malformed
// repository name records nothing.
func TestNoteProducerVisitsRecordsProducerTurnRepos(t *testing.T) {
	// The ledger override keeps the test off any live contributors
	// directory, the same guarantee the role turn ledger's tests have.
	old := repoVisitsPath
	repoVisitsPath = filepath.Join(t.TempDir(), repoVisitsFileName)
	t.Cleanup(func() { repoVisitsPath = old })
	s := &Server{deps: &Dependencies{Config: repoVisitsTestConfig()}}
	now := time.Now().UTC()
	s.noteProducerVisits("scanner", "alice", "t1", roleTurnDetail{Repo: "myorg/repo1"}, now)
	if _, ok := s.repoVisits().get("myorg/repo1"); ok {
		t.Fatal("a resolves-class role's turn recorded a producer visit")
	}
	s.noteProducerVisits("quality", "alice", "t1", roleTurnDetail{
		Repo:   "myorg/repo2",
		Issues: []string{"myorg/repo1#7", "not a ref", "myorg/repo3#9"},
		Pulls:  []string{"myorg/repo2#12"},
	}, now)
	for _, repo := range []string{"myorg/repo1", "myorg/repo2", "myorg/repo3"} {
		if _, ok := s.repoVisits().get(repo); !ok {
			t.Errorf("%s not recorded from the turn's focus and items", repo)
		}
	}
	// A turn that names nothing (no focus, no items) records nothing.
	before := len(s.repoVisits().list())
	s.noteProducerVisits("quality", "alice", "t2", roleTurnDetail{Repo: "not a repo"}, now)
	if after := len(s.repoVisits().list()); after != before {
		t.Fatalf("malformed repo recorded: %d visits, want %d", after, before)
	}
}

// The flag's arithmetic (#28769): a repository is expected back within one
// rotation of its producer (a cadence interval times the repositories that
// role covers), with one extra rotation of grace. The honest negatives: a
// hive with no recorded visit flags nothing, a repository visited within the
// window flags nothing, and a repository whose producers have no cadence to
// scale a rotation by has no expectation to miss.
func TestProducerRotationFlagRules(t *testing.T) {
	cfg := repoVisitsTestConfig()
	now := time.Now().UTC()

	// Fresh hive: producers have never reported a visit. Silence, not a
	// false gap on every repository.
	fresh := buildProducerRotation(cfg, "", newRepoVisitStore(""), now)
	if fresh.flag("myorg/repo1", false, now) {
		t.Fatal("a hive with no recorded producer visit flagged a repository")
	}
	// The window is the cadence times the covered repositories: 1h x 3.
	if window := fresh.windows["myorg/repo1"]; window != 3*time.Hour {
		t.Fatalf("window = %v, want 3h", window)
	}

	// The incident: producers visit two repositories and never the third.
	// repo1 was just visited, repo2's last pass was one full grace period
	// (2 x 3h) ago, and repo3 has never been visited while the producers
	// have been rotating at least that long.
	st := newRepoVisitStore("")
	st.note("myorg/repo1", "quality", "alice", "t1", now)
	st.note("myorg/repo2", "quality", "alice", "t1", now.Add(-7*time.Hour))
	skipped := buildProducerRotation(cfg, "", st, now)
	if !skipped.flag("myorg/repo3", false, now) {
		t.Fatal("a repository no producer ever visited was not flagged")
	}
	// The just-visited one is within its window: no flag.
	if skipped.flag("myorg/repo1", false, now) {
		t.Fatal("a repository visited within the grace window was flagged")
	}
	// The stale one is past the grace window: flagged as overdue.
	if !skipped.flag("myorg/repo2", false, now) {
		t.Fatal("a repository past its expected rotation was not flagged")
	}

	// Just inside the grace window: no flag, and a never-visited repository
	// is not flagged either until a full grace period of producer activity
	// has passed — a fresh rotation has not had time to reach it.
	st3 := newRepoVisitStore("")
	st3.note("myorg/repo1", "quality", "alice", "t1", now.Add(-5*time.Hour))
	st3.note("myorg/repo2", "quality", "alice", "t1", now.Add(-5*time.Hour))
	inside := buildProducerRotation(cfg, "", st3, now)
	if inside.flag("myorg/repo1", false, now) {
		t.Fatal("a repository inside its grace window was flagged")
	}
	if inside.flag("myorg/repo3", false, now) {
		t.Fatal("a never-visited repository was flagged before one grace period of producer activity")
	}
}

// The honest negatives that leave a repository with no expectation at all:
// a paused repository is the paused pill's question, a producer whose
// cadence is paused expects no pass anywhere, a producer the operator
// disabled or paused runs no turns, and a repository outside the producer's
// scope is a coverage gap (#29104), not a missed rotation.
func TestProducerRotationFlagWithoutExpectation(t *testing.T) {
	cfg := repoVisitsTestConfig()
	now := time.Now().UTC()
	st := newRepoVisitStore("")
	st.note("myorg/repo1", "quality", "alice", "t1", now.Add(-10*time.Hour))
	st.note("myorg/repo2", "quality", "alice", "t1", now.Add(-10*time.Hour))

	rotation := buildProducerRotation(cfg, "", st, now)
	if rotation.flag("myorg/repo3", true, now) {
		t.Fatal("a paused repository was flagged: the paused pill already reports it")
	}

	// A paused cadence: no producer turn is expected, so no repository is
	// overdue for one.
	paused := repoVisitsTestConfig()
	paused.Governor.Modes[config.IdleModeKey] = config.ModeConfig{
		Cadences: map[string]config.Cadence{"quality": "pause"},
	}
	if r := buildProducerRotation(paused, "", st, now); r.flag("myorg/repo3", false, now) {
		t.Fatal("a repository was flagged while its producer's cadence is paused")
	} else if _, ok := r.windows["myorg/repo3"]; ok {
		t.Fatal("a paused cadence contributed a rotation window")
	}

	// The operator paused the producer agent itself.
	agentPaused := repoVisitsTestConfig()
	agentPaused.Agents["quality"] = config.AgentConfig{Enabled: true, Paused: true}
	if r := buildProducerRotation(agentPaused, "", st, now); r.flag("myorg/repo3", false, now) {
		t.Fatal("a repository was flagged while its producer agent is paused")
	}

	// No cadence named for the producer: the governor does not pace it, so
	// there is no interval to scale a rotation by.
	unset := repoVisitsTestConfig()
	unset.Governor.Modes[config.IdleModeKey] = config.ModeConfig{}
	if r := buildProducerRotation(unset, "", st, now); r.flag("myorg/repo3", false, now) {
		t.Fatal("a repository was flagged with no producer cadence to expect")
	}
}

// The rotation window follows the producer's own scope: a repository the
// producer's declared repo scope excludes has no window from that role —
// its coverage gap is the coverage pill's report (#29104) — and a scoped
// producer's window scales by the repositories it actually covers.
func TestProducerRotationWindowFollowsScope(t *testing.T) {
	scoped := repoVisitsTestConfig()
	scoped.Agents["quality"] = config.AgentConfig{Enabled: true, Repos: []string{"repo1"}}
	now := time.Now().UTC()
	rotation := buildProducerRotation(scoped, "", newRepoVisitStore(""), now)
	if _, ok := rotation.windows["myorg/repo2"]; ok {
		t.Fatal("a repository outside the producer's scope was given a rotation window")
	}
	// 1h x 1 repository, not 1h x 3.
	if window := rotation.windows["myorg/repo1"]; window != time.Hour {
		t.Fatalf("scoped producer window = %v, want 1h", window)
	}
}

// The payload keys the repo card reads: the last visit, the expected window
// and the flag must reach the browser as lastProducerVisit,
// producerRotationSeconds and producerRotationOverdue, or the card silently
// renders no pill — the failure shape #28769 opened on.
func TestProducerRotationPayloadKeys(t *testing.T) {
	cfg := repoVisitsTestConfig()
	now := time.Now().UTC()
	st := newRepoVisitStore("")
	st.note("myorg/repo1", "quality", "alice", "t1", now.Add(-10*time.Hour))
	st.note("myorg/repo2", "quality", "alice", "t1", now.Add(-1*time.Hour))
	rotation := buildProducerRotation(cfg, "", st, now)

	repos := buildRepos(cfg, nil, governor.State{})
	attachProducerRotation(repos, rotation, now)
	skipped := repoVisitsRow(t, repos, "repo3")
	if !skipped.ProducerRotationOverdue {
		t.Error("repo3 (never visited) was not flagged on its row")
	}
	if skipped.LastProducerVisit != "" {
		t.Errorf("repo3 lastProducerVisit = %q, want empty", skipped.LastProducerVisit)
	}
	if skipped.ProducerRotationSeconds != int64((3 * time.Hour).Seconds()) {
		t.Errorf("repo3 producerRotationSeconds = %d, want 10800", skipped.ProducerRotationSeconds)
	}
	visited := repoVisitsRow(t, repos, "repo2")
	if visited.ProducerRotationOverdue {
		t.Error("repo2 (visited, within grace) was flagged on its row")
	}
	if visited.LastProducerVisit == "" {
		t.Error("repo2 lastProducerVisit is empty: the card's tooltip has nothing to say")
	}

	b, err := json.Marshal(repos)
	if err != nil {
		t.Fatal(err)
	}
	var all []map[string]any
	if err := json.Unmarshal(b, &all); err != nil {
		t.Fatal(err)
	}
	for _, row := range all {
		if row["name"] != "repo3" {
			continue
		}
		if row["producerRotationOverdue"] != true {
			t.Fatalf("repo3 producerRotationOverdue = %#v, want true", row["producerRotationOverdue"])
		}
		if row["producerRotationSeconds"] != float64(10800) {
			t.Fatalf("repo3 producerRotationSeconds = %#v, want 10800", row["producerRotationSeconds"])
		}
		if _, ok := row["lastProducerVisit"]; ok {
			t.Fatalf("repo3 lastProducerVisit = %#v, want absent", row["lastProducerVisit"])
		}
		return
	}
	t.Fatal("repo3 not found in payload")
}

// The status build carries the flag only when it can see the visit ledger:
// a build without a hub (an agent-only snapshot, a test) flags nothing,
// the same nil-honesty stageStore has.
func TestProducerRotationSnapshotWithoutHub(t *testing.T) {
	var options statusOptions
	rotation := options.producerRotationSnapshot(repoVisitsTestConfig(), "", time.Now().UTC())
	if len(rotation.last) != 0 {
		t.Fatalf("a build without a hub read %d visits, want none", len(rotation.last))
	}
	if rotation.flag("myorg/repo1", false, time.Now().UTC()) {
		t.Fatal("a build without a hub flagged a repository")
	}
}
