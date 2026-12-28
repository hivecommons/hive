package config

import (
	"fmt"
	"strings"
)

// The clanker-requested policy's per-repository actions (hivecommons/hive
// #23935). The policy previously had one behaviour, park; these actions add
// close and report, and let a repository switch the policy off for itself
// alone. The actions are ordered by severity: close acts on GitHub the most,
// then park, then report and off, which only observe.
const (
	// ClankerActionOff means the policy does nothing in this repository. It
	// exists only as a per-repository override: the hive-wide switch already
	// means off, so the hive-wide action has no off value.
	ClankerActionOff ClankerAction = "off"
	// ClankerActionPark is today's behaviour: label, hold and one notice.
	ClankerActionPark ClankerAction = "park"
	// ClankerActionClose also closes PRs from unapproved authors.
	ClankerActionClose ClankerAction = "close"
	// ClankerActionReport changes nothing on GitHub and records what close
	// would have closed.
	ClankerActionReport ClankerAction = "report"
)

// ClankerAction is the clanker-requested policy's action for one repository.
type ClankerAction string

// String returns the action's configuration spelling.
func (a ClankerAction) String() string { return string(a) }

// KnownClankerActions is every action value, in the severity order the admin
// MCP widening rule uses. The hive-wide set excludes off.
var KnownClankerActions = []ClankerAction{ClankerActionClose, ClankerActionPark, ClankerActionReport, ClankerActionOff}

// KnownHiveClankerActions is the action set valid hive-wide. There is no
// hive-wide off: the existing clanker_requested switch already means off.
var KnownHiveClankerActions = []ClankerAction{ClankerActionPark, ClankerActionClose, ClankerActionReport}

// MaxClankerRequestedMessageLen caps the editable close and park notices, in
// bytes, the same way MaxClankerRequestedAddendumLen caps the addendum.
const MaxClankerRequestedMessageLen = 4000

// DefaultClankerApprovedTiers is the contributor trust tier set that counts
// as approved when the operator has not chosen one: the operator-granted
// tiers. The automatically granted contributor tier and the self-registered
// newcomer tier are deliberately absent.
var DefaultClankerApprovedTiers = []string{"trusted", "merger", "advisor"}

// KnownContributorTiers is the tier vocabulary the approved-tier setting
// accepts. revoked is deliberately absent: a revoked contributor is never
// approved, whatever the set says.
var KnownContributorTiers = []string{"newcomer", "contributor", "trusted", "merger", "advisor"}

// ClankerApprovedUser is one GitHub account approved for the policy's
// leniency. Matched on ID so an account stays approved after it is renamed;
// Login is display only.
type ClankerApprovedUser struct {
	ID    int64  `yaml:"id" json:"id"`
	Login string `yaml:"login" json:"login"`
}

// ClankerPolicy is the effective clanker-requested policy for one
// repository: the single resolved view every reader of the policy consumes.
// The zero value is off with no label.
type ClankerPolicy struct {
	// Action is the repository's effective action.
	Action ClankerAction
	// Label is the policy's hold label.
	Label string
	// ApprovedTiers is the effective contributor tier set (may be empty).
	ApprovedTiers []string
	// ApprovedIDs maps approved GitHub account IDs to logins. A repository's
	// own entries add to the hive-wide list; they never remove from it.
	ApprovedIDs map[int64]string
	// CloseMessage and ParkMessage are the resolved notice texts. Empty means
	// the built-in wording.
	CloseMessage string
	ParkMessage  string
	// Addendum is the existing clanker_requested_addendum, appended after
	// both notices.
	Addendum string
	// ContributeURL is this hive's contributor page (the dashboard's public
	// origin plus /contribute), or "" when the hive knows no public origin.
	ContributeURL string
}

