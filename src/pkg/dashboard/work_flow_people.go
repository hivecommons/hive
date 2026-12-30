package dashboard

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Whose work the "Where the work went" chart follows
// (hivecommons/hive#28299). An issue belongs to somebody in three ways: they
// filed it, they opened a pull request for it, or they merged one. All three
// come from the hive's own records. A pull request counts for the agent role
// the attributed history names, and for the account that opened it.
//
// The ids are "person:<login>", "role:<agent role>" (the same as the chart's
// source), workFlowPeopleHive for the hive where no role is on record, and
// workFlowPeopleEndUsers for everybody the Customers feature tags. End users
// are only ever that one group: their logins are not offered.

const (
	workFlowPeoplePerson     = "person:"
	workFlowPeopleHive       = "hive"
	workFlowPeopleEndUsers   = "end-users"
	workFlowPeopleHiveLabel  = "The hive, no role named"
	workFlowPeopleUsersLabel = "End users"

	workFlowAsFiled  = "filed"
	workFlowAsWorked = "worked"
	workFlowAsMerged = "merged"

	// workFlowMaxPeople bounds one request's selection, workFlowPeopleListed
	// the list the picker offers.
	workFlowMaxPeople    = 20
	workFlowPeopleListed = 200

	// workFlowNoAgent is what a contributor's own session signs as.
	workFlowNoAgent = "contributor"
)

var (
	workFlowAs       = []string{workFlowAsFiled, workFlowAsWorked, workFlowAsMerged}
	workFlowPeopleID = regexp.MustCompile(`^(?:hive|end-users|role:[A-Za-z0-9][A-Za-z0-9_-]{0,63}|person:[A-Za-z0-9][A-Za-z0-9_-]{0,63}(?:\[bot\])?)$`)
)

// WorkFlowPerson is one choice of the contributor filter. Count is how many
// issues of the window, the repositories and the RFC chosen it would keep.
type WorkFlowPerson struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Count int    `json:"count"`
}

// parseWorkFlowPeople checks person= and as=. Every way of taking part is the
// same as none given.
func parseWorkFlowPeople(people, as []string) (ids, ways []string, err error) {
	for _, id := range people {
		if id = strings.TrimSpace(id); id == "" {
			continue
		}
		if !workFlowPeopleID.MatchString(id) {
			return nil, nil, errors.New("person must be person:<login>, role:<agent role>, hive or end-users")
		}
		ids = workFlowAddPeople(ids, strings.ToLower(id))
	}
	if len(ids) > workFlowMaxPeople {
		return nil, nil, fmt.Errorf("at most %d people", workFlowMaxPeople)
	}
	sort.Strings(ids)
	for _, way := range as {
		if way = strings.TrimSpace(way); way != "" && !slices.Contains(workFlowAs, way) {
			return nil, nil, errors.New("as must be filed, worked or merged")
		}
	}
	for _, way := range workFlowAs {
		if slices.Contains(as, way) {
			ways = append(ways, way)
		}
	}
	if len(ids) == 0 || len(ways) == len(workFlowAs) {
		ways = nil
	}
	return ids, ways, nil
}

// workFlowAddPeople adds the ids that are not there yet. Logins and roles do
// not differ by case.
func workFlowAddPeople(to []string, ids ...string) []string {
	for _, id := range ids {
		if !slices.ContainsFunc(to, func(have string) bool { return strings.EqualFold(have, id) }) {
			to = append(to, id)
		}
	}
	return to
}

func workFlowIsBot(login string) bool {
	return strings.HasSuffix(strings.ToLower(login), botLoginSuffix)
}

// workFlowHands says who worked on an issue and who merged its pull requests.
type workFlowHands struct {
	qualify func(string) string
	// agent is the hive agent that wrote a pull request.
	agent   map[string]string
	byPR    map[string]MergedLedgerEntry
	byIssue map[string][]MergedLedgerEntry
}

