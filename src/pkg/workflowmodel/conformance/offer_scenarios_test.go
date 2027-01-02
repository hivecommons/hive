package conformance

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// The owner's acceptance condition for the worker lanes
// (hivecommons/hive#28659): scenarios in the conformance suite for who is
// offered an item and who is refused, for every shipped workflow, naming
// the ACMM level and who opened the item the way #28679's scenario table
// does. The answer pinned is the one every surface that offers work reads
// behind decisions.worker_verdict: stageengine.Evaluate under the level and
// the opener cap, read through stageengine.WorkerOfferOf — the issue lanes
// (the listing, the claim check), the fix queue, the scheduler's kicks and
// the workflow hand-outs. An engine change that moves who is offered an
// item, or who is refused, fails here. What only the asking worker can
// settle (its capabilities, its repository scope, its quota) stays at the
// claim and is not part of these scenarios.
//
// The rows:
//
//   - the issue lanes: an actionable issue at every level and every opener
//     the table names, with the two repository-ceiling rows. Below L3 the
//     verdict offers it to nobody (agents do not open pull requests there);
//     from L3 it is offered to a contributor — or to the workflow's own
//     agent profile when the workflow hands that state to one, in which
//     case no contributor lane offers it.
//   - the refusals an issue carries: triage (an ask), a person's hold, and
//     a live claim — which enters the state a workflow hands to its own
//     agent (the CNCF TechDocs drafter on accepted), so the claim hands the
//     issue to that profile and no contributor lane offers it.
//   - the fix queue: a red pull request at every level, by a hive agent
//     (each of the table's openers), a contributor's relay and a person.
//     The hive's fixer, the contributor, or the author; the workflow's own
//     agent profile when it hands that fixing state to one (the TechDocs
//     verifier on drafting); no answer when the workflow covers no state
//     for the author's fixing stage, in which case the queue keeps its own
//     answer.
//   - the review and merge lanes: a green unreviewed pull request goes to
//     the reviewer; a ready one is offered to nobody below L6 (a person
//     merges it) and at L6 with automatic merge on nobody either (the hive
//     merges it); and the restricted openers (red team, cross-repository
//     outreach, an untrusted contributor) ask a person at L6 too.

// offerKindOf maps the engine's item kind to the workflow model's.
func offerKindOf(kind stagelabels.Item) workflowmodel.ItemKind {
	if kind == stagelabels.PRItem {
		return workflowmodel.KindPR
	}
	return workflowmodel.KindIssue
}

// offerShape is the offer's answer, the reason aside: who the verdict hands
// the item to, that it offers it to nobody, or that it answered nothing.
func offerShape(o stageengine.WorkerOffer) string {
	switch {
	case !o.Known:
		return "no answer"
	case !o.Offered:
		return "nobody"
	case o.Workflow:
		return "the workflow's own " + o.Worker
	default:
		return o.Worker
	}
}

// offerFixQueue is the fix queue's answer to an offer of this shape, so the
// scenario asserts the queue reads what the scenario expects it to.
func offerFixQueue(o stageengine.WorkerOffer) bool {
	return o.Known && o.Offered && !o.Workflow &&
		(o.Worker == stageengine.WorkerFixer || o.Worker == stageengine.WorkerContributor)
}

// expectedOffer names what the lanes answer for an item whose verdict the
// engine lands on stage: no answer when the workflow covers no state for
// the stage, the workflow's own agent profile when it hands that state to
// one and the verdict neither asks a person nor holds the item (the
// built-in workflow never dispatches), or the worker the engine's ladder
// names, offered or not.
func expectedOffer(p *workflowmodel.Profile, stage stagelabels.Stage, kind stagelabels.Item, worker string, offered, dispatchable bool) stageengine.WorkerOffer {
	state, ok := p.StateForNumber(stage.Number())
	if !ok {
		return stageengine.WorkerOffer{}
	}
	if dispatchable && !p.BuiltIn {
		if target, ok := p.DispatchFor(state); ok && target.AppliesTo(offerKindOf(kind)) && strings.TrimSpace(target.Profile) != "" {
			return stageengine.WorkerOffer{Known: true, Offered: true, Worker: target.Profile, Workflow: true}
		}
	}
	return stageengine.WorkerOffer{Known: true, Offered: offered, Worker: worker}
}

