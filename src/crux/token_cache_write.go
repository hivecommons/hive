package crux

import (
	"fmt"
	"os"
)

// AgentTokenCacheCreatePerms is the mode WriteAgentTokenCache creates a
// missing per-agent token cache with: owner-only, so a cache the entrypoint
// did not pre-create never leaks a token to the group every agent shares.
const AgentTokenCacheCreatePerms os.FileMode = 0o600

// WriteAgentTokenCache writes token into the per-agent token cache at
// cachePath, in place, and reports whether the file was there before the
// write (existed) and whether it had the entrypoint's pre-created shape
// (preCreated; see AgentTokenCachePreCreated).
//
// Both token deliverers — pkg/github's in-process AppAuth and crux/hivecap's
// sidecar AppTokenWriter — write through this one function
// (hivecommons/hive#28606), so the delivery invariant is held in one place:
//
// The entrypoint pre-creates each cache as root, before the privilege drop,
// as dev:hive-<agent> 0640. The deliverer runs as dev without CAP_CHOWN, so
// the write MUST be in place: O_TRUNC on the existing inode, so a shorter
// token fully replaces a longer one while the inode keeps its owner, group
// and mode. A write-temp-then-rename would replace that inode with a fresh
// dev-owned one and silently lock the agent out of its token. The perm
// argument to OpenFile only applies when the file is missing.
//
// ownerOnly (shared-UID mode, which has no private agent group) chmods the
// file to AgentTokenCacheCreatePerms even if an earlier deployment
// pre-created it group-readable. The caller creates the directory.
func WriteAgentTokenCache(cachePath, token string, ownerOnly bool) (existed, preCreated bool, err error) {
	if info, statErr := os.Stat(cachePath); statErr == nil {
		existed = true
		preCreated = AgentTokenCachePreCreated(info)
	}
	f, err := os.OpenFile(cachePath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, AgentTokenCacheCreatePerms)
	if err != nil {
		return existed, preCreated, fmt.Errorf("opening agent token cache %s: %w", cachePath, err)
	}
	if ownerOnly {
		if err := f.Chmod(AgentTokenCacheCreatePerms); err != nil {
			_ = f.Close()
			return existed, preCreated, fmt.Errorf("securing shared-UID token cache %s: %w", cachePath, err)
		}
	}
	if _, err := f.WriteString(token); err != nil {
		_ = f.Close() // best-effort cleanup; the write error is what's returned
		return existed, preCreated, fmt.Errorf("writing agent token cache %s: %w", cachePath, err)
	}
	if err := f.Close(); err != nil {
		return existed, preCreated, fmt.Errorf("closing agent token cache %s: %w", cachePath, err)
	}
	return existed, preCreated, nil
}
