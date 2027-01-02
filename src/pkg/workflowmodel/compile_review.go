package workflowmodel

import (
	"strings"

	"github.com/hivecommons/hive/pkg/perspectives"
)

// ReviewPerspectives returns the workflow's declared perspective names and
// focus overrides, and reports whether the workflow declares any.
func (p *Profile) ReviewPerspectives() (names []string, focus map[string]string, ok bool) {
	if p == nil || len(p.Review.Perspectives) == 0 {
		return nil, nil, false
	}
	names = make([]string, 0, len(p.Review.Perspectives))
	focus = make(map[string]string, len(p.Review.Perspectives))
	for _, rp := range p.Review.Perspectives {
		names = append(names, rp.Name)
		if rp.Focus != "" {
			focus[rp.Name] = rp.Focus
		}
	}
	return names, focus, true
}

func (c *compiler) review() {
	ps := c.m.Spec.Review.Perspectives
	if len(ps) == 0 {
		return
	}
	names := make([]string, 0, len(ps))
	focus := make(map[string]string, len(ps))
	seen := make(map[string]bool, len(ps))
	out := make([]ReviewPerspective, 0, len(ps))
	for _, rp := range ps {
		name := strings.ToLower(strings.TrimSpace(rp.Name))
		if name == "" {
			c.errorf(CodeBadReviewPerspective, "", "spec.review.perspectives entry has an empty name")
			return
		}
		if seen[name] {
			c.errorf(CodeBadReviewPerspective, name, "duplicate review perspective %q", name)
			return
		}
		seen[name] = true
		names = append(names, name)
		if strings.TrimSpace(rp.Focus) != "" {
			focus[name] = rp.Focus
		}
		out = append(out, ReviewPerspective{Name: name, Focus: rp.Focus})
	}
	// The perspective rules live in pkg/perspectives (a leaf package) rather
	// than pkg/review: review imports pkg/config, config imports
	// pkg/stageengine and stageengine imports this package, so importing
	// review from here would close an import cycle.
	if _, err := perspectives.NewPerspectiveSet(names, focus); err != nil {
		c.errorf(CodeBadReviewPerspective, "", "spec.review.perspectives: %v", err)
		return
	}
	c.p.Review = Review{Perspectives: out}
}
