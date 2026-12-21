package github

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hivecommons/hive/pkg/evidence"
)

// ReviewEvidenceRetention describes how long bundles are kept, for the API's
// retention block. Bundles live on the durable data dir and nothing prunes
// them automatically; what an operator (or a volume wipe) removes is reported
// as expired, never as silent absence (hivecommons/hive#11061).
const ReviewEvidenceRetention = "review evidence bundles under /data/evidence are kept until an operator removes them; a bundle this hive can prove existed (its PR directory remains, or a newer bundle links to it) is reported expired"

// ReviewEvidenceVerifier verifies bundles against the configured signing key.
// A zero-value verifier accepts only correctly hashed unsigned bundles. When a
// key is configured, every bundle must carry a valid signature under that key;
// an unsigned replacement is not accepted as a downgrade.
type ReviewEvidenceVerifier struct {
	publicKey ed25519.PublicKey
}

// NewReviewEvidenceVerifier loads the public half of the configured signing
// key once. The private key is not retained. An empty path produces a
// verifier for unsigned bundles. A configured but missing key fails closed:
// otherwise deleting the key could downgrade dashboard reads to unsigned.
func NewReviewEvidenceVerifier(signingKeyFile string) (ReviewEvidenceVerifier, error) {
	signingKeyFile = strings.TrimSpace(signingKeyFile)
	key, err := evidence.LoadSigningKey(signingKeyFile)
	if err != nil {
		return ReviewEvidenceVerifier{}, err
	}
	if len(key) == 0 {
		if signingKeyFile != "" {
			return ReviewEvidenceVerifier{}, errors.New("evidence: configured signing key is unavailable")
		}
		return ReviewEvidenceVerifier{}, nil
	}
	return ReviewEvidenceVerifier{publicKey: key.Public().(ed25519.PublicKey)}, nil
}

func reviewEvidenceVerifierForKey(key ed25519.PrivateKey) ReviewEvidenceVerifier {
	if len(key) != ed25519.PrivateKeySize {
		return ReviewEvidenceVerifier{}
	}
	return ReviewEvidenceVerifier{publicKey: key.Public().(ed25519.PublicKey)}
}

// PolicyKey identifies the trust policy: two verifiers with the same key
// accept and reject exactly the same bundles, so a cache of verified bundles
// keyed by it never serves a bundle the current policy would reject.
func (v ReviewEvidenceVerifier) PolicyKey() string {
	return string(v.publicKey)
}

// Verify rejects modified bundles. Signed bundles require the configured
// public key; unsigned bundles are accepted only in unsigned mode and only
// when their content hash still matches.
func (v ReviewEvidenceVerifier) Verify(b *evidence.Bundle) error {
	if b == nil {
		return errors.New("evidence: nil bundle")
	}
	if len(v.publicKey) > 0 {
		return evidence.Verify(b, v.publicKey)
	}
	if b.Signed {
		return errors.New("evidence: signed bundle cannot be verified without the signing key")
	}
	hash, err := evidence.Hash(b)
	if err != nil {
		return err
	}
	if hash != b.Hash {
		return errors.New("evidence: hash mismatch: bundle content changed after sealing")
	}
	return nil
}

// LoadVerifiedReviewEvidence reads one bundle and verifies its integrity
// before returning any fields to the caller.
func LoadVerifiedReviewEvidence(path string, verifier ReviewEvidenceVerifier) (*evidence.Bundle, error) {
	b, err := LoadReviewEvidence(path)
	if err != nil {
		return nil, err
	}
	if err := verifier.Verify(b); err != nil {
		return nil, fmt.Errorf("verifying %s: %w", path, err)
	}
	return b, nil
}

// ReviewEvidenceEntry is one bundle as stored: the parsed bundle plus the
// exact bytes on disk, so a download serves what was sealed byte for byte.
type ReviewEvidenceEntry struct {
	Bundle *evidence.Bundle
	Raw    []byte
	Path   string
}

// ReviewEvidenceLookup is the answer to "which bundle is this?". Entry is nil
// when no bundle matched; Expired then says whether one is known to have
// existed and been removed, Ambiguous that a head prefix matched more than
// one bundle, and Reason explains either way.
type ReviewEvidenceLookup struct {
	Entry     *ReviewEvidenceEntry
	Expired   bool
	Ambiguous bool
	Reason    string
}

// ReviewEvidenceDir is the directory holding every bundle for repo#number
// under root (ReviewEvidenceRoot when empty).
func ReviewEvidenceDir(root, repo string, number int) string {
	return filepath.Dir(ReviewEvidencePath(root, repo, number, "head"))
}

// ListReviewEvidence returns every readable bundle for repo#number, oldest
// first, including PR- and repo-level fallback bundles. A PR with no
// directory has no bundles and is not an error. Files that do not parse,
// or that belong to a different PR, are skipped.
func ListReviewEvidence(root, repo string, number int) ([]ReviewEvidenceEntry, error) {
	return listReviewEvidence(root, repo, number, nil)
}

