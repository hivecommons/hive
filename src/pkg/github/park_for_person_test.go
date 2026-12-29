package github

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
)

// gateClient is a client with the park gate in the given mode and its audit
// lines collected. It has no GitHub transport: the tests stay off the paths
// that write.
func gateClient(mode string) (*Client, *[]AuditRecord) {
	c := &Client{}
	var audit []AuditRecord
	c.SetOneRule(OneRuleHooks{
		Mode:     func() string { return mode },
		Settings: askpolicy.DefaultSettings,
		Audit:    func(rec AuditRecord) { audit = append(audit, rec) },
	})
	return c, &audit
}

var (
	lapsedClaim = ParkIntent{Producer: "test-claim", Facts: askpolicy.Facts{Kind: askpolicy.KindIssue, ClaimLapsed: true}}
	triage      = ParkIntent{Producer: "test-triage", Facts: askpolicy.Facts{Kind: askpolicy.KindIssue, TriagePending: true}}
	ownerStep   = ParkIntent{Producer: "test-owner", Facts: askpolicy.Facts{Kind: askpolicy.KindIssue, OwnerOnlyStep: "set the secret"}}
)

func TestParkForPersonAdmitsOnlyWhatTheRuleAsks(t *testing.T) {
	ctx := context.Background()

	c, audit := gateClient(config.OneRuleModeEnforce)
	if _, o, ok := c.ParkForPerson(ctx, "acme/repo", 1, lapsedClaim); ok || o.State != askpolicy.StateMoving {
		t.Fatalf("a lapsed claim was admitted: %+v", o)
	}
	if len(*audit) != 1 || (*audit)[0].Action != AuditParkRefused || !strings.Contains((*audit)[0].Detail, "test-claim") {
		t.Fatalf("audit = %+v", *audit)
	}
	// The same refusal again is not audited again.
	c.ParkForPerson(ctx, "acme/repo", 1, lapsedClaim)
	if len(*audit) != 1 {
		t.Fatalf("a repeated refusal was audited again: %+v", *audit)
	}
	granted, o, ok := c.ParkForPerson(ctx, "acme/repo", 2, triage)
	if !ok || !o.Asks() {
		t.Fatalf("triage was not admitted: %+v", o)
	}
	if g, has := askpolicy.GrantFrom(granted); !has || g.Ask == nil || g.Ask.Kind != askpolicy.AskIssueTriage {
		t.Fatalf("the admitted context carries no grant: %+v", g)
	}
	if _, o, ok := c.ParkForPerson(ctx, "acme/repo", 3, ownerStep); !ok || o.State != askpolicy.StateOwnerWait {
		t.Fatalf("a plain wait was not admitted: %+v", o)
	}

	report, reported := gateClient(config.OneRuleModeReport)
	if _, _, ok := report.ParkForPerson(ctx, "acme/repo", 1, lapsedClaim); !ok {
		t.Fatal("report mode refuses nothing")
	}
	if len(*reported) != 1 || (*reported)[0].Action != AuditParkWouldRefuse {
		t.Fatalf("report mode audit = %+v", *reported)
	}

	off, quiet := gateClient(config.OneRuleModeOff)
	if _, _, ok := off.ParkForPerson(ctx, "acme/repo", 1, lapsedClaim); !ok || len(*quiet) != 0 {
		t.Fatalf("with the rule off everything is admitted and nothing is audited: %+v", *quiet)
	}
	if (&Client{}).OneRuleMode() != config.OneRuleModeOff {
		t.Fatal("a client with no hooks does not consult the rule")
	}
	var none *Client
	none.SetOneRule(OneRuleHooks{})
	if none.OneRuleMode() != config.OneRuleModeOff || none.parkFirstSight("x", "r", 1, "p") {
		t.Fatal("a nil client is off")
	}
}

