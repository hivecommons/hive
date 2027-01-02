package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Author-kind classification for the tracker's rows, extracted from
// stage_tracker.go for the go-file-size ratchet: that file sat at its
// baseline and v6 grew it past it (hivecommons/hive#29448 on top of
// hivecommons/hive#29479), so the classifiers live here now. They answer one
// question — who produced an item, and on what evidence — for every row
// builder that needs it.

// Author kinds, mirrored by value from pkg/authorkind (hivecommons/hive#12573)
// so this package works whether or not that package has landed.
const (
	authorKindHuman    = "human"
	authorKindClanker  = "clanker"
	authorKindHive     = "hive"
	authorKindLabelPfx = "author/"
	authorKindSrcLabel = "label"
	authorKindSrcInfer = "inferred"
	// authorKindSrcRelay is trusted relay evidence from the audit trail. It
	// outranks a stale author/hive label and the App login on task-token PRs.
	authorKindSrcRelay = "relay"
	// authorKindSrcRegistry: the author has a contributor-hub profile on
	// this hive, so its connected clanker pushed the item (authorkind rule
	// "registry", the same one the stage engine applies).
	authorKindSrcRegistry = "registry"
	botLoginSuffix        = "[bot]"
)

// stageTrackerRegistryAuthorKind overlays the contributor-hub registry on
// an inferred author kind, mirroring pkg/authorkind's registry rule
// (RelayKnown → Clanker) so the tracker row and its claimant agree with the stage
// engine's own classification (hivecommons/hive#16015). An author/<kind>
// label and a hive (App-authored) verdict are stronger and stand; a
// registered contributor's login otherwise reads clanker, source registry.
func stageTrackerRegistryAuthorKind(kind, source, author string, isClankerOwner func(string) bool) (string, string) {
	if source == authorKindSrcLabel || kind == authorKindHive || isClankerOwner == nil {
		return kind, source
	}
	if author = strings.TrimSpace(author); author == "" || !isClankerOwner(author) {
		return kind, source
	}
	return authorKindClanker, authorKindSrcRegistry
}

// stageTrackerAuthorKind classifies relay evidence first, then an explicit
// author/<kind> label, else from the hive markers the snapshot kept.
func stageTrackerAuthorKind(labels []string, author string, appAuthored, hiveAttributed, relayPushed bool) (kind, source string) {
	if relayPushed {
		return authorKindClanker, authorKindSrcRelay
	}
	for _, l := range labels {
		switch strings.ToLower(strings.TrimSpace(l)) {
		case authorKindLabelPfx + authorKindHive:
			return authorKindHive, authorKindSrcLabel
		case authorKindLabelPfx + authorKindClanker:
			if kind != authorKindHive {
				kind = authorKindClanker
			}
		case authorKindLabelPfx + authorKindHuman:
			if kind == "" {
				kind = authorKindHuman
			}
		}
	}
	if kind != "" {
		return kind, authorKindSrcLabel
	}
	switch {
	case appAuthored:
		return authorKindHive, authorKindSrcInfer
	case hiveAttributed:
		return authorKindClanker, authorKindSrcInfer
	}
	for _, l := range labels {
		if strings.HasPrefix(strings.ToLower(l), "agent/") {
			return authorKindHive, authorKindSrcInfer
		}
	}
	if strings.HasSuffix(strings.ToLower(strings.TrimSpace(author)), botLoginSuffix) {
		return "", ""
	}
	if strings.TrimSpace(author) == "" {
		return "", ""
	}
	return authorKindHuman, authorKindSrcInfer
}

func stageTrackerRelayPushed(pr github.PullRequest) bool {
	return pr.AppAuthored && github.OpenPRAuthorLookup("").Author(pr.Repo, pr.Number, pr.CreatedAt).RelayPushed()
}

// stageTrackerTier is the author/<tier> admission label without its prefix.
func stageTrackerTier(labels []string) string {
	for _, l := range labels {
		lower := strings.ToLower(strings.TrimSpace(l))
		rest, ok := strings.CutPrefix(lower, stagelabels.AuthorPrefix)
		if !ok {
			continue
		}
		switch rest {
		case "trusted", "contributor", "newcomer", "untrusted":
			return rest
		}
	}
	return ""
}
