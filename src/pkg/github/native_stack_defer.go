package github

import (
	"fmt"
	"strings"
)

// DeferNativeStackLayers sends a red native-stack layer's failure to the
// lowest red layer of its stack (hivecommons/hive#22615). GitHub runs every
// layer's checks against the stack base, so a layer inherits the code of
// every layer below it: when a lower layer is red, the upper layer's red is
// most likely the same failure, and fixing it there would push the same fix
// twice into one stack (or rebase a layer GitHub owns). The deferred layer
// leaves PRs.Items / PRs.Held — so no fix-pr, repair kick or CI re-run — and
// is listed in the work view's "carried" bucket as waiting on the lower
// layer. It returns on the next pass once the lower layer is green or
// merged. Call it after EnrichCIStatus; it reads only the CI status that
// enrichment filled in and makes no API call.
//
// It returns how many layers it deferred.
func (c *Client) DeferNativeStackLayers(result *ActionableResult) int {
	if c == nil || result == nil {
		return 0
	}
	type layer struct {
		pr  *PullRequest
		red bool
	}
	// repo|stack -> position -> layer
	stacks := map[string]map[int]layer{}
	note := func(list []PullRequest) {
		for i := range list {
			pr := &list[i]
			if pr.NativeStack == nil || pr.NativeStack.Stack == 0 {
				continue
			}
			key := fmt.Sprintf("%s|%d", strings.ToLower(pr.Repo), pr.NativeStack.Stack)
			if stacks[key] == nil {
				stacks[key] = map[int]layer{}
			}
			stacks[key][pr.NativeStack.OpenPosition] = layer{pr: pr, red: nativeLayerRed(*pr)}
		}
	}
	note(result.PRs.Items)
	note(result.PRs.Held)
	deferTo := map[string]int{}
	for _, layers := range stacks {
		lowestRed, lowestPR := 0, 0
		for pos, l := range layers {
			if l.red && (lowestRed == 0 || pos < lowestRed) {
				lowestRed, lowestPR = pos, l.pr.Number
			}
		}
		if lowestRed == 0 {
			continue
		}
		for pos, l := range layers {
			if l.red && pos > lowestRed {
				deferTo[fmt.Sprintf("%s#%d", strings.ToLower(l.pr.Repo), l.pr.Number)] = lowestPR
			}
		}
	}
	if len(deferTo) == 0 {
		return 0
	}
	deferred := 0
	filter := func(list []PullRequest, actionable bool) []PullRequest {
		kept := list[:0:0]
		for _, pr := range list {
			lower, ok := deferTo[fmt.Sprintf("%s#%d", strings.ToLower(pr.Repo), pr.Number)]
			if !ok {
				kept = append(kept, pr)
				continue
			}
			deferred++
			result.addWorkPR(pr.Repo, nativeLayerWorkPR(pr, lower))
			if actionable && result.WorkBreakdownByRepo != nil {
				if b, ok := result.WorkBreakdownByRepo[pr.Repo]; ok {
					b.PRs.Actionable = max(0, b.PRs.Actionable-1)
					b.PRs.Carried++
					result.WorkBreakdownByRepo[pr.Repo] = b
				}
			}
			if c.logger != nil {
				c.logger.Info("native stack: red layer deferred to the lowest red layer",
					"repo", pr.Repo, "pr", pr.Number, "stack", pr.NativeStack.Stack, "position", pr.NativeStack.OpenPosition, "lowest_red", lower)
			}
		}
		return kept
	}
	result.PRs.Items = filter(result.PRs.Items, true)
	result.PRs.Held = filter(result.PRs.Held, false)
	return deferred
}

// nativeLayerRed is the fix loop's own "red" test: a failing required check
// whose checks are no longer running.
func nativeLayerRed(pr PullRequest) bool {
	return pr.HasFailingRequiredCheck() && !pr.CIChecksRunning
}

func nativeLayerWorkPR(pr PullRequest, lower int) RepoWorkPR {
	stack := *pr.NativeStack
	return RepoWorkPR{
		Repo:             pr.Repo,
		Number:           pr.Number,
		Title:            pr.Title,
		Author:           pr.Author,
		Labels:           append([]string(nil), pr.Labels...),
		Draft:            pr.Draft,
		AppAuthored:      pr.AppAuthored,
		HiveAttributed:   pr.HiveAttributed,
		WorkflowOpened:   pr.WorkflowOpened,
		CreatedAt:        pr.CreatedAt,
		UpdatedAt:        pr.UpdatedAt,
		URL:              pr.URL,
		BaseRef:          pr.BaseRef,
		HeadSHA:          pr.HeadSHA,
		Bucket:           workBucketPRCarried,
		Reason:           fmt.Sprintf("%s: waiting on #%d, the lowest red layer", stack.Label(), lower),
		ReferencedIssues: pr.ReferencedIssues,
		CarriedIn:        lower,
		NativeStack:      &stack,
		Credits:          append([]string(nil), pr.Credits...),
	}
}
