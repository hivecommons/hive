package contributortrust

import (
	"strings"
	"testing"
	"time"
)

func newTestPolicy() *Policy {
	return New(Caps{}, RateLimits{AbuseDenials: 1000}, false)
}

func claim(tier Tier, labels ...string) Request {
	return Request{Agent: "hanthor/muse", Repo: "hivecommons/hive", Issue: 42, Action: ActionClaim, Tier: tier, IssueLabels: labels, Now: t0}
}

func mustDeny(t *testing.T, d Decision, want string) {
	t.Helper()
	if d.Allowed {
		t.Fatalf("allowed, want denial containing %q", want)
	}
	if !strings.Contains(d.Reason, want) {
		t.Fatalf("reason %q, want it to contain %q", d.Reason, want)
	}
	if d.Entry.Outcome != OutcomeDenied || d.Entry.Reason != d.Reason {
		t.Fatalf("audit entry %+v does not record the denial", d.Entry)
	}
}

func mustAllow(t *testing.T, d Decision) {
	t.Helper()
	if !d.Allowed || d.DryRun {
		t.Fatalf("denied: %q (dry-run %v)", d.Reason, d.DryRun)
	}
	if d.Entry.Outcome != OutcomeAllowed {
		t.Fatalf("audit entry %+v does not record the allow", d.Entry)
	}
}

func TestClaimCapsPerTier(t *testing.T) {
	p := newTestPolicy()
	for _, tc := range []struct {
		tier Tier
		cap  int
	}{{TierNewcomer, 1}, {TierContributor, 3}, {TierMaintainerSponsored, 5}} {
		r := claim(tc.tier, LabelApprovedDirection)
		r.ActiveClaims = tc.cap - 1
		mustAllow(t, p.Authorize(r))
		r.ActiveClaims = tc.cap
		mustDeny(t, p.Authorize(r), "claim cap reached")
	}
}

func TestClaimCapOverrideOnlyLowers(t *testing.T) {
	p := New(Caps{ClaimCaps: map[Tier]int{TierContributor: 1, TierNewcomer: 10}}, RateLimits{}, false)
	r := claim(TierContributor)
	r.ActiveClaims = 1
	mustDeny(t, p.Authorize(r), "at most 1 open claim")
	r = claim(TierNewcomer, LabelApprovedDirection)
	r.ActiveClaims = 1
	mustDeny(t, p.Authorize(r), "at most 1 open claim")
}

func TestNewcomerNeedsApprovedDirection(t *testing.T) {
	p := newTestPolicy()
	mustDeny(t, p.Authorize(claim(TierNewcomer, "stage/010-actionable")), "may only claim issues labelled approved-direction")
	mustAllow(t, p.Authorize(claim(TierNewcomer, "stage/010-actionable", "Approved-Direction")))
	mustAllow(t, p.Authorize(claim(TierContributor, "stage/010-actionable")))
}

func TestNeedsHumanIsRefusedForEveryTier(t *testing.T) {
	p := newTestPolicy()
	for _, tier := range Tiers {
		mustDeny(t, p.Authorize(claim(tier, LabelNeedsHuman, LabelApprovedDirection)), "reserved for people")
	}
}

func TestRequiredTierMatchesAuthorize(t *testing.T) {
	for _, labels := range [][]string{
		nil, {LabelApprovedDirection}, {"security"}, {"Kind/Security", LabelApprovedDirection},
		{"area/security"}, {LabelNeedsTriage}, {LabelNeedsTriage, LabelApprovedDirection},
	} {
		need := RequiredTier(labels)
		for _, tier := range Tiers {
			r := claim(tier, labels...)
			r.Note = "ready to work"
			if got := newTestPolicy().Authorize(r).Allowed; got != tier.AtLeast(need) {
				t.Errorf("%v: Authorize(%s) = %v, RequiredTier = %s", labels, tier, got, need)
			}
		}
	}
}

