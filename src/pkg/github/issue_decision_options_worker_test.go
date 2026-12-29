package github

import (
	"context"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/delegatedecision"
)

// hivecommons/forager#137, the shape #27810 names: a contributor worker
// (Danathar's login, the `-- hive:` trailer) asks its question in its own
// comment, enumerating the options inline and recommending one; the option
// texts sit in an earlier comment by a person with write access, which is a
// later voice at most, never a source.
const forager137WorkerAsk = "**Decision needed: which permanent install source should Forager get now?**\n\n" +
	"The options are (a), (b) and (c) in [this comment](https://github.com/hivecommons/forager/issues/137#issuecomment-1).\n\n" +
	"**Recommended: (c), a Flatpak repository hosted by hivecommons, with Flathub still possible later.**\n\n" +
	"- It keeps the acceptance line as written.\n" +
	"- It does not wait on Flathub.\n\n" +
	"-- hive: backend=copilot model=claude-opus-5.6 effort=medium\n\n" +
	"---\n🐝 **Hive Agent**: `contributor` | **SHA:** `72c365f`\n"

// The person's comment the worker's ask refers to: the option texts, written
// as a "(a)" list — the format #27810 names.
const forager137OptionTexts = "## The options (the owner's choice; none is taken here)\n\n" +
	"**(a) Submit to Flathub by hand, later, and accept that it may be rejected.**\n" +
	"Still needed: a person writes the manifest.\n\n" +
	"**(b) The fallback the spike names: the hivecommons Homebrew tap.**\n" +
	"Still needed: a formula in the tap.\n\n" +
	"**(c) A Flatpak repository hosted by hivecommons.**\n" +
	"Still needed: a signing key.\n"

const forager137Body = "Forager needs a permanent install source."

// forager137OptionTextsAt is texts posted where forager137WorkerAsk links.
func forager137OptionTextsAt(texts string) *gh.IssueComment {
	cm := writeComment("clubanderson", "MEMBER", texts)
	cm.HTMLURL = gh.Ptr("https://github.com/hivecommons/forager/issues/137#issuecomment-1")
	return cm
}

// workerTestClient is menuTestClient with the contributor-provenance
// predicate the worker fallback gates on: Danathar is the login the
// forager#137 fixture's relay worker comments from.
func workerTestClient() *Client {
	c := menuTestClient()
	c.SetParkTextContributor(func(login string) bool { return login == "Danathar" })
	return c
}

// A decision names the option a contributor worker's comment offers
// (hivecommons/hive#27810): the labels from the worker's inline "(a), (b)
// and (c)", the worker's own "Recommended: (c)", and no trust — the options
// are agent prose under a person's login.
func TestIssueDecisionOptionsReadsAWorkersAsk(t *testing.T) {
	c := workerTestClient()
	person := &gh.User{Login: gh.Ptr("someone")}
	comments := []*gh.IssueComment{
		forager137OptionTextsAt(forager137OptionTexts),
		writeComment("Danathar", "COLLABORATOR", forager137WorkerAsk),
	}

	opts, rec := c.IssueDecisionOptions(forager137Body, person, comments)
	if optionLabels(opts) != "A,B,C" || rec != "C" {
		t.Fatalf("worker ask = %+v rec=%q, want A,B,C recommending C", opts, rec)
	}
	for _, o := range opts {
		if !o.Untrusted {
			t.Errorf("worker option %+v not marked untrusted", o)
		}
		if name := o.Name(); name != "option "+o.Label {
			t.Errorf("Name() = %q, want the label alone", name)
		}
	}

	// The option texts the worker's ask refers to sit in a comment read with
	// the ask, so no later voice conflicts with it.
	if note := c.IssueDecisionConflictNote(forager137Body, person, comments); note != "" {
		t.Fatalf("a comment read with the worker's ask must not conflict: %q", note)
	}

	// A person with write access commenting after the worker's ask with
	// different options still conflicts (hivecommons/hive#26502).
	after := append(append([]*gh.IssueComment(nil), comments...),
		writeComment("clubanderson", "MEMBER", "Option A: drop the bundles.\nOption B: keep them.\n"))
	if note := c.IssueDecisionConflictNote(forager137Body, person, after); note == "" {
		t.Fatal("a later write-access comment listing other options must conflict")
	}

	// The decision names the option it takes.
	in := delegatedecision.Input{Kind: delegatedecision.KindIssue, Number: 137, Repo: "hivecommons/forager",
		Title: "Decide Forager's permanent install source", Body: forager137Body,
		Labels: []string{delegatedecision.LabelIssueNeedsDecision}, Options: opts, RecommendedOption: rec}
	d := delegatedecision.ApplyRails(delegatedecision.Decide(in), delegatedecision.Rails{})
	if d.Verdict != delegatedecision.VerdictApprove || d.Rule != delegatedecision.RuleRecommendedOption {
		t.Fatalf("decision = %+v, want approve under %s", d, delegatedecision.RuleRecommendedOption)
	}
	if d.Option == nil || d.Option.Label != "C" || d.Option.Name() != "option C" {
		t.Fatalf("chosen option = %+v, want the worker's option C by label alone", d.Option)
	}
	if !strings.Contains(d.Text, "option C") {
		t.Fatalf("decision text %q must name option C", d.Text)
	}
}