// ListVerifiedReviewEvidence is ListReviewEvidence with fail-closed integrity
// verification. A matching bundle with an invalid hash or signature makes the
// whole lookup fail instead of being omitted as though it never existed.
func ListVerifiedReviewEvidence(root, repo string, number int, verifier ReviewEvidenceVerifier) ([]ReviewEvidenceEntry, error) {
	return listReviewEvidence(root, repo, number, &verifier)
}

func listReviewEvidence(root, repo string, number int, verifier *ReviewEvidenceVerifier) ([]ReviewEvidenceEntry, error) {
	dir := ReviewEvidenceDir(root, repo, number)
	names, err := reviewEvidenceFileNames(dir)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", dir, err)
	}
	var out []ReviewEvidenceEntry
	for _, name := range names {
		path := resolveReviewEvidencePath(filepath.Join(dir, name))
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var b evidence.Bundle
		if err := json.Unmarshal(raw, &b); err != nil || b.Number != number || !strings.EqualFold(b.Repo, strings.TrimSpace(repo)) {
			continue
		}
		if verifier != nil {
			if err := verifier.Verify(&b); err != nil {
				return nil, fmt.Errorf("verifying %s: %w", path, err)
			}
		}
		out = append(out, ReviewEvidenceEntry{Bundle: &b, Raw: raw, Path: path})
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Bundle, out[j].Bundle
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Before(b.CreatedAt)
		}
		return a.ID < b.ID
	})
	return out, nil
}

// FindReviewEvidence selects the bundle for repo#number. An empty head picks
// the newest bundle (the latest head Hive reviewed); otherwise head matches a
// bundle's head SHA exactly or as a unique prefix of at least 7 characters.
func FindReviewEvidence(root, repo string, number int, head string) (ReviewEvidenceLookup, error) {
	return findReviewEvidence(root, repo, number, head, nil)
}

// FindVerifiedReviewEvidence is FindReviewEvidence over integrity-verified
// entries. Invalid matching evidence is reported as an error, never served.
func FindVerifiedReviewEvidence(root, repo string, number int, head string, verifier ReviewEvidenceVerifier) (ReviewEvidenceLookup, error) {
	return findReviewEvidence(root, repo, number, head, &verifier)
}

func findReviewEvidence(root, repo string, number int, head string, verifier *ReviewEvidenceVerifier) (ReviewEvidenceLookup, error) {
	entries, err := listReviewEvidence(root, repo, number, verifier)
	if err != nil {
		return ReviewEvidenceLookup{}, err
	}
	head = strings.ToLower(strings.TrimSpace(head))
	if head == "" {
		if len(entries) > 0 {
			return ReviewEvidenceLookup{Entry: &entries[len(entries)-1]}, nil
		}
		return reviewEvidenceMissing(root, repo, number, "", entries), nil
	}
	var matches []int
	for i, e := range entries {
		h := strings.ToLower(e.Bundle.HeadSHA)
		if h == head {
			return ReviewEvidenceLookup{Entry: &entries[i]}, nil
		}
		if len(head) >= 7 && strings.HasPrefix(h, head) {
			matches = append(matches, i)
		}
	}
	switch len(matches) {
	case 1:
		return ReviewEvidenceLookup{Entry: &entries[matches[0]]}, nil
	case 0:
		return reviewEvidenceMissing(root, repo, number, head, entries), nil
	}
	return ReviewEvidenceLookup{Ambiguous: true, Reason: fmt.Sprintf("head %q matches %d bundles; give more of the SHA", head, len(matches))}, nil
}

// reviewEvidenceMissing decides between "expired" and "never recorded". A
// bundle is known to have existed when a retained bundle names it as its
// previous head, or when the PR's directory survives with no bundles left in
// it (the writer only creates it to hold one).
func reviewEvidenceMissing(root, repo string, number int, head string, entries []ReviewEvidenceEntry) ReviewEvidenceLookup {
	if head != "" {
		for _, e := range entries {
			prev := strings.ToLower(e.Bundle.PreviousBundleID)
			if _, prevHead, ok := strings.Cut(prev, "@"); ok && (prevHead == head || (len(head) >= 7 && strings.HasPrefix(prevHead, head))) {
				return ReviewEvidenceLookup{Expired: true, Reason: fmt.Sprintf("bundle for head %s was linked from %s but is no longer retained", head, e.Bundle.ID)}
			}
		}
	}
	if len(entries) == 0 {
		for _, dir := range reviewEvidenceDirs(ReviewEvidenceDir(root, repo, number)) {
			if info, err := os.Stat(dir); err == nil && info.IsDir() {
				return ReviewEvidenceLookup{Expired: true, Reason: "bundles for this PR were recorded but are no longer retained"}
			}
		}
		return ReviewEvidenceLookup{Reason: "no review evidence was recorded for this PR"}
	}
	return ReviewEvidenceLookup{Reason: fmt.Sprintf("no review evidence was recorded for head %s", head)}
}