func newWorkFlowHands(in workFlowInputs) workFlowHands {
	h := workFlowHands{qualify: in.Qualify, agent: map[string]string{}, byPR: map[string]MergedLedgerEntry{}, byIssue: map[string][]MergedLedgerEntry{}}
	for _, pr := range in.Authored {
		if pr.HiveAgent != "" && pr.HiveAgent != workFlowNoAgent {
			h.agent[workFlowKey(in.Qualify(effectivePRRepo(pr)), pr.Number)] = pr.HiveAgent
		}
	}
	for _, e := range in.Merged {
		h.byPR[workFlowKey(in.Qualify(e.Repo), e.Number)] = e
		if e.Issue > 0 {
			key := workFlowKey(in.Qualify(e.Repo), e.Issue)
			h.byIssue[key] = append(h.byIssue[key], e)
		}
	}
	return h
}

// of reads the live records; what the collector stamped on the issue earlier
// is not repeated here. a's repository is qualified.
func (h workFlowHands) of(a ghpkg.IssueActivity, churn ghpkg.IssueChurn) (workers, mergedBy []string) {
	wrote := func(repo string, number int, author string) {
		if agent := h.agent[workFlowKey(repo, number)]; agent != "" {
			workers = workFlowAddPeople(workers, workFlowSourceRole+agent)
			if workFlowIsBot(author) {
				return // the hive's own account, and the role says more
			}
		}
		if author != "" {
			workers = workFlowAddPeople(workers, workFlowPeoplePerson+author)
		}
	}
	merge := func(e MergedLedgerEntry) {
		switch e.MergedBy {
		case "":
		case MergedByHive:
			mergedBy = workFlowAddPeople(mergedBy, workFlowPeopleHive)
		default:
			mergedBy = workFlowAddPeople(mergedBy, workFlowPeoplePerson+e.MergedBy)
		}
	}
	for _, group := range [][]ghpkg.IssuePRRecord{churn.Open, churn.ClosedUnmerged, churn.Merged} {
		for _, pr := range group {
			repo := h.qualify(nonEmpty(pr.PRRepo, a.Repo))
			wrote(repo, pr.PRNumber, pr.PRAuthor)
			if e, ok := h.byPR[workFlowKey(repo, pr.PRNumber)]; ok {
				merge(e)
			}
		}
	}
	for _, e := range h.byIssue[workFlowKey(a.Repo, a.Number)] {
		wrote(h.qualify(e.Repo), e.Number, e.Author)
		merge(e)
	}
	return workers, mergedBy
}

// people is everybody an issue belongs to, per way. source is the chart's
// source for it, "" when that is not on record.
func (k *workFlowRecords) people(a ghpkg.IssueActivity, source string, at time.Time) map[string][]string {
	workers, mergedBy := k.hands.of(a, k.in.churn(a))
	workers, mergedBy = workFlowAddPeople(slices.Clone(a.Workers), workers...), workFlowAddPeople(slices.Clone(a.MergedBy), mergedBy...)
	if !at.IsZero() && a.ClosedAt.IsZero() {
		mergedBy = nil // it was still open then
	}
	var filed []string
	switch {
	case strings.HasPrefix(source, workFlowSourceRole):
		filed = append(filed, source)
	case strings.HasPrefix(source, workFlowSourceHive), source == workFlowSourceUnnamed:
		filed = append(filed, workFlowPeopleHive)
	}
	if a.Author != "" && (a.Human || !k.hiveLogin[strings.ToLower(a.Author)]) {
		filed = workFlowAddPeople(filed, workFlowPeoplePerson+a.Author)
	}
	return map[string][]string{workFlowAsFiled: k.named(filed), workFlowAsWorked: k.named(workers), workFlowAsMerged: k.named(mergedBy)}
}

// named replaces the logins a reader cannot choose: the hive's own account is
// the hive, and an end user is one of the end users.
func (k *workFlowRecords) named(ids []string) []string {
	var out []string
	for _, id := range ids {
		if login, ok := strings.CutPrefix(id, workFlowPeoplePerson); ok {
			switch {
			case k.hiveLogin[strings.ToLower(login)]:
				id = workFlowPeopleHive
			case ghpkg.EndUserAuthor(login):
				id = workFlowPeopleEndUsers
			}
		}
		out = workFlowAddPeople(out, id)
	}
	return out
}

