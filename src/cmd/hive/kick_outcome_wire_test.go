package main

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/kickoutcome"
)

func TestKickOutcomeSenderAttributesAndFilesRefusals(t *testing.T) {
	s, _ := kickoutcome.Open("", nil)
	wf := func(agent, message string) bool { return message == "handoff" }
	var gotIDs []string
	send := kickOutcomeSender(s, func(agent, message, kickID string) error {
		gotIDs = append(gotIDs, kickID)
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
	_ = send("a", "handoff", "k-one")
	_ = send("a", "plain", "k-two")
	_ = send("a", "busy", "k-three")
	_ = send("a", "mystery", "k-four")
	if err := send("a", "paused", "k-five"); err == nil {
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
	// The kick id passes through untouched (#28931): the wrapper attributes
	// and files refusals, it never mints or rewrites the id.
	if want := []string{"k-one", "k-two", "k-three", "k-four", "k-five"}; !reflect.DeepEqual(gotIDs, want) {
		t.Fatalf("kick ids = %v, want %v passed through", gotIDs, want)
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

func TestKickOutcomeReviewAction(t *testing.T) {
	s, _ := kickoutcome.Open("", nil)
	now := time.Now()
	s.Delivered("reviewer", now)
	kickOutcomeAgentAction(s, github.AgentAction{Agent: "reviewer", Kind: github.AgentActionReview, At: now.Add(time.Second)})
	s.SetClock(func() time.Time { return now.Add(time.Minute) })
	if v, _ := s.LatestOf("reviewer"); v.Kind != kickoutcome.KindReviewed {
		t.Fatalf("review outcome = %+v", v)
	}
}

func TestKickOutcomeRelayWritesFileTheirOwnKind(t *testing.T) {
	for relay, want := range map[string]string{
		github.AgentActionIssueCreate:   kickoutcome.KindFiledIssue,
		github.AgentActionClose:         kickoutcome.KindClosed,
		github.AgentActionClaim:         kickoutcome.KindClaimed,
		github.AgentActionRequestReview: kickoutcome.KindRequestedReview,
		github.AgentActionEditPR:        kickoutcome.KindEditedPR,
		github.AgentActionLabel:         kickoutcome.KindLabelled,
	} {
		s, _ := kickoutcome.Open("", nil)
		now := time.Now()
		s.Delivered("a", now)
		kickOutcomeAgentAction(s, github.AgentAction{Agent: "a", Kind: relay, Repo: "org/repo", Number: 9, At: now.Add(time.Second), NoOp: true})
		kickOutcomeAgentAction(s, github.AgentAction{Agent: "a", Kind: github.AgentActionComment, At: now.Add(time.Second), NoOp: true})
		if r := s.Records("a", 0)[0]; r.CommentAt != nil || r.IssueFiled != nil || r.Closed != nil || r.Claimed != nil || r.ReviewRequested != nil || r.PREdited != nil || r.Labelled != nil {
			t.Fatalf("%s: a write that changed nothing was filed: %+v", relay, r)
		}
		kickOutcomeAgentAction(s, github.AgentAction{Agent: "a", Kind: relay, Repo: "org/repo", Number: 9, At: now.Add(time.Second)})
		if d := s.Recent("a", 1)[0]; d.Kind != want || d.Repo != "org/repo" || d.Number != 9 {
			t.Fatalf("%s: %+v", relay, d)
		}
	}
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
	latest, detail := kickOutcomeSource{s: s}.Recent("scanner", 10)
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
