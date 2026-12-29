package automerge

// Tests for the `lgtm` restore pass (hivecommons/hive#27770): a bot
// (kubestellar-prow[bot]) consuming `lgtm` off a fully-labelled green PR
// while `approved` survives. The pass must re-apply `lgtm` alone, take a
// person's take-back as final, respect the soak, bound restorable
// consumptions per head, ignore the oversize rule the self-satisfaction
// pass applies (the person's label is the authority, not the hive's
// approval), and run the change-request gate before writing.

import (
	"context"
	"testing"
	"time"
)

// lgtmRestoreNow is the fake engine's clock (newSelfSatisfyEngine pins it).
var lgtmRestoreNow = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

// lgtmRestoreLabelEvent builds one `labeled`/`unlabeled` issue event.
func lgtmRestoreLabelEvent(event, label, actor string, at time.Time) map[string]any {
	return map[string]any{"event": event, "label": map[string]string{"name": label}, "actor": map[string]string{"login": actor}, "created_at": at}
}

// lgtmRestoreBotConsumption is the observed incident shape on PR #27653: a
// person applied both labels, prow consumed `lgtm` a soak-length after.
func lgtmRestoreBotConsumption() []map[string]any {
	return []map[string]any{
		lgtmRestoreLabelEvent("labeled", "lgtm", "clubanderson", lgtmRestoreNow.Add(-40*time.Minute)),
		lgtmRestoreLabelEvent("labeled", "approved", "clubanderson", lgtmRestoreNow.Add(-40*time.Minute)),
		lgtmRestoreLabelEvent("unlabeled", "lgtm", "kubestellar-prow[bot]", lgtmRestoreNow.Add(-30*time.Minute)),
	}
}

// lgtmRestoreComment builds one issue comment.
func lgtmRestoreComment(author, body string, at time.Time) map[string]any {
	return map[string]any{"user": map[string]string{"login": author}, "body": body, "created_at": at}
}