// chosen keeps the issues of the selected people, in the selected ways.
func (k *workFlowRecords) chosen(placed []workFlowPlaced) []workFlowPlaced {
	if len(k.in.People) == 0 {
		return placed
	}
	var out []workFlowPlaced
	for _, p := range placed {
		if slices.ContainsFunc(k.part(p), func(id string) bool { return slices.Contains(k.in.People, strings.ToLower(id)) }) {
			out = append(out, p)
		}
	}
	return out
}

// part is everybody who took part in an issue in one of the selected ways.
func (k *workFlowRecords) part(p workFlowPlaced) []string {
	var ids []string
	for _, way := range workFlowAs {
		if len(k.in.As) == 0 || slices.Contains(k.in.As, way) {
			ids = workFlowAddPeople(ids, p.people[way]...)
		}
	}
	return ids
}

// peopleOptions is the picker's list: the groups first, then by issues.
func (k *workFlowRecords) peopleOptions(placed []workFlowPlaced) []WorkFlowPerson {
	byID := map[string]*WorkFlowPerson{}
	note := func(id string) *WorkFlowPerson {
		key := strings.ToLower(id)
		if byID[key] == nil {
			byID[key] = &WorkFlowPerson{ID: key, Label: workFlowPeopleLabel(id)}
		}
		return byID[key]
	}
	for _, p := range placed {
		for _, id := range k.part(p) {
			note(id).Count++
		}
	}
	for _, id := range k.in.People {
		note(id)
	}
	out := make([]WorkFlowPerson, 0, len(byID))
	for _, p := range byID {
		out = append(out, *p)
	}
	rank := func(id string) int {
		switch {
		case id == workFlowPeopleEndUsers:
			return 0
		case id == workFlowPeopleHive:
			return 1
		case strings.HasPrefix(id, workFlowSourceRole):
			return 2
		}
		return 3
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if rank(a.ID) != rank(b.ID) {
			return rank(a.ID) < rank(b.ID)
		}
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		return a.ID < b.ID
	})
	// A long list is cut, and somebody chosen stays on it.
	kept := out[:0]
	for i, p := range out {
		if i < workFlowPeopleListed || slices.Contains(k.in.People, p.ID) {
			kept = append(kept, p)
		}
	}
	return kept
}

func workFlowPeopleLabel(id string) string {
	switch {
	case id == workFlowPeopleHive:
		return workFlowPeopleHiveLabel
	case id == workFlowPeopleEndUsers:
		return workFlowPeopleUsersLabel
	case strings.HasPrefix(id, workFlowSourceRole):
		return workFlowRoleLabel(strings.TrimPrefix(id, workFlowSourceRole))
	}
	return strings.TrimPrefix(id, workFlowPeoplePerson)
}

// workFlowPeopleNotes says what the records do not know about people.
func workFlowPeopleNotes(in workFlowInputs, from time.Time) []string {
	if len(in.People) == 0 || slices.Equal(in.As, []string{workFlowAsFiled}) {
		return nil
	}
	var notes []string
	since := in.Now.Add(-ghpkg.IssuePRHistoryRetention())
	if s := in.Rollup.PeopleSince; !s.IsZero() && s.Before(since) {
		since = s
	}
	if from.Before(since) {
		notes = append(notes, fmt.Sprintf("The hive has who worked on an issue and who merged it since %s only. Issues closed before that may be missing here, unless one of the people chosen filed them.", since.UTC().Format("2 Jan 2006")))
	}
	if in.Compare && (len(in.As) == 0 || slices.Contains(in.As, workFlowAsWorked)) {
		notes = append(notes, "For the period before, work counts whenever it was done, also later than the same age, so its numbers can read a little high.")
	}
	return notes
}
