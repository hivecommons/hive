package agent

import (
	"context"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/hivecommons/hive/crux"
)

// Runtime OS identity for agents added after boot (#21602).
//
// On a UID-isolated install the entrypoint gives every agent it sees at boot
// a Unix user hive-<name> at its mapped UID, a private group hive-<name> that
// only that user is in, and a token cache owned dev:hive-<name> mode 0640.
// The hive process runs as dev after the privilege drop and cannot do any of
// that itself, so an agent imported or enabled at runtime used to launch as a
// bare <uid>:<gid> with a dev-only 0600 token cache it could not read.
//
// Before launch the manager now checks that identity. When it is missing it
// provisions it through the same root su-exec helper the hive already uses for
// session sandboxes (usersession_priv.go), running exactly the steps the
// entrypoint runs at boot. If that still leaves the identity incomplete, the
// launch fails closed with an error that says to restart the hive container,
// instead of starting an agent that cannot read its token. No token file is
// ever made readable beyond the agent's private group.

// agentIdentityTimeout bounds the root provisioning call.
const agentIdentityTimeout = 30 * time.Second

// agentIdentityNameRe bounds the names handed to the root provisioning script.
// Agent names become part of a user and group name, so only the characters
// useradd accepts there are allowed.
var agentIdentityNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,26}$`)

// agentIdentityReservedNames would map to a hive-<name> user or group the
// image already owns: hive-launch gates the setuid-root su-exec helper and
// hive-transcribe isolates the audio decoder (see the Dockerfile). Keep in
// sync with reservedAgentNames in src/pkg/config, which this module cannot
// import.
var agentIdentityReservedNames = []string{"launch", "transcribe"}

// Seams for tests: the root runner, the token cache dir and the probe.
var (
	agentIdentityPrivRun  privRunFunc = execUserSessionPriv
	agentIdentityCacheDir             = crux.DefaultAgentTokenCacheDir
	agentIdentityProbe                = probeAgentIdentity
)

// agentIdentityProvisionScript runs as root and mirrors the entrypoint's
// per-agent loop (hive_ensure_agent_user, the hive-<name> group, and the
// token cache pre-creation). Unlike the boot path it never deletes or renumbers
// an existing user: a UID or name that already belongs to someone else is an
// error, so the launch fails closed rather than touching another identity.
// An existing hive-<name> group is adopted only if it is private to this agent:
// no other member and no other account's primary group.
//
// $1 agent name, $2 agent uid, $3 owner uid for the cache (the hive's own),
// $4 token cache path.
const agentIdentityProvisionScript = `set -eu
name="$1"; uid="$2"; owner="$3"; cache="$4"
u="hive-$name"
holder="$(getent passwd "$uid" | cut -d: -f1 || true)"
if [ -n "$holder" ] && [ "$holder" != "$u" ]; then
  echo "uid $uid already belongs to $holder" >&2; exit 1
fi
if entry="$(getent group "$u")"; then
  gid="$(printf '%s\n' "$entry" | cut -d: -f3)"
  members="$(printf '%s\n' "$entry" | cut -d: -f4)"
  if [ -n "$members" ] && [ "$members" != "$u" ]; then
    echo "group $u is not private: members $members" >&2; exit 1
  fi
  accounts="$(getent passwd)"
  others="$(printf '%s\n' "$accounts" | awk -F: -v g="$gid" -v u="$u" '$4 == g && $1 != u {print $1}')"
  if [ -n "$others" ]; then
    echo "group $u is the primary group of $others" >&2; exit 1
  fi
fi
if id -u "$u" >/dev/null 2>&1; then
  cur="$(id -u "$u")"
  if [ "$cur" != "$uid" ]; then echo "$u exists with uid $cur, want $uid" >&2; exit 1; fi
else
  useradd --system -u "$uid" -g node -d /data/home -M -s /bin/bash "$u"
