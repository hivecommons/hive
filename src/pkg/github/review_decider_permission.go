package github

import (
	"context"
	"strings"
	"sync"
	"time"
)

// Who a HUMAN DECISION NEEDED line may @-mention (hivecommons/hive#22716).
//
// Dashboard access is not repository access: on a hub-managed hive,
// dashboard.authorized_users lists people who run or support the hive but
// have no role in a managed project. A review addresses a decision only to a
// login that can act on the PR, so the planner keeps a decider only when
// GitHub reports write, maintain or admin on the PR's repository.

// reviewWriterTTL is how long one permission read answers for a login and
// repository. A collaborator change takes up to this long to show on a
// decision line; the read happens at most once per login and repo per TTL.
const reviewWriterTTL = time.Hour

type reviewWriterEntry struct {
	writer bool
	at     time.Time
}

// reviewWriterCache memoises ReviewRepoWriter answers. Zero value is ready.
type reviewWriterCache struct {
	m sync.Map // lower(owner/repo) + "\x00" + lower(login) -> reviewWriterEntry
}

// repoPermissionCanWrite reports whether a GitHub repository permission
// level lets its holder merge, close or label: write, maintain or admin.
func repoPermissionCanWrite(level string) bool {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "admin", "maintain", "write":
		return true
	}
	return false
}

// ReviewRepoWriter reports whether login holds write, maintain or admin
// permission on repo, and whether that is known. A failed read is unknown
// (false, false) and is not cached, so the next cycle asks again; callers
// treat unknown as not a writer and never @-mention on it.
func (c *Client) ReviewRepoWriter(ctx context.Context, repo, login string) (bool, bool) {
	login = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(login), "@"))
	if c == nil || c.client == nil || login == "" {
		return false, false
	}
	owner, name := c.splitRepo(strings.TrimSpace(repo))
	if owner == "" || name == "" {
		return false, false
	}
	key := strings.ToLower(owner+"/"+name) + "\x00" + strings.ToLower(login)
	if writer, known := c.reviewWriters.lookup(key); known {
		return writer, true
	}
	perm, _, err := c.client.Repositories.GetPermissionLevel(WithRESTCaller(ctx, "hive:review_decider_permission"), owner, name, login)
	if err != nil || perm == nil {
		return false, false
	}
	writer := repoPermissionCanWrite(perm.GetPermission()) || repoPermissionCanWrite(perm.GetRoleName())
	c.reviewWriters.m.Store(key, reviewWriterEntry{writer: writer, at: time.Now()})
	return writer, true
}

// KnownReviewRepoWriter reads the planner's permission cache without
// making a GitHub call from the activity monitor.
func (c *Client) KnownReviewRepoWriter(repo, login string) bool {
	owner, name := c.splitRepo(strings.TrimSpace(repo))
	key := strings.ToLower(owner+"/"+name) + "\x00" + strings.ToLower(strings.TrimSpace(login))
	writer, known := c.reviewWriters.lookup(key)
	return known && writer
}

func (cache *reviewWriterCache) lookup(key string) (bool, bool) {
	if v, ok := cache.m.Load(key); ok {
		if e := v.(reviewWriterEntry); time.Since(e.at) < reviewWriterTTL {
			return e.writer, true
		}
	}
	return false, false
}