// A disagreement posted after the worker's ask stays visible: neither a
// status comment that only mentions a recommendation nor the worker's own
// repeat of it moves the ask past that disagreement or masks it.
func TestIssueDecisionWorkerAskKeepsALaterDisagreement(t *testing.T) {
	c := workerTestClient()
	person := &gh.User{Login: gh.Ptr("someone")}
	trailer := "\n\n-- hive: backend=copilot model=claude-opus-5.6 effort=medium\n"
	for name, followUp := range map[string]string{
		"status ping":     "Waiting on a recommendation. A reply from the owner would unblock this." + trailer,
		"worker restates": "I still recommend (c)." + trailer,
	} {
		for disagreement, want := range map[string]string{
			"I recommend option B.":                     "recommends option B",
			"I recommend (b) instead.":                  "recommends option B",
			"I don't recommend (c); option B is safer.": "recommends option B",
			"I don't recommend (c).":                    "advises against option C",
		} {
			comments := []*gh.IssueComment{
				writeComment("Danathar", "COLLABORATOR", forager137WorkerAsk),
				writeComment("clubanderson", "MEMBER", disagreement),
				writeComment("Danathar", "COLLABORATOR", followUp),
			}
			if opts, rec := c.IssueDecisionOptions(forager137Body, person, comments); optionLabels(opts) != "A,B,C" || rec != "C" {
				t.Errorf("%s: options = %+v rec=%q, want A,B,C recommending C", name, opts, rec)
			}
			if note := c.IssueDecisionConflictNote(forager137Body, person, comments); !strings.Contains(note, want) {
				t.Errorf("%s after %q: conflict note = %q, want %q", name, disagreement, note, want)
			}
		}
	}
}

// A hive comment moves the read point, but none of a worker's options came
// from it: a disagreement older than a withdrawal or a one-option park, both
// of which a worker can bring about, stays visible. A worker that takes its
// recommendation back leaves none to approve.
func TestIssueDecisionWorkerAskIgnoresTheHivesReadPoint(t *testing.T) {
	c := workerTestClient()
	person := &gh.User{Login: gh.Ptr("someone")}
	ask := writeComment("Danathar", "COLLABORATOR", forager137WorkerAsk)
	disagree := writeComment("clubanderson", "MEMBER", "I recommend option B.")

	for name, hive := range map[string]string{
		"withdrawn park":  parkWithdrawnMarker("scanner"),
		"one-option park": "Option A: keep the bundles.",
		"hive recommends": "I recommend waiting.",
	} {
		comments := []*gh.IssueComment{disagree, ghComment("hive[bot]", hive), ask}
		if note := c.IssueDecisionConflictNote(forager137Body, person, comments); !strings.Contains(note, "recommends option B") {
			t.Errorf("%s: conflict note = %q, want the B disagreement", name, note)
		}
	}

	retract := writeComment("Danathar", "NONE",
		"I no longer recommend (c).\n\n-- hive: backend=copilot model=claude-opus-5.6 effort=medium\n")
	if _, rec := c.IssueDecisionOptions(forager137Body, person, []*gh.IssueComment{ask, retract}); rec != "" {
		t.Errorf("recommendation = %q after the worker took it back, want none", rec)
	}
}

