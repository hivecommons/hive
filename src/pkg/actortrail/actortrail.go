// Package actortrail turns the claim ledger's per-item actor trail into the
// one line the Activity Monitor and a consolidation PR show. It is a pure
// read model: it reads the entries the claim gate and the pipeline already
// wrote (pkg/claims) plus the existing role credit marker, and it never
// writes, approves or gates anything.
package actortrail

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/claims"
)

// Input is one row's raw material.
type Input struct {
	// Kind is "issue" or "pr".
	Kind string
	// Trail is the item's ledger actor trail, oldest first.
	Trail []claims.TrailEntry
	// Credits is the body's role credit list (github.ParseCreditMarker), the
	// fallback for items recorded before the trail existed.
	Credits []string
	// ChildCount is, on a PR row, the number of child issues it covers.
	ChildCount int
	// PRRef names the row's own pull request ("owner/repo#N"), used on a PR
	// row when no trail entry names it.
	PRRef string
}

// Pipeline is the rendered actor trail. Every field is display metadata.
type Pipeline struct {
	// Root is the root RFC a child was filed from ("owner/repo#N").
	Root string `json:"root,omitempty"`
	// Filer is the agent or process that filed the child.
	Filer string `json:"filer,omitempty"`
	// FilerRole is the role that filed it ("decomposer", "spektacular").
	FilerRole string `json:"filer_role,omitempty"`
	// Claimer is the holder the claim ledger names.
	Claimer string `json:"claimer,omitempty"`
	// Consolidator is the process that folded the children into one PR.
	Consolidator string `json:"consolidator,omitempty"`
	// PR is the pull request that consolidated or carries the item.
	PR string `json:"pr,omitempty"`
	// Children is how many child issues the PR covers.
	Children int `json:"children,omitempty"`
	// Note is the one sentence the row draws. Empty means the item is not
	// part of a Spek pipeline and must render exactly as it did before.
	Note string `json:"note"`
}

// Build derives the pipeline line from the ledger trail, falling back to the
// role credit marker for an item filed before the trail was recorded. It
// returns nil when there is no pipeline, so an ordinary item carries no
// object and its row is unchanged.
func Build(in Input) *Pipeline {
	p := &Pipeline{}
	var root string
	var sawFiled, sawConsolidated bool
	for _, e := range in.Trail {
		switch e.Stage {
		case claims.TrailStageFiled:
			sawFiled = true
			if p.Filer == "" {
				p.Filer, p.FilerRole = e.Actor, e.Role
			}
			if root == "" && e.Root > 0 {
				root = ref(e.RootRepo, e.Root)
			}
		case claims.TrailStageClaimed:
			if e.Actor != "" {
				p.Claimer = e.Actor
			}
		case claims.TrailStageConsolidated:
			sawConsolidated = true
			if p.Consolidator == "" {
				p.Consolidator = e.Actor
			}
			if p.PR == "" && e.PR > 0 {
				p.PR = ref(e.PRRepo, e.PR)
			}
			if p.Children == 0 && len(e.Children) > 0 {
				p.Children = len(e.Children)
			}
		case claims.TrailStageCarried:
			if p.PR == "" && e.PR > 0 {
				p.PR = ref(e.PRRepo, e.PR)
			}
		}
	}
	for _, credit := range in.Credits {
		role, who, _ := strings.Cut(strings.TrimSpace(credit), ":")
		switch role {
		case claims.TrailRoleDecomposer, claims.TrailRoleSpektacular:
			sawFiled = true
			if p.Filer == "" {
				p.Filer, p.FilerRole = who, role
			}
		case claims.TrailRoleConsolidator:
			sawConsolidated = true
			if p.Consolidator == "" {
				p.Consolidator = who
			}
		}
	}

	switch in.Kind {
	case "pr":
		if p.Children == 0 && in.ChildCount > 0 {
			p.Children = in.ChildCount
		}
		if p.PR == "" {
			p.PR = in.PRRef
		}
		// This PR is a consolidation only when the record or the marker says
		// so. An ordinary PR with linked issues stays ordinary.
		if sawConsolidated && p.Children > 0 {
			p.Note = consolidatedNote(p)
		}
	default:
		if root != "" {
			p.Root = root
			switch {
			case p.PR != "":
				p.Note = fmt.Sprintf("from RFC %s; consolidated into PR %s", root, p.PR)
			case sawFiled:
				p.Note = "from RFC " + root
			}
		}
	}
	if p.Note == "" {
		return nil
	}
	return p
}

// consolidatedNote is the consolidated-PR row sentence, e.g.
// "consolidated 6 child issues filed by decomposer scanner".
func consolidatedNote(p *Pipeline) string {
	noun := "child issues"
	if p.Children == 1 {
		noun = "child issue"
	}
	role := p.FilerRole
	if role == "" {
		role = claims.TrailRoleDecomposer
	}
	note := fmt.Sprintf("consolidated %d %s filed by %s", p.Children, noun, role)
	if p.Filer != "" {
		note += " " + p.Filer
	}
	return note
}

// ref renders "owner/repo#N"; a missing repo still yields a readable "#N".
func ref(repo string, number int) string {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return "#" + strconv.Itoa(number)
	}
	return repo + "#" + strconv.Itoa(number)
}
