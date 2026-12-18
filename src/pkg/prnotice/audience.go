package prnotice

import (
	"sort"
	"strings"
)

// Transition is the hook transition a notice came from. The values match
// the hook catalog names (#25210) so a hook action can pass its own name
// through unchanged.
type Transition string

const (
	// TransitionStageChanged is a PR entering a stage, or leaving one.
	TransitionStageChanged Transition = "pr_stage_changed"
	// TransitionMerged is a PR merging.
	TransitionMerged Transition = "pr_merged"
	// TransitionClosed is a PR closing without merging.
	TransitionClosed Transition = "pr_closed"
	// TransitionStalled is the health flip the stage pass emits with
	// to_stage=stalled (#25211).
	TransitionStalled Transition = "pr_stalled"
)

// StalledStage is the to_stage value a stalled health event carries,
// matching the stage/stalled health label rather than a pipeline stage.
const StalledStage = "stalled"

// EventFor maps a transition and its destination stage to the operator
// event it belongs to. It reports false for a stage move no event covers
// (most of the pipeline), so those cost nothing.
func EventFor(transition Transition, toStage string) (string, bool) {
	switch transition {
	case TransitionMerged:
		return EventMerged, true
	case TransitionClosed:
		return EventClosed, true
	case TransitionStalled:
		return EventStalled, true
	}
	if transition != TransitionStageChanged {
		return "", false
	}
	stage := stageSlug(toStage)
	switch {
	case stage == StalledStage:
		return EventStalled, true
	case stageMatchesAny(stage, "needs-author", "returned-to-contributor"):
		return EventSentBack, true
	case stageMatchesAny(stage, "needs-decision"):
		// 045 (issue) and 085 (PR) share the slug; only 085 reaches here
		// because PR notices are PR-only, but the check is kind-blind.
		return EventNeedsDecision, true
	case stageMatchesAny(stage, "ready-for-human-merge"):
		return EventReadyToMerge, true
	}
	return "", false
}

// stageSlug drops the numeric prefix ("085-needs-decision" ->
// "needs-decision"). A bare slug passes through.
func stageSlug(stage string) string {
	s := strings.ToLower(strings.TrimSpace(stage))
	if i := strings.Index(s, "-"); i > 0 && i <= 4 {
		if isDigits(s[:i]) {
			return s[i+1:]
		}
	}
	return s
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func stageMatchesAny(stage string, wants ...string) bool {
	for _, w := range wants {
		if stage == w {
			return true
		}
	}
	return false
}

// stageMatches compares a configured stage filter with a stage value. An
// operator may write either the full label value ("085-needs-decision") or
// the bare slug ("needs-decision"); the number is ignored, because the
// number is display and the slug is meaning.
func stageMatches(want, stage string) bool {
	want = strings.TrimSpace(want)
	stage = strings.TrimSpace(stage)
	if want == "" {
		return false
	}
	if strings.EqualFold(want, stage) {
		return true
	}
	return strings.EqualFold(stageSlug(want), stageSlug(stage))
}

// authorKind canonicalises an author kind. The spec says person,
// contributor clanker and hive; older surfaces say human, clanker and
// hive. A person and a human are the same thing here.
func authorKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "person", "human":
		return "person"
	case "clanker", "contributor-clanker", "agent":
		return "clanker"
	case "hive":
		return "hive"
	case "bot":
		return "bot"
	default:
		return strings.ToLower(strings.TrimSpace(kind))
	}
}

// Recipient is one operator the notice is for, with the channels they
// chose for this event.
type Recipient struct {
	User     string
	Channels []ChannelRef
	Digest   bool
}

// Suppressed is one operator a channel-level reason kept from a notice.
type Suppressed struct {
	User    string
	Channel ChannelRef
	Reason  Reason
	Detail  string
}