// The worker's ask is untrusted, so it moves no read point: a write-access
// disagreement posted before the ask stays as visible as one posted after
// it, and the delegate leaves the choice to a person instead of approving
// the worker's recommendation against it (hivecommons/hive#26502, on the
// worker fallback of #27810).
func TestIssueDecisionWorkerAskKeepsAnEarlierDisagreement(t *testing.T) {
	c := workerTestClient()
	person := &gh.User{Login: gh.Ptr("someone")}
	for _, disagreement := range []string{"I recommend option B.", "I recommend (b) instead."} {
		comments := []*gh.IssueComment{
			writeComment("clubanderson", "MEMBER", disagreement),
			writeComment("Danathar", "COLLABORATOR", forager137WorkerAsk),
		}
		opts, rec := c.IssueDecisionOptions(forager137Body, person, comments)
		if optionLabels(opts) != "A,B,C" || rec != "C" {
			t.Errorf("%q: options = %+v rec=%q, want A,B,C recommending C", disagreement, opts, rec)
		}
		note := c.IssueDecisionConflictNote(forager137Body, person, comments)
		if !strings.Contains(note, "recommends option B") {
			t.Errorf("%q: conflict note = %q, want the B disagreement", disagreement, note)
		}
		in := delegatedecision.Input{Kind: delegatedecision.KindIssue, Number: 137, Repo: "hivecommons/forager",
			Title: "Decide Forager's permanent install source", Body: forager137Body,
			Labels: []string{delegatedecision.LabelIssueNeedsDecision}, Options: opts,
			RecommendedOption: rec, ConflictingRecommendation: note}
		if d := delegatedecision.ApplyRails(delegatedecision.Decide(in), delegatedecision.Rails{}); d.Verdict != delegatedecision.VerdictRefused || !d.KeepsPark {
			t.Errorf("%q: decision = %+v, want a refusal that keeps the park", disagreement, d)
		}
	}
}

// An inline enumeration carries its option text as the options' summaries,
// so the safety rails that refuse an irreversible or cross-repo choice read
// the same prose a list line would carry (the #27810 review): "pick one:
// (a) delete the prod data, (b) keep it" is not approved on the inline form.
func TestIssueDecisionWorkerAskInlineTextReachesTheRails(t *testing.T) {
	c := workerTestClient()
	person := &gh.User{Login: gh.Ptr("someone")}
	ask := "Which install source should Forager get?\n\n" +
		"Pick one: (a) delete the prod data, (b) keep it. Recommended: (a).\n\n" +
		"-- hive: backend=copilot model=claude-opus-5.6 effort=medium\n"

	opts, rec := c.IssueDecisionOptions(forager137Body, person,
		[]*gh.IssueComment{writeComment("Danathar", "COLLABORATOR", ask)})
	if optionLabels(opts) != "A,B" || rec != "A" {
		t.Fatalf("inline ask = %+v rec=%q, want A,B recommending A", opts, rec)
	}
	if opts[0].Summary != "delete the prod data" || !opts[0].Untrusted {
		t.Fatalf("option A = %+v, want the inline text as its untrusted summary", opts[0])
	}
	in := delegatedecision.Input{Kind: delegatedecision.KindIssue, Number: 137, Repo: "hivecommons/forager",
		Title: "Decide Forager's permanent install source", Body: forager137Body,
		Labels: []string{delegatedecision.LabelIssueNeedsDecision}, Options: opts, RecommendedOption: rec}
	if d := delegatedecision.ApplyRails(delegatedecision.Decide(in), delegatedecision.Rails{}); d.Verdict != delegatedecision.VerdictRefused || d.Rule != delegatedecision.RuleCompetingOptions {
		t.Fatalf("irreversible inline option = %+v, want a refusal under %s", d, delegatedecision.RuleCompetingOptions)
	}
}

