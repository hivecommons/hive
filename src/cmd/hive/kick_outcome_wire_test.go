package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/advisory"
	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/ioscan"
	"github.com/hivecommons/hive/pkg/kickoutcome"
)

func TestKickOutcomeSenderAttributesAndFilesRefusals(t *testing.T) {
	s, _ := kickoutcome.Open("", nil)
	wf := func(agent, message string) bool { return message == "handoff" }
	send := kickOutcomeSender(s, func(agent, message string) error {
		switch message {
		case "paused":
			return errors.New("agent a cannot be kicked: it is paused")
		case "busy":
			return crux.ErrAgentBusy
		case "mystery":
			return errors.New("nobody documented this")
		}
		s.Delivered(agent, time.Now())
		return nil
	}, wf)
	_ = send("a", "handoff")
	_ = send("a", "plain")
	_ = send("a", "busy")
	_ = send("a", "mystery")
	if err := send("a", "paused"); err == nil {
		t.Fatal("the send error was swallowed")
	}
	rs := s.Records("a", 0)
	if len(rs) != 3 {
		t.Fatalf("want 2 kicks and 1 documented refusal, got %d: %+v", len(rs), rs)
	}
	if rs[2].TriggerKind != kickoutcome.TriggerWorkflowDispatch || rs[1].TriggerKind != kickoutcome.TriggerGovernor {
		t.Fatalf("triggers: %+v", rs)
	}
	if rs[0].RefusalCode != "paused" {
		t.Fatalf("refusal: %+v", rs[0])
	}
}

func TestKickOutcomeRelayActionsFileOnTheKick(t *testing.T) {
	s, _ := kickoutcome.Open("", nil)
	now := time.Now()
	s.Delivered("a", now)
	kickOutcomeAgentAction(s, github.AgentAction{Agent: "a", Kind: github.AgentActionPush, Branch: "fix/x", SHA: "abc123", At: now.Add(time.Minute)})
	s.SetClock(func() time.Time { return now.Add(2 * time.Minute) })
	if v, _ := s.LatestOf("a"); v.Kind != kickoutcome.KindPushedCommit {
		t.Fatalf("%+v", v)
	}
	kickOutcomeAgentAction(s, github.AgentAction{Agent: "a", Kind: "unknown", At: now})
}

func TestKickOutcomeDeliveredIgnoresOtherEvents(t *testing.T) {
	s, _ := kickoutcome.Open("", nil)
	kickOutcomeDelivered(s, crux.KickEvent{Agent: "a", Event: crux.KickEventQueued, At: time.Now()})
	if len(s.Records("a", 0)) != 0 {
		t.Fatal("a queued event opened a kick record")
	}
	kickOutcomeDelivered(s, crux.KickEvent{Agent: "a", Event: crux.KickEventDelivered, At: time.Now()})
	if len(s.Records("a", 0)) != 1 {
		t.Fatal("a delivered event did not")
	}
}

func TestKickOutcomeBackoffWithheldIsRefusedWithoutAgentText(t *testing.T) {
	s, _ := kickoutcome.Open("", nil)
	kickOutcomeBackoffWithheld(s, "scanner", "rate_limit", 90*time.Second, time.Now())
	latest, detail := (kickOutcomeSource{s: s}).Recent("scanner", 10)
	b, err := json.Marshal(map[string]any{"latest": latest, "kicks": detail})
	if err != nil {
		t.Fatal(err)
	}
	out := string(b)
	if !strings.Contains(out, `"refused"`) || !strings.Contains(out, "provider_backoff") {
		t.Fatalf("withheld kick not recorded as a provider_backoff refusal: %s", out)
	}
	// The reason is the hive's own text; the provider error line (agent
	// output) is never passed in, so nothing of it can be quoted.
	if strings.Contains(out, "quota exceeded") {
		t.Fatalf("agent text quoted: %s", out)
	}
	kickOutcomeBackoffWithheld(nil, "scanner", "x", 0, time.Now())
}

