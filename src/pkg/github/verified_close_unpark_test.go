package github

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

func verificationLaneEvent(event, actor, actorType string, at time.Time) map[string]any {
	ev := timelineEvent(event, actor, actorType, "", at.Format(time.RFC3339))
	ev["label"] = map[string]any{"name": VerifyCloseLabel}
	return ev
}

func TestVerifiedClose_SettledPartialReleasesHivePark(t *testing.T) {
	resetTrackerReadsForTest(t)
	fake := newIssueStageServer(t)
	c := NewClientForTest(fake.srv.URL, "acme", []string{"widgets"}, testLogger())
	c.SetAppBotLogin("hive[bot]")
	c.SetIssueStageLabels(func() IssueStagePolicy { return IssueStagePolicy{Enabled: true} })
	store := stagelabels.NewStore("", stageNow)
	store.Observe(stagelabels.Key("acme/widgets", 7), stagelabels.Actionable, "actionable")
	now := stageNow()
	step := verifyCloseSettleInterval + time.Minute
	fake.mu.Lock()
	fake.timelines = map[int][]map[string]any{7: {
		timelineEvent("commented", "hive[bot]", "Bot", VerificationMarker(VerificationVerdictComplete, 21),
			now.Add(-time.Hour).Format(time.RFC3339)),
	}}
	fake.pullRequests = map[int]string{21: ""}
	fake.mu.Unlock()
	labels := []string{stagelabels.Actionable.Label(), PartiallyAddressedLabel, "role/retained"}
	sweep := func(at time.Time) {
		t.Helper()
		fake.mu.Lock()
		added, removed := len(fake.added[7]), len(fake.removed[7])
		fake.mu.Unlock()
		result := &ActionableResult{}
		result.Issues = IssueResultFromItems([]Issue{{
			Repo: "acme/widgets", Number: 7, Title: "Finish remaining criteria",
			Labels: slices.Clone(labels),
		}})
		syncSeeded(t, fake, c, result, store, at)
		fake.mu.Lock()
		defer fake.mu.Unlock()
		if _, closed := fake.closed[7]; closed {
			t.Fatal("remaining work and an unmerged PR must never close")
		}
		// Replay recorded writes into the next enumeration; the shared fake
		// records POST label adds without updating its label truth.
		for _, label := range fake.added[7][added:] {
			labels = addIssueLabel(labels, label)
		}
		for _, label := range fake.removed[7][removed:] {
			labels = removeIssueLabel(labels, label)
		}
	}
	sweep(now)
	if slices.Contains(labels, VerifyCloseLabel) {
		t.Fatal("a complete verdict must settle before parking")
	}
	sweep(now.Add(step))
	if !slices.Contains(labels, VerifyCloseLabel) {
		t.Fatal("the complete verdict with an unmerged PR must first park")
	}
	fake.mu.Lock()
	fake.timelines[7] = append(fake.timelines[7],
		verificationLaneEvent("labeled", "hive[bot]", "Bot", now.Add(step)),
		timelineEvent("commented", "hive[bot]", "Bot", VerificationMarker(VerificationVerdictPartial, 21),
			now.Add(step+time.Minute).Format(time.RFC3339)))
	fake.mu.Unlock()
	sweep(now.Add(2 * step))
	if !slices.Contains(labels, VerifyCloseLabel) {
		t.Fatal("the replacement partial verdict must settle before releasing the park")
	}
	sweep(now.Add(3 * step))
	if slices.Contains(labels, VerifyCloseLabel) || !slices.Contains(labels, VerifiedOpenLabel) {
		t.Fatalf("settled partial must replace the hive park with verified-open: labels=%v", labels)
	}
	sweep(now.Add(3*step + time.Minute))
	if stagelabels.Current(labels) != stagelabels.Actionable || hardSuppressIssueLabel(labels) != "" {
		t.Fatalf("the next fresh enumeration must restore actionable remainder work: labels=%v", labels)
	}
	if !slices.Contains(labels, "role/retained") {
		t.Fatalf("unrelated labels must survive the transition: labels=%v", labels)
	}
}