fi
getent group "$u" >/dev/null 2>&1 || groupadd --system "$u"
usermod -aG "$u" "$u"
if [ -L "$cache" ]; then echo "refusing symlinked token cache $cache" >&2; exit 1; fi
touch "$cache"
chown -h "$owner:$u" "$cache"
chmod 640 "$cache"
`

// agentIdentityRequired reports whether agent runs under the entrypoint's UID
// isolation contract, the only mode in which hive-<name> identities exist.
func (m *Manager) agentIdentityRequired(agent *AgentProcess) bool {
	if m.uidMap == nil || agent.UID <= 0 {
		return false
	}
	markerDir, revision, _ := m.uidMap.IsolationContract(agent.Name)
	return markerDir != "" && revision != ""
}

// ensureAgentIdentity makes sure agent's OS identity and token cache exist
// before it launches, provisioning them when they are missing, and returns an
// error (so the launch does not happen) when they still are not right.
func (m *Manager) ensureAgentIdentity(ctx context.Context, agent *AgentProcess) error {
	if !m.agentIdentityRequired(agent) {
		return nil
	}
	// Checked before the probe: a reserved name's hive-<name> user that
	// already looks complete must not launch either.
	if slices.Contains(agentIdentityReservedNames, agent.Name) {
		return fmt.Errorf("agent %s cannot launch: the name is reserved because hive-%s is a system user or group of the image; rename the agent", agent.Name, agent.Name)
	}
	cachePath := crux.AgentTokenCachePath(agentIdentityCacheDir, agent.Name)
	owner := os.Getuid()
	probeErr := agentIdentityProbe(agent.Name, agent.UID, owner, cachePath)
	if probeErr == nil {
		return nil
	}
	if !agentIdentityNameRe.MatchString(agent.Name) {
		return fmt.Errorf("agent %s has no OS identity (%v) and its name cannot be provisioned at runtime; restart the hive container so the entrypoint provisions it before launch: %w", agent.Name, probeErr, crux.ErrAgentIdentityUnprovisioned)
	}
	m.logger.Info("provisioning OS identity for agent added at runtime",
		"agent", agent.Name, "uid", agent.UID, "reason", probeErr.Error())
	pctx, cancel := context.WithTimeout(ctx, agentIdentityTimeout)
	defer cancel()
	out, runErr := agentIdentityPrivRun(pctx, userSessionRootSpec, nil,
		"sh", "-c", agentIdentityProvisionScript, "sh",
		agent.Name, strconv.Itoa(agent.UID), strconv.Itoa(owner), cachePath)
	if err := agentIdentityProbe(agent.Name, agent.UID, owner, cachePath); err != nil {
		detail := err.Error()
		if runErr != nil {
			detail = outputErr("provisioning failed", runErr, out).Error() + "; " + detail
		}
		return fmt.Errorf("agent %s cannot launch: its OS user, private group or token cache is missing and runtime provisioning did not complete (%s); restart the hive container so the entrypoint provisions it before launch: %w", agent.Name, detail, crux.ErrAgentIdentityUnprovisioned)
	}
	m.logger.Info("provisioned OS identity for agent added at runtime",
		"agent", agent.Name, "uid", agent.UID, "user", "hive-"+agent.Name, "token_cache", cachePath)
	return nil
}

// probeAgentIdentity checks the identity the entrypoint creates at boot:
// hive-<name> at uid, a hive-<name> group with that user in it, and a regular
// token cache file owned owner:hive-<name> with mode 0640.
func probeAgentIdentity(name string, uid, owner int, cachePath string) error {
	userName := "hive-" + name
	u, err := user.Lookup(userName)
	if err != nil {
		return fmt.Errorf("user %s: %w", userName, err)
	}
	if u.Uid != strconv.Itoa(uid) {
		return fmt.Errorf("user %s has uid %s, want %d", userName, u.Uid, uid)
	}
	g, err := user.LookupGroup(userName)
	if err != nil {
		return fmt.Errorf("group %s: %w", userName, err)
	}
	gids, err := u.GroupIds()
	if err != nil {
		return fmt.Errorf("groups of %s: %w", userName, err)
	}
	if !slices.Contains(gids, g.Gid) {
		return fmt.Errorf("user %s is not in group %s", userName, userName)
	}
	fi, err := os.Lstat(cachePath)
	if err != nil {
		return fmt.Errorf("token cache %s: %w", filepath.Base(cachePath), err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.Mode().IsRegular() || !ok {
		return fmt.Errorf("token cache %s is not a regular file", filepath.Base(cachePath))
	}
	if int(st.Uid) != owner || strconv.Itoa(int(st.Gid)) != g.Gid || fi.Mode().Perm() != 0o640 {
		return fmt.Errorf("token cache %s is %d:%d %#o, want %d:%s 0640",
			filepath.Base(cachePath), st.Uid, st.Gid, fi.Mode().Perm(), owner, g.Gid)
	}
	return nil
}

// ensureAgentIdentityForStart is Start's identity gate (#21602): an agent
// added at runtime has no hive-<name> user, private group or readable token
// cache until something provisions them. Do it now, or refuse the launch
// rather than start an agent that cannot read its token.
func (m *Manager) ensureAgentIdentityForStart(ctx context.Context, name string, agent *AgentProcess) error {
	err := m.ensureAgentIdentity(ctx, agent)
	if err != nil {
		m.logger.Error("agent launch refused: OS identity not provisioned", "agent", name, "uid", agent.UID, "error", err)
		m.audit(AuditAgentStartFailed, name, auditFields(
			"outcome", "failure",
			"backend", agent.effectiveBackend(),
			"model", agent.effectiveModel(),
			"error", err.Error(),
			"stage", "agent_identity",
		))
	}
	return err
}
