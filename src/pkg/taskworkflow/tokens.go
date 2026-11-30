package taskworkflow

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/hivecommons/hive/pkg/keystore"
)

// Run-trigger tokens (design "Auth"). An owner creates one per workflow for
// an external scheduler. It is shown once; hive keeps only its SHA-256, in a
// keystore-sealed file. A token may start runs of its one workflow with
// params and read the status of that workflow's runs, and nothing else. It
// is revocable at once, and every accepted or refused use is audited by the
// caller.

// TokenPrefix marks a run-trigger token so it is recognisable in logs and
// secret scanners.
const TokenPrefix = "htw_" // #nosec G101 -- a public marker prefix, not a credential

// Token limits.
const (
	tokenSecretBytes      = 32
	tokenIDBytes          = 6
	MaxTokensPerWorkflow  = 20
	MaxTokenNameLen       = 64
	MaxTokenTTL           = 366 * 24 * time.Hour
	tokensFile            = "tokens.sealed" // #nosec G101 -- a file name; the file holds hashes only
	tokensDirMode         = 0o700
	tokenStoreSchemaLevel = 1
)

// Token errors. Each is a distinct refusal reason for the audit trail.
var (
	ErrTokenUnknown       = errors.New("unknown token")
	ErrTokenRevoked       = errors.New("token revoked")
	ErrTokenExpired       = errors.New("token expired")
	ErrTokenWrongWorkflow = errors.New("token is for another workflow")
	ErrTokenLimit         = errors.New("too many tokens for this workflow")
	ErrTokenName          = errors.New("token name must be 1 to 64 printable characters")
)

// Token is one stored run-trigger token. Hash never leaves the store.
type Token struct {
	ID         string     `json:"id"`
	Workflow   string     `json:"workflow"`
	Name       string     `json:"name"`
	Hash       string     `json:"hash,omitempty"`
	CreatedBy  string     `json:"created_by,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	RevokedBy  string     `json:"revoked_by,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	Uses       int        `json:"uses"`
}

type tokenFile struct {
	SchemaVersion int     `json:"schema_version"`
	Tokens        []Token `json:"tokens"`
}

// TokenStore keeps run-trigger tokens in one sealed file.
type TokenStore struct {
	path string
	now  func() time.Time
	mu   sync.Mutex
	// known holds the hash of every stored token, refreshed on each load
	// and save, so an unknown token is refused from memory without
	// reading (decrypting) the sealed file. This process is the file's
	// only writer, so the index cannot go stale. Nil until the first load.
	known map[string]bool
}

// remember refreshes the in-memory hash index from f.
func (t *TokenStore) remember(f *tokenFile) {
	known := make(map[string]bool, len(f.Tokens))
	for _, tok := range f.Tokens {
		known[tok.Hash] = true
	}
	t.known = known
}

// NewTokenStore returns the token store in dir (the task workflow store
// directory).
func NewTokenStore(dir string, now func() time.Time) *TokenStore {
	if now == nil {
		now = time.Now
	}
	return &TokenStore{path: filepath.Join(dir, tokensFile), now: now}
}

func hashToken(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func (t *TokenStore) load() (*tokenFile, error) {
	b, err := keystore.ReadFile(context.Background(), t.path)
	if errors.Is(err, os.ErrNotExist) {
		f := &tokenFile{SchemaVersion: tokenStoreSchemaLevel}
		t.remember(f)
		return f, nil
	}
	if err != nil {
		return nil, err
	}
	var f tokenFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("run-trigger tokens: %w", err)
	}
	t.remember(&f)
	return &f, nil
}

func (t *TokenStore) save(f *tokenFile) error {
	f.SchemaVersion = tokenStoreSchemaLevel
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(t.path), tokensDirMode); err != nil {
		return err
	}
	if err := keystore.WriteFile(context.Background(), t.path, b); err != nil {
		return err
	}
	t.remember(f)
	return nil
}