// hivecommons/hive#27696: an issue is not parked on the owner while the
// hive's own open pull request already closes it.
func TestParkForPersonLooksForTheHivesOwnOpenPR(t *testing.T) {
	const bot = "hive[bot]"
	spent := ParkIntent{Producer: "test-spent", Facts: askpolicy.Facts{Kind: askpolicy.KindIssue, WorkerFailed: true}, Tried: askpolicy.StepsSpent()}
	choice := ParkIntent{Producer: "test-choice", Facts: askpolicy.Facts{Kind: askpolicy.KindIssue, ChoiceOwed: true, Options: 2}}
	prAsk := ParkIntent{Producer: "test-pr", Facts: askpolicy.Facts{Kind: askpolicy.KindPR, SentinelFlag: true}}
	own := guardPR{Number: 7, Body: "Fixes #42", User: bot}
	for _, tc := range []struct {
		name       string
		mode       string
		intent     ParkIntent
		pr         guardPR
		failList   bool
		wantParked bool
		wantAudit  string
	}{
		{name: "steps spent", mode: config.OneRuleModeEnforce, intent: spent, pr: own, wantAudit: AuditParkRefused},
		{name: "choice", mode: config.OneRuleModeEnforce, intent: choice, pr: own, wantAudit: AuditParkRefused},
		{name: "own draft", mode: config.OneRuleModeEnforce, intent: choice, pr: guardPR{Number: 7, Body: "Fixes #42", User: bot, Draft: true}, wantAudit: AuditParkRefused},
		{name: "report mode", mode: config.OneRuleModeReport, intent: choice, pr: own, wantParked: true, wantAudit: AuditParkWouldRefuse},
		{name: "rule off", mode: config.OneRuleModeOff, intent: choice, pr: own, wantParked: true},
		{name: "triage", mode: config.OneRuleModeEnforce, intent: triage, pr: own, wantParked: true},
		{name: "owner-only step", mode: config.OneRuleModeEnforce, intent: ownerStep, pr: own, wantParked: true},
		{name: "a pull request's own ask", mode: config.OneRuleModeEnforce, intent: prAsk, pr: own, wantParked: true},
		{name: "a person's pull request", mode: config.OneRuleModeEnforce, intent: choice, pr: guardPR{Number: 7, Body: "Fixes #42", User: "human"}, wantParked: true},
		{name: "partial pull request", mode: config.OneRuleModeEnforce, intent: choice, pr: guardPR{Number: 7, Body: "Refs #42 (partial)", User: bot}, wantParked: true},
		{name: "held pull request", mode: config.OneRuleModeEnforce, intent: choice, pr: guardPR{Number: 7, Body: "Fixes #42", User: bot, Labels: []string{"hold"}}, wantParked: true},
		{name: "unreadable listing", mode: config.OneRuleModeEnforce, intent: choice, pr: own, failList: true, wantParked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &guardServer{open: []guardPR{tc.pr}}
			if tc.failList {
				g.failPath, g.failStatus = "/pulls", http.StatusForbidden
			}
			c := NewClientForTest(g.start(t).URL, "o", []string{"r"}, prTestLogger())
			c.SetAppBotLogin(bot)
			var audit []AuditRecord
			c.SetOneRule(OneRuleHooks{
				Mode:  func() string { return tc.mode },
				Audit: func(rec AuditRecord) { audit = append(audit, rec) },
			})
			_, outcome, parked := c.ParkForPerson(context.Background(), "o/r", 42, tc.intent)
			if parked != tc.wantParked {
				t.Fatalf("parked = %v, want %v: %+v", parked, tc.wantParked, outcome)
			}
			if tc.wantAudit == "" {
				if len(audit) != 0 {
					t.Fatalf("audit = %+v, want none", audit)
				}
				return
			}
			if len(audit) != 1 || audit[0].Action != tc.wantAudit || !strings.Contains(audit[0].Detail, "#7") {
				t.Fatalf("audit = %+v, want one %s naming #7", audit, tc.wantAudit)
			}
		})
	}
}

