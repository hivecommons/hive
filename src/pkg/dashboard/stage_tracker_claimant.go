package dashboard

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// StageTrackerClaimant names who holds a tracker row right now — the
// identity, not just the kind the actor icon already draws. The SPA
// appends it to the lit chevron (" · quality", " · @alice",
// " · @bob's clanker", " · quality@alchemy") and adds one "Held by:" line
// to the chevron hover (hivecommons/hive#15422).
//
// Kind is claimantKindHiveAgent (Agent is the lane name; Hive is set only
// when the claim came from another hive), claimantKindClanker (Login is
// the contributor the connected hive acts for) or claimantKindPerson
// (Login is the GitHub login). Since is when they took it when known;
// Source says where the identity was read from.
type StageTrackerClaimant struct {
	Kind  string `json:"kind"`
	Login string `json:"login,omitempty"`
	Agent string `json:"agent,omitempty"`
	Hive  string `json:"hive,omitempty"`
	// Session is the relay session that took a contributor claim
	// (claims.Claim.Session), when the ledger recorded one. The holder's login
	// is the shared contributor registration, so this is what tells two relay
	// sessions under one id apart, and what the row's actor label carries when
	// the holder is a clanker (actor_kind.go).
	Session string `json:"session,omitempty"`
	// ContributorID is the relay identity (c-<hex>) behind a contributor
	// claim, when the ledger recorded one. It lets a row's hover name the same
	// relay the decision dialog names. It is an identity, NOT a login: it is
	// never a source for an avatar URL on its own.
	ContributorID string     `json:"contributor_id,omitempty"`
	Since         *time.Time `json:"since,omitempty"`
	// ExpiresAt is when the holder's claim lapses unless renewed. It is
	// carried only for ledger claims (the claim itself knows its lease);
	// marker, assignee and author derivations leave it empty, and the phone
	// row then never paints a stale-claim tint it cannot justify.
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Source    string     `json:"source"`
}

const (
	claimantKindHiveAgent = "hive-agent"
	claimantKindClanker   = "clanker"
	claimantKindPerson    = "person"

	claimantSourceClaimLedger  = "claim-ledger"
	claimantSourceClaimComment = "claim-comment"
	claimantSourceAssignee     = "assignee"
	claimantSourceKickHistory  = "kick-history"
	claimantSourceAuthor       = "author"
	// claimantSourceFixQueue: the relay that holds the row's rework as a
	// fix-pr task, when that is not the author's (hivecommons/hive#26249).
	claimantSourceFixQueue = "fix-queue"

	agentLaneLabelPrefix = "agent/"
)

// stageTrackerClaimInputs is everything the claimant derivation reads,
// gathered by the tracker build so the derivation itself is pure.
type stageTrackerClaimInputs struct {
	// Ledger is the worker-claim ledger's live claim, when the ledger is
	// on and holds one.
	Ledger *claims.Claim
	// MarkerKind / MarkerHolder / MarkerHive are the issue's live claim as
	// read from GitHub (Issue.ClaimKind / ClaimedBy / ClaimHive): a
	// `hive:claim` marker when MarkerKind is set, else an assignee or lease.
	MarkerKind, MarkerHolder, MarkerHive string
	Assignees                            []string
	// Worker is the busy agent on the item from the status payload, when any.
	Worker     *stageTrackerWorker
	Since      *time.Time
	HiveID     string
	Labels     []string
	Author     string
	AuthorKind string
	// HiveAgent is the agent named by a hive PR's `— hive:` attribution
	// trailer (github.PullRequest.HiveAgent), when the enumeration kept it.
	HiveAgent string
	// IsClankerOwner reports whether a GitHub login belongs to a registered
	// contributor with a connected hive (a clanker owner). Nil means unknown.
	IsClankerOwner func(login string) bool
}