func TestKickOutcomeSourceReportsBeadsInKickWindow(t *testing.T) {
	store, err := beads.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	old, err := store.Create("old", beads.TypeTask, beads.PriorityLow, "scanner", "")
	if err != nil {
		t.Fatal(err)
	}
	s, _ := kickoutcome.Open("", nil)
	start := time.Now()
	s.Delivered("scanner", start)
	if err := store.Close(old.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("new", beads.TypeTask, beads.PriorityLow, "scanner", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("different actor", beads.TypeTask, beads.PriorityLow, "other", ""); err != nil {
		t.Fatal(err)
	}
	s.TurnEnded("scanner", "", "", start, time.Now())
	source := kickOutcomeSource{s: s, beadStores: func() map[string]*beads.Store {
		return map[string]*beads.Store{"scanner": store}
	}}
	latest, details := source.Recent("scanner", 10)
	view := latest.(kickoutcome.View)
	kicks := details.([]kickoutcome.Detail)
	if view.Kind != kickoutcome.KindRecordedBeads || kicks[0].Beads == nil ||
		kicks[0].Beads.Created != 1 || kicks[0].Beads.Closed != 1 || kicks[0].Beads.Updated != 0 {
		t.Fatalf("unexpected outcome: %+v %+v", view, kicks)
	}
	all := source.Latest().(map[string]kickoutcome.View)
	if all["scanner"].Kind != kickoutcome.KindRecordedBeads {
		t.Fatalf("latest: %+v", all["scanner"])
	}
}

// A topic claim the hive releases during the kick is hive bookkeeping, not
// the agent's bead activity: the agent's stand-down must still show.
func TestKickOutcomeSourceSkipsTopicClaimBeads(t *testing.T) {
	store, err := beads.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimTopic("scanner", beads.TopicClaim{Key: "deps-bump", Repo: "acme/widget", PR: 5, Branch: "deps/a"}); err != nil {
		t.Fatal(err)
	}
	s, _ := kickoutcome.Open("", nil)
	start := time.Now()
	s.Delivered("scanner", start)
	if n, err := store.ReleaseTopicsForPR("acme/widget", 5, beads.TopicStateMerged); err != nil || n != 1 {
		t.Fatalf("release: %d, %v", n, err)
	}
	s.TurnEnded("scanner", "stand-down", "nothing to do", start, time.Now())
	source := kickOutcomeSource{s: s, beadStores: func() map[string]*beads.Store {
		return map[string]*beads.Store{"scanner": store}
	}}
	latest, details := source.Recent("scanner", 10)
	if view := latest.(kickoutcome.View); view.Kind != kickoutcome.KindStoodDown {
		t.Fatalf("topic-claim release counted as bead activity: %+v %+v", view, details)
	}
}

// A canary-leak advisory bead the hive files under the leaking agent's actor
// during a kick is not the agent's bead work.
func TestKickOutcomeSourceSkipsCanaryLeakBeads(t *testing.T) {
	store, err := beads.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, _ := kickoutcome.Open("", nil)
	start := time.Now()
	s.Delivered("scanner", start)
	b := &boot{beadStores: map[string]*beads.Store{"scanner": store}, dashSrv: dashboard.NewServer(0, restoreTestLogger())}
	b.handleCanaryLeak(ioscan.CanaryLeak{Agent: "scanner", Source: "github-comment"})
	if n := len(store.List(beads.ListFilter{})); n != 1 {
		t.Fatalf("canary bead not filed: %d beads", n)
	}
	s.TurnEnded("scanner", "stand-down", "nothing to do", start, time.Now())
	source := kickOutcomeSource{s: s, beadStores: func() map[string]*beads.Store {
		return map[string]*beads.Store{"scanner": store}
	}}
	latest, details := source.Recent("scanner", 10)
	if view := latest.(kickoutcome.View); view.Kind != kickoutcome.KindStoodDown {
		t.Fatalf("canary-leak bead counted as bead activity: %+v %+v", view, details)
	}
}

// The staleness sweep's stale_unverified mark bumps UpdatedAt on an agent's
// advisory bead; that hive write is not the agent's update.
func TestKickOutcomeSourceSkipsStaleSweepUpdate(t *testing.T) {
	store, err := beads.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bead, err := store.Create("finding", beads.TypeAdvisory, beads.PriorityLow, "scanner", "")
	if err != nil {
		t.Fatal(err)
	}
	s, _ := kickoutcome.Open("", nil)
	// The kick starts just after the bead was created, so only the sweep's
	// write can fall inside the window; no wall-clock sleep is needed.
	start := bead.CreatedAt.Time.Add(time.Nanosecond)
	s.Delivered("scanner", start)
	if err := store.SetMetadata(bead.ID, advisory.StaleUnverifiedMetadataKey, "not re-reported"); err != nil {
		t.Fatal(err)
	}
	s.TurnEnded("scanner", "stand-down", "nothing to do", start, time.Now())
	source := kickOutcomeSource{s: s, beadStores: func() map[string]*beads.Store {
		return map[string]*beads.Store{"scanner": store}
	}}
	latest, details := source.Recent("scanner", 10)
	if view := latest.(kickoutcome.View); view.Kind != kickoutcome.KindStoodDown {
		t.Fatalf("stale sweep counted as bead activity: %+v %+v", view, details)
	}
}

// The PR-linked heal sweep closes an agent's advisory bead on merge, keeping
// the agent as actor; that hive close is not the agent's bead work.
func TestKickOutcomeSourceSkipsHiveAutoClose(t *testing.T) {
	store, err := beads.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bead, err := store.Create("SQL injection in login handler", beads.TypeAdvisory, beads.PriorityLow, "scanner", "")
	if err != nil {
		t.Fatal(err)
	}
	s, _ := kickoutcome.Open("", nil)
	start := bead.CreatedAt.Time.Add(time.Nanosecond)
	s.Delivered("scanner", start)
	if closed := advisory.ClosePRLinkedAdvisoryBeads(map[string]*beads.Store{"scanner": store}, "Fix SQL injection in login handler"); len(closed) != 1 {
		t.Fatalf("heal did not close the bead: %v", closed)
	}
	s.TurnEnded("scanner", "stand-down", "nothing to do", start, time.Now())
	source := kickOutcomeSource{s: s, beadStores: func() map[string]*beads.Store {
		return map[string]*beads.Store{"scanner": store}
	}}
	latest, details := source.Recent("scanner", 10)
	if view := latest.(kickoutcome.View); view.Kind != kickoutcome.KindStoodDown {
		t.Fatalf("hive auto-close counted as bead activity: %+v %+v", view, details)
	}
}

// The retro and digest sweeps stamp metadata on an agent's already-closed
// beads, bumping UpdatedAt; that hive write is not the agent's update.
func TestKickOutcomeSourceSkipsUpdateOnBeadClosedBeforeKick(t *testing.T) {
	store, err := beads.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bead, err := store.Create("done work", beads.TypeTask, beads.PriorityLow, "scanner", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(bead.ID); err != nil {
		t.Fatal(err)
	}
	closed, err := store.Get(bead.ID)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := kickoutcome.Open("", nil)
	// The kick starts just after the bead was closed.
	start := closed.ClosedAt.Time.Add(time.Nanosecond)
	s.Delivered("scanner", start)
	if err := store.SetMetadata(bead.ID, "retro_analyzed_at", time.Now().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	s.TurnEnded("scanner", "stand-down", "nothing to do", start, time.Now())
	source := kickOutcomeSource{s: s, beadStores: func() map[string]*beads.Store {
		return map[string]*beads.Store{"scanner": store}
	}}
	latest, details := source.Recent("scanner", 10)
	if view := latest.(kickoutcome.View); view.Kind != kickoutcome.KindStoodDown {
		t.Fatalf("metadata stamp on closed bead counted as bead activity: %+v %+v", view, details)
	}
}

// Beads the hive files under the agent's actor during its turn (ioscan
// classifier advisory, sandbox broker rejection, prior-art filing refusal)
// are not the agent's bead work.
func TestKickOutcomeSourceSkipsHiveFiledBeads(t *testing.T) {
	cases := map[string]func(store *beads.Store) error{
		"ioscan classifier": func(store *beads.Store) error {
			b, err := store.Create(ioscanClassifierBeadTitlePrefix+"block", beads.TypeAdvisory, beads.PriorityHigh, "scanner", "")
			if err != nil {
				return err
			}
			return store.SetMetadata(b.ID, ioscanClassifierMetadataKey, "score=0.9")
		},
		"sandbox broker rejection": func(store *beads.Store) error {
			b, err := store.Create(sandboxBrokerRejectedBeadTitle, beads.TypeAdvisory, beads.PriorityHigh, "scanner", "")
			if err != nil {
				return err
			}
			return store.SetMetadata(b.ID, sandboxBrokerRejectionMetadataKey, "push refused")
		},
		"prior-art refusal": func(store *beads.Store) error {
			(&boot{beadStores: map[string]*beads.Store{"scanner": store}}).recordPriorArtRefusal("already filed", "matches #1", "scanner", "hivecommons/hive")
			return nil
		},
	}
	for name, file := range cases {
		t.Run(name, func(t *testing.T) {
			store, err := beads.NewStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			s, _ := kickoutcome.Open("", nil)
			start := time.Now()
			s.Delivered("scanner", start)
			if err := file(store); err != nil {
				t.Fatal(err)
			}
			if n := len(store.List(beads.ListFilter{})); n != 1 {
				t.Fatalf("hive bead not filed: %d beads", n)
			}
			s.TurnEnded("scanner", "stand-down", "nothing to do", start, time.Now())
			source := kickOutcomeSource{s: s, beadStores: func() map[string]*beads.Store {
				return map[string]*beads.Store{"scanner": store}
			}}
			latest, details := source.Recent("scanner", 10)
			if view := latest.(kickoutcome.View); view.Kind != kickoutcome.KindStoodDown {
				t.Fatalf("hive-filed bead counted as bead activity: %+v %+v", view, details)
			}
		})
	}
}

// A bead closed before the kick and reopened during it keeps its old
// ClosedAt; the in-window update is still the agent's work.
func TestKickOutcomeSourceCountsUpdateOnReopenedBead(t *testing.T) {
	store, err := beads.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bead, err := store.Create("done work", beads.TypeTask, beads.PriorityLow, "scanner", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(bead.ID); err != nil {
		t.Fatal(err)
	}
	closed, err := store.Get(bead.ID)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := kickoutcome.Open("", nil)
	start := closed.ClosedAt.Time.Add(time.Nanosecond)
	s.Delivered("scanner", start)
	if err := store.Update(bead.ID, func(b *beads.Bead) { b.Status = beads.StatusOpen }); err != nil {
		t.Fatal(err)
	}
	s.TurnEnded("scanner", "stand-down", "nothing to do", start, time.Now())
	source := kickOutcomeSource{s: s, beadStores: func() map[string]*beads.Store {
		return map[string]*beads.Store{"scanner": store}
	}}
	latest, details := source.Recent("scanner", 10)
	view := latest.(kickoutcome.View)
	if view.Kind != kickoutcome.KindRecordedBeads {
		t.Fatalf("reopen not counted as bead activity: %+v %+v", view, details)
	}
}

// A latest kick that never ended stops absorbing bead writes once it is past
// RunningCeiling, the point where Derive no longer calls it running.
func TestKickOutcomeSourceCapsOpenKickWindow(t *testing.T) {
	store, err := beads.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, _ := kickoutcome.Open("", nil)
	s.Delivered("scanner", time.Now().Add(-kickoutcome.RunningCeiling-time.Hour))
	if _, err := store.Create("later", beads.TypeTask, beads.PriorityLow, "scanner", ""); err != nil {
		t.Fatal(err)
	}
	source := kickOutcomeSource{s: s, beadStores: func() map[string]*beads.Store {
		return map[string]*beads.Store{"scanner": store}
	}}
	latest, details := source.Recent("scanner", 10)
	if view := latest.(kickoutcome.View); view.Kind != kickoutcome.KindEndedNoVisibleAction {
		t.Fatalf("abandoned kick absorbed a later bead: %+v %+v", view, details)
	}
}
