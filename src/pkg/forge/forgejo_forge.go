package forge

// forgejoForge is the Forgejo adapter. It embeds the Gitea REST client and
// differs only in the kind it reports.
type forgejoForge struct {
	*giteaForge
}

// newForgejoForge constructs the Forgejo adapter with the same token and BaseURL
// rules as newGiteaForge.
func newForgejoForge(token string, opts Options) (*forgejoForge, error) {
	g, err := newGiteaFamilyForge(KindForgejo, token, opts)
	if err != nil {
		return nil, err
	}
	return &forgejoForge{giteaForge: g}, nil
}

func (f *forgejoForge) Kind() Kind { return KindForgejo }

// forgejoFacts are the facts the Forgejo adapter reports (facts.go): it
// shares the Gitea review gate, so approvals are carried by the
// conventional lgtm/approved labels, not counted by a role, and its merge
// path accepts every neutral merge strategy.
var forgejoFacts = append([]Fact{FactApprovalsByLabel}, mergeStrategyFacts...)

var _ Forge = (*forgejoForge)(nil)
var _ Merger = (*forgejoForge)(nil)