// ClankerRequestedPolicyForRepo resolves the clanker-requested policy for
// one repository: the repository's own override where it sets one, otherwise
// the hive-wide action while the hive-wide switch is on, otherwise off. Tier
// sets and account lists follow the same inherit rule, except that a
// repository's account entries add to the hive-wide list rather than replace
// it, and a repository's tier set replaces the hive-wide set (an explicitly
// empty repository set approves no tier there, which differs from inheriting).
func (c *Config) ClankerRequestedPolicyForRepo(repo string) ClankerPolicy {
	if c == nil {
		return ClankerPolicy{}
	}
	rt := c.Project.IssueFilter.ReporterTrust
	p := ClankerPolicy{
		Label:         rt.EffectiveClankerRequestedLabel(),
		Addendum:      rt.ClankerRequestedAddendum,
		ContributeURL: c.ClankerContributeURL(),
	}
	if rp, ok := c.RepoPolicyFor(repo); ok {
		if rp.ClankerRequestedAction != nil {
			p.Action = parseClankerAction(*rp.ClankerRequestedAction)
		}
		if rp.ClankerRequestedApprovedTiers != nil {
			// An explicitly empty set is a real value (no tier approves
			// here), so the copy must stay non-nil to differ from inherit.
			p.ApprovedTiers = append([]string{}, *rp.ClankerRequestedApprovedTiers...)
		}
		if rp.ClankerRequestedCloseMessage != nil {
			p.CloseMessage = *rp.ClankerRequestedCloseMessage
		}
		if rp.ClankerRequestedParkMessage != nil {
			p.ParkMessage = *rp.ClankerRequestedParkMessage
		}
		p.ApprovedIDs = clankerApprovedIDMap(rt.ClankerRequestedApprovedUsers, rp.ClankerRequestedApprovedUsers)
	}
	if p.Action == "" {
		if rt.ClankerRequestedOn() {
			p.Action = parseClankerAction(rt.clankerRequestedActionValue())
		} else {
			p.Action = ClankerActionOff
		}
	}
	if p.ApprovedTiers == nil {
		if rt.ClankerRequestedApprovedTiers != nil {
			p.ApprovedTiers = append([]string{}, *rt.ClankerRequestedApprovedTiers...)
		} else {
			p.ApprovedTiers = append([]string{}, DefaultClankerApprovedTiers...)
		}
	}
	if p.ApprovedIDs == nil {
		p.ApprovedIDs = clankerApprovedIDMap(rt.ClankerRequestedApprovedUsers, nil)
	}
	return p
}

// ClankerContributeURL returns this hive's contributor page: the first of
// dashboard.public_url and hub.dashboard_url that is set, plus /contribute.
// It returns "" when neither is set, so a notice never links a page nobody
// can reach. The order matches the first-time contributor welcome.
func (c *Config) ClankerContributeURL() string {
	if c == nil {
		return ""
	}
	for _, u := range []string{c.Dashboard.PublicURL, c.HubView().DashboardURL} {
		if u = strings.TrimRight(strings.TrimSpace(u), "/"); u != "" {
			return u + "/contribute"
		}
	}
	return ""
}

// clankerRequestedActionValue returns the raw hive-wide action setting, "" when
// unset (which reads as park).
func (r ReporterTrustConfig) clankerRequestedActionValue() string {
	if r.ClankerRequestedAction == nil {
		return ""
	}
	return strings.TrimSpace(*r.ClankerRequestedAction)
}

// EffectiveClankerRequestedAction returns the hive-wide action, park when
// unset. It does not consider the switch: read ClankerRequestedPolicyForRepo
// for a repository's effective action.
func (r ReporterTrustConfig) EffectiveClankerRequestedAction() ClankerAction {
	return parseClankerAction(r.clankerRequestedActionValue())
}

func parseClankerAction(v string) ClankerAction {
	switch ClankerAction(strings.TrimSpace(v)) {
	case ClankerActionOff, ClankerActionClose, ClankerActionReport:
		return ClankerAction(strings.TrimSpace(v))
	default:
		// "" and park both read as park, matching the pre-existing behaviour.
		return ClankerActionPark
	}
}