func TestRequestDryRun(t *testing.T) {
	p := newTestPolicy()
	r := claim(TierNewcomer, LabelApprovedDirection)
	r.DryRun = true
	if d := p.Authorize(r); !d.Allowed || !d.DryRun || d.Entry.Outcome != OutcomeDryRun {
		t.Fatalf("rehearsed claim = %+v", d)
	}
	r = claim(TierNewcomer)
	r.DryRun = true
	mustDeny(t, p.Authorize(r), "may only claim issues labelled approved-direction")
}

func TestSecurityIssuesNeedSponsoredTier(t *testing.T) {
	p := newTestPolicy()
	for _, label := range []string{"security", "kind/security", "area/security"} {
		mustDeny(t, p.Authorize(claim(TierContributor, label)), "need the maintainer-sponsored tier")
		mustDeny(t, p.Authorize(claim(TierNewcomer, label, LabelApprovedDirection)), "need the maintainer-sponsored tier")
		mustAllow(t, p.Authorize(claim(TierMaintainerSponsored, label)))
	}
}

func TestNeedsTriageClaimNeedsTierAndNote(t *testing.T) {
	p := newTestPolicy()
	mustDeny(t, p.Authorize(claim(TierContributor, LabelNeedsTriage)), "needs-triage issues need the maintainer-sponsored tier")
	mustDeny(t, p.Authorize(claim(TierMaintainerSponsored, LabelNeedsTriage)), "needs a note")
	r := claim(TierMaintainerSponsored, LabelNeedsTriage)
	r.Note = "   "
	mustDeny(t, p.Authorize(r), "needs a note")
	r.Note = "reproduced on v6, scope is one file"
	mustAllow(t, p.Authorize(r))
}

func TestNoSelfGrantedApprovedDirection(t *testing.T) {
	p := newTestPolicy()
	for _, action := range []Action{ActionSetLabels, ActionFileIssue, ActionSubmit} {
		r := Request{Agent: "hanthor/muse", Repo: "o/r", Issue: 7, Action: action, Tier: TierMaintainerSponsored, Labels: []string{"kind/bug", "Approved-Direction"}, Now: t0}
		mustDeny(t, p.Authorize(r), "cannot add it to its own task")
	}
}

func TestForbiddenAuthoritiesForEveryTier(t *testing.T) {
	p := newTestPolicy()
	for _, tier := range Tiers {
		for _, action := range []Action{ActionMerge, ActionPublish, ActionSign, ActionDeploy} {
			r := Request{Agent: "hanthor/muse", Repo: "o/r", Issue: 7, Action: action, Tier: tier, Now: t0}
			mustDeny(t, p.Authorize(r), "not an authority any contributor tier grants")
		}
	}
}

func TestFilingsPerDayCap(t *testing.T) {
	p := New(Caps{FilingsPerDay: 2}, RateLimits{}, false)
	r := Request{Agent: "hanthor/muse", Repo: "o/r", Action: ActionFileIssue, Tier: TierContributor, FilingsToday: 1, Now: t0}
	mustAllow(t, p.Authorize(r))
	r.FilingsToday = 2
	mustDeny(t, p.Authorize(r), "filing cap reached: 2 issues per day")

	def := newTestPolicy()
	r.FilingsToday = DefaultFilingsPerDay
	mustDeny(t, def.Authorize(r), "filing cap reached")
	r.FilingsToday = DefaultFilingsPerDay - 1
	mustAllow(t, def.Authorize(r))
}

func TestKillSwitchStopsWritesNotReads(t *testing.T) {
	p := newTestPolicy()
	p.Kill.Stop("hanthor/muse", "", "abusing claims", "andy", t0)
	mustDeny(t, p.Authorize(claim(TierContributor)), "stopped by andy (hanthor/muse): abusing claims")
	hb := Request{Agent: "hanthor/muse", Repo: "o/r", Issue: 1, Action: ActionHeartbeat, Tier: TierContributor, Now: t0}
	mustDeny(t, p.Authorize(hb), "stopped by andy")
	who := Request{Agent: "hanthor/muse", Action: ActionWhoami, Tier: TierContributor, Now: t0}
	mustAllow(t, p.Authorize(who))

	other := claim(TierContributor)
	other.Agent = "someone/else"
	mustAllow(t, p.Authorize(other))

	p.Kill.Stop("", "hivecommons/hive", "repo incident", "andy", t0)
	mustDeny(t, p.Authorize(other), "stopped by andy (hivecommons/hive): repo incident")
	p.Kill.Resume("", "hivecommons/hive")
	mustAllow(t, p.Authorize(other))
}

