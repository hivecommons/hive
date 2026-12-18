package github

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// The GitHub reads behind stacked-PR detection (stacked_prs.go,
// hivecommons/hive#22615): the native-stack feature probe, the batched
// commit / native-stack query and the head-containment check.

// stackHasLayerShape reports whether some open PR targets another open
// PR's head branch: the only shape a native stack can have, so a repo
// without it never pays for the native-stack lookup.
func stackHasLayerShape(cands []stackCandidate) bool {
	heads := map[string]bool{}
	for _, k := range cands {
		if k.HeadRef != "" {
			heads[k.HeadRef] = true
		}
	}
	for _, k := range cands {
		if heads[k.BaseRef] {
			return true
		}
	}
	return false
}

// stackCommitsMissing reports whether some open non-draft head has no
// cached commit set.
func (c *Client) stackCommitsMissing(cands []stackCandidate) bool {
	c.stacked.mu.Lock()
	defer c.stacked.mu.Unlock()
	for _, k := range cands {
		if k.Draft || k.HeadSHA == "" {
			continue
		}
		if _, ok := c.stacked.commits[strings.ToLower(k.HeadSHA)]; !ok {
			return true
		}
	}
	return false
}

const nativeStackProbeQuery = `{__type(name:"PullRequest"){fields{name}}}`

// nativeStacksSupported feature-detects PullRequest.stackEntry once (a
// failed probe is retried after an hour). A GitHub without it — GHES, or
// before the preview — runs the fallback detection only.
func (c *Client) nativeStacksSupported(ctx context.Context) bool {
	c.stacked.mu.Lock()
	known, at := c.stacked.nativeSupport, c.stacked.nativeCheckedAt
	c.stacked.mu.Unlock()
	if known == 1 {
		return true
	}
	if known == -1 || (!at.IsZero() && time.Since(at) < time.Hour) {
		return false
	}
	var out struct {
		Type *struct {
			Fields []struct {
				Name string `json:"name"`
			} `json:"fields"`
		} `json:"__type"`
	}
	err := c.graphQL(WithRESTCaller(ctx, "hive:stacked_prs"), nativeStackProbeQuery, nil, &out)
	support := 0
	if err == nil {
		support = -1
		if out.Type != nil {
			for _, f := range out.Type.Fields {
				if f.Name == "stackEntry" {
					support = 1
					break
				}
			}
		}
	}
	c.stacked.mu.Lock()
	c.stacked.nativeSupport, c.stacked.nativeCheckedAt = support, time.Now()
	c.stacked.mu.Unlock()
	return support == 1
}

// NativeStacksSupported is nativeStacksSupported for callers outside the
// package: active stacking (governor.stacked_prs.mode, hivecommons/hive#22846)
// opens a new native-stack layer only when the GitHub serving the hive
// exposes PullRequest.stackEntry, and holds the work as before otherwise.
// The answer is cached, so a call costs nothing after the first probe.
func (c *Client) NativeStacksSupported(ctx context.Context) bool {
	if c == nil {
		return false
	}
	return c.nativeStacksSupported(ctx)
}

const stackGraphQueryFmt = `query($owner:String!,$name:String!,$cursor:String){
  repository(owner:$owner,name:$name){
    pullRequests(states:OPEN,first:50,after:$cursor){
      pageInfo{hasNextPage endCursor}
      nodes{number headRefOid commits(last:100){totalCount nodes{commit{oid}}}%s}
    }
  }
}`

const stackGraphNativeFields = ` stackEntry{position stack{number size baseRefName entries(first:50){nodes{position pullRequest{number state}}}}}`

type stackGraphResponse struct {
	Repository struct {
		PullRequests struct {
			PageInfo struct {
				HasNextPage bool   `json:"hasNextPage"`
				EndCursor   string `json:"endCursor"`
			} `json:"pageInfo"`
			Nodes []struct {
				Number     int    `json:"number"`
				HeadRefOid string `json:"headRefOid"`
				Commits    struct {
					TotalCount int `json:"totalCount"`
					Nodes      []struct {
						Commit struct {
							OID string `json:"oid"`
						} `json:"commit"`
					} `json:"nodes"`
				} `json:"commits"`
				StackEntry *struct {
					Position int `json:"position"`
					Stack    *struct {
						Number      int    `json:"number"`
						Size        int    `json:"size"`
						BaseRefName string `json:"baseRefName"`
						Entries     struct {
							Nodes []struct {
								Position    int `json:"position"`
								PullRequest *struct {
									Number int    `json:"number"`
									State  string `json:"state"`
								} `json:"pullRequest"`
							} `json:"nodes"`
						} `json:"entries"`
					} `json:"stack"`
				} `json:"stackEntry"`
			} `json:"nodes"`
		} `json:"pullRequests"`
	} `json:"repository"`
}