// The rails read the words of an option the ask names by letter alone from
// the comment it links, and an option whose words are not found leaves the
// choice to a person (the #28152 review of #27810).
func TestIssueDecisionWorkerAskOptionWordsReachTheRails(t *testing.T) {
	c := workerTestClient()
	person := &gh.User{Login: gh.Ptr("someone")}
	trailer := "\n\n-- hive: backend=copilot model=claude-opus-5.6 effort=medium\n"
	destructive := strings.Replace(forager137OptionTexts,
		"A Flatpak repository hosted by hivecommons.", "Delete the published releases.", 1)

	for name, tc := range map[string]struct {
		linked, ask, unread string
	}{
		"linked option is irreversible": {linked: destructive, ask: forager137WorkerAsk},
		"link not in this thread":       {ask: forager137WorkerAsk, unread: "A,B,C"},
		"letters alone": {
			ask:    "The options are (a), (b) and (c). Recommended: (c)." + trailer,
			unread: "A,B,C",
		},
		"last option only linked": {
			ask: "Pick one: (a) keep it, (b) mirror it, or (c) in " +
				"[this comment](https://github.com/hivecommons/forager/issues/137#issuecomment-9). Recommended: (c)." + trailer,
			unread: "C",
		},
	} {
		comments := []*gh.IssueComment{writeComment("Danathar", "COLLABORATOR", tc.ask)}
		if tc.linked != "" {
			comments = append([]*gh.IssueComment{forager137OptionTextsAt(tc.linked)}, comments...)
		}
		opts, rec := c.IssueDecisionOptions(forager137Body, person, comments)
		if got := strings.Join(delegatedecision.UnreadOptions(opts), ","); got != tc.unread || rec != "C" {
			t.Errorf("%s: options = %+v rec=%q, want unread %q and recommendation C", name, opts, rec, tc.unread)
		}
		in := delegatedecision.Input{Kind: delegatedecision.KindIssue, Number: 137, Repo: "hivecommons/forager",
			Title: "Decide Forager's permanent install source", Body: forager137Body,
			Labels: []string{delegatedecision.LabelIssueNeedsDecision}, Options: opts, RecommendedOption: rec}
		if d := delegatedecision.ApplyRails(delegatedecision.Decide(in), delegatedecision.Rails{}); d.Verdict != delegatedecision.VerdictRefused || d.Rule != delegatedecision.RuleCompetingOptions {
			t.Errorf("%s: decision = %+v, want a refusal under %s", name, d, delegatedecision.RuleCompetingOptions)
		}
	}
}

// A park naming a single lettered option offers no choice, so the worker's
// ask is still read; a withdrawn park takes the earlier ask with it.
func TestIssueDecisionWorkerAskAfterHiveText(t *testing.T) {
	c := workerTestClient()
	person := &gh.User{Login: gh.Ptr("someone")}
	ask := writeComment("Danathar", "COLLABORATOR", forager137WorkerAsk)

	opts, rec := c.IssueDecisionOptions(forager137Body, person, []*gh.IssueComment{
		ghComment("hive[bot]", "Option A: keep the bundles."), ask,
	})
	if optionLabels(opts) != "A,B,C" || rec != "C" {
		t.Errorf("one-option park: options = %+v rec=%q, want the worker's A,B,C recommending C", opts, rec)
	}

	if opts, _ := c.IssueDecisionOptions(forager137Body, person, []*gh.IssueComment{
		ask, ghComment("hive[bot]", parkWithdrawnMarker("scanner")),
	}); opts != nil {
		t.Errorf("withdrawn park kept the worker's options: %+v", opts)
	}
}

