package github

import (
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

// A decision names the option a contributor worker's comment offers
// (hivecommons/hive#27810): the labels from the worker's inline "(a), (b)
// and (c)", the worker's own "Recommended: (c)", and no trust — the options
// are agent prose under a person's login.
func TestIssueDecisionOptionsReadsAWorkersAsk(t *testing.T) {
	c := menuTestClient()
	person := &gh.User{Login: gh.Ptr("someone")}
	comments := []*gh.IssueComment{
		writeComment("clubanderson", "MEMBER", forager137OptionTexts),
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

// A worker that writes its options as a "(a)" list carries the summaries
// too, untrusted like the rest of its prose.
func TestIssueDecisionOptionsReadsAWorkersList(t *testing.T) {
	c := menuTestClient()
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
	c := menuTestClient()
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