// clankerApprovedIDMap unions the hive-wide and repository account lists into
// one ID-keyed map. Repository entries only add: an ID on the hive-wide list
// stays approved whatever a repository lists.
func clankerApprovedIDMap(hive, repo []ClankerApprovedUser) map[int64]string {
	if len(hive) == 0 && len(repo) == 0 {
		return nil
	}
	out := make(map[int64]string, len(hive)+len(repo))
	for _, u := range hive {
		if u.ID > 0 {
			out[u.ID] = u.Login
		}
	}
	for _, u := range repo {
		if u.ID > 0 {
			if _, ok := out[u.ID]; !ok {
				out[u.ID] = u.Login
			}
		}
	}
	return out
}

// ClankerRequestedActiveAnywhere reports whether the clanker-requested policy
// can act anywhere on this hive: the hive-wide switch is on, or any repository
// policy carries its own action. The hold-label set uses this so a single
// repository opting in keeps its policy-labelled PRs held.
func (c *Config) ClankerRequestedActiveAnywhere() bool {
	if c == nil {
		return false
	}
	if c.Project.IssueFilter.ReporterTrust.ClankerRequestedOn() {
		return true
	}
	for _, rp := range c.Project.RepoPolicies {
		if rp.ClankerRequestedAction != nil {
			return true
		}
	}
	return false
}

// clankerRepoTierSetValid reports whether every tier in the set is known.
func clankerTierSetValid(tiers []string) bool {
	for _, t := range tiers {
		known := false
		for _, k := range KnownContributorTiers {
			if strings.EqualFold(strings.TrimSpace(t), k) {
				known = true
				break
			}
		}
		if !known {
			return false
		}
	}
	return true
}

// ValidateRepoPolicyClanker rejects malformed clanker-requested overrides on
// one repository policy. A repository action may also be off, unlike the
// hive-wide action.
func ValidateRepoPolicyClanker(rp RepoPolicy) error {
	if rp.ClankerRequestedAction != nil && !knownClankerAction(*rp.ClankerRequestedAction, KnownClankerActions) {
		return fmt.Errorf("project.repo_policies: repo %q clanker_requested_action: %q is not one of %s",
			rp.Repo, *rp.ClankerRequestedAction, joinClankerActions(KnownClankerActions))
	}
	if rp.ClankerRequestedApprovedTiers != nil && !clankerTierSetValid(*rp.ClankerRequestedApprovedTiers) {
		return fmt.Errorf("project.repo_policies: repo %q clanker_requested_approved_tiers: unknown tier (one of %s)",
			rp.Repo, strings.Join(KnownContributorTiers, ", "))
	}
	if err := clankerUsersValid(rp.ClankerRequestedApprovedUsers); err != nil {
		return fmt.Errorf("project.repo_policies: repo %q %s", rp.Repo, err)
	}
	for name, msg := range map[string]*string{
		"clanker_requested_close_message": rp.ClankerRequestedCloseMessage,
		"clanker_requested_park_message":  rp.ClankerRequestedParkMessage,
	} {
		if msg != nil && len(*msg) > MaxClankerRequestedMessageLen {
			return fmt.Errorf("project.repo_policies: repo %q %s: %d bytes exceeds the %d-byte limit",
				rp.Repo, name, len(*msg), MaxClankerRequestedMessageLen)
		}
	}
	return nil
}

// clankerUsersValid rejects malformed account entries and duplicate IDs.
func clankerUsersValid(users []ClankerApprovedUser) error {
	seen := map[int64]bool{}
	for _, u := range users {
		if u.ID <= 0 {
			return fmt.Errorf("clanker_requested_approved_users: entry %q has no account id", u.Login)
		}
		if strings.TrimSpace(u.Login) == "" {
			return fmt.Errorf("clanker_requested_approved_users: id %d has no login", u.ID)
		}
		if seen[u.ID] {
			return fmt.Errorf("clanker_requested_approved_users: id %d listed twice", u.ID)
		}
		seen[u.ID] = true
	}
	return nil
}