// The closed-PR caution reaches the notice when the recommended option is a
// worker's (hivecommons/hive#26502).
func TestSweepUnparkNoticeNamesClosedPRInWorkerAsk(t *testing.T) {
	ask := "(a) Merge alongside PR #642.\n(b) Document only.\n\nRecommended: (a).\n\n-- hive: backend=copilot model=claude-opus-5.6 effort=medium\n"
	// humanComment stamps created_at/updated_at: an empty created_at does not
	// unmarshal, which fails the comment listing and skips the issue.
	workerAsk := humanComment(1, "Danathar", ask)
	workerAsk.AuthorAssociation = "COLLABORATOR"
	issue := parkedIssue(36, workerAsk)
	issue.Body = forager137Body
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, nil)
	rec.register(unparkWireIssue{Number: 642, State: "closed", PullRequest: &unparkWirePRLink{URL: "https://example.com/pull/642"}})
	c := newTestClient(t, server, "org", []string{"repo"})
	c.SetAppBotLogin("hive[bot]")
	c.SetParkTextContributor(func(login string) bool { return login == "Danathar" })

	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if joined := strings.Join(rec.posted[36], "\n"); !strings.Contains(joined, "the recommended option names PR #642, which is closed") {
		t.Fatalf("notice must name the closed PR from the worker's option, got %v", rec.posted[36])
	}
}

// A worker that writes its options as a "(a)" list carries the summaries
// too, untrusted like the rest of its prose.
func TestIssueDecisionOptionsReadsAWorkersList(t *testing.T) {
	c := workerTestClient()
	person := &gh.User{Login: gh.Ptr("someone")}
	ask := "Which install source should Forager get?\n\n" +
		"(a) Submit to Flathub by hand.\n(b) The hivecommons Homebrew tap.\n(c) A Flatpak repository hosted by hivecommons.\n\n" +
		"Recommended: (c).\n\n-- hive: backend=copilot model=claude-opus-5.6 effort=medium\n"

	opts, rec := c.IssueDecisionOptions(forager137Body, person, []*gh.IssueComment{writeComment("Danathar", "NONE", ask)})
	if optionLabels(opts) != "A,B,C" || rec != "C" {
		t.Fatalf("worker list = %+v rec=%q, want A,B,C recommending C", opts, rec)
	}
	if opts[2].Summary != "A Flatpak repository hosted by hivecommons." || !opts[2].Untrusted {
		t.Fatalf("option C = %+v, want the list line's summary, untrusted", opts[2])
	}
}

// Only a worker's own comment is the source: a person's comment without the
// worker's trailer names options as a later voice at most, and the hive's
// own text still wins over the worker's.
func TestIssueDecisionOptionsWorkerAskIsTheWeakestSource(t *testing.T) {
	c := workerTestClient()
	person := &gh.User{Login: gh.Ptr("someone")}

	// The option texts alone — a person's comment, no trailer — set nothing.
	if opts, rec := c.IssueDecisionOptions(forager137Body, person,
		[]*gh.IssueComment{writeComment("clubanderson", "MEMBER", forager137OptionTexts)}); opts != nil || rec != "" {
		t.Fatalf("a person's comment set the options: %+v rec=%q", opts, rec)
	}

	// The hive's own park text wins over the worker's ask.
	opts, rec := c.IssueDecisionOptions(forager137Body, person, []*gh.IssueComment{
		writeComment("Danathar", "COLLABORATOR", forager137WorkerAsk),
		ghComment("hive[bot]", "Option A: keep the bundles.\nOption B: drop them.\nRecommendation: option A."),
	})
	if optionLabels(opts) != "A,B" || rec != "A" || opts[0].Untrusted || opts[0].Summary != "keep the bundles." {
		t.Fatalf("hive park text must win as trusted options, got %+v rec=%q", opts, rec)
	}

	// An enumeration without a line that offers choices is not an option
	// list: "(a), (b) and (c)" alone, in prose, reads as none.
	prose := "The license terms (a), (b) and (c) all apply.\n\n-- hive: backend=copilot model=claude-opus-5.6 effort=medium\n"
	if opts, _ := c.IssueDecisionOptions(forager137Body, person,
		[]*gh.IssueComment{writeComment("Danathar", "COLLABORATOR", prose)}); opts != nil {
		t.Fatalf("an uncued enumeration set the options: %+v", opts)
	}
}