func TestVerifiedClose_PartialPreservesHumanAndUnknownParks(t *testing.T) {
	for _, tc := range []struct {
		name         string
		actor        string
		actorType    string
		humanRemoved bool
		hold         bool
	}{
		{name: "human applied the park", actor: "alice", actorType: "User"},
		{name: "unknown park provenance"},
		{name: "a person removed the lane before the hive reapplied it", actor: "hive[bot]", actorType: "Bot", humanRemoved: true},
		{name: "human hold remains", actor: "hive[bot]", actorType: "Bot", hold: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetTrackerReadsForTest(t)
			fake := newIssueStageServer(t)
			c := NewClientForTest(fake.srv.URL, "acme", []string{"widgets"}, testLogger())
			c.SetAppBotLogin("hive[bot]")
			now := stageNow()
			events := []map[string]any{
				timelineEvent("commented", "hive[bot]", "Bot", VerificationMarker(VerificationVerdictComplete, 21),
					now.Add(-3*time.Hour).Format(time.RFC3339)),
			}

			if tc.actor != "" {
				events = append(events, verificationLaneEvent("labeled", tc.actor, tc.actorType, now.Add(-2*time.Hour)))
			}
			if tc.humanRemoved {
				events = append(events,
					verificationLaneEvent("unlabeled", "alice", "User", now.Add(-90*time.Minute)),
					verificationLaneEvent("labeled", "hive[bot]", "Bot", now.Add(-80*time.Minute)))
			}
			events = append(events, timelineEvent("commented", "hive[bot]", "Bot",
				VerificationMarker(VerificationVerdictPartial, 21), now.Add(-time.Hour).Format(time.RFC3339)))
			labels := []string{PartiallyAddressedLabel, VerifyCloseLabel, "role/retained"}
			if tc.hold {
				labels = append(labels, "hold")
			}
			fake.mu.Lock()
			fake.truth[7] = slices.Clone(labels)
			fake.timelines = map[int][]map[string]any{7: events}
			fake.mu.Unlock()
			in := IssueStageInput{Repo: "acme/widgets", Number: 7, Labels: labels}
			store := stagelabels.NewStore("", stageNow)
			key := stagelabels.Key(in.Repo, in.Number)
			c.closeVerifiedComplete(t.Context(), in, store, key, now, testLogger())
			c.closeVerifiedComplete(t.Context(), in, store, key, now.Add(verifyCloseSettleInterval+time.Minute), testLogger())
			fake.mu.Lock()
			defer fake.mu.Unlock()
			if len(fake.removed[7]) != 0 {
				t.Fatalf("human or unknown ownership must not release any labels: removed=%v", fake.removed[7])
			}
			if tc.humanRemoved && slices.Contains(fake.added[7], VerifiedOpenLabel) {
				t.Fatal("the human lane-removal guard must still skip the entire transition")
			}
		})
	}
}

func TestVerifiedClose_PartialKeepsParkWhenVerifiedOpenWriteFails(t *testing.T) {
	resetTrackerReadsForTest(t)
	fake := newIssueStageServer(t)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widgets/issues/7/labels" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		fake.srv.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.Close)
	c := NewClientForTest(proxy.URL, "acme", []string{"widgets"}, testLogger())
	c.SetAppBotLogin("hive[bot]")
	now := stageNow()
	labels := []string{PartiallyAddressedLabel, VerifyCloseLabel}
	fake.mu.Lock()
	fake.truth[7] = slices.Clone(labels)
	fake.timelines = map[int][]map[string]any{7: {
		verificationLaneEvent("labeled", "hive[bot]", "Bot", now.Add(-2*time.Hour)),
		timelineEvent("commented", "hive[bot]", "Bot", VerificationMarker(VerificationVerdictPartial, 21),
			now.Add(-time.Hour).Format(time.RFC3339)),
	}}
	fake.mu.Unlock()
	in := IssueStageInput{Repo: "acme/widgets", Number: 7, Labels: labels}
	store := stagelabels.NewStore("", stageNow)
	key := stagelabels.Key(in.Repo, in.Number)
	c.closeVerifiedComplete(t.Context(), in, store, key, now, nil)
	c.closeVerifiedComplete(t.Context(), in, store, key, now.Add(verifyCloseSettleInterval+time.Minute), nil)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.removed[7]) != 0 {
		t.Fatalf("a refused verified-open write must preserve the park: removed=%v", fake.removed[7])
	}
}