func TestRateLimitDeniesWithRetryAndAudits(t *testing.T) {
	p := New(Caps{}, RateLimits{RequestsPerMinute: 2, WritesPerMinute: 1, AbuseDenials: 1000}, false)
	mustAllow(t, p.Authorize(claim(TierContributor)))
	d := p.Authorize(claim(TierContributor))
	mustDeny(t, d, "rate limit")
	if d.RetryAfter <= 0 {
		t.Fatalf("RetryAfter = %v, want positive", d.RetryAfter)
	}
	who := Request{Agent: "hanthor/muse", ClientKey: "203.0.113.9", Action: ActionWhoami, Tier: TierNewcomer, Now: t0}
	mustAllow(t, p.Authorize(who))
	mustAllow(t, p.Authorize(who))
	mustDeny(t, p.Authorize(who), "rate limit")

	denied := p.Audit.Query(AuditQuery{Outcome: OutcomeDenied})
	if len(denied) != 2 {
		t.Fatalf("audit has %d denials, want 2", len(denied))
	}
}

func TestRepeatedRefusalsTripAbuseCooldown(t *testing.T) {
	p := New(Caps{}, RateLimits{AbuseDenials: 3, AbuseCooldown: time.Hour}, false)
	r := claim(TierNewcomer) // no approved-direction: refused by a guardrail, not the limiter
	mustDeny(t, p.Authorize(r), "approved-direction")
	mustDeny(t, p.Authorize(r), "approved-direction")
	mustDeny(t, p.Authorize(r), "approved-direction")
	d := p.Authorize(claim(TierNewcomer, LabelApprovedDirection))
	mustDeny(t, d, "rate limit")
	if d.RetryAfter != time.Hour {
		t.Fatalf("RetryAfter = %v, want the abuse cooldown", d.RetryAfter)
	}
	if _, ok := p.Limiter.CooledUntil("hanthor/muse", t0); !ok {
		t.Fatal("abusive agent must be in cooldown")
	}
}

func TestAbuseCooldownStillAllowsReadsAndWindDown(t *testing.T) {
	p := New(Caps{}, RateLimits{AbuseDenials: 3, AbuseCooldown: time.Hour}, false)
	r := claim(TierNewcomer)
	for i := 0; i < 3; i++ {
		mustDeny(t, p.Authorize(r), "approved-direction")
	}
	if _, ok := p.Limiter.CooledUntil("hanthor/muse", t0); !ok {
		t.Fatal("agent must be in cooldown")
	}
	// A cooled agent can still hand its work back and see why it is refused.
	for _, a := range []Action{ActionRelease, ActionReportBlocked, ActionWhoami, ActionUsageStatus, ActionListTasks} {
		mustAllow(t, p.Authorize(Request{Agent: "hanthor/muse", Repo: "hivecommons/hive", Issue: 42, Action: a, Tier: TierNewcomer, Now: t0}))
	}
	// Everything else stays refused for the cooldown.
	for _, a := range []Action{ActionClaim, ActionHeartbeat, ActionSubmit, ActionFileIssue, ActionSetLabels, ActionReportUsage} {
		d := p.Authorize(Request{Agent: "hanthor/muse", Repo: "hivecommons/hive", Issue: 42, Action: a, Tier: TierNewcomer, IssueLabels: []string{LabelApprovedDirection}, Now: t0})
		mustDeny(t, d, "rate limit")
		if d.RetryAfter != time.Hour {
			t.Fatalf("%s RetryAfter = %v, want the cooldown", a, d.RetryAfter)
		}
	}
	// The exemption is from the cooldown only: the per-minute budgets still bind.
	tight := New(Caps{}, RateLimits{WritesPerMinute: 1, AbuseDenials: 1000}, false)
	rel := Request{Agent: "hanthor/muse", Repo: "o/r", Issue: 1, Action: ActionRelease, Tier: TierNewcomer, Now: t0}
	mustAllow(t, tight.Authorize(rel))
	mustDeny(t, tight.Authorize(rel), "rate limit")
}

