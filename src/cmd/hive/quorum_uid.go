package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"strconv"
)

// Quorum child uid isolation (#27635, problem 1 of #27251). Quorum runs in
// the hive container and parses untrusted input — Opus and DAVE frames from
// Discord, Discord gateway events — so on a hive with per-agent UID
// isolation it must not run as the hive uid: a defect in that path would
// hand the attacker hive's files under /data and the credentials hive holds.
// The entrypoint provisions the user the way it provisions the reviewer turn
// CLI's (dashboard.ReviewerTurnIdentity): a fixed identity in the UID map,
// no workspace and no token group, plus a private group nothing else holds
// that the runtime directory carries, so the child's secret files are
// readable by the Quorum user alone.
//
// This host reads the UID map itself rather than importing crux/agent (the
// Crux boundary, as reviewer_identity_uidmap.go does).

// quorumIdentity is the UID-map identity for the Quorum child. The OS user
// and its private group are both "hive-" + quorumIdentity, the prefix the
// entrypoint gives every per-agent user — the same naming hive-turn and
// hive-spek use, so no agent name an operator writes can collide with the
// Quorum user.
const quorumIdentity = "hive-quorum"

// Paths the entrypoint provisions for the Quorum child (#27635): the runtime
// directory hive writes the child's secret files into (dev-owned, group
// hive-hive-quorum, setgid, so files written into it land in that group and
// mode 0640 keeps them readable by the Quorum user alone) and the child's
// HOME. Both sit beside /var/run/hive, not inside it: the entrypoint keeps
// that directory 0700 for the hive uid because it holds the ttyd socket, so
// the Quorum user could not reach its token file there and exited on every
// start (#27808). Variables so tests can stage them.
var (
	quorumRuntimeDir = "/var/run/hive-quorum"
	quorumHomeDir    = "/var/run/hive-quorum-home"
)

// quorumUIDMapPaths are the UID maps the entrypoint writes, in the order the
// agent manager loads them (the durable /data copy first, then the runtime
// copy). A variable so tests can stage maps. No import of crux/agent (the
// Crux boundary ratchet), so the values mirror its PersistedUIDMapPath and UIDMapPath:
var quorumUIDMapPaths = []string{"/data/.hive/uid-map.json", "/var/run/hive/uid-map.json"}

// Resolution seams, replaced by tests.
var (
	quorumLookupUser  = user.Lookup
	quorumLookupGroup = user.LookupGroup
	quorumLookPath    = exec.LookPath
)

// quorumExecUser resolves the su-exec "user:group" spec the Quorum child
// runs as. No UID map at all means the deployment has no per-agent UID
// isolation: "" runs the child as the hive uid, exactly as before (#27635).
// A map that lacks the Quorum identity, or a missing user, private group or
// su-exec, is an error rather than a fallback to the hive uid — isolation is
// active, and Quorum parsing untrusted input with hive's credentials is what
// the isolation exists to prevent. A seam so tests can stage each outcome.
var quorumExecUser = resolveQuorumExecUser

func resolveQuorumExecUser() (string, error) {
	uid, err := quorumMappedUID()
	if err != nil || uid == 0 {
		// uid 0: no readable map, so no per-agent UID isolation; the child
		// runs as the hive uid as it always did.
		return "", err
	}
	name := "hive-" + quorumIdentity
	u, err := quorumLookupUser(name)
	if err != nil {
		return "", fmt.Errorf("per-agent UID isolation is active but the Quorum user %s has no passwd entry; restart hive so the entrypoint provisions it", name)
	}
	if passwdUID, err := strconv.Atoi(u.Uid); err != nil || passwdUID != uid {
		return "", fmt.Errorf("per-agent UID isolation is active but the Quorum user %s holds uid %s while the UID map holds %d; restart hive so the entrypoint re-provisions it", name, u.Uid, uid)
	}
	if _, err := quorumLookupGroup(name); err != nil {
		return "", fmt.Errorf("per-agent UID isolation is active but the Quorum group %s has no group entry; restart hive so the entrypoint provisions it", name)
	}
	if _, err := quorumLookPath("su-exec"); err != nil {
		return "", fmt.Errorf("su-exec unavailable to run the Quorum child as its own user: %w", err)
	}
	// user:group, not the bare user: su-exec would take the user's primary
	// group (the shared group every agent uid holds), and the secret files
	// are group-readable by the private group alone.
	return name + ":" + name, nil
}

// quorumMappedUID loads the first UID map that reads and parses, the way the
// agent manager picks one, and returns the uid the map gives the Quorum
// identity. 0 means no readable map (no isolation); an error means a map
// exists that names no uid for Quorum — fail closed, never fall back to the
// hive uid while isolation is active.
func quorumMappedUID() (int, error) {
	for _, p := range quorumUIDMapPaths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var m struct {
			Agents map[string]int `json:"agents"`
		}
		if err := json.Unmarshal(data, &m); err != nil {
			continue
		}
		uid := m.Agents[quorumIdentity]
		if uid <= 0 {
			return 0, fmt.Errorf("per-agent UID isolation is active but the identity %q has no UID; restart hive so the entrypoint provisions it", quorumIdentity)
		}
		return uid, nil
	}
	return 0, nil
}