// stageTrackerIssueClaimant derives the holder of a claimed / in-progress
// issue: the worker ledger first, then the claim marker read from GitHub,
// then an assignee, then the agent the status payload says is on it. Nil
// when nothing names anyone.
func stageTrackerIssueClaimant(in stageTrackerClaimInputs) *StageTrackerClaimant {
	if c := in.Ledger; c != nil && c.Holder != "" {
		out := &StageTrackerClaimant{Source: claimantSourceClaimLedger, Since: in.Since}
		if !c.ClaimedAt.IsZero() {
			out.Since = timePtr(c.ClaimedAt)
		}
		if !c.ExpiresAt.IsZero() {
			out.ExpiresAt = timePtr(c.ExpiresAt)
		}
		switch c.Kind {
		case claims.KindAgent:
			out.Kind, out.Agent = claimantKindHiveAgent, c.Holder
		case claims.KindContributor, claims.KindExternal:
			out.Kind, out.Login = claimantKindClanker, c.Holder
			out.Session = c.Session
			out.ContributorID = contributorIDFromHolderID(c.HolderID)
		default:
			out.Kind, out.Login = claimantKindPerson, c.Holder
		}
		out.Hive = stageTrackerForeignHive(c.Hive, in.HiveID)
		return out
	}
	if in.MarkerHolder != "" {
		out := &StageTrackerClaimant{Source: claimantSourceClaimComment, Since: in.Since}
		switch in.MarkerKind {
		case string(claims.KindAgent):
			out.Kind, out.Agent = claimantKindHiveAgent, in.MarkerHolder
		case string(claims.KindContributor), string(claims.KindExternal):
			out.Kind, out.Login = claimantKindClanker, in.MarkerHolder
		case string(claims.KindHuman):
			out.Kind, out.Login = claimantKindPerson, in.MarkerHolder
		default:
			// No kind: the live claim is an assignee (issueclaim.SourceAssignee).
			out.Source = claimantSourceAssignee
			out.Kind, out.Login = stageTrackerLoginKind(in.MarkerHolder, in.IsClankerOwner), in.MarkerHolder
		}
		out.Hive = stageTrackerForeignHive(in.MarkerHive, in.HiveID)
		return out
	}
	for _, a := range in.Assignees {
		if a = strings.TrimSpace(a); a != "" {
			return &StageTrackerClaimant{Kind: stageTrackerLoginKind(a, in.IsClankerOwner), Login: a, Since: in.Since, Source: claimantSourceAssignee}
		}
	}
	if w := in.Worker; w != nil && w.Agent != "" {
		out := &StageTrackerClaimant{Kind: claimantKindHiveAgent, Agent: w.Agent, Since: in.Since, Source: claimantSourceKickHistory}
		if !w.At.IsZero() {
			out.Since = timePtr(w.At)
		}
		return out
	}
	return nil
}

// stageTrackerPRClaimant derives who holds a PR row: a live worker-ledger
// claim on the PR first (source claim-ledger), else the author, by the author kind the row
// already resolved. A hive PR names the agent on it (the status payload's
// busy agent, else the attribution trailer's agent, else the agent/<lane>
// label) and the adopting agent counts the same way. Nil for a foreign bot
// or an unknown author kind (hivecommons/hive#15422; PR in progress rows
// too, hivecommons/hive#15541).
func stageTrackerPRClaimant(in stageTrackerClaimInputs) *StageTrackerClaimant {
	if c := in.Ledger; c != nil && c.Holder != "" {
		return stageTrackerIssueClaimant(stageTrackerClaimInputs{Ledger: c, Since: in.Since, HiveID: in.HiveID})
	}
	switch in.AuthorKind {
	case authorKindHive:
		out := &StageTrackerClaimant{Kind: claimantKindHiveAgent, Since: in.Since, Source: claimantSourceAuthor}
		if w := in.Worker; w != nil && w.Agent != "" {
			out.Agent, out.Source = w.Agent, claimantSourceKickHistory
			if !w.At.IsZero() {
				out.Since = timePtr(w.At)
			}
			return out
		}
		out.Agent = strings.TrimSpace(in.HiveAgent)
		if out.Agent == "" {
			out.Agent = stageTrackerAgentLane(in.Labels)
		}
		if out.Agent == "" {
			out.Login = in.Author
		}
		if out.Agent == "" && out.Login == "" {
			return nil
		}
		return out
	case authorKindClanker:
		if in.Author == "" {
			return nil
		}
		return &StageTrackerClaimant{Kind: claimantKindClanker, Login: in.Author, Since: in.Since, Source: claimantSourceAuthor}
	case authorKindHuman:
		if in.Author == "" {
			return nil
		}
		return &StageTrackerClaimant{Kind: claimantKindPerson, Login: in.Author, Since: in.Since, Source: claimantSourceAuthor}
	}
	return nil
}

