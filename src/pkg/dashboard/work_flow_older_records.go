package dashboard

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/evidence"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The issue record of an earlier version says who opened an issue and when it
// closed, but not which role filed it or why it closed
// (hivecommons/hive#28271). The chart draws such issues at once and names what
// is missing; the collector's background fill completes them.

// workFlowUnreadSource holds the issues of older records whose filer cannot be
// told. Guessing one would hide that.
var workFlowUnreadSource = WorkFlowBand{Key: workFlowSourceUnread, Label: "Filer not on record", Definition: "From an older record that does not say which agent role, or which kind of person, filed the issue."}

func workFlowPerson(a ghpkg.IssueActivity) string {
	return strings.ToLower(a.Repo + " " + a.Author)
}

// recall completes a record of an earlier version with what the newer ones say
// about the same person. ok is false when who filed it stays unknown.
func (k *workFlowRecords) recall(a ghpkg.IssueActivity) (ghpkg.IssueActivity, bool) {
	if a.Detailed() {
		return a, true
	}
	a.Human = a.Kind == evidence.AuthorHuman
	trusted, known := k.trusted[workFlowPerson(a)]
	a.Trusted = trusted
	return a, a.Human && known
}

// workFlowUnreadNote says how much of the chart rests on older records, and
// whether the hive is completing them.
func workFlowUnreadNote(placed []workFlowPlaced, fill map[string]int) string {
	n := 0
	for _, p := range placed {
		if p.unread {
			n++
		}
	}
	if n == 0 {
		return ""
	}
	note := fmt.Sprintf("%d of these issues come from older records that do not say which role filed them or why they closed.", n)
	reading := len(fill) == 0
	for _, page := range fill {
		reading = reading || page > 0
	}
	if reading {
		note += " The hive is reading that from GitHub in the background, a few pages every 5 minutes, and they move to their own bands as it does."
	}
	return note
}