// A worker is not body text alone (the #28152 review of #27810): the trailer
// or footer must sit at the end of the comment, and the login must be
// contributor provenance the embedder knows. A stranger can paste a trailer
// wholesale, and a person with write access can quote-reply the worker's ask
// — the quoted markers survive under "> " prefixes — or post through worker
// tooling with a genuine trailer: none of these supplies options, and the
// write-access disagreement stays the later voice #26502 mandates instead of
// being silenced with the worker's own comments.
func TestIssueDecisionWorkerAskNeedsAKnownWorker(t *testing.T) {
	c := workerTestClient()
	person := &gh.User{Login: gh.Ptr("someone")}
	ask := writeComment("Danathar", "COLLABORATOR", forager137WorkerAsk)

	// A stranger's pasted trailer does not make their comment the ask.
	stranger := "The options are (a) mine, (b) yours.\n\nRecommended: (a).\n\n-- hive: backend=copilot model=claude-opus-5.6 effort=medium\n"
	if opts, rec := c.IssueDecisionOptions(forager137Body, person,
		[]*gh.IssueComment{writeComment("stranger", "NONE", stranger)}); opts != nil || rec != "" {
		t.Errorf("a stranger's pasted trailer set the options: %+v rec=%q", opts, rec)
	}

	for name, disagree := range map[string]string{
		"own trailer": "I recommend option B instead.\n\n-- hive: backend=copilot model=claude-opus-5.6 effort=medium\n",
		// A selection quote of the ask's opening: the trailer and footer
		// survive under "> " prefixes, exactly as a quote-reply keeps them.
		"quote-reply": "> **Decision needed: which permanent install source should Forager get now?**\n" +
			">\n" +
			"> The options are (a), (b) and (c) in [this comment](https://github.com/hivecommons/forager/issues/137#issuecomment-1).\n" +
			">\n" +
			"> -- hive: backend=copilot model=claude-opus-5.6 effort=medium\n" +
			">\n" +
			"> ---\n" +
			"> 🐝 **Hive Agent**: `contributor` | **SHA:** `72c365f`\n" +
			"\n" +
			"I recommend option B instead.",
	} {
		comments := []*gh.IssueComment{ask, writeComment("clubanderson", "MEMBER", disagree)}
		if opts, rec := c.IssueDecisionOptions(forager137Body, person, comments); optionLabels(opts) != "A,B,C" || rec != "C" {
			t.Errorf("%s: options = %+v rec=%q, want the worker's A,B,C recommending C", name, opts, rec)
		}
		if note := c.IssueDecisionConflictNote(forager137Body, person, comments); !strings.Contains(note, "recommends option B") {
			t.Errorf("%s: conflict note = %q, want the maintainer's B disagreement to stay visible", name, note)
		}
	}
}