// Create mints a token for workflow. The secret is returned once and never
// stored. ttl <= 0 means no expiry.
func (t *TokenStore) Create(workflow, name, by string, ttl time.Duration) (string, Token, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > MaxTokenNameLen || strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return "", Token{}, ErrTokenName
	}
	if ttl > MaxTokenTTL {
		ttl = MaxTokenTTL
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	f, err := t.load()
	if err != nil {
		return "", Token{}, err
	}
	live := 0
	for _, tok := range f.Tokens {
		if tok.Workflow == workflow && tok.RevokedAt == nil {
			live++
		}
	}
	if live >= MaxTokensPerWorkflow {
		return "", Token{}, ErrTokenLimit
	}
	var raw [tokenSecretBytes]byte
	var id [tokenIDBytes]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", Token{}, err
	}
	if _, err := rand.Read(id[:]); err != nil {
		return "", Token{}, err
	}
	secret := TokenPrefix + base64.RawURLEncoding.EncodeToString(raw[:])
	now := t.now().UTC()
	tok := Token{ID: "tok_" + hex.EncodeToString(id[:]), Workflow: workflow, Name: name, Hash: hashToken(secret), CreatedBy: by, CreatedAt: now}
	if ttl > 0 {
		tok.ExpiresAt = timePtr(now.Add(ttl))
	}
	f.Tokens = append(f.Tokens, tok)
	if err := t.save(f); err != nil {
		return "", Token{}, err
	}
	tok.Hash = ""
	return secret, tok, nil
}

// List returns a workflow's tokens (all workflows when workflow is ""),
// newest first, without hashes.
func (t *TokenStore) List(workflow string) ([]Token, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	f, err := t.load()
	if err != nil {
		return nil, err
	}
	var out []Token
	for _, tok := range f.Tokens {
		if workflow == "" || tok.Workflow == workflow {
			tok.Hash = ""
			out = append(out, tok)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

// Revoke marks a token revoked. Revoking twice is not an error.
func (t *TokenStore) Revoke(workflow, id, by string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	f, err := t.load()
	if err != nil {
		return err
	}
	for i := range f.Tokens {
		tok := &f.Tokens[i]
		if tok.ID != id || tok.Workflow != workflow {
			continue
		}
		if tok.RevokedAt == nil {
			tok.RevokedAt, tok.RevokedBy = timePtr(t.now().UTC()), by
		}
		return t.save(f)
	}
	return ErrTokenUnknown
}

// RevokeWorkflow revokes every token of a deleted workflow.
func (t *TokenStore) RevokeWorkflow(workflow, by string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	f, err := t.load()
	if err != nil {
		return err
	}
	changed := false
	for i := range f.Tokens {
		if f.Tokens[i].Workflow == workflow && f.Tokens[i].RevokedAt == nil {
			f.Tokens[i].RevokedAt, f.Tokens[i].RevokedBy = timePtr(t.now().UTC()), by
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return t.save(f)
}

// Verify checks secret for workflow. On success it records the use and
// returns the token (without hash). Every failure is one of the Token
// errors, so the caller can audit the reason.
func (t *TokenStore) Verify(workflow, secret string) (Token, error) {
	if !strings.HasPrefix(secret, TokenPrefix) {
		return Token{}, ErrTokenUnknown
	}
	h := hashToken(secret)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.known != nil && !t.known[h] {
		// Refused from memory: a flood of made-up tokens never reaches
		// the keystore.
		return Token{}, ErrTokenUnknown
	}
	f, err := t.load()
	if err != nil {
		return Token{}, err
	}
	idx := -1
	for i := range f.Tokens {
		if subtle.ConstantTimeCompare([]byte(f.Tokens[i].Hash), []byte(h)) == 1 {
			idx = i
		}
	}
	if idx < 0 {
		return Token{}, ErrTokenUnknown
	}
	tok := &f.Tokens[idx]
	now := t.now().UTC()
	switch {
	case tok.Workflow != workflow:
		return Token{}, ErrTokenWrongWorkflow
	case tok.RevokedAt != nil:
		return Token{}, ErrTokenRevoked
	case tok.ExpiresAt != nil && now.After(*tok.ExpiresAt):
		return Token{}, ErrTokenExpired
	}
	tok.LastUsedAt = timePtr(now)
	tok.Uses++
	if err := t.save(f); err != nil {
		return Token{}, err
	}
	out := *tok
	out.Hash = ""
	return out, nil
}