// offerHiveAuthor is a hive agent opener: the scenario table's openers, the
// restricted red-team and outreach lanes among them.
func offerHiveAuthor(agent string) stageengine.AuthorFacts {
	return stageengine.AuthorFacts{Login: agent, Kind: authorkind.Hive, SelfAuthored: true, Role: stagelabels.RoleTrusted}
}

// A contributor's relay (another hive's clanker) and a person open the
// pull-request rows the table's openers do not.
const (
	offerContributorLogin = "a-contributor"
	offerPersonLogin      = "a-person"
)

func offerContributorAuthor() stageengine.AuthorFacts {
	return stageengine.AuthorFacts{Login: offerContributorLogin, Kind: authorkind.Clanker}
}

func offerPersonAuthor() stageengine.AuthorFacts {
	return stageengine.AuthorFacts{Login: offerPersonLogin, Kind: authorkind.Human}
}

// offerIssueFacts is an open issue opened by author; set mutates its issue
// facts.
func offerIssueFacts(author stageengine.AuthorFacts, set func(*stageengine.IssueFacts)) stageengine.Facts {
	f := stageengine.Facts{
		Ref:    stageengine.Ref{Owner: testOwner, Repo: testRepo, Number: scenarioIssueNo, Kind: stagelabels.IssueItem},
		Open:   true,
		Author: author,
		Issue:  &stageengine.IssueFacts{Bucket: stageengine.BucketActionable},
	}
	if set != nil {
		set(f.Issue)
	}
	return f
}

// offerPRFacts is an open, non-draft pull request opened by author; set
// mutates its pull-request facts.
func offerPRFacts(author stageengine.AuthorFacts, set func(*stageengine.PRFacts)) stageengine.Facts {
	f := stageengine.Facts{
		Ref:    stageengine.Ref{Owner: testOwner, Repo: testRepo, Number: scenarioPRNo, Kind: stagelabels.PRItem},
		Open:   true,
		Author: author,
		PR:     &stageengine.PRFacts{HeadSHA: "head"},
	}
	if set != nil {
		set(f.PR)
	}
	return f
}

// offerAt evaluates the item under the level, the repository ceiling and
// the opener the scenario names, with the repository's automatic-merge
// switch the scenario names, and reads the worker offer the lanes read.
func offerAt(p *workflowmodel.Profile, f stageengine.Facts, hive int, repo *int, autoMerge bool) stageengine.WorkerOffer {
	ef, cap := stageengine.EvalFactsFromEngine(f, hive, repo)
	cap.Opener.Agent = f.Author.Login
	cap.RepoAutoMergeKnown, cap.RepoAutoMerge = true, autoMerge
	return stageengine.WorkerOfferOf(p, f.Ref.Kind, stageengine.Evaluate(p, ef, cap))
}

// offerLine is one transcript line: what the lanes answer, and why.
func offerLine(o stageengine.WorkerOffer) string {
	return "offered to " + offerShape(o) + ": " + o.Reason
}