// stageTrackerAgentLane is the lane named by an agent/<lane> label, or "".
func stageTrackerAgentLane(labels []string) string {
	for _, l := range labels {
		if lane, ok := strings.CutPrefix(strings.TrimSpace(l), agentLaneLabelPrefix); ok && lane != "" {
			return lane
		}
	}
	return ""
}

// stageTrackerLoginKind is clanker for a registered contributor's login
// (its connected hive acts for them), else person.
func stageTrackerLoginKind(login string, isClankerOwner func(string) bool) string {
	if isClankerOwner != nil && isClankerOwner(login) {
		return claimantKindClanker
	}
	return claimantKindPerson
}

// stageTrackerForeignHive is the claim's hive when it is not this hive.
func stageTrackerForeignHive(hive, local string) string {
	hive = strings.TrimSpace(hive)
	if hive == "" || strings.EqualFold(hive, strings.TrimSpace(local)) {
		return ""
	}
	return hive
}

// stageTrackerClaimantStage says whether a row at this stage shows its
// holder: issues while claimed or with a PR under way; PRs from the moment
// they exist (an unclassified or in-progress PR lights "PR in progress"
// under its issue, hivecommons/hive#15541) through review, the author's
// rework and adoption, before the merge gate (where the gate word carries
// its own live detail).
func stageTrackerClaimantStage(kind string, stage int) bool {
	if kind == "pr" {
		return stage < trackerNumberAwaitingMerge
	}
	return stage == trackerNumberClaimed || stage == trackerNumberPRInProgress
}

// stageTrackerIsClankerOwner memoises the contributor-registry lookup for
// one tracker build: a login with a profile is a clanker owner.
func stageTrackerIsClankerOwner() func(string) bool {
	seen := map[string]bool{}
	return func(login string) bool {
		key := strings.ToLower(strings.TrimSpace(login))
		if key == "" {
			return false
		}
		if v, ok := seen[key]; ok {
			return v
		}
		v := findContributor(strings.TrimSpace(login)) != nil
		seen[key] = v
		return v
	}
}

// stageTrackerLedgerClaim reads the worker ledger's live claim for the
// issue, nil when the ledger is off or holds none.
func (s *Server) stageTrackerLedgerClaim(repo string, number int) *claims.Claim {
	l := s.claimsLedger()
	if l == nil {
		return nil
	}
	c, ok := l.Lookup(repo, number)
	if !ok {
		return nil
	}
	return &c
}

// dropEndedOwnClaim blanks a claim the last enumeration read from this hive's
// own claim comment when this hive's ledger no longer holds it: the ledger
// writes that comment, so the listing is only old, and a released issue must not
// go on reading as claimed (hivecommons/hive#26624). Another hive's claim and an
// assignee stay: no ledger here speaks for them.
func (s *Server) dropEndedOwnClaim(repo string, issue github.Issue, hiveID string) github.Issue {
	if issue.ClaimedBy == "" || issue.ClaimKind == "" || issue.ClaimHive == "" || stageTrackerForeignHive(issue.ClaimHive, hiveID) != "" ||
		s.claimsLedger() == nil || s.stageTrackerLedgerClaim(repo, issue.Number) != nil {
		return issue
	}
	issue.ClaimedBy, issue.ClaimKind, issue.ClaimHive = "", "", ""
	issue.ClaimStartedAt, issue.ClaimExpiresAt = nil, nil
	return issue
}