func TestForbiddenAuthoritiesSpendBudgetAndHonourCooldown(t *testing.T) {
	// A flood of merge requests cannot bypass the limiter or churn the audit
	// log without bound: each spends the request budget.
	p := New(Caps{}, RateLimits{RequestsPerMinute: 1, AbuseDenials: 1000}, false)
	merge := Request{Agent: "hanthor/muse", Repo: "o/r", Issue: 7, Action: ActionMerge, Tier: TierMaintainerSponsored, Now: t0}
	mustDeny(t, p.Authorize(merge), "not an authority")
	mustDeny(t, p.Authorize(merge), "rate limit")

	// And once the key is in cooldown, the cooldown answers, not the guardrail.
	cooled := New(Caps{}, RateLimits{AbuseDenials: 2, AbuseCooldown: time.Hour}, false)
	mustDeny(t, cooled.Authorize(merge), "not an authority")
	mustDeny(t, cooled.Authorize(merge), "not an authority")
	d := cooled.Authorize(merge)
	mustDeny(t, d, "rate limit")
	if d.RetryAfter != time.Hour {
		t.Fatalf("RetryAfter = %v, want the cooldown", d.RetryAfter)
	}
}

func TestUnknownActionsAreRefused(t *testing.T) {
	p := newTestPolicy()
	for _, a := range []Action{"merge_pr", "deploy-prod", "claim_tasks", ""} {
		r := Request{Agent: "hanthor/muse", Repo: "o/r", Issue: 7, Action: a, Tier: TierMaintainerSponsored, Now: t0}
		mustDeny(t, p.Authorize(r), "unknown actions are refused")
	}
	for _, a := range []Action{ActionListTasks, ActionWhoami, ActionUsageStatus, ActionClaim, ActionHeartbeat, ActionReportBlocked, ActionSubmit, ActionRelease, ActionReportUsage, ActionFileIssue, ActionSetLabels, ActionMerge, ActionPublish, ActionSign, ActionDeploy} {
		if !a.Known() {
			t.Fatalf("%s must be a known action", a)
		}
	}
}

func TestLabelAllowListBindsEveryTool(t *testing.T) {
	p := New(Caps{AllowedLabels: []string{"good first issue"}}, RateLimits{AbuseDenials: 1000}, false)
	for _, a := range []Action{ActionFileIssue, ActionClaim, ActionSubmit, ActionHeartbeat} {
		r := Request{Agent: "hanthor/muse", Repo: "o/r", Issue: 7, Action: a, Tier: TierMaintainerSponsored, Labels: []string{"kind/bug", "priority/p0"}, Now: t0}
		mustDeny(t, p.Authorize(r), `"priority/p0" is not on the label allow-list`)
		r.Labels = []string{"kind/bug", "good first issue"}
		mustAllow(t, p.Authorize(r))
	}
}

func TestDryRunAllowsWithoutWriting(t *testing.T) {
	p := New(Caps{}, RateLimits{}, true)
	d := p.Authorize(claim(TierContributor))
	if !d.Allowed || !d.DryRun || d.Entry.Outcome != OutcomeDryRun {
		t.Fatalf("dry-run decision = %+v", d)
	}
	// Refusals are still refusals in dry-run so a dry run shows real policy.
	mustDeny(t, p.Authorize(claim(TierNewcomer)), "approved-direction")
}

func TestNotesAreScrubbedBeforeAudit(t *testing.T) {
	p := newTestPolicy()
	r := claim(TierMaintainerSponsored, LabelNeedsTriage)
	r.Note = "token ghp_" + strings.Repeat("b", 36) + " leaked here"
	d := p.Authorize(r)
	mustAllow(t, d)
	if strings.Contains(d.Note, "ghp_bbbb") || strings.Contains(d.Entry.Note, "ghp_bbbb") {
		t.Fatalf("secret reached the note or audit: %q / %q", d.Note, d.Entry.Note)
	}
	if d.NoteRedactions != 1 || !strings.Contains(d.Note, "<redacted:github-token>") {
		t.Fatalf("redactions=%d note=%q", d.NoteRedactions, d.Note)
	}
}