// TestWorkerOfferScenariosAtEveryLevelAndOpener runs the offer scenarios
// for every shipped workflow: who is offered an item and who is refused,
// at every ACMM level and for every opener the scenario table names.
func TestWorkerOfferScenariosAtEveryLevelAndOpener(t *testing.T) {
	// The actionable issue's answer at each level, across every shipped
	// workflow: the offered set the issue lanes read must not depend on the
	// workflow (the "any two workflows" row of the table).
	issueLaneShapes := map[int]map[string]bool{}

	for key, m := range registered(t) {
		t.Run(key, func(t *testing.T) {
			p, _, err := workflowmodel.Compile(m)
			if err != nil {
				t.Fatal(err)
			}
			lines := []string{"workflow " + p.Name + "@" + p.Version, "definition " + p.Hash, ""}

			// The issue lanes: an actionable issue at every level and
			// opener, with the repository-ceiling rows. The level decides:
			// nobody below L3, a contributor (or the workflow's own agent)
			// from L3. Who filed the issue changes nothing.
			lines = append(lines, "# the issue lanes: an actionable issue")
			byLevel := map[int]string{}
			for _, s := range allLevelScenarios() {
				level := stageengine.EffectiveACMMLevel(s.hive, s.override)
				offer := offerAt(p, offerIssueFacts(offerHiveAuthor(s.opener), nil), s.hive, s.override, true)
				want := stageengine.WorkerOffer{Known: true} // nobody: agents do not open pull requests below L3
				if level >= 3 {
					want = expectedOffer(p, stagelabels.Actionable, stagelabels.IssueItem, stageengine.WorkerContributor, true, true)
				}
				lines = append(lines, s.header(s.config())...)
				lines = append(lines, offerLine(offer), "")
				if got := offerShape(offer); got != offerShape(want) {
					t.Errorf("%s: the actionable issue is offered to %q, want %q", s.title, got, offerShape(want))
				}
				if offer.Known && !offer.Offered && offer.Reason == "" {
					t.Errorf("%s: the refusal carries no reason", s.title)
				}
				if prev, ok := byLevel[level]; ok && prev != offerShape(offer) {
					t.Errorf("%s: the actionable issue's offer moved at L%d (%q after %q)", s.title, level, offerShape(offer), prev)
				} else {
					byLevel[level] = offerShape(offer)
				}
				if issueLaneShapes[level] == nil {
					issueLaneShapes[level] = map[string]bool{}
				}
				issueLaneShapes[level][offerShape(offer)] = true
			}

			// The refusals an issue carries, at L4 with the quality opener:
			// a triage ask, a person's hold and a live claim. The claim is
			// the one that can hand the issue to the workflow's own agent.
			lines = append(lines, "# the issue lanes: the refusals an issue carries")
			for _, r := range []struct {
				name string
				set  func(*stageengine.IssueFacts)
				want stageengine.WorkerOffer
			}{
				{"waits for triage", func(i *stageengine.IssueFacts) { i.TriageAwaiting = "carries needs-triage" },
					expectedOffer(p, stagelabels.TriageNeeded, stagelabels.IssueItem, "", false, false)},
				{"held by a person", func(i *stageengine.IssueFacts) { i.HoldLabel = "hold" },
					stageengine.WorkerOffer{Known: true}}, // a hold is never offered, whatever the workflow covers
				{"claimed", func(i *stageengine.IssueFacts) {
					i.Bucket, i.Claim = stageengine.BucketClaimed, &stageengine.ClaimFact{Holder: "worker"}
				}, expectedOffer(p, stagelabels.Claimed, stagelabels.IssueItem, "", false, true)},
			} {
				offer := offerAt(p, offerIssueFacts(offerHiveAuthor("quality"), r.set), 4, nil, true)
				lines = append(lines, "level L4 in force (hive L4), opener quality (hive agent)", r.name, offerLine(offer), "")
				if got := offerShape(offer); got != offerShape(r.want) {
					t.Errorf("%s (%s): offered to %q, want %q", r.name, key, got, offerShape(r.want))
				}
				if offer.Known && !offer.Offered && !offer.Workflow && offer.Reason == "" {
					t.Errorf("%s (%s): the refusal carries no reason", r.name, key)
				}
			}

			// The fix queue: a red pull request at every level, by a hive
			// agent (each of the table's openers), a contributor's relay
			// and a person. Who opened it decides which worker owes the
			// fix; the level decides nothing here.
			lines = append(lines, "# the fix queue: a red pull request by who opened it")
			red := func(author stageengine.AuthorFacts) stageengine.Facts {
				return offerPRFacts(author, func(pr *stageengine.PRFacts) { pr.Checks = stageengine.ParseChecks("red") })
			}
			classes := []struct {
				name   string
				author func(string) stageengine.AuthorFacts
				logins []string
				stage  stagelabels.Stage
				worker string
			}{
				{"hive agent", offerHiveAuthor, scenarioOpeners, stagelabels.Fixing, stageengine.WorkerFixer},
				{"contributor's relay", func(string) stageengine.AuthorFacts { return offerContributorAuthor() },
					[]string{offerContributorLogin}, stagelabels.ReturnedToContributor, stageengine.WorkerContributor},
				{"person", func(string) stageengine.AuthorFacts { return offerPersonAuthor() },
					[]string{offerPersonLogin}, stagelabels.NeedsAuthor, "author"},
			}
			for _, class := range classes {
				want := expectedOffer(p, class.stage, stagelabels.PRItem, class.worker, true, true)
				var shape string
				for level := 1; level <= 6; level++ {
					for _, login := range class.logins {
						offer := offerAt(p, red(class.author(login)), level, nil, true)
						lines = append(lines, fmt.Sprintf("level L%d in force (hive L%d)", level, level),
							fmt.Sprintf("opener %s (%s)", login, class.name), offerLine(offer), "")
						if got := offerShape(offer); got != offerShape(want) {
							t.Errorf("red pull request by %s at L%d: offered to %q, want %q", login, level, got, offerShape(want))
						}
						if offer.ToFixQueue() != offerFixQueue(want) {
							t.Errorf("red pull request by %s at L%d: the fix queue's answer is %t, want %t", login, level, offer.ToFixQueue(), offerFixQueue(want))
						}
						if s := offerShape(offer); shape != "" && s != shape {
							t.Errorf("red pull request by %s: the offer moved with the level or the opener (%q after %q)", login, s, shape)
						} else {
							shape = s
						}
					}
				}
			}

			// The review and merge lanes: a green unreviewed pull request
			// goes to the reviewer, and a ready one is offered to nobody —
			// below L6 a person merges it, at L6 with automatic merge on
			// the hive merges it, and the restricted openers ask a person
			// at L6 too.
			lines = append(lines, "# the review and merge lanes")
			green := func(author stageengine.AuthorFacts) stageengine.Facts {
				return offerPRFacts(author, func(pr *stageengine.PRFacts) { pr.Checks = stageengine.ParseChecks("green") })
			}
			ready := func(author stageengine.AuthorFacts) stageengine.Facts {
				return offerPRFacts(author, func(pr *stageengine.PRFacts) {
					pr.Checks = stageengine.ParseChecks("green")
					pr.Review.State = stageengine.ParseReview("approved")
				})
			}
			for _, r := range []struct {
				name         string
				facts        stageengine.Facts
				hive         int
				stage        stagelabels.Stage
				worker       string
				offered      bool
				dispatchable bool
			}{
				{"green, unreviewed, at L4", green(offerHiveAuthor("quality")), 4,
					stagelabels.ReviewPending, "reviewer", true, true},
				{"ready at L5: a person merges it", ready(offerHiveAuthor("quality")), 5,
					stagelabels.ReadyForHumanMerge, "", false, false},
				{"ready at L6, automatic merge on: the hive merges it", ready(offerHiveAuthor("quality")), 6,
					stagelabels.AwaitingMergeAdmission, "", false, true},
				{"ready at L6 from the red-team agent: held for review", ready(offerHiveAuthor("redteam")), 6,
					stagelabels.ReadyForHumanMerge, "", false, false},
				{"ready at L6 from outreach into a repository it does not manage: held for review", ready(offerHiveAuthor("outreach")), 6,
					stagelabels.ReadyForHumanMerge, "", false, false},
				{"ready at L6 from an untrusted contributor: asks a person", ready(offerContributorAuthor()), 6,
					stagelabels.ReadyForHumanMerge, "", false, false},
			} {
				offer := offerAt(p, r.facts, r.hive, nil, true)
				want := expectedOffer(p, r.stage, stagelabels.PRItem, r.worker, r.offered, r.dispatchable)
				opener := r.facts.Author.Login + " (" + string(r.facts.Author.Kind) + ")"
				lines = append(lines, fmt.Sprintf("level L%d in force (hive L%d)", r.hive, r.hive),
					"opener "+opener, r.name, offerLine(offer), "")
				if got := offerShape(offer); got != offerShape(want) {
					t.Errorf("%s (%s): offered to %q, want %q", r.name, key, got, offerShape(want))
				}
				if offer.ToContributor() || offer.ToFixQueue() {
					t.Errorf("%s (%s): offered to the contributor lanes or the fix queue (%+v)", r.name, key, offer)
				}
				if offer.Known && !offer.Offered && offer.Reason == "" {
					t.Errorf("%s (%s): the refusal carries no reason", r.name, key)
				}
			}

			assertNoGitHubOnlyTokens(t, "offer scenarios("+key+")", strings.Join(lines, "\n"))
		})
	}

	// The offered set the issue lanes read does not depend on the workflow:
	// at every level, every shipped workflow offers the actionable issue to
	// the same worker — a contributor from L3, nobody below (the "as L5"
	// ceiling rows folded into their level above).
	for level, shapes := range issueLaneShapes {
		if len(shapes) > 1 {
			t.Errorf("L%d: the actionable issue is offered differently across the shipped workflows: %v", level, shapes)
		}
	}
}
