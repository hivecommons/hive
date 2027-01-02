package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/hivecommons/hive/pkg/github"
)

// splitMergeRepo splits a repo into owner and name at the LAST "/", so a
// nested forge path ("group/sub/repo") keeps its whole namespace as the owner
// and never collapses onto another owner's same-named repo. A bare name takes
// org as its owner; with no org the owner stays "" (unresolved). ok is false
// for a spelling with an empty name or an empty owner segment.
func splitMergeRepo(repo, org string) (owner, name string, ok bool) {
	repo = strings.TrimSpace(repo)
	i := strings.LastIndex(repo, "/")
	if i < 0 {
		return strings.TrimSpace(org), repo, repo != ""
	}
	owner, name = repo[:i], repo[i+1:]
	if owner == "" || name == "" || strings.HasPrefix(owner, "/") || strings.HasSuffix(owner, "/") || strings.Contains(owner, "//") {
		return "", "", false
	}
	return owner, name, true
}

// mergeTargetEligibleIn is mergeTargetEligible bound to the repository OWNER
// (#29553, CWE-863): the authorization key is the full owner/repo plus the
// number and the head SHA, so an eligible entry in one owner can never
// satisfy a request naming another owner's same-named repo. It returns a
// denial reason an operator can read when it refuses.
//
// Resolution: a qualified request ("owner/repo", or a nested forge path) must
// match an entry with the same owner, case-insensitively. A bare request
// ("repo") resolves against org, the hive's own organization, so both request
// forms keep landing the hive's own PRs. With no org to resolve against, a
// bare request is authorized only when exactly one owner's entry carries that
// name and number; two owners colliding on the bare name fail closed as
// ambiguous. Bare entries in the list are qualified with org the same way.
func mergeTargetEligibleIn(org, repo string, number int, expectSHA string) (bool, string) {
	data, err := os.ReadFile(mergeEligiblePath)
	if err != nil {
		return false, "merge-eligible list unreadable" // fail closed: no list ⇒ nothing is eligible
	}
	var payload struct {
		Items []struct {
			Number  int    `json:"number"`
			Repo    string `json:"repo"`
			HeadSHA string `json:"head_sha"`
		} `json:"merge_eligible"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return false, "merge-eligible list unparseable" // fail closed: unparseable list ⇒ deny
	}
	wantOwner, wantName, ok := splitMergeRepo(repo, org)
	if !ok {
		return false, fmt.Sprintf("repo %q does not resolve to an owner/repo", repo)
	}
	wantSHA := strings.TrimSpace(expectSHA)
	matched := -1
	for i, it := range payload.Items {
		if it.Number != number {
			continue
		}
		owner, name, ok := splitMergeRepo(it.Repo, org)
		if !ok || !strings.EqualFold(name, wantName) {
			continue
		}
		if wantOwner != "" {
			if strings.EqualFold(owner, wantOwner) {
				matched = i
				break
			}
			continue
		}
		// Bare request with no hive org: only an unambiguous owner resolves.
		if matched >= 0 && !strings.EqualFold(splitOwner(payload.Items[matched].Repo, org), owner) {
			return false, fmt.Sprintf("bare repo %q matches eligible entries in more than one owner and no hive org is configured to resolve it", repo)
		}
		if matched < 0 {
			matched = i
		}
	}
	if matched < 0 {
		if wantOwner == "" {
			return false, "not listed"
		}
		return false, fmt.Sprintf("not listed for owner %q", wantOwner)
	}
	// M4: bind authorization to the governor-observed head. An empty stored
	// SHA cannot be proven to match, so it fails closed rather than
	// authorizing an unpinned head.
	stored := strings.TrimSpace(payload.Items[matched].HeadSHA)
	if stored == "" || stored != wantSHA {
		return false, "listed at a different head"
	}
	return true, ""
}

// splitOwner is splitMergeRepo's owner alone.
func splitOwner(repo, org string) string {
	owner, _, _ := splitMergeRepo(repo, org)
	return owner
}

// bindMergeAuthzForOrg is bindMergeAuthz with the hive's org, against which a
// bare request repo is resolved before the owner-bound eligible-list match
// (#29553). org is read on every request so a config reload takes effect; nil
// or "" leaves bare requests to the unambiguous-owner rule.
func bindMergeAuthzForOrg(inner func(agent string, fileUID int, repo string) error, org func() string) github.MergeRequestAuthorizer {
	return func(agent string, fileUID int, repo string, number int, expectSHA string) error {
		if err := inner(agent, fileUID, repo); err != nil {
			return err
		}
		// (a) Require a pinned head SHA. An empty expectSHA means "merge whatever
		// HEAD is now", which is the TOCTOU hole: a PR that was eligible when the
		// governor last looked could have had a malicious commit pushed since.
		// MergePR passes expectSHA as the required head SHA, so a moved head fails
		// cleanly — but only if we insist it is set.
		if strings.TrimSpace(expectSHA) == "" {
			return fmt.Errorf("merge target %s#%d has no expected head SHA — refusing to merge an unpinned head (TOCTOU guard)", repo, number)
		}
		// (b) Require the target to be in the governor's current merge-eligible
		// list AT the expected head SHA. This binds authorization to a PR the
		// hive actually deemed landable this cycle, at the exact commit it
		// reviewed, so an injected agent cannot request landing an arbitrary
		// reachable PR (e.g. its own) whose required checks happen to pass, nor
		// land an eligible PR at a head that moved after review (M4, CWE-367).
		// Read fresh + fail closed (see mergeTargetEligible).
		// The key is the full owner/repo: a bare request resolves against the
		// hive's org, and an eligible entry never authorizes a same-named repo
		// in another owner (#29553).
		hiveOrg := ""
		if org != nil {
			hiveOrg = org()
		}
		if ok, reason := mergeTargetEligibleIn(hiveOrg, repo, number, expectSHA); !ok {
			return fmt.Errorf("merge target %s#%d is not in the current merge-eligible list at head %s (%s) — only governor-approved PRs may be landed via the merge relay, and only at the reviewed head SHA", repo, number, expectSHA, reason)
		}
		return nil
	}
}

// hiveOrg is the hive's own organization, read fresh from the live config,
// against which the merge relay resolves a bare request repo (#29553).
func (b *boot) hiveOrg() string {
	if b == nil || b.cfg == nil {
		return ""
	}
	return strings.TrimSpace(b.cfg.Project.Org)
}
