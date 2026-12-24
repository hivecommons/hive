package dashboard

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// The contributor round-robin on the websocket reviewer path
// (hivecommons/hive#26271): offerClankerReviewTask asks the turn-keeper per
// review-queue head and books the hand-out, as selectTask does for issues.

// clankerReviewRotationHub is clankerReviewTestHub with a second reviewer,
// bob, whose verdict grant covers bobRepos, and the rotation's state in a
// temporary file.
func clankerReviewRotationHub(t *testing.T, bobRepos ...string) (*ContributeWSHub, *Server) {
	t.Helper()
	old := rotationStatePathOverride.Load()
	path := filepath.Join(t.TempDir(), rotationStateFileName)
	rotationStatePathOverride.Store(&path)
	t.Cleanup(func() { rotationStatePathOverride.Store(old) })
	hub, s := clankerReviewTestHub(t)
	cfg := s.deps.Config
	cfg.Hub.ClankerAgentGrants = append(cfg.Hub.ClankerAgentGrants, config.ClankerAgentGrant{Login: "bob", Role: "reviewer"})
	cfg.Review.ExternalVerdicts.Grants = append(cfg.Review.ExternalVerdicts.Grants,
		config.ExternalVerdictGrant{Login: "bob", Role: "reviewer", Repos: bobRepos})
	return hub, s
}

// clankerReviewerConnAs is clankerReviewerConn for any login.
func clankerReviewerConnAs(hub *ContributeWSHub, login, id string) *ContributorConnection {
	conn := clankerReviewerConn(hub, id, "reviewer", true, capClankerReviewV1)
	conn.profile = &ContributorProfile{GitHubUsername: login, ContributorID: "c-" + login, TrustTier: "trusted"}
	return conn
}

func wantReviewOffer(t *testing.T, who string, msg *WSMessage, number int) {
	t.Helper()
	if msg == nil || msg.Type != clankerReviewAssignType || msg.Number != number {
		t.Fatalf("%s: want review offer for #%d, got %+v", who, number, msg)
	}
}

func wantNoReviewOffer(t *testing.T, who string, msg *WSMessage) {
	t.Helper()
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableNoMatchingWork {
		t.Fatalf("%s: want task_unavailable %s, got %+v", who, taskUnavailableNoMatchingWork, msg)
	}
}

// Alice runs two reviewer relays and bob one. Without the round-robin
// alice's second relay takes the second head and bob, who was waiting
// first, gets nothing; with it the heads alternate between the logins.
func TestClankerReviewRoundRobinAlternatesReviewers(t *testing.T) {
	hub, s := clankerReviewRotationHub(t, clankerReviewTestRepo)
	bob := clankerReviewerConnAs(hub, "bob", "conn-bob-1")
	alice1 := clankerReviewerConnAs(hub, "alice", "conn-alice-1")
	alice2 := clankerReviewerConnAs(hub, "alice", "conn-alice-2")

	// Bob's relay asks while the queue is empty and waits.
	setClankerReviewQueue(hub)
	wantNoReviewOffer(t, "bob on an empty queue", hub.selectTaskOrEval(bob))

	a, b := reviewEntry(clankerReviewTestRepo, 11, "aaa111"), reviewEntry(clankerReviewTestRepo, 12, "bbb222")
	a.Author, b.Author = "carol", "carol"
	setClankerReviewQueue(hub, a, b)
	// Neither login has been served: the asker takes the first head.
	wantReviewOffer(t, "alice's first relay", hub.selectTaskOrEval(alice1), 11)

	// Alice was just served and bob is waiting: #12 is bob's.
	msg := hub.selectTaskOrEval(alice2)
	wantNoReviewOffer(t, "alice's second relay", msg)
	if !strings.Contains(msg.Message, "bob") || msg.RetryAfterS <= 0 {
		t.Fatalf("withheld answer should name bob's turn and ask again soon: %+v", msg)
	}
	if _, held := s.clankerLaneClaims().liveClaim(clankerReviewRole, clankerReviewTestRepo, 12); held {
		t.Fatal("#12 was claimed although it is kept for bob")
	}

	wantReviewOffer(t, "bob's relay", hub.selectTaskOrEval(bob), 12)
	claim, ok := s.clankerLaneClaims().liveClaim(clankerReviewRole, clankerReviewTestRepo, 12)
	if !ok || !strings.EqualFold(claim.Holder, "bob") {
		t.Fatalf("#12 claim = %+v ok=%v, want held by bob", claim, ok)
	}

	// The status payload counts one review handed to each login.
	given := map[string]int{}
	for _, lane := range s.contributorRotationStatus(time.Now(), nil).Lanes {
		if lane.Role != clankerReviewRole {
			continue
		}
		for _, row := range lane.Contributors {
			given[row.Login] = row.Given
		}
	}
	if given["alice"] != 1 || given["bob"] != 1 {
		t.Fatalf("reviewer lane given = %v, want alice 1 and bob 1", given)
	}
}

// A waiting reviewer whose verdict grant does not cover the repository can
// never take its heads, so none is kept for it.
func TestClankerReviewRoundRobinSkipsReviewerWithoutGrant(t *testing.T) {
	hub, _ := clankerReviewRotationHub(t, "otherorg/elsewhere")
	bob := clankerReviewerConnAs(hub, "bob", "conn-bob-1")
	alice1 := clankerReviewerConnAs(hub, "alice", "conn-alice-1")
	alice2 := clankerReviewerConnAs(hub, "alice", "conn-alice-2")

	setClankerReviewQueue(hub)
	wantNoReviewOffer(t, "bob on an empty queue", hub.selectTaskOrEval(bob))
	setClankerReviewQueue(hub, reviewEntry(clankerReviewTestRepo, 11, "aaa111"), reviewEntry(clankerReviewTestRepo, 12, "bbb222"))
	wantReviewOffer(t, "alice's first relay", hub.selectTaskOrEval(alice1), 11)
	wantReviewOffer(t, "alice's second relay", hub.selectTaskOrEval(alice2), 12)
}

// A head reserved for its own author (the turn-keeper is not taught about
// authors) is released when the author's relay asks and cannot take it: the
// decline passes the turn on, with no clock moved.
func TestClankerReviewRoundRobinOwnPRDoesNotHoldTheTurn(t *testing.T) {
	hub, _ := clankerReviewRotationHub(t, clankerReviewTestRepo)
	bob := clankerReviewerConnAs(hub, "bob", "conn-bob-1")
	alice1 := clankerReviewerConnAs(hub, "alice", "conn-alice-1")
	alice2 := clankerReviewerConnAs(hub, "alice", "conn-alice-2")

	setClankerReviewQueue(hub)
	wantNoReviewOffer(t, "bob on an empty queue", hub.selectTaskOrEval(bob))
	first, own := reviewEntry(clankerReviewTestRepo, 11, "aaa111"), reviewEntry(clankerReviewTestRepo, 12, "bbb222")
	first.Author, own.Author = "carol", "bob"
	setClankerReviewQueue(hub, first, own)
	wantReviewOffer(t, "alice's first relay", hub.selectTaskOrEval(alice1), 11)
	// Bob is next in turn and has a worker waiting, so #12 is kept for him.
	wantNoReviewOffer(t, "alice's second relay while #12 is kept for bob", hub.selectTaskOrEval(alice2))
	// Bob's relay never reviews its own PR: it takes nothing, which declines.
	wantNoReviewOffer(t, "bob, whose own PR is the only head left", hub.selectTaskOrEval(bob))
	wantReviewOffer(t, "alice's second relay after bob declined", hub.selectTaskOrEval(alice2), 12)
}