func TestEveryDecisionIsQueryable(t *testing.T) {
	p := newTestPolicy()
	p.Authorize(claim(TierContributor))
	p.Authorize(claim(TierNewcomer))
	sub := Request{Agent: "other/agent", Repo: "hivecommons/hive", Issue: 9, Action: ActionSubmit, Tier: TierContributor, Now: t0.Add(time.Minute)}
	p.Authorize(sub)

	if got := p.Audit.Query(AuditQuery{Agent: "hanthor/muse"}); len(got) != 2 {
		t.Fatalf("agent query = %d entries, want 2", len(got))
	}
	if got := p.Audit.Query(AuditQuery{Repo: "hivecommons/hive", Action: ActionSubmit}); len(got) != 1 || got[0].Agent != "other/agent" || got[0].Issue != 9 {
		t.Fatalf("submit query = %+v", got)
	}
	if got := p.Audit.Query(AuditQuery{Issue: 42, Outcome: OutcomeDenied}); len(got) != 1 || got[0].Tier != TierNewcomer {
		t.Fatalf("denied query = %+v", got)
	}
	if d := p.Authorize(Request{Agent: "x/y", Action: ActionWhoami, Tier: TierNewcomer}); d.Entry.At.IsZero() {
		t.Fatal("zero Now must be replaced by the clock")
	}
}

func TestSetLabelsAllowListAndProtectedLabels(t *testing.T) {
	p := New(Caps{AllowedLabels: []string{"good first issue"}}, RateLimits{RequestsPerMinute: 1000, WritesPerMinute: 1000, AbuseDenials: 1000}, false)
	set := func(add, remove []string) Request {
		return Request{Agent: "hanthor/muse", Repo: "o/r", Issue: 7, Action: ActionSetLabels, Tier: TierMaintainerSponsored, Labels: add, RemoveLabels: remove, Now: t0}
	}
	mustAllow(t, p.Authorize(set([]string{"kind/bug", "Area/Dashboard", "good first issue"}, nil)))
	mustDeny(t, p.Authorize(set([]string{"kind/bug", "priority/p0"}, nil)), `"priority/p0" is not on the label allow-list`)
	mustDeny(t, p.Authorize(set([]string{"kind/"}, nil)), "not on the label allow-list")
	for _, l := range []string{"lgtm", "approved", "hold", LabelNeedsHuman, "stage/090-ready-for-human-merge", "do-not-merge/hold", "tide/merge-method-squash", "kind/security"} {
		mustDeny(t, p.Authorize(set([]string{l}, nil)), "cannot add it")
		mustDeny(t, p.Authorize(set(nil, []string{l})), "cannot remove it")
	}
	// Protected labels stay refused even when an operator lists them.
	wide := New(Caps{AllowedLabels: []string{"lgtm"}}, RateLimits{AbuseDenials: 1000}, false)
	mustDeny(t, wide.Authorize(set([]string{"lgtm"}, nil)), "cannot add it")
	// Removing a plain classification label is fine; removing a protected
	// one is refused on every tool, not only set_labels.
	mustAllow(t, p.Authorize(set(nil, []string{"kind/bug"})))
	sub := Request{Agent: "hanthor/muse", Repo: "o/r", Issue: 7, Action: ActionSubmit, Tier: TierContributor, RemoveLabels: []string{"needs-human"}, Now: t0}
	mustDeny(t, p.Authorize(sub), "cannot remove it")
}

func TestStoppedAgentMayStillReleaseAndReportBlocked(t *testing.T) {
	p := newTestPolicy()
	p.Kill.Stop("hanthor/muse", "", "incident", "andy", t0)
	for _, a := range []Action{ActionRelease, ActionReportBlocked} {
		r := Request{Agent: "hanthor/muse", Repo: "o/r", Issue: 1, Action: a, Tier: TierContributor, Note: "handing back", Now: t0}
		mustAllow(t, p.Authorize(r))
	}
	for _, a := range []Action{ActionHeartbeat, ActionSubmit, ActionFileIssue, ActionSetLabels} {
		r := Request{Agent: "hanthor/muse", Repo: "o/r", Issue: 1, Action: a, Tier: TierContributor, Now: t0}
		mustDeny(t, p.Authorize(r), "stopped by andy")
	}
}

