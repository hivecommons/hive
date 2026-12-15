package hub

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Scoped read-only Hub MCP tokens (#23448, decision D1, option A). Only the
// target hive's owner may mint one; it reads that one hive's operational data
// through POST /api/hub/mcp, never writes, is stored only as a hash, expires
// (30 days by default, 90 at most), is revocable, and every mint, use and
// revoke is audited by token ID. The minter's ownership of the hive is checked
// again on every call, so a token dies with the minter's ownership.

const (
	hubMCPTokenPrefix      = "hmt_"
	hubMCPTokenDefaultDays = 30
	hubMCPTokenMaxDays     = 90
	hubMCPTokenMaxPerOwner = 20
)

type hubMCPTokenRecord struct {
	ID        string    `json:"id"`
	Hash      string    `json:"hash"` // hex sha256 of the secret half; the secret itself is never stored
	Owner     string    `json:"owner"`
	Hive      string    `json:"hive"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Revoked   bool      `json:"revoked,omitempty"`
}

// hubMCPTokenStore keeps token records in one JSON file under the marketplace
// volume. The zero value is ready to use; the file is read on every call. The
// mutex is per process, so the store assumes a single writer: with several hub
// replicas sharing the volume, a concurrent mint and revoke can lose the
// revocation. Run one replica, or add a cross-process lock first. Leaf lock.
type hubMCPTokenStore struct {
	mu sync.Mutex
}

func hubMCPTokenFile() string {
	return filepath.Join(hubMarketplaceDir, "hub-mcp-tokens.json")
}

// loadLocked returns the stored records. A missing file is an empty store; any
// other read or parse error is returned so callers fail closed instead of
// rewriting the file and dropping every live token.
func (st *hubMCPTokenStore) loadLocked() ([]hubMCPTokenRecord, error) {
	raw, err := os.ReadFile(hubMCPTokenFile())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var recs []hubMCPTokenRecord
	if err := json.Unmarshal(raw, &recs); err != nil {
		return nil, err
	}
	return recs, nil
}

func (st *hubMCPTokenStore) saveLocked(recs []hubMCPTokenRecord) error {
	raw, err := json.Marshal(recs)
	if err != nil {
		return err
	}
	return marketplaceWriteAtomic(hubMCPTokenFile(), raw)
}

func hubMCPTokenHash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func hubMCPRandom(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("hub mcp token: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// mint stores a new token and returns its raw value, shown to the caller once.
func (st *hubMCPTokenStore) mint(owner, hive string, days int, now time.Time) (string, hubMCPTokenRecord, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	recs, err := st.loadLocked()
	if err != nil {
		return "", hubMCPTokenRecord{}, false
	}
	live := recs[:0:0]
	count := 0
	for _, r := range recs {
		if !r.Revoked && now.Before(r.ExpiresAt) {
			live = append(live, r)
			if canonicalEqual(r.Owner, owner) {
				count++
			}
		}
	}
	if count >= hubMCPTokenMaxPerOwner {
		return "", hubMCPTokenRecord{}, false
	}
	id, secret := hubMCPRandom(9), hubMCPRandom(32)
	rec := hubMCPTokenRecord{ID: id, Hash: hubMCPTokenHash(secret), Owner: owner, Hive: hive, CreatedAt: now, ExpiresAt: now.Add(time.Duration(days) * 24 * time.Hour)}
	if st.saveLocked(append(live, rec)) != nil {
		return "", hubMCPTokenRecord{}, false
	}
	return hubMCPTokenPrefix + id + "." + secret, rec, true
}

// verify returns the record a raw token names when its secret matches and it
// is neither revoked nor expired.
func (st *hubMCPTokenStore) verify(raw string, now time.Time) (hubMCPTokenRecord, bool) {
	body, ok := strings.CutPrefix(raw, hubMCPTokenPrefix)
	id, secret, found := strings.Cut(body, ".")
	if !ok || !found || id == "" || secret == "" {
		return hubMCPTokenRecord{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	want := hubMCPTokenHash(secret)
	recs, err := st.loadLocked()
	if err != nil {
		return hubMCPTokenRecord{}, false
	}
	for _, r := range recs {
		if r.ID == id {
			if subtle.ConstantTimeCompare([]byte(r.Hash), []byte(want)) != 1 || r.Revoked || !now.Before(r.ExpiresAt) {
				return hubMCPTokenRecord{}, false
			}
			return r, true
		}
	}
	return hubMCPTokenRecord{}, false
}

func (st *hubMCPTokenStore) list(owner string, now time.Time) []hubMCPTokenRecord {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []hubMCPTokenRecord
	recs, _ := st.loadLocked()
	for _, r := range recs {
		if canonicalEqual(r.Owner, owner) && !r.Revoked && now.Before(r.ExpiresAt) {
			r.Hash = ""
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

// revoke marks the owner's token revoked and reports whether one was found.
func (st *hubMCPTokenStore) revoke(owner, id string) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	recs, err := st.loadLocked()
	if err != nil {
		return false
	}
	for i := range recs {
		if recs[i].ID == id && canonicalEqual(recs[i].Owner, owner) && !recs[i].Revoked {
			recs[i].Revoked = true
			return st.saveLocked(recs) == nil
		}
	}
	return false
}

// hubMCPOwnsHive is the owner-only test for scoped tokens. It passes for a
// hosted hive's recorded owner, an unexpired owner grant on a hosted hive, or a
// self-service hive's owner: exactly the hives fleet_health reports. Hub admin
// and read-write roles do not count.
func (s *HubServer) hubMCPOwnsHive(actor string, user *SaaSUser, hiveID string) bool {
	if user == nil || user.Blocked || hiveID == "" {
		return false
	}
	// A spoke's self-reported registry owner is not proof of ownership, so only
	// hosted hives (which have a SaaS record) count for the owner checks.
	if sh := loadSaaSHive(hiveID); sh != nil {
		if canonicalEqual(sh.Owner, actor) {
			return true
		}
		if user.Hives[hiveID] == roleOwner && !accessGrantExpired(user.HiveExpiry[hiveID], time.Now()) {
			return true
		}
	}
	for _, h := range s.selfService.list() {
		if h.ID == hiveID && selfServiceOwns(h, actor) {
			return true
		}
	}
	return false
}

// hubMCPSessionUser resolves the caller's hub session cookie.
func (s *HubServer) hubMCPSessionUser(r *http.Request) (string, *SaaSUser, string) {
	for _, value := range hubSessionCookieValues(r) {
		if login, ok := s.verifyHubUserCookie(value); ok {
			if user := loadSaaSUser(login); user != nil {
				return login, user, value
			}
		}
	}
	return "", nil, ""
}

// hubMCPBearer extracts a scoped token from the Authorization header.
func hubMCPBearer(r *http.Request) (string, bool) {
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	raw = strings.TrimSpace(raw)
	return raw, ok && strings.HasPrefix(raw, hubMCPTokenPrefix)
}

func (s *HubServer) hubMCPTokenAudit(actor, event, tokenID, hive string) {
	s.logger.Info("audit: hub mcp token", "actor", actor, "event", event, "token_id", tokenID, "hive", hive)
}

// handleHubMCPTokens serves POST (mint), GET (list) and DELETE (revoke) on
// /api/hub/mcp/tokens, for a signed-in hub session only: a token can never
// mint or revoke tokens.
func (s *HubServer) handleHubMCPTokens(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, user, _ := s.hubMCPSessionUser(r)
	if user == nil {
		writeJSONError(w, http.StatusUnauthorized, "hub session required")
		return
	}
	if user.Blocked || !isCSRFSafe(r) {
		writeJSONError(w, http.StatusForbidden, "hub session not permitted for this request")
		return
	}
	if s.blockIfImpersonatingWrite(w, r) {
		return
	}
	now := time.Now()
	w.Header().Set("Content-Type", "application/json")
	switch r.Method {
	case http.MethodGet:
		_ = json.NewEncoder(w).Encode(map[string]any{"tokens": s.hubMCPTokens.list(actor, now)})
	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		if id == "" || !s.hubMCPTokens.revoke(actor, id) {
			writeJSONError(w, http.StatusNotFound, "no such token")
			return
		}
		s.hubMCPTokenAudit(actor, "revoke", id, "")
		_ = json.NewEncoder(w).Encode(map[string]any{"revoked": id})
	case http.MethodPost:
		var body struct {
			Hive string `json:"hive"`
			Days int    `json:"days"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		if dec.Decode(&body) != nil || !hubMCPHiveIDPattern.MatchString(body.Hive) || body.Days < 0 || body.Days > hubMCPTokenMaxDays {
			writeJSONError(w, http.StatusBadRequest, "hive and days (1-90) required")
			return
		}
		if body.Days == 0 {
			body.Days = hubMCPTokenDefaultDays
		}
		if !s.hubMCPOwnsHive(actor, user, body.Hive) {
			writeJSONError(w, http.StatusForbidden, "only the hive's owner may mint a token")
			return
		}
		raw, rec, ok := s.hubMCPTokens.mint(actor, body.Hive, body.Days, now)
		if !ok {
			writeJSONError(w, http.StatusTooManyRequests, "token limit reached or store unavailable")
			return
		}
		s.hubMCPTokenAudit(actor, "mint", rec.ID, rec.Hive)
		rec.Hash = ""
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"token": raw, "id": rec.ID, "hive": rec.Hive, "expires_at": rec.ExpiresAt, "note": "shown once; read-only"})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