func TestLGTMRestoreSkipReasonMatrix(t *testing.T) {
	base := lgtmRestoreFacts{
		State:            "open",
		BaseRef:          "v5",
		DefaultBranch:    "v5",
		Labels:           []string{"approved", "size/L"},
		Now:              lgtmRestoreNow,
		Soak:             15 * time.Minute,
		Mergeable:        boolPtr(true),
		MergeableState:   "unstable",
		RequireMergeable: true,
		Consumption: lgtmRestoreConsumption{
			AppliedAt:    lgtmRestoreNow.Add(-40 * time.Minute),
			ConsumedAt:   lgtmRestoreNow.Add(-30 * time.Minute),
			ConsumedBy:   "kubestellar-prow[bot]",
			Consumptions: 1,
		},
	}
	tests := []struct {
		name   string
		mutate func(*lgtmRestoreFacts)
		want   string
	}{
		{name: "person's PR, consumed by prow, eligible", want: ""},
		{name: "closed", mutate: func(f *lgtmRestoreFacts) { f.State = "closed" }, want: "not-open"},
		{name: "draft", mutate: func(f *lgtmRestoreFacts) { f.Draft = true }, want: "draft"},
		{name: "missing base", mutate: func(f *lgtmRestoreFacts) { f.BaseRef = "" }, want: "missing-base"},
		{name: "not default branch", mutate: func(f *lgtmRestoreFacts) { f.BaseRef = "release-1" }, want: "not-default-branch"},
		{name: "lgtm present", mutate: func(f *lgtmRestoreFacts) { f.Labels = append(f.Labels, "lgtm") }, want: "lgtm-present"},
		{name: "approved missing", mutate: func(f *lgtmRestoreFacts) { f.Labels = []string{"size/L"} }, want: "approved-missing"},
		{name: "hold", mutate: func(f *lgtmRestoreFacts) { f.Labels = append(f.Labels, "hold") }, want: "label:hold"},
		{name: "do not merge", mutate: func(f *lgtmRestoreFacts) { f.Labels = append(f.Labels, "do-not-merge/hold") }, want: "label:do-not-merge/hold"},
		{name: "needs human", mutate: func(f *lgtmRestoreFacts) { f.Labels = append(f.Labels, "needs-human") }, want: "label:needs-human"},
		{name: "needs owner merge", mutate: func(f *lgtmRestoreFacts) { f.Labels = append(f.Labels, "needs-owner-merge") }, want: "label:needs-owner-merge"},
		{name: "085 decision", mutate: func(f *lgtmRestoreFacts) { f.Labels = append(f.Labels, "stage/085-needs-decision") }, want: "label:stage/085-needs-decision"},
		{name: "045 decision", mutate: func(f *lgtmRestoreFacts) { f.Labels = append(f.Labels, "stage/045-needs-decision") }, want: "label:stage/045-needs-decision"},
		{name: "WIP", mutate: func(f *lgtmRestoreFacts) { f.Labels = append(f.Labels, "WIP") }, want: "label:wip"},
		{name: "no stage (a person's PR)", mutate: func(f *lgtmRestoreFacts) { f.Labels = []string{"approved"} }, want: ""},
		{name: "080 awaiting merge admission", mutate: func(f *lgtmRestoreFacts) { f.Labels = append(f.Labels, selfSatisfyTestStage) }, want: ""},
		{name: "095 pre-merge soak", mutate: func(f *lgtmRestoreFacts) { f.Labels = append(f.Labels, "stage/095-pre-merge-soak") }, want: ""},
		{name: "050 review pending", mutate: func(f *lgtmRestoreFacts) { f.Labels = append(f.Labels, "stage/050-review-pending") }, want: ""},
		{name: "090 a person's merge", mutate: func(f *lgtmRestoreFacts) { f.Labels = append(f.Labels, "stage/090-ready-for-human-merge") }, want: "stage:stage/090-ready-for-human-merge"},
		{name: "070 sent back", mutate: func(f *lgtmRestoreFacts) { f.Labels = append(f.Labels, "stage/070-fixing") }, want: "stage:stage/070-fixing"},
		// The oversize rule the self-satisfaction pass applies does not
		// govern a restore: the person put `lgtm` on the XXL change and
		// machinery consumed it (hivecommons/hive#27770).
		{name: "size XL is restorable", mutate: func(f *lgtmRestoreFacts) { f.Labels = append(f.Labels, "size/XL") }, want: ""},
		{name: "size XXL is restorable", mutate: func(f *lgtmRestoreFacts) { f.Labels = append(f.Labels, "size/XXL") }, want: ""},
		{name: "person took the label back", mutate: func(f *lgtmRestoreFacts) { f.Consumption.PersonTakenBack = true }, want: "lgtm-taken-back"},
		{name: "lgtm never applied on the head", mutate: func(f *lgtmRestoreFacts) { f.Consumption.AppliedAt = time.Time{} }, want: "lgtm-not-consumed"},
		{name: "lgtm never consumed by a bot", mutate: func(f *lgtmRestoreFacts) { f.Consumption.ConsumedAt = time.Time{} }, want: "lgtm-not-consumed"},
		{name: "consumed a third time is exhausted", mutate: func(f *lgtmRestoreFacts) { f.Consumption.Consumptions = 3 }, want: "restore-exhausted"},
		{name: "consumed twice is still restorable", mutate: func(f *lgtmRestoreFacts) { f.Consumption.Consumptions = 2 }, want: ""},
		{name: "consumed inside the soak", mutate: func(f *lgtmRestoreFacts) { f.Consumption.ConsumedAt = lgtmRestoreNow.Add(-5 * time.Minute) }, want: "consumed-recently"},
		{name: "conflicting", mutate: func(f *lgtmRestoreFacts) { f.MergeableState = "dirty" }, want: "not-mergeable"},
		{name: "behind", mutate: func(f *lgtmRestoreFacts) { f.MergeableState = "behind" }, want: "not-mergeable"},
		{name: "mergeable false", mutate: func(f *lgtmRestoreFacts) { f.Mergeable = boolPtr(false) }, want: "not-mergeable"},
		{name: "mergeable absent on the fresh read", mutate: func(f *lgtmRestoreFacts) { f.Mergeable = nil }, want: "not-mergeable"},
		{name: "blocked is the missing-label state, not a conflict", mutate: func(f *lgtmRestoreFacts) { f.MergeableState = "blocked" }, want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := base
			f.Labels = append([]string(nil), base.Labels...)
			if tc.mutate != nil {
				tc.mutate(&f)
			}
			if got := lgtmRestoreSkipReason(f); got != tc.want {
				t.Fatalf("lgtmRestoreSkipReason() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLGTMConsumedOnHead(t *testing.T) {
	tests := []struct {
		name   string
		events []map[string]any
		want   lgtmRestoreConsumption
	}{
		{
			name:   "prow consumed the person's label",
			events: lgtmRestoreBotConsumption(),
			want: lgtmRestoreConsumption{
				AppliedAt:    lgtmRestoreNow.Add(-40 * time.Minute),
				ConsumedAt:   lgtmRestoreNow.Add(-30 * time.Minute),
				ConsumedBy:   "kubestellar-prow[bot]",
				Consumptions: 1,
			},
		},
		{
			name: "a person's take-back is final",
			events: []map[string]any{
				lgtmRestoreLabelEvent("labeled", "lgtm", "clubanderson", lgtmRestoreNow.Add(-40*time.Minute)),
				lgtmRestoreLabelEvent("unlabeled", "lgtm", "maintainer", lgtmRestoreNow.Add(-30*time.Minute)),
			},
			want: lgtmRestoreConsumption{AppliedAt: lgtmRestoreNow.Add(-40 * time.Minute), Consumptions: 0, PersonTakenBack: true},
		},
		{
			name: "the App's own removal is final",
			events: []map[string]any{
				lgtmRestoreLabelEvent("labeled", "lgtm", "clubanderson", lgtmRestoreNow.Add(-40*time.Minute)),
				lgtmRestoreLabelEvent("unlabeled", "lgtm", testHiveAppBotLogin, lgtmRestoreNow.Add(-30*time.Minute)),
			},
			want: lgtmRestoreConsumption{AppliedAt: lgtmRestoreNow.Add(-40 * time.Minute), PersonTakenBack: true},
		},
		{
			name: "a label applied before the push never applied to this head",
			events: []map[string]any{
				// headObservedAt is the spec's UpdatedAt, one hour ago; a
				// label two hours ago predates the head.
				lgtmRestoreLabelEvent("labeled", "lgtm", "clubanderson", lgtmRestoreNow.Add(-2*time.Hour)),
				lgtmRestoreLabelEvent("unlabeled", "lgtm", "kubestellar-prow[bot]", lgtmRestoreNow.Add(-30*time.Minute)),
			},
			want: lgtmRestoreConsumption{},
		},
		{
			name: "a plain user account is never machinery",
			events: []map[string]any{
				lgtmRestoreLabelEvent("labeled", "lgtm", "clubanderson", lgtmRestoreNow.Add(-40*time.Minute)),
				lgtmRestoreLabelEvent("unlabeled", "lgtm", "k8s-triage-robot", lgtmRestoreNow.Add(-30*time.Minute)),
			},
			want: lgtmRestoreConsumption{AppliedAt: lgtmRestoreNow.Add(-40 * time.Minute), PersonTakenBack: true},
		},
		{
			name: "consumptions accumulate across re-applications",
			events: []map[string]any{
				lgtmRestoreLabelEvent("labeled", "lgtm", "clubanderson", lgtmRestoreNow.Add(-50*time.Minute)),
				lgtmRestoreLabelEvent("unlabeled", "lgtm", "kubestellar-prow[bot]", lgtmRestoreNow.Add(-45*time.Minute)),
				lgtmRestoreLabelEvent("labeled", "lgtm", testHiveAppBotLogin, lgtmRestoreNow.Add(-40*time.Minute)),
				lgtmRestoreLabelEvent("unlabeled", "lgtm", "kubestellar-prow[bot]", lgtmRestoreNow.Add(-35*time.Minute)),
				lgtmRestoreLabelEvent("labeled", "lgtm", "clubanderson", lgtmRestoreNow.Add(-33*time.Minute)),
				lgtmRestoreLabelEvent("unlabeled", "lgtm", "kubestellar-prow[bot]", lgtmRestoreNow.Add(-30*time.Minute)),
			},
			want: lgtmRestoreConsumption{
				AppliedAt:    lgtmRestoreNow.Add(-33 * time.Minute),
				ConsumedAt:   lgtmRestoreNow.Add(-30 * time.Minute),
				ConsumedBy:   "kubestellar-prow[bot]",
				Consumptions: 3,
			},
		},
		{
			name:   "no lgtm events at all",
			events: nil,
			want:   lgtmRestoreConsumption{},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			engine, _, _, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{{
				Number: 7, Author: "Danathar", Labels: []string{"approved", "size/L"}, Mergeable: "unstable",
				Events: tc.events,
			}}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
			got, err := engine.lgtmConsumedOnHead(context.Background(), "acme", "widget", 7, lgtmRestoreNow.Add(-time.Hour))
			if err != nil {
				t.Fatalf("lgtmConsumedOnHead error = %v", err)
			}
			if got != tc.want {
				t.Fatalf("lgtmConsumedOnHead() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestLGTMRestorePassReappliesOnlyLgtm(t *testing.T) {
	engine, transport, _, events := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{{
		// PR #27653's shape: a person's PR, size/L, approved surviving,
		// lgtm consumed by prow half an hour ago.
		Number: 7, Author: "Danathar", Labels: []string{"approved", "size/L"}, Mergeable: "unstable",
		Events: lgtmRestoreBotConsumption(),
	}}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
	result, err := engine.SweepLGTMRestore(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("pass error = %v", err)
	}
	if result.Applied != 1 || result.Skipped != 0 {
		t.Fatalf("result = %+v, want one applied", result)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.calls) != 1 {
		t.Fatalf("label writes = %+v, want one", transport.calls)
	}
	call := transport.calls[0]
	if call.Repo != "acme/widget" || call.Number != 7 || len(call.Labels) != 1 || call.Labels[0] != "lgtm" {
		t.Fatalf("label call = %+v, want acme/widget#7 [lgtm] only", call)
	}
	if len(*events) != 1 {
		t.Fatalf("audit events = %+v, want one", *events)
	}
	e := (*events)[0]
	if e.Evidence != "restore" || e.HeadSHA != "head7" || len(e.Labels) != 1 || e.Labels[0] != "lgtm" {
		t.Fatalf("audit event = %+v, want evidence=restore labels=[lgtm] head7", e)
	}
}

// The pass declines every consumption that is not machinery eating a
// person's label on a green, mergeable head — and restores an oversize PR,
// unlike the self-satisfaction pass, because the person's label is the
// authority.
func TestLGTMRestorePassDeclines(t *testing.T) {
	now := lgtmRestoreNow
	tests := []struct {
		name      string
		spec      selfSatisfyPRSpec
		wantCalls int
	}{
		{name: "size XXL is restorable", wantCalls: 1, spec: selfSatisfyPRSpec{
			Number: 7, Author: "Danathar", Labels: []string{"approved", "size/XXL"}, Mergeable: "unstable",
			Events: lgtmRestoreBotConsumption(),
		}},
		{name: "a person removed lgtm", spec: selfSatisfyPRSpec{
			Number: 7, Author: "Danathar", Labels: []string{"approved"}, Mergeable: "unstable",
			Events: []map[string]any{
				lgtmRestoreLabelEvent("labeled", "lgtm", "clubanderson", now.Add(-40*time.Minute)),
				lgtmRestoreLabelEvent("unlabeled", "lgtm", "maintainer", now.Add(-30*time.Minute)),
			},
		}},
		{name: "lgtm was never applied", spec: selfSatisfyPRSpec{
			Number: 7, Author: "Danathar", Labels: []string{"approved"}, Mergeable: "unstable",
		}},
		{name: "approved was consumed too", spec: selfSatisfyPRSpec{
			Number: 7, Author: "Danathar", Labels: []string{"size/L"}, Mergeable: "unstable",
			Events: lgtmRestoreBotConsumption(),
		}},
		{name: "lgtm already present", spec: selfSatisfyPRSpec{
			Number: 7, Author: "Danathar", Labels: []string{"approved", "lgtm"}, Mergeable: "unstable",
			Events: lgtmRestoreBotConsumption(),
		}},
		{name: "hold label", spec: selfSatisfyPRSpec{
			Number: 7, Author: "Danathar", Labels: []string{"approved", "hold"}, Mergeable: "unstable",
			Events: lgtmRestoreBotConsumption(),
		}},
		{name: "stage/090 a person's merge", spec: selfSatisfyPRSpec{
			Number: 7, Author: "Danathar", Labels: []string{"approved", "stage/090-ready-for-human-merge"}, Mergeable: "unstable",
			Events: lgtmRestoreBotConsumption(),
		}},
		{name: "consumed inside the soak", spec: selfSatisfyPRSpec{
			Number: 7, Author: "Danathar", Labels: []string{"approved"}, Mergeable: "unstable",
			Events: []map[string]any{
				lgtmRestoreLabelEvent("labeled", "lgtm", "clubanderson", now.Add(-10*time.Minute)),
				lgtmRestoreLabelEvent("unlabeled", "lgtm", "kubestellar-prow[bot]", now.Add(-5*time.Minute)),
			},
		}},
		{name: "consumed a third time on the head", spec: selfSatisfyPRSpec{
			Number: 7, Author: "Danathar", Labels: []string{"approved"}, Mergeable: "unstable",
			Events: []map[string]any{
				lgtmRestoreLabelEvent("labeled", "lgtm", "clubanderson", now.Add(-50*time.Minute)),
				lgtmRestoreLabelEvent("unlabeled", "lgtm", "kubestellar-prow[bot]", now.Add(-45*time.Minute)),
				lgtmRestoreLabelEvent("labeled", "lgtm", "clubanderson", now.Add(-44*time.Minute)),
				lgtmRestoreLabelEvent("unlabeled", "lgtm", "kubestellar-prow[bot]", now.Add(-43*time.Minute)),
				lgtmRestoreLabelEvent("labeled", "lgtm", "clubanderson", now.Add(-42*time.Minute)),
				lgtmRestoreLabelEvent("unlabeled", "lgtm", "kubestellar-prow[bot]", now.Add(-41*time.Minute)),
			},
		}},
		{name: "an open change request", spec: selfSatisfyPRSpec{
			Number: 7, Author: "Danathar", Labels: []string{"approved"}, Mergeable: "unstable",
			Events: lgtmRestoreBotConsumption(),
			Reviews: []map[string]any{{
				"id": 1, "user": map[string]string{"login": "reviewer"}, "state": "CHANGES_REQUESTED",
				"commit_id": "head7", "submitted_at": now.Add(-20 * time.Minute),
			}},
		}},
		// A person's `/lgtm cancel` makes Prow remove the label for them, so
		// the label event's actor is the bot: without reading the comments the
		// pass would count the withdrawal as a consumption and put the label
		// back after the soak, and Tide could merge a PR a reviewer withdrew
		// from (#27786 review).
		{name: "a person's /lgtm cancel comment", spec: selfSatisfyPRSpec{
			Number: 7, Author: "Danathar", Labels: []string{"approved"}, Mergeable: "unstable",
			Events: lgtmRestoreBotConsumption(),
			Comments: []map[string]any{
				lgtmRestoreComment("maintainer", "/lgtm cancel", now.Add(-30*time.Minute)),
			},
		}},
		{name: "a person's /lgtm cancel in a review body", spec: selfSatisfyPRSpec{
			Number: 7, Author: "Danathar", Labels: []string{"approved"}, Mergeable: "unstable",
			Events: lgtmRestoreBotConsumption(),
			Reviews: []map[string]any{{
				"id": 1, "user": map[string]string{"login": "reviewer"}, "state": "COMMENTED",
				"body": "/lgtm cancel", "commit_id": "head7", "submitted_at": now.Add(-30 * time.Minute),
			}},
		}},
		{name: "a /lgtm cancel before the application predates the head's take", spec: selfSatisfyPRSpec{
			Number: 7, Author: "Danathar", Labels: []string{"approved"}, Mergeable: "unstable",
			Events: lgtmRestoreBotConsumption(),
			Comments: []map[string]any{
				lgtmRestoreComment("maintainer", "/lgtm cancel", now.Add(-45*time.Minute)),
			},
		}, wantCalls: 1},
		{name: "a bot's /lgtm cancel comment is not a human withdrawal", spec: selfSatisfyPRSpec{
			Number: 7, Author: "Danathar", Labels: []string{"approved"}, Mergeable: "unstable",
			Events: lgtmRestoreBotConsumption(),
			Comments: []map[string]any{
				lgtmRestoreComment("kubestellar-prow[bot]", "/lgtm cancel", now.Add(-30*time.Minute)),
			},
		}, wantCalls: 1},
		{name: "a /lgtm give comment is not a cancel", spec: selfSatisfyPRSpec{
			Number: 7, Author: "Danathar", Labels: []string{"approved"}, Mergeable: "unstable",
			Events: lgtmRestoreBotConsumption(),
			Comments: []map[string]any{
				lgtmRestoreComment("maintainer", "/lgtm", now.Add(-30*time.Minute)),
			},
		}, wantCalls: 1},
		{name: "no tide status", spec: selfSatisfyPRSpec{
			Number: 7, Author: "Danathar", Labels: []string{"approved"}, Mergeable: "unstable", NoTide: true,
			Events: lgtmRestoreBotConsumption(),
		}},
		{name: "red CI", spec: selfSatisfyPRSpec{
			Number: 7, Author: "Danathar", Labels: []string{"approved"}, Mergeable: "unstable", CheckConc: "failure",
			Events: lgtmRestoreBotConsumption(),
		}},
		{name: "conflicting", spec: selfSatisfyPRSpec{
			Number: 7, Author: "Danathar", Labels: []string{"approved"}, Mergeable: "dirty",
			Events: lgtmRestoreBotConsumption(),
		}},
		{name: "draft", spec: selfSatisfyPRSpec{
			Number: 7, Author: "Danathar", Labels: []string{"approved"}, Mergeable: "unstable", Draft: true,
			Events: lgtmRestoreBotConsumption(),
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if len(tc.spec.Reviews) > 0 {
				// The package stubs the change-request gate to see none; a case
				// that serves reviews needs the real gate to read them.
				realChangesRequestedGate(t)
			}
			engine, transport, _, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{tc.spec}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
			result, err := engine.SweepLGTMRestore(context.Background(), AutoMergeSweepOptions{})
			if err != nil {
				t.Fatalf("pass error = %v", err)
			}
			transport.mu.Lock()
			defer transport.mu.Unlock()
			if len(transport.calls) != tc.wantCalls || result.Applied != tc.wantCalls {
				t.Fatalf("label writes = %+v applied = %d, want %d", transport.calls, result.Applied, tc.wantCalls)
			}
		})
	}
}

// A backdated head commit must not inherit a label from the head it
// replaced (#27786 review): the pass has no author gate, so an untrusted
// author is in scope, and the label-event floor is the head's first
// server-side observation (the pinned updated_at), not headPushedAt — which
// lets the pusher-written committer date win while the head is younger than
// min_head_age. Here the head was pushed 25 minutes ago (the updated_at
// pin), the commit claims a committer date two hours old, and the label was
// applied 90 minutes ago — before the push, on the previous head. Prow's
// removal after the push is the lgtm plugin's normal stale drop, not a pool
// consumption, so nothing is restored even though the removal is past the
// soak and every other gate would pass.
func TestLGTMRestorePassDeclinesBackdatedHead(t *testing.T) {
	engine, transport, _, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{{
		Number: 97, Author: "Danathar", Labels: []string{"approved"}, Mergeable: "unstable",
		CreatedAt:       lgtmRestoreNow.Add(-3 * time.Hour),
		UpdatedAt:       lgtmRestoreNow.Add(-25 * time.Minute),
		HeadCommitterAt: lgtmRestoreNow.Add(-2 * time.Hour),
		Events: []map[string]any{
			lgtmRestoreLabelEvent("labeled", "lgtm", "clubanderson", lgtmRestoreNow.Add(-90*time.Minute)),
			lgtmRestoreLabelEvent("unlabeled", "lgtm", "kubestellar-prow[bot]", lgtmRestoreNow.Add(-20*time.Minute)),
		},
	}}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
	// min_head_age above the head's age opens the window where headPushedAt
	// would take the commit's backdated committer date; the observation pin
	// must not follow it down.
	engine.minHeadAge = time.Hour
	result, err := engine.SweepLGTMRestore(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("pass error = %v", err)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.calls) != 0 || result.Applied != 0 {
		t.Fatalf("label writes = %+v applied = %d, want none: the label predates the head's server-side observation", transport.calls, result.Applied)
	}
}

// The pass is off with the policy off, and the per-pass cap bounds it.
func TestLGTMRestorePassPolicyAndCap(t *testing.T) {
	specs := []selfSatisfyPRSpec{
		{Number: 7, Author: "Danathar", Labels: []string{"approved"}, Mergeable: "unstable", Events: lgtmRestoreBotConsumption()},
		{Number: 8, Author: "Danathar", Labels: []string{"approved"}, Mergeable: "unstable", Events: lgtmRestoreBotConsumption()},
	}
	t.Run("policy off", func(t *testing.T) {
		engine, transport, _, _ := newSelfSatisfyEngine(t, specs, SelfSatisfyPolicy{Soak: 15 * time.Minute})
		if _, err := engine.SweepLGTMRestore(context.Background(), AutoMergeSweepOptions{}); err != nil {
			t.Fatalf("pass error = %v", err)
		}
		transport.mu.Lock()
		defer transport.mu.Unlock()
		if len(transport.calls) != 0 {
			t.Fatalf("label writes = %+v, want none with the policy off", transport.calls)
		}
	})
	t.Run("max per pass", func(t *testing.T) {
		engine, transport, _, _ := newSelfSatisfyEngine(t, specs, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 1})
		result, err := engine.SweepLGTMRestore(context.Background(), AutoMergeSweepOptions{})
		if err != nil {
			t.Fatalf("pass error = %v", err)
		}
		transport.mu.Lock()
		defer transport.mu.Unlock()
		if len(transport.calls) != 1 || result.Applied != 1 {
			t.Fatalf("label writes = %+v applied = %d, want the per-pass cap of 1", transport.calls, result.Applied)
		}
	})
}