// fetchStackGraph reads every open PR's own commits (into the head-keyed
// commit cache) and, when native is set, its native-stack membership, with
// one paginated GraphQL query. A failed page leaves what it could not read
// unknown: those PRs are treated as standalone this pass.
func (c *Client) fetchStackGraph(ctx context.Context, owner, name string, native bool) map[int]NativeStackEntry {
	ctx = WithRESTCaller(ctx, "hive:stacked_prs")
	extra := ""
	if native {
		extra = stackGraphNativeFields
	}
	query := fmt.Sprintf(stackGraphQueryFmt, extra)
	var entries map[int]NativeStackEntry
	var cursor string
	for page := 0; page < 20; page++ {
		vars := map[string]any{"owner": owner, "name": name}
		if cursor != "" {
			vars["cursor"] = cursor
		}
		var out stackGraphResponse
		if err := c.graphQL(ctx, query, vars, &out); err != nil {
			if c.logger != nil {
				c.logger.Warn("stacked PRs: commit lookup failed; treating PRs as standalone this pass", slog.String("repo", owner+"/"+name), slog.String("error", err.Error()))
			}
			return entries
		}
		c.stacked.mu.Lock()
		if c.stacked.commits == nil || len(c.stacked.commits) > stackCacheMax {
			c.stacked.commits = map[string]stackCommitSet{}
		}
		for _, n := range out.Repository.PullRequests.Nodes {
			if e := n.StackEntry; e != nil && e.Stack != nil && e.Stack.Number > 0 {
				if entries == nil {
					entries = map[int]NativeStackEntry{}
				}
				entry := NativeStackEntry{Stack: e.Stack.Number, Position: e.Position, Size: e.Stack.Size, Trunk: e.Stack.BaseRefName, OpenPosition: 1, OpenSize: 1}
				if len(e.Stack.Entries.Nodes) > 0 {
					entry.OpenSize = 0
					for _, en := range e.Stack.Entries.Nodes {
						if en.PullRequest == nil || !strings.EqualFold(en.PullRequest.State, "OPEN") {
							continue
						}
						entry.OpenSize++
						if en.Position < e.Position {
							entry.OpenPosition++
						}
					}
					entry.OpenSize = max(entry.OpenSize, entry.OpenPosition)
				} else {
					// No entry list: fall back to GitHub's raw position.
					entry.OpenPosition, entry.OpenSize = e.Position, e.Stack.Size
				}
				entries[n.Number] = entry
			}
			if n.HeadRefOid == "" {
				continue
			}
			set := stackCommitSet{oids: map[string]bool{}, total: n.Commits.TotalCount}
			for _, cn := range n.Commits.Nodes {
				set.oids[strings.ToLower(cn.Commit.OID)] = true
			}
			set.truncated = n.Commits.TotalCount > len(n.Commits.Nodes)
			c.stacked.commits[strings.ToLower(n.HeadRefOid)] = set
		}
		c.stacked.mu.Unlock()
		pi := out.Repository.PullRequests.PageInfo
		if !pi.HasNextPage || pi.EndCursor == "" {
			return entries
		}
		cursor = pi.EndCursor
	}
	return entries
}

// stackContains answers whether stack s's own commits include k's head,
// from the pair cache, then the commit cache, then (for a stack whose
// commits the batched query truncated) one compare call within budget.
func (c *Client) stackContains(ctx context.Context, owner, name string, s, k stackCandidate, budget *int) bool {
	sh, kh := strings.ToLower(s.HeadSHA), strings.ToLower(k.HeadSHA)
	pairKey := sh + ".." + kh
	c.stacked.mu.Lock()
	if v, ok := c.stacked.pairs[pairKey]; ok {
		c.stacked.mu.Unlock()
		return v
	}
	sset, sok := c.stacked.commits[sh]
	kset, kok := c.stacked.commits[kh]
	c.stacked.mu.Unlock()
	if !sok {
		return false
	}
	if kok && kset.total == 0 {
		// The constituent has no commits of its own: nothing to carry.
		c.storeStackPair(pairKey, false)
		return false
	}
	if sset.oids[kh] {
		c.storeStackPair(pairKey, true)
		return true
	}
	if !sset.truncated {
		c.storeStackPair(pairKey, false)
		return false
	}
	if *budget <= 0 || c.client == nil {
		return false
	}
	*budget--
	// compare k...s: s contains k when k has nothing s lacks.
	cmp, _, err := c.client.Repositories.CompareCommits(WithRESTCaller(ctx, "hive:stacked_prs"), owner, name, k.HeadSHA, s.HeadSHA, &gh.ListOptions{PerPage: 1})
	if err != nil {
		if c.logger != nil {
			c.logger.Debug("stacked PRs: compare failed", slog.String("repo", owner+"/"+name), slog.Int("stack", s.Number), slog.Int("pr", k.Number), slog.String("error", err.Error()))
		}
		return false
	}
	in := cmp.GetBehindBy() == 0 && cmp.GetAheadBy() > 0
	c.storeStackPair(pairKey, in)
	return in
}

func (c *Client) storeStackPair(key string, v bool) {
	c.stacked.mu.Lock()
	defer c.stacked.mu.Unlock()
	if c.stacked.pairs == nil || len(c.stacked.pairs) > stackCacheMax {
		c.stacked.pairs = map[string]bool{}
	}
	c.stacked.pairs[key] = v
}