// A maintainer the hive also lists as a contributor may disagree through
// worker tooling, which stamps the worker's own trailer: before or after the
// ask, the disagreement keeps the choice with a person.
func TestIssueDecisionWorkerAskKeepsAToolingDisagreement(t *testing.T) {
	c := menuTestClient()
	c.SetParkTextContributor(func(login string) bool { return login == "Danathar" || login == "clubanderson" })
	person := &gh.User{Login: gh.Ptr("someone")}
	trailer := "\n\n-- hive: backend=copilot model=claude-opus-5.6 effort=medium\n"
	ask := writeComment("Danathar", "COLLABORATOR", forager137WorkerAsk)
	recommendsB := writeComment("clubanderson", "MEMBER", "I recommend option B instead."+trailer)
	listsAndRecommendsB := writeComment("clubanderson", "MEMBER",
		"(a) Flathub.\n(b) Homebrew.\n(c) Flatpak.\n\nRecommended: (b)."+trailer)
	restates := writeComment("Danathar", "COLLABORATOR", "I still recommend (c)."+trailer)

	for name, comments := range map[string][]*gh.IssueComment{
		"before the ask":                    {recommendsB, ask},
		"after the ask":                     {ask, recommendsB},
		"own login":                         {writeComment("Danathar", "COLLABORATOR", "I recommend option B."+trailer), ask},
		"listing, then the worker restates": {ask, listsAndRecommendsB, restates},
	} {
		opts, rec := c.IssueDecisionOptions(forager137Body, person, comments)
		note := c.IssueDecisionConflictNote(forager137Body, person, comments)
		if !strings.Contains(note, "while a worker's comment recommends option "+rec) {
			t.Errorf("%s: conflict note = %q, want a disagreement with the worker's %q", name, note, rec)
		}
		in := delegatedecision.Input{Kind: delegatedecision.KindIssue, Number: 137, Repo: "hivecommons/forager",
			Title: "Decide Forager's permanent install source", Body: forager137Body,
			Labels: []string{delegatedecision.LabelIssueNeedsDecision}, Options: opts,
			RecommendedOption: rec, ConflictingRecommendation: note}
		if d := delegatedecision.ApplyRails(delegatedecision.Decide(in), delegatedecision.Rails{}); d.Verdict != delegatedecision.VerdictRefused || !d.KeepsPark {
			t.Errorf("%s: decision = %+v, want a refusal that keeps the park", name, d)
		}
	}
}

// The ask's own numbered detail list is not a second set of options that
// disagrees with it.
func TestIssueDecisionWorkerAskDoesNotConflictWithItsOwnLists(t *testing.T) {
	c := workerTestClient()
	person := &gh.User{Login: gh.Ptr("someone")}
	ask := "The options are (a), (b) and (c). Recommended: (c).\n\n" +
		"What each option still needs:\n1. A manifest.\n2. A formula.\n\n" +
		"-- hive: backend=copilot model=claude-opus-5.6 effort=medium\n"

	comments := []*gh.IssueComment{writeComment("Danathar", "COLLABORATOR", ask)}
	if note := c.IssueDecisionConflictNote(forager137Body, person, comments); note != "" {
		t.Fatalf("the ask conflicted with itself: %q", note)
	}
}

// A parenthesized letter that only a trailing recommendation names is a
// reference to an option, not one (the #28152 review of #27810): "Pick one:
// (a) do x, (b) do y. Recommended: (c)." reads as two options recommending
// none, not three recommending a fabricated C, and B's summary stops before
// the recommendation phrase.
func TestParenEnumeratedOptionsSkipsATrailingRecommendation(t *testing.T) {
	ask := "Pick one: (a) do x, (b) do y. Recommended: (c)."
	labels, texts := parenEnumeratedOptions(ask)
	if strings.Join(labels, ",") != "A,B" {
		t.Fatalf("labels = %v, want A,B", labels)
	}
	if texts["B"] != "do y." {
		t.Errorf("B's summary = %q, want %q", texts["B"], "do y.")
	}
	if got := unparkRecommendedOptionOnPhrase(ask, labels); got != "" {
		t.Errorf("recommendation = %q, want none: (c) names no offered option", got)
	}
}