// An agent's decision request on such an issue is pointed at the pull request;
// a risk only a person may take still parks.
func TestAgentDecisionRequestGoesToTheHivesOwnOpenPR(t *testing.T) {
	const question = "Question: which default should the timer use?\n\n1. ten seconds\n2. one minute\n\nRecommendation: 1."
	setup := func(c *Client) {
		c.SetAgentIssueDecisionPolicy("resolve")
		c.SetAppBotLogin("hive[bot]")
		c.SetOneRule(OneRuleHooks{Mode: func() string { return config.OneRuleModeEnforce }})
		c.openPRLinks().repos[c.canonicalRepo("o/r")] = &openPRLinkIndex{fetchedAt: time.Now(), prs: []*gh.PullRequest{{
			Number: gh.Ptr(7), Body: gh.Ptr("Fixes #42"), User: &gh.User{Login: gh.Ptr("hive[bot]")},
		}}}
	}
	request := func(number int, body string) IssueRequest {
		return IssueRequest{Kind: "comment", Repo: "o/r", Number: number, Agent: "scanner", NeedsDecision: true, Body: body}
	}

	writes, bodies, resp := runNeedsDecisionCommentCapture(t, nil, request(42, question), false, setup)
	if strings.Join(writes, ",") != "comment" || !resp.OK {
		t.Fatalf("writes = %v ok = %v, want the comment and no park", writes, resp.OK)
	}
	if !strings.Contains(bodies[0], "Continue on #7") || strings.Contains(bodies[0], "Decision taken by hive") || strings.Contains(bodies[0], unparkOwnerStepMarker) {
		t.Fatalf("comment = %q, want it to point at #7 and claim no decision", bodies[0])
	}

	parked := "label:" + NeedsDecisionStageLabel + ",comment"
	for name, req := range map[string]IssueRequest{
		"risk question": request(42, "Risk: security posture\n"+question),
		"other issue":   request(43, question),
	} {
		if writes, _, _ := runNeedsDecisionCommentCapture(t, nil, req, false, setup); strings.Join(writes, ",") != parked {
			t.Fatalf("%s: writes = %v, want %s", name, writes, parked)
		}
	}
}

func TestAddLabelsDropsAParkLabelWithoutAGrant(t *testing.T) {
	ctx := context.Background()
	labels := []string{"kind/bug", issueNeedsHumanLabel, NeedsDecisionStageLabel}

	c, audit := gateClient(config.OneRuleModeEnforce)
	kept := c.admitParkLabels(ctx, "acme/repo", 1, labels)
	if strings.Join(kept, ",") != "kind/bug,"+NeedsDecisionStageLabel {
		t.Fatalf("kept = %v, want the park label dropped and the stage label left to its one writer", kept)
	}
	if len(*audit) != 1 || (*audit)[0].Action != AuditParkLabelDropped {
		t.Fatalf("audit = %+v", *audit)
	}
	if got := c.admitParkLabels(ctx, "acme/repo", 1, []string{"kind/bug", issueBlockedLabel}); len(got) != 2 {
		t.Fatalf("labels that park nobody on a person pass: %v", got)
	}
	// A person's own request, a migration, and a write the gate admitted pass.
	for _, granted := range []context.Context{PersonParkContext(ctx), MigrationParkContext(ctx)} {
		if got := c.admitParkLabels(granted, "acme/repo", 1, labels); len(got) != len(labels) {
			t.Fatalf("a granted write lost labels: %v", got)
		}
	}
	// A producer that states its facts through the context is asked.
	if got := c.admitParkLabels(WithParkIntent(ctx, lapsedClaim), "acme/repo", 5, labels); len(got) != 2 {
		t.Fatalf("a declared intent the rule refuses keeps only the other labels: %v", got)
	}
	if got := c.admitParkLabels(WithParkIntent(ctx, triage), "acme/repo", 6, labels); len(got) != len(labels) {
		t.Fatalf("a declared intent the rule admits keeps every label: %v", got)
	}

	report, reported := gateClient(config.OneRuleModeReport)
	if got := report.admitParkLabels(ctx, "acme/repo", 1, labels); len(got) != len(labels) || len(*reported) != 1 {
		t.Fatalf("report mode drops nothing and audits once: %v %+v", got, *reported)
	}
	off, _ := gateClient(config.OneRuleModeOff)
	if got := off.admitParkLabels(ctx, "acme/repo", 1, labels); len(got) != len(labels) {
		t.Fatalf("with the rule off nothing is dropped: %v", got)
	}
	var none *Client
	if got := none.admitParkLabels(ctx, "acme/repo", 1, labels); len(got) != len(labels) {
		t.Fatal("a nil client drops nothing")
	}
}