// stageTrackerLiveIssueClaim is the live claim Activity Detail renders for an
// issue, read from the claim record rather than from the stage labels
// (hivecommons/hive#24247). The worker ledger is authoritative - it carries
// who holds it, since when and the kind the row names - and the claim the
// enumerator read off the issue's `hive:issue-claim-ledger` comment (or an
// assignee) is the fallback for a claim another hive wrote. nil when neither
// holds a live claim.
func (s *Server) stageTrackerLiveIssueClaim(repo string, number int, issue github.Issue, now time.Time) *claims.Claim {
	if c := s.stageTrackerLedgerClaim(repo, number); c != nil && c.Holder != "" {
		return c
	}
	holder := strings.TrimSpace(issue.ClaimedBy)
	if holder == "" {
		return nil
	}
	// ClaimAdvisory means the live-claim filter deliberately did NOT honour
	// this claim (contributor cool-off, starvation guard): the issue stays
	// actionable, so it must not render as claimed (hivecommons/hive#13579).
	if strings.TrimSpace(issue.ClaimAdvisory) != "" {
		return nil
	}
	// ClaimedBy is only ever set for a live claim, and its expiry is the
	// marker's until=. A marker past it is not live whatever the label says.
	if issue.ClaimExpiresAt != nil && !now.Before(*issue.ClaimExpiresAt) {
		return nil
	}
	kind, _ := claims.ParseKind(issue.ClaimKind)
	c := &claims.Claim{Holder: holder, Kind: kind, Hive: issue.ClaimHive}
	if issue.ClaimStartedAt != nil {
		c.ClaimedAt = *issue.ClaimStartedAt
	}
	if issue.ClaimExpiresAt != nil {
		c.ExpiresAt = *issue.ClaimExpiresAt
	}
	return c
}

// contributorIDFromHolderID extracts the relay identity from a claim's
// HolderID, which may carry a session suffix ("c-<hex>#session"). Anything that
// is not the c-<hex> shape is dropped rather than displayed: a row must not
// present a session label as if it were a contributor id.
func contributorIDFromHolderID(holderID string) string {
	id, _, _ := strings.Cut(strings.TrimSpace(holderID), "#")
	if !contributorIDLikeRE.MatchString(id) {
		return ""
	}
	return id
}

// stageTrackerLiveClaimReason is the row reason a claim read from the claim
// record carries instead of the stale stage labels' own.
const stageTrackerLiveClaimReason = "live claim (claim record; labels lag)"

// stageTrackerPromoteLiveClaim renders a live claim at the claimed stage when
// the labels left the row at 010-actionable - the shape a failed or rolled-back
// claim label write produces. Activity Detail must never show a held issue as
// unclaimed, so the claim record wins and the labels are secondary
// (hivecommons/hive#24247).
func stageTrackerPromoteLiveClaim(it *StageTrackerItem, c *claims.Claim) bool {
	if it == nil || c == nil || c.Holder == "" || it.Stage != trackerNumberActionable {
		return false
	}
	// A parked or held row is waiting on a person, not being worked: the
	// park/hold reads first and a stale claim record does not repaint it.
	if it.Hold != nil {
		return false
	}
	for _, mod := range it.Modifiers {
		if mod == modNeedsHuman {
			return false
		}
	}
	stage := stagelabels.Claimed
	it.Stage = stage.Number()
	it.StageSlug = stage.Slug()
	it.StageLabel = stage.Label()
	it.Reason = stageTrackerLiveClaimReason
	// The caption and actor were written for 010-actionable ("waiting for
	// the scanner"); a promoted row is claimed, so it reads as claimed.
	it.Caption, it.Actor = stageTrackerCaption(stage, it.Reason, it.Author, it.Kind, it.Mirrored, stagelabels.Record{}, false, it.LinkedPR, it.Head)
	if !c.ClaimedAt.IsZero() {
		since := c.ClaimedAt
		it.StageSince = &since
	}
	return true
}