// Audience resolves who hears about n. The rule from the spec:
//
//   - an event the operator has not enabled sends them nothing;
//   - a PR the operator watches always notifies them, whatever their
//     filters;
//   - an unwatched PR notifies them only when it matches the filters they
//     set, and with no filters at all only watched PRs notify.
//
// A channel the hive has disabled is dropped here and reported as
// channel_disabled, so the operator can see their preference did not take
// effect. Result order is by operator login, then channel, for
// deterministic rendering and tests.
func Audience(users []UserPrefs, n Notice, channelEnabled func(ChannelRef) bool) ([]Recipient, []Suppressed) {
	var recipients []Recipient
	var suppressed []Suppressed
	for _, u := range users {
		if u.User == "" {
			continue
		}
		pref := u.Events[n.Event]
		if pref == nil || !pref.Enabled {
			continue
		}
		if !audienceScope(u, pref, n) {
			suppressed = append(suppressed, Suppressed{
				User:   u.User,
				Reason: ReasonScope,
				Detail: "not watched and outside the event's filters",
			})
			continue
		}
		wanted := append([]ChannelRef(nil), pref.Channels...)
		if pref.Digest && !hasChannel(wanted, ChannelRef{Kind: ChannelEmailDigest}) {
			wanted = append(wanted, ChannelRef{Kind: ChannelEmailDigest})
		}
		if len(wanted) == 0 {
			suppressed = append(suppressed, Suppressed{
				User:   u.User,
				Reason: ReasonChannelDisabled,
				Detail: "no channel chosen for this event",
			})
			continue
		}
		var mine []ChannelRef
		for _, ref := range wanted {
			ref.Kind = strings.TrimSpace(ref.Kind)
			ref.Name = strings.TrimSpace(ref.Name)
			if !ref.Valid() {
				continue
			}
			if channelEnabled != nil && !channelEnabled(ref) {
				suppressed = append(suppressed, Suppressed{
					User:    u.User,
					Channel: ref,
					Reason:  ReasonChannelDisabled,
					Detail:  "channel is not enabled on this hive",
				})
				continue
			}
			if !noticeAllowsChannel(n, ref) {
				suppressed = append(suppressed, Suppressed{
					User:    u.User,
					Channel: ref,
					Reason:  ReasonChannelDisabled,
					Detail:  "channel is outside the hook's channels list",
				})
				continue
			}
			if hasChannel(mine, ref) {
				continue
			}
			mine = append(mine, ref)
		}
		if len(mine) == 0 {
			continue
		}
		sortChannels(mine)
		recipients = append(recipients, Recipient{User: u.User, Channels: mine, Digest: pref.Digest})
	}
	sort.SliceStable(recipients, func(i, j int) bool { return recipients[i].User < recipients[j].User })
	return recipients, suppressed
}

// noticeAllowsChannel applies the hook's params.channels restriction. An
// empty list allows every channel; otherwise the channel kind must appear
// in it. The list is matched on kind only: a hook names "slack", not one
// operator's named Slack destination.
func noticeAllowsChannel(n Notice, ref ChannelRef) bool {
	if len(n.Channels) == 0 {
		return true
	}
	kind := strings.ToLower(strings.TrimSpace(ref.Kind))
	for _, allowed := range n.Channels {
		if kind == allowed {
			return true
		}
	}
	return false
}

// normalizeChannelKinds lowercases, trims and dedupes a channel kind list,
// dropping blanks. nil in, nil out, so an unrestricted notice stays
// unrestricted.
func normalizeChannelKinds(kinds []string) []string {
	var out []string
	for _, k := range kinds {
		k = strings.ToLower(strings.TrimSpace(k))
		if k == "" {
			continue
		}
		dup := false
		for _, have := range out {
			if have == k {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, k)
		}
	}
	return out
}

func hasChannel(list []ChannelRef, ref ChannelRef) bool {
	for _, have := range list {
		if have.Key() == ref.Key() {
			return true
		}
	}
	return false
}

func sortChannels(list []ChannelRef) {
	sort.SliceStable(list, func(i, j int) bool { return list[i].Key() < list[j].Key() })
}

// audienceScope applies the watch-then-filter rule.
func audienceScope(u UserPrefs, pref *EventPref, n Notice) bool {
	if u.WatchesPR(n.PRKey()) {
		return true
	}
	return filtersMatch(pref, n)
}

// filtersMatch reports whether an unwatched PR matches the operator's
// filters. Every field the operator set must match; an operator who set
// none matches nothing, which is exactly "with no filters, only watched
// PRs notify".
func filtersMatch(pref *EventPref, n Notice) bool {
	set := false
	if len(pref.Repos) > 0 {
		set = true
		if !matchesRepo(pref.Repos, n.Repo) {
			return false
		}
	}
	if len(pref.Stages) > 0 {
		set = true
		if !matchesStage(pref.Stages, n) {
			return false
		}
	}
	if len(pref.Authors) > 0 {
		set = true
		if !matchesFold(pref.Authors, n.Author) {
			return false
		}
	}
	if len(pref.AuthorKinds) > 0 {
		set = true
		kind := authorKind(n.AuthorKind)
		matched := false
		for _, want := range pref.AuthorKinds {
			if authorKind(want) == kind {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return set
}

func matchesRepo(wants []string, repo string) bool {
	return matchesFold(wants, repo)
}

func matchesFold(wants []string, got string) bool {
	got = strings.TrimSpace(got)
	if got == "" {
		return false
	}
	for _, want := range wants {
		if strings.EqualFold(strings.TrimSpace(want), got) {
			return true
		}
	}
	return false
}

// matchesStage matches the stages an event carries: the destination of a
// stage event, and "stalled" for a health event.
func matchesStage(wants []string, n Notice) bool {
	candidates := []string{n.ToStage}
	if n.Event == EventStalled {
		candidates = append(candidates, StalledStage)
	}
	for _, want := range wants {
		for _, c := range candidates {
			if stageMatches(want, c) {
				return true
			}
		}
	}
	return false
}