func TestAnAgentsBareQuestionIsNotParked(t *testing.T) {
	bare := "Decision needed: a maintainer must decide how to proceed."
	proposal := "Decision needed.\n\nOption A: keep the flag.\nOption B: remove it.\n\nRecommendation: option A."
	c, _ := gateClient(config.OneRuleModeEnforce)
	if d := c.oneRuleDecisionDowngrade("", bare); !d.Active || d.Note != oneRuleBareQuestionNote {
		t.Fatalf("a bare question was parked: %+v", d)
	}
	if d := c.oneRuleDecisionDowngrade("", proposal); d.Active {
		t.Fatalf("a proposal with options and a recommendation was not parked: %+v", d)
	}
	off, _ := gateClient(config.OneRuleModeOff)
	if d := off.oneRuleDecisionDowngrade("", bare); d.Active {
		t.Fatal("with the rule off nothing is downgraded")
	}
	if f := decisionRequestFacts("", proposal); f.Options < 2 || !f.Recommendation || !f.ChoiceOwed {
		t.Fatalf("facts of a proposal = %+v", f)
	}
	numbered := "Pick one of these options:\n\n1. keep it\n2. drop it\n"
	if f := decisionRequestFacts("", numbered); f.Options != 2 || f.Recommendation {
		t.Fatalf("facts of a numbered list = %+v", f)
	}
}

func TestUpgradeSweepFactsAndGuards(t *testing.T) {
	c, _ := gateClient(config.OneRuleModeEnforce)
	c.SetSentinelAlertLabel("sentinel-alert")
	for _, label := range []string{askpolicy.LabelStuck, "hive/supersession-pending", "Sentinel-Alert"} {
		if !sweepLabelGuardsMerge(c, HiveHoldMigrationItem{Labels: []string{"kind/bug", label}}) {
			t.Errorf("%q must keep the hive's label in place", label)
		}
	}
	if sweepLabelGuardsMerge(c, HiveHoldMigrationItem{Labels: []string{"kind/bug"}}) {
		t.Fatal("an ordinary item is not guarded")
	}
	settings := askpolicy.DefaultSettings()
	// A pull request's facts are not in a listing: the sweep leaves it alone,
	// before it reads anything about it.
	if entry := c.sweepOneRuleItem(context.Background(), settings, HiveHoldMigrationItem{Repo: "acme/repo", Number: 9, Type: "pr"}, false, &OneRuleSweepReport{}); entry.Verdict != OneRuleSweepKeptPR {
		t.Fatalf("a pull request: %+v, want it left to the lanes", entry)
	}
	if !personSteered("thanks\n  /hive decision keep it as it is\n") || personSteered("see the /hive commands in the docs") {
		t.Fatal("personSteered reads a command at the start of a line only")
	}
	choice := sweepOneRuleFacts(HiveHoldMigrationItem{Type: "issue", Body: "Option A: one.\nOption B: two.\nRecommendation: A."})
	if o := settings.Resolve(choice, nil); !o.Asks() || o.Ask.Kind != askpolicy.AskIssueChoice {
		t.Fatalf("an issue that proposes options stays an ask: %+v", o)
	}
	bare := sweepOneRuleFacts(HiveHoldMigrationItem{Type: "issue", Body: "Somebody should look at this."})
	if o := settings.Resolve(bare, nil); o.Asks() {
		t.Fatalf("an issue that proposes nothing is released: %+v", o)
	}
}
