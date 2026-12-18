package proxy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Key persistence for the sandbox read relay (#24623). Per-kick keys live in
// memory, so a hive restart used to revoke every running Job's key and every
// mid-run gh or git read failed with 407. The relay now records, for each live
// key, only its sha256 digest with the kick's agent name and repository scope,
// in a 0600 file on the data volume. The key itself is never written, so the
// file cannot be replayed as a credential. Records expire after
// sandboxReadKeyMaxAge, which bounds a key whose release was lost to a crash.
const (
	sandboxReadKeyMaxAge   = 12 * time.Hour
	sandboxReadKeyFileMode = 0o600
	sandboxReadKeyDirMode  = 0o700
)

type sandboxReadKeyRecord struct {
	Agent   string    `json:"agent"`
	Scoped  bool      `json:"scoped"`
	Scope   []string  `json:"scope,omitempty"`
	Expires time.Time `json:"expires"`
}

// loadKeys restores persisted kicks. An unreadable or corrupt file leaves the
// relay with no restored keys (the pre-persistence behaviour) and is logged.
func (r *SandboxReadRelay) loadKeys() {
	if r.opts.KeyStorePath == "" {
		return
	}
	data, err := os.ReadFile(r.opts.KeyStorePath)
	if err != nil {
		if !os.IsNotExist(err) {
			r.p.logger.Warn("sandbox read relay: cannot read persisted keys; running Jobs must be restarted", "error", err.Error())
		}
		return
	}
	var recs map[string]sandboxReadKeyRecord
	if err := json.Unmarshal(data, &recs); err != nil {
		r.p.logger.Warn("sandbox read relay: persisted keys are unreadable and were ignored", "error", err.Error())
		return
	}
	now := r.now()
	restored := 0
	for hexDigest, rec := range recs {
		raw, err := hex.DecodeString(hexDigest)
		if err != nil || len(raw) != sha256.Size || !rec.Expires.After(now) {
			continue
		}
		var digest [sha256.Size]byte
		copy(digest[:], raw)
		kick := newSandboxReadKick(rec.Agent, rec.Scope, rec.Scoped)
		kick.expires = rec.Expires
		r.keys[digest] = kick
		restored++
	}
	r.p.logger.Info("sandbox read relay: restored kick keys after restart", "restored", restored)
}

// saveKeysLocked writes the live kicks atomically. keysMu must be held. A
// failure is logged and does not fail the enrollment: the key still works
// until the next restart.
func (r *SandboxReadRelay) saveKeysLocked() {
	if r.opts.KeyStorePath == "" {
		return
	}
	recs := make(map[string]sandboxReadKeyRecord, len(r.keys))
	for digest, kick := range r.keys {
		scope := make([]string, 0, len(kick.scope))
		for s := range kick.scope {
			scope = append(scope, s)
		}
		sort.Strings(scope)
		recs[hex.EncodeToString(digest[:])] = sandboxReadKeyRecord{Agent: kick.agent, Scoped: kick.scoped, Scope: scope, Expires: kick.expires}
	}
	data, err := json.Marshal(recs)
	if err == nil {
		err = writeFileAtomic(r.opts.KeyStorePath, data)
	}
	if err != nil {
		r.p.logger.Warn("sandbox read relay: cannot persist kick keys; a hive restart will revoke running Jobs' keys", "error", err.Error())
	}
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, sandboxReadKeyDirMode); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".relay-keys-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(sandboxReadKeyFileMode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func newSandboxReadKick(agent string, repos []string, scoped bool) *sandboxReadKick {
	kick := &sandboxReadKick{agent: agent, scoped: scoped, scope: map[string]bool{}, released: make(chan struct{})}
	for _, repo := range repos {
		kick.scope[strings.ToLower(strings.TrimSpace(repo))] = true
	}
	return kick
}