func TestTierDerivedFromRecordOverridesAssertedTier(t *testing.T) {
	p := newTestPolicy()
	r := claim(TierMaintainerSponsored, LabelNeedsHuman)
	r.Record = &Record{} // brand-new agent: the asserted tier must not count
	d := p.Authorize(r)
	mustDeny(t, d, "need the maintainer-sponsored tier")
	if d.Entry.Tier != TierNewcomer {
		t.Fatalf("audit tier = %s, want the derived newcomer", d.Entry.Tier)
	}
	r.Record = &Record{Sponsored: true}
	mustAllow(t, p.Authorize(r))
	// Without a record the caller's tier stands.
	r.Record = nil
	mustAllow(t, p.Authorize(r))
}

func TestRecordTierChangeIsAudited(t *testing.T) {
	p := newTestPolicy()
	if _, ok := p.RecordTierChange("hanthor/muse", TierNewcomer, Record{}, t0); ok {
		t.Fatal("unchanged tier must not be recorded")
	}
	ch, ok := p.RecordTierChange("hanthor/muse", TierNewcomer, Record{MergedPRs: PromoteToContributorAt}, t0)
	if !ok || !ch.Promotion || ch.To != TierContributor {
		t.Fatalf("change = %+v ok=%v", ch, ok)
	}
	ch, ok = p.RecordTierChange("hanthor/muse", TierMaintainerSponsored, Record{Sponsored: true, Strikes: strikes(DemotionStrikes, t0)}, t0)
	if !ok || ch.Promotion {
		t.Fatalf("demotion = %+v ok=%v", ch, ok)
	}
	got := p.Audit.Query(AuditQuery{Agent: "hanthor/muse", Action: ActionTierChange})
	if len(got) != 2 || got[0].Tier != TierNewcomer || !strings.Contains(got[0].Reason, "demoted from maintainer-sponsored to newcomer") || !strings.Contains(got[1].Reason, "promoted from newcomer to contributor") {
		t.Fatalf("tier-change audit = %+v", got)
	}
}

func TestRevokedAgentIsRefusedEveryWriteButMayWindDown(t *testing.T) {
	p := newTestPolicy()
	for _, rec := range []*Record{nil, {Revoked: true, Sponsored: true, MergedPRs: 50}} {
		for _, a := range []Action{ActionClaim, ActionHeartbeat, ActionSubmit, ActionFileIssue, ActionSetLabels, ActionReportUsage} {
			r := Request{Agent: "hanthor/muse", Repo: "o/r", Issue: 1, Action: a, Tier: TierRevoked, Record: rec, IssueLabels: []string{LabelApprovedDirection}, Now: t0}
			d := p.Authorize(r)
			mustDeny(t, d, "revoked")
			if d.Entry.Tier != TierRevoked {
				t.Fatalf("audit tier = %s, want revoked", d.Entry.Tier)
			}
		}
		for _, a := range []Action{ActionRelease, ActionReportBlocked, ActionWhoami, ActionListTasks} {
			r := Request{Agent: "hanthor/muse", Repo: "o/r", Issue: 1, Action: a, Tier: TierRevoked, Record: rec, Now: t0}
			mustAllow(t, p.Authorize(r))
		}
	}
}

func TestRestoringARevokedAgentIsAudited(t *testing.T) {
	p := newTestPolicy()
	ch, ok := p.RecordTierChange("hanthor/muse", TierRevoked, Record{}, t0)
	if !ok || !ch.Promotion || ch.From != TierRevoked || ch.To != TierNewcomer {
		t.Fatalf("restore = %+v ok=%v", ch, ok)
	}
	ch, ok = p.RecordTierChange("hanthor/muse", TierContributor, Record{Revoked: true, MergedPRs: 10}, t0)
	if !ok || ch.Promotion || ch.To != TierRevoked {
		t.Fatalf("revocation = %+v ok=%v", ch, ok)
	}
}
