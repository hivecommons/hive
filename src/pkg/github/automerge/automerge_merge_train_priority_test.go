package automerge

import (
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

// mergeTrainPriorityTestItems is a classifier with stars and the
// priority/high label on, counting the given star keys.
func mergeTrainPriorityTestItems(starred ...string) func() *hgithub.PriorityItemClassifier {
	return func() *hgithub.PriorityItemClassifier {
		return hgithub.NewPriorityItemClassifier(hgithub.PriorityItemPolicy{
			Enabled: true, Stars: true, EndUserIssues: true, Labels: []string{"priority/high"}, OrdinaryAfter: 3,
		}, starred)
	}
}

func mergeTrainPriorityTestPR(number int, labels ...string) *gh.PullRequest {
	pr := &gh.PullRequest{Number: gh.Ptr(number)}
	for _, name := range labels {
		pr.Labels = append(pr.Labels, &gh.Label{Name: gh.Ptr(name)})
	}
	return pr
}

// A pull request an owner starred, or one carrying a high-priority label, is
// the priority class and leads an older ordinary pull request in the one
// train order (hivecommons/hive#26438).
func TestMergeTrainPriorityClass_StarredAndLabelledLeadOrdinary(t *testing.T) {
	c := New(nil, Options{PriorityItems: mergeTrainPriorityTestItems("Acme/Widgets#12")})

	starred := c.mergeTrainPriorityClass("acme", "widgets", mergeTrainPriorityTestPR(12))
	if starred != mergeTrainClassPriority {
		t.Fatalf("starred pull request acme/widgets#12: class = %d, want %d (priority)", starred, mergeTrainClassPriority)
	}
	if got := c.mergeTrainPriorityClass("acme", "widgets", mergeTrainPriorityTestPR(13, "Priority/High")); got != mergeTrainClassPriority {
		t.Errorf("pull request #13 with the priority/high label: class = %d, want %d (priority)", got, mergeTrainClassPriority)
	}
	ordinary := c.mergeTrainPriorityClass("acme", "widgets", mergeTrainPriorityTestPR(14, "kind/bug"))
	if ordinary != mergeTrainClassOrdinary {
		t.Errorf("pull request #14 with no star and no priority label: class = %d, want %d (ordinary)", ordinary, mergeTrainClassOrdinary)
	}
	// A star on the same number in another repository does not count.
	if got := c.mergeTrainPriorityClass("acme", "gadgets", mergeTrainPriorityTestPR(12)); got != mergeTrainClassOrdinary {
		t.Errorf("acme/gadgets#12 (the star is on acme/widgets#12): class = %d, want %d (ordinary)", got, mergeTrainClassOrdinary)
	}

	// The refresh-slot order: #12 was opened an hour after #14 and still leads.
	t0 := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	notCooling := func(preparationCandidate) bool { return false }
	older := preparationCandidate{Number: 14, Created: t0, Priority: ordinary}
	newer := preparationCandidate{Number: 12, Created: t0.Add(time.Hour), Priority: starred}
	if !preparationTicketLess(newer, older, notCooling) || preparationTicketLess(older, newer, notCooling) {
		t.Errorf("preparationTicketLess: starred #12 must lead older ordinary #14")
	}
	// The stack order reads the same class.
	if stackTicketLess(stackTicket{Priority: starred, Created: t0.Add(time.Hour)}, stackTicket{Priority: ordinary, Created: t0}) >= 0 {
		t.Errorf("stackTicketLess: the starred ticket must sort before the older ordinary one")
	}
}

// With no classifier, a nil one, or hub.priority_items off, every pull
// request is the ordinary class, which is zero: the value a ticket saved
// before the classes existed carries. The order is then the one before
// hivecommons/hive#26438.
func TestMergeTrainPriorityClass_OffIsOneClass(t *testing.T) {
	ordinary, priority := mergeTrainClassOrdinary, mergeTrainClassPriority
	if ordinary != 0 || priority >= ordinary {
		t.Fatalf("classes: ordinary = %d, priority = %d; ordinary must be 0 and priority must be lower", ordinary, priority)
	}
	pr := mergeTrainPriorityTestPR(12, "priority/high")
	off := func() *hgithub.PriorityItemClassifier {
		return hgithub.NewPriorityItemClassifier(hgithub.PriorityItemPolicy{Enabled: false, Stars: true, Labels: []string{"priority/high"}}, []string{"acme/widgets#12"})
	}
	engines := map[string]*Engine{}
	engines["no PriorityItems option"] = New(nil, Options{})
	engines["PriorityItems returns nil"] = New(nil, Options{PriorityItems: func() *hgithub.PriorityItemClassifier { return nil }})
	engines["hub.priority_items is off"] = New(nil, Options{PriorityItems: off})
	engines["nil engine"] = nil
	for name, c := range engines {
		if got := c.mergeTrainPriorityClass("acme", "widgets", pr); got != ordinary {
			t.Errorf("%s: class = %d, want %d (ordinary)", name, got, ordinary)
		}
	}
	on := New(nil, Options{PriorityItems: mergeTrainPriorityTestItems("acme/widgets#12")})
	if got := on.mergeTrainPriorityClass("acme", "widgets", nil); got != ordinary {
		t.Errorf("nil pull request: class = %d, want %d (ordinary)", got, ordinary)
	}
}

// A pull request that inherits a priority reason from an issue it closes is
// the priority class whether the tracker stored the reason under the
// qualified or the bare repository name (hivecommons/hive#26438).
func TestMergeTrainPriorityClass_InheritedUnderEitherSpelling(t *testing.T) {
	for _, key := range []string{"acme/widgets#21", "widgets#21"} {
		items := func() *hgithub.PriorityItemClassifier {
			return mergeTrainPriorityTestItems()().WithInherited(map[string][]string{key: {hgithub.PriorityReasonStarred}})
		}
		c := New(nil, Options{PriorityItems: items})
		if got := c.mergeTrainPriorityClass("acme", "widgets", mergeTrainPriorityTestPR(21)); got != mergeTrainClassPriority {
			t.Errorf("inherited under %q: class = %d, want %d (priority)", key, got, mergeTrainClassPriority)
		}
		if got := c.mergeTrainPriorityClass("acme", "widgets", mergeTrainPriorityTestPR(22)); got != mergeTrainClassOrdinary {
			t.Errorf("inherited under %q, other PR #22: class = %d, want ordinary", key, got)
		}
	}
}