// reviewEvidenceFileNames lists distinct bundle file names in the canonical
// directory and fallbacks. A missing canonical directory is not an error:
// the writer may have recorded the PR only in a fallback.
func reviewEvidenceFileNames(dir string) ([]string, error) {
	seen := map[string]bool{}
	var names []string
	for i, d := range reviewEvidenceDirs(dir) {
		entries, err := os.ReadDir(d)
		if err != nil {
			if i == 0 && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			continue
		}
		for _, e := range entries {
			if e.IsDir() || filepath.Ext(e.Name()) != ".json" || seen[e.Name()] {
				continue
			}
			seen[e.Name()] = true
			names = append(names, e.Name())
		}
	}
	return names, nil
}

// ReviewEvidencePublicKey is the hex Ed25519 public key for the signing key
// at path, or "" when no key is configured (the writer then seals bundles
// unsigned). It lets a download carry the key a verifier needs without ever
// exposing the private half.
func ReviewEvidencePublicKey(path string) (string, error) {
	key, err := evidence.LoadSigningKey(path)
	if err != nil || len(key) == 0 {
		return "", err
	}
	return hex.EncodeToString(key.Public().(ed25519.PublicKey)), nil
}

// ReviewBundleState is the verified review evidence bundle's own reading of
// a head: the head it covers, whether every configured perspective posted a
// verdict for it, and its aggregate verdict (approve, changes_requested or
// requires_human). It is read from the signed per-perspective bundle, not
// from review-verdicts.json, so the stage pass can see a complete review
// whose artifact aggregate has not caught up (hivecommons/hive#25460).
type ReviewBundleState struct {
	Head     string
	Complete bool
	Verdict  string
}

// VerifiedReviewBundleState loads and verifies the bundle for repo#number at
// head and summarizes it. A missing, unreadable or unverifiable bundle is the
// zero state: incomplete, no verdict, and the caller keeps today's routing.
func VerifiedReviewBundleState(repo string, number int, head string, verifier ReviewEvidenceVerifier) ReviewBundleState {
	if strings.TrimSpace(head) == "" {
		return ReviewBundleState{}
	}
	b, err := LoadVerifiedReviewEvidence(ReviewEvidencePath("", repo, number, head), verifier)
	if err != nil || b == nil {
		return ReviewBundleState{}
	}
	return ReviewBundleStateFromEvidence(b)
}

// ReviewBundleStateFromEvidence summarizes b. Complete means every
// perspective the bundle's policy snapshotted has a verdict for the head; a
// bundle that recorded no perspective set is incomplete (the review's
// coverage cannot be established). The aggregate is conservative: any
// requires_human perspective keeps the head a person's, so a sibling's
// change request never hides a security or risk decision; otherwise any
// changes_requested / reject perspective makes it changes_requested, and
// only an all-approve bundle approves.
func ReviewBundleStateFromEvidence(b *evidence.Bundle) ReviewBundleState {
	if b == nil {
		return ReviewBundleState{}
	}
	state := ReviewBundleState{Head: strings.TrimSpace(b.HeadSHA)}
	configured := b.Policy.Perspectives
	if len(configured) == 0 {
		return state
	}
	// The newest verdict per perspective; on a tie a non-approve wins, as the
	// tracker's latest-verdict read does.
	latest := map[string]evidence.Verdict{}
	for _, v := range b.Verdicts {
		p := strings.ToLower(strings.TrimSpace(v.Perspective))
		if p == "" || strings.TrimSpace(v.Verdict) == "" {
			continue
		}
		prev, ok := latest[p]
		if !ok || v.RecordedAt.After(prev.RecordedAt) ||
			(v.RecordedAt.Equal(prev.RecordedAt) && strings.EqualFold(prev.Verdict, "approve") && !strings.EqualFold(v.Verdict, "approve")) {
			latest[p] = v
		}
	}
	complete := true
	allApprove := true
	changes, human := false, false
	for _, p := range configured {
		v, ok := latest[strings.ToLower(strings.TrimSpace(p))]
		if !ok {
			complete = false
			continue
		}
		switch strings.ToLower(strings.TrimSpace(v.Verdict)) {
		case "approve", "approved":
		case "requires_human", "needs_decision":
			human = true
			allApprove = false
		case "changes_requested", "reject", "rejected", "request_changes":
			changes = true
			allApprove = false
		default:
			allApprove = false
		}
	}
	state.Complete = complete
	// An incomplete bundle is not a decision: a perspective that has not
	// posted yet could still route the head to a person or approve it, so
	// reporting an aggregate here would turn partial coverage into a
	// verdict (hivecommons/hive#25460). Callers act on Verdict only once
	// Complete is true.
	if !complete {
		return state
	}
	switch {
	case human:
		state.Verdict = "requires_human"
	case changes:
		state.Verdict = "changes_requested"
	case allApprove:
		state.Verdict = "approve"
	}
	return state
}
