package dashboard

import (
	"slices"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The classifier the hive installs for its own issue order is the one the
// lanes read: it is active on a server with a config and it counts an
// owner's star.
func TestServerPriorityItemClassifierReadsCountedStars(t *testing.T) {
	s := priorityLaneServer(t)
	starAs(t, s, "Olive", config.RoleOwner, "myorg/repo1#21")
	c := s.PriorityItemClassifier()
	if !c.Active() {
		t.Fatal("the exported classifier must be active on a server that has a config: it is the one the lanes read")
	}
	if got := c.Reasons(21, nil, false, "myorg/repo1"); !slices.Equal(got, []string{ghpkg.PriorityReasonStarred}) {
		t.Fatalf("reasons for the owner-starred item = %v, want [starred]", got)
	}
	if got := c.Reasons(20, nil, false, "myorg/repo1"); got != nil {
		t.Fatalf("reasons for an unstarred item = %v, want none", got)
	}
	var none *Server
	if none.PriorityItemClassifier().Active() {
		t.Fatal("a nil server must have no active classifier")
	}
}
