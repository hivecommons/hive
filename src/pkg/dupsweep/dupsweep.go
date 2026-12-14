// Package dupsweep clusters open pull requests that plausibly do the same
// work, so a human can collapse a queue that nobody has the cross-PR view to
// collapse today (hivecommons/hive#7469).
//
// # Why this is not the reviewer
//
// The review swarm judges ONE change at a time and is deliberately denied the
// PR body and the author's rationale. Duplicate detection is a comparison
// BETWEEN PRs using exactly that intent signal, so the reviewer is the wrong
// instrument for it — not a weak one, the wrong kind. This package is
// therefore a separate, purely mechanical pass: it reads changed-file sets and
// diff hashes, never prose, and forms no verdict about code quality.
//
// # Why the output is a suggestion and never an action
//
// File-set identity is a CANDIDATE GENERATOR, not a verdict. The same
// clustering that correctly collapses three PRs binding the same workflow
// inputs also groups three renovate digest bumps for three different images
// that happen to share renovate.json, and three unrelated fixes to one file.
// There is no threshold that separates those cases from the file set alone.
//
// So nothing here closes, labels, approves or merges anything. The product is
// a rendered suggestion naming a survivor and its evidence; a human decides.
// Find() returns clusters, Render() turns one into markdown, and that is the
// entire surface.
package dupsweep

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Confidence grades how much the file-set match is corroborated. It is
// advisory ordering for a human reader, not a gate: BOTH tiers are candidates
// and neither licenses an automated action.
type Confidence string

const (
	// ConfidenceFindingIdentity means every PR in the cluster carries the same
	// deterministic finding identity: subject digest, predicate, and normalized
	// location. This is stronger than title/file similarity and remains purely
	// offline.
	ConfidenceFindingIdentity Confidence = "finding-identity"
	// ConfidenceSharedUpstreamRef means every PR in the cluster cites the same
	// upstream commit SHA, upstream PR, or GHSA advisory in its body. Unlike a
	// changed-file match this is an explicit, author-supplied claim about what
	// the PR ports, so it survives even when the two diffs touch different
	// files. It is still only a candidate: two PRs can cite the same advisory
	// and fix different parts of it, so the rendered output is a suggestion.
	ConfidenceSharedUpstreamRef Confidence = "shared-upstream-ref"
	// ConfidenceIdenticalDiff means every PR in the cluster touches the same
	// files AND produces a byte-identical patch. This is the strongest signal
	// available without reading intent, and it is the one that separates a
	// genuine re-submission from renovate bumping three different image
	// digests in one file.
	ConfidenceIdenticalDiff Confidence = "identical-diff"
	// ConfidenceSameFiles means the changed-file sets match but the patches
	// differ. Informative, and the tier with all the known false positives in
	// it, so the rendered text says so explicitly.
	ConfidenceSameFiles Confidence = "same-files"
	// ConfidenceUnknown means the sweep found a candidate but lacks enough
	// corroborating evidence to grade it. It is still surfaced for a human and
	// never licenses an automated merge/close.
	ConfidenceUnknown Confidence = "unknown"
)

// PR is the minimum a clustering pass needs. Note what is absent: body,
// rationale, labels, review state. Nothing here is prose the cluster reasons
// about, which is what keeps this pass mechanical.
type PR struct {
	Repo      string
	Number    int
	Title     string
	Author    string
	URL       string
	Draft     bool
	CreatedAt time.Time
	// Files are the PR's changed paths. Order is irrelevant; Find normalizes.
	Files []string
	// DiffHash fingerprints the patch content. Empty means "unknown", which
	// downgrades the cluster to ConfidenceSameFiles rather than silently
	// claiming a match — an absent signal must never read as a positive one.
	DiffHash string
	// FindingKey is an optional deterministic identity for a finding record
	// associated with the PR. It is populated by callers that can extract the
	// subject/predicate/location record without reading prose semantically.
	FindingKey string
	// UpstreamRefs are the canonical upstream references the PR body cites:
	// full commit SHAs, owner/repo#N upstream PRs, and GHSA advisory ids.
	// Callers extract these mechanically; Find clusters PRs sharing one.
	UpstreamRefs []string
}

// Cluster is one group of PRs that change the same files, with the survivor
// already chosen and the rest listed as supersedable.
type Cluster struct {
	Repo string
	// Files is the shared, normalized changed-file set.
	Files []string
	// FindingKey is set when this cluster was formed by the finding identity
	// pass instead of by exact file-set identity.
	FindingKey string
	// UpstreamRef is set when this cluster was formed by the shared upstream
	// reference pass. It is the canonical form of the reference both PRs cite
	// (a full SHA, an owner/repo#N PR, or a GHSA id) and is shown in the
	// rendered suggestion so a maintainer can verify the claim.
	UpstreamRef string
	Confidence  Confidence
	// BotSeries marks a cluster whose members are all the same bot account
	// running the same job again: the same title once versions, dates and
	// hashes are set aside, or a byte-identical patch (see sameJob). Sharing
	// a file is not enough — renovate bumping two different dependencies in
	// one package.json is two jobs. Those are superseded BY CONSTRUCTION —
	// the newest regeneration is the survivor — and they get one summary
	// comment rather than one comment per PR, because a bot re-opening the
	// same PR daily would otherwise turn this sweep into the noise source it
	// is meant to reduce.
	BotSeries bool
	// Survivor is the PR the suggestion proposes keeping.
	Survivor PR
	// Superseded are the other members, ascending by PR number.
	Superseded []PR
}

// Key is a stable identifier for the cluster's subject: the repo and the
// file-set fingerprint. It is embedded in the rendered comment marker so a
// later sweep edits its own prior suggestion in place instead of stacking a
// new one, and so a cluster whose membership changes still updates rather
// than duplicates.
func (c Cluster) Key() string {
	if c.UpstreamRef != "" {
		return c.Repo + "@upstream:" + fingerprint([]string{normalizeUpstreamRef(c.UpstreamRef)})
	}
	if c.FindingKey != "" {
		return c.Repo + "@finding:" + fingerprint([]string{c.FindingKey})
	}
	return c.Repo + "@" + fingerprint(c.Files)
}

// Members returns the survivor followed by the superseded PRs.
func (c Cluster) Members() []PR {
	out := make([]PR, 0, len(c.Superseded)+1)
	out = append(out, c.Survivor)
	out = append(out, c.Superseded...)
	return out
}

// Targets returns the PRs a suggestion should be posted on.
//
// For an ordinary cluster that is the LATER PRs: the survivor's author did
// nothing wrong and does not need a notification, while the author of a
// duplicate does. For a bot series it is the survivor alone — one summary for
// the whole series, per #7469.
//
// A shared-upstream-ref cluster posts on EVERY member. Both authors believed
// they were porting the same fix and neither can see the other from their own
// PR, so both need the link in order to pick one; and deciding which of them
// is the survivor is deliberately left to a maintainer (#23767).
func (c Cluster) Targets() []PR {
	if c.UpstreamRef != "" {
		return append([]PR(nil), c.Members()...)
	}
	if c.BotSeries {
		return []PR{c.Survivor}
	}
	return append([]PR(nil), c.Superseded...)
}

// Options tunes Find. The zero value is usable and conservative.
type Options struct {
	// MinFiles is the smallest changed-file count a PR must have to be
	// clustered at all. Zero means DefaultMinFiles.
	MinFiles int
	// MaxFiles drops PRs above a file count where "same file set" stops being
	// a useful signal and starts being an expensive coincidence (a
	// tree-wide reformat). Zero means DefaultMaxFiles.
	MaxFiles int
	// MaxClusters caps the returned clusters. Zero means DefaultMaxClusters.
	MaxClusters int
	// BotAuthors are extra author logins to treat as a regenerating bot in
	// addition to the "[bot]" suffix GitHub App accounts carry. Matched
	// case-insensitively.
	BotAuthors []string
	// FindingKey returns a deterministic finding identity for a PR-like item.
	// Empty means the item does not carry a finding record and should only
	// participate in the legacy file-set pass.
	FindingKey func(PR) string
}

const (
	// DefaultMinFiles is 1: a single-file cluster IS informative (two PRs
	// both removing automerge from renovate.json is a real duplicate), it is
	// just also where the false positives live. Filtering it out would lose
	// true positives to buy nothing, since the output is a suggestion either
	// way.
	DefaultMinFiles = 1
	// DefaultMaxFiles bounds the other end. A 500-file PR matching another
	// 500-file PR is almost certainly two runs of the same generator, which
	// is already covered by the bot-series path; outside that, huge identical
	// sets are rare enough that excluding them costs nothing and keeps one
	// mega-cluster from crowding out the actionable ones.
	DefaultMaxFiles = 200
	// DefaultMaxClusters bounds a single sweep's output so a pathological
	// queue cannot produce unbounded suggestions.
	DefaultMaxClusters = 20
)

type clusterBucket struct {
	repo        string
	files       []string
	findingKey  string
	upstreamRef string
	members     []PR
}

// Find groups PRs whose normalized changed-file sets are identical, within a
// repo. Cross-repo clustering is deliberately not attempted: two repos sharing
// a path like .github/workflows/ci.yml is coincidence, not duplication.
//
// Drafts are excluded. A draft is not competing for the queue slot the sweep
// exists to free, and commenting on one is pure noise.
//
// Results are deterministic: clusters ordered by repo then survivor number,
// members ascending by number.
func Find(prs []PR, opts Options) []Cluster {
	minFiles := opts.MinFiles
	if minFiles <= 0 {
		minFiles = DefaultMinFiles
	}
	maxFiles := opts.MaxFiles
	if maxFiles <= 0 {
		maxFiles = DefaultMaxFiles
	}
	maxClusters := opts.MaxClusters
	if maxClusters <= 0 {
		maxClusters = DefaultMaxClusters
	}

	order := make([]string, 0, len(prs))
	buckets := make(map[string]*clusterBucket, len(prs))
	identityOrder := make([]string, 0, len(prs))
	identityBuckets := make(map[string]*clusterBucket, len(prs))
	upstreamOrder := make([]string, 0, len(prs))
	upstreamBuckets := make(map[string]*clusterBucket, len(prs))

	for _, pr := range prs {
		if pr.Draft || pr.Repo == "" || pr.Number <= 0 {
			continue
		}
		files := normalizeFiles(pr.Files)
		if len(files) < minFiles || len(files) > maxFiles {
			continue
		}
		key := pr.Repo + "@" + fingerprint(files)
		b, ok := buckets[key]
		if !ok {
			b = &clusterBucket{repo: pr.Repo, files: files}
			buckets[key] = b
			order = append(order, key)
		}
		copyPR := pr
		copyPR.Files = files
		b.members = append(b.members, copyPR)

		if opts.FindingKey != nil {
			findingKey := strings.TrimSpace(opts.FindingKey(copyPR))
			if findingKey != "" {
				idKey := pr.Repo + "@finding:" + findingKey
				ib, ok := identityBuckets[idKey]
				if !ok {
					ib = &clusterBucket{repo: pr.Repo, findingKey: findingKey}
					identityBuckets[idKey] = ib
					identityOrder = append(identityOrder, idKey)
				}
				ib.files = normalizeFiles(append(ib.files, files...))
				ib.members = append(ib.members, copyPR)
			}
		}
		for _, ref := range normalizeUpstreamRefs(pr.UpstreamRefs) {
			upKey := pr.Repo + "@upstream:" + normalizeUpstreamRef(ref)
			ub, ok := upstreamBuckets[upKey]
			if !ok {
				ub = &clusterBucket{repo: pr.Repo, upstreamRef: ref}
				upstreamBuckets[upKey] = ub
				upstreamOrder = append(upstreamOrder, upKey)
			}
			ub.files = normalizeFiles(append(ub.files, files...))
			ub.members = append(ub.members, copyPR)
		}
	}

	clusters := make([]Cluster, 0, len(order)+len(identityOrder)+len(upstreamOrder))
	clusterByMembers := map[string]int{}
	for _, key := range order {
		b := buckets[key]
		if len(b.members) < 2 {
			continue
		}
		c, ok := buildCluster(b, opts.BotAuthors, false)
		if !ok {
			continue
		}
		clusterByMembers[memberKey(c.Members())] = len(clusters)
		clusters = append(clusters, c)
	}
	for _, key := range identityOrder {
		b := identityBuckets[key]
		if len(b.members) < 2 {
			continue
		}
		c, ok := buildCluster(b, opts.BotAuthors, true)
		if !ok {
			continue
		}
		mkey := memberKey(c.Members())
		if i, ok := clusterByMembers[mkey]; ok {
			clusters[i] = c
			continue
		}
		clusterByMembers[mkey] = len(clusters)
		clusters = append(clusters, c)
	}
	// The shared-upstream-ref pass runs last and replaces a same-member
	// cluster from the weaker passes: an explicit "I port this commit/advisory"
	// is a stronger claim than a file-set coincidence, and its marker key is
	// what makes the comment a durable link between the two PRs (#23767).
	for _, key := range upstreamOrder {
		b := upstreamBuckets[key]
		if len(b.members) < 2 {
			continue
		}
		c, ok := buildCluster(b, opts.BotAuthors, false)
		if !ok {
			continue
		}
		mkey := memberKey(c.Members())
		if i, ok := clusterByMembers[mkey]; ok {
			clusters[i] = c
			continue
		}
		clusterByMembers[mkey] = len(clusters)
		clusters = append(clusters, c)
	}

	sort.SliceStable(clusters, func(i, j int) bool {
		if clusters[i].Repo != clusters[j].Repo {
			return clusters[i].Repo < clusters[j].Repo
		}
		return clusters[i].Survivor.Number < clusters[j].Survivor.Number
	})
	if len(clusters) > maxClusters {
		clusters = clusters[:maxClusters]
	}
	return clusters
}

// buildCluster turns a bucket into a cluster. ok is false when the bucket is
// one bot's independent jobs that merely share a file: renovate bumping
// different dependencies in one package.json, the false positive #7469 names.
// Those are not duplicates of each other at all. A finding identity or a
// byte-identical patch is evidence beyond the shared file, so those still
// cluster. A shared upstream reference is deliberately NOT such an exemption
// for a single bot: dependabot/renovate bodies routinely quote upstream
// owner/repo#N changelog PRs and advisory ids, so two bumps for different
// dependencies can cite the same ref without being the same job. The same-bot
// guard therefore applies to the upstream-ref pass too; only a same-job
// series (or a byte-identical patch) still clusters there.
func buildCluster(b *clusterBucket, botAuthors []string, identity bool) (Cluster, bool) {
	members := append([]PR(nil), b.members...)
	sort.Slice(members, func(i, j int) bool { return members[i].Number < members[j].Number })

	baseConfidence := gradeConfidence(members, identity)
	confidence := baseConfidence
	if b.upstreamRef != "" {
		confidence = ConfidenceSharedUpstreamRef
	}
	sameBot := sameBotAuthor(members, botAuthors)
	botSeries := sameBot && (baseConfidence == ConfidenceIdenticalDiff || sameJob(members))
	if sameBot && !botSeries && confidence != ConfidenceFindingIdentity {
		return Cluster{}, false
	}
	survivor := pickSurvivor(members, botSeries)
	superseded := make([]PR, 0, len(members)-1)
	for _, m := range members {
		if m.Number != survivor.Number {
			superseded = append(superseded, m)
		}
	}
	return Cluster{
		Repo:        b.repo,
		Files:       b.files,
		FindingKey:  b.findingKey,
		UpstreamRef: b.upstreamRef,
		Confidence:  confidence,
		BotSeries:   botSeries,
		Survivor:    survivor,
		Superseded:  superseded,
	}, true
}

func memberKey(members []PR) string {
	nums := make([]string, 0, len(members))
	for _, m := range members {
		nums = append(nums, fmt.Sprintf("%s#%d", m.Repo, m.Number))
	}
	sort.Strings(nums)
	return strings.Join(nums, ",")
}

// pickSurvivor chooses which PR the suggestion proposes keeping.
//
// Ordinary cluster: the EARLIEST PR. The first author to propose the change
// should not be asked to stand down in favour of someone who arrived later,
// and in the measured #7469 cases the earliest submission was also the more
// complete one. Ties (and missing timestamps) fall back to the lowest number,
// which is the same ordering by another name and keeps the result stable.
//
// Bot series: the NEWEST. A bot regenerating an artifact produces a strictly
// fresher output each run, so every earlier PR in the series is superseded by
// construction and keeping the oldest would propose merging stale data.
func pickSurvivor(members []PR, botSeries bool) PR {
	best := members[0]
	for _, m := range members[1:] {
		if botSeries {
			if newer(m, best) {
				best = m
			}
			continue
		}
		if newer(best, m) {
			best = m
		}
	}
	return best
}

// newer reports whether a was created after b, falling back to PR number when
// either timestamp is absent so the comparison is always total.
func newer(a, b PR) bool {
	if a.CreatedAt.IsZero() || b.CreatedAt.IsZero() || a.CreatedAt.Equal(b.CreatedAt) {
		return a.Number > b.Number
	}
	return a.CreatedAt.After(b.CreatedAt)
}

// sameBotAuthor reports whether every member is the same bot account. All
// three conditions matter: same author (two different bots are not a series),
// a bot account (a human resubmitting is NOT superseded by construction and
// must get the ordinary earliest-survives treatment), and more than one member.
// It is necessary for a series, not sufficient: see sameJob.
func sameBotAuthor(members []PR, extra []string) bool {
	if len(members) < 2 {
		return false
	}
	author := members[0].Author
	if !looksLikeBot(author, extra) {
		return false
	}
	for _, m := range members[1:] {
		if !strings.EqualFold(m.Author, author) {
			return false
		}
	}
	return true
}

// sameJob reports whether every member's title names the same job once the
// tokens a rerun changes are set aside. A regeneration bot titles every run
// alike ("chore: update churn", "regenerate X (2026-11-16)"); a dependency
// bot names the dependency, so "update dependency vue-tsc to v3.3.14" and
// "update dependency js-yaml to v5" are two jobs even though both edit
// package.json. The head branch cannot tell these apart: two open PRs never
// share one, whether they are reruns or separate bumps.
func sameJob(members []PR) bool {
	job := jobTitle(members[0].Title)
	for _, m := range members[1:] {
		if jobTitle(m.Title) != job {
			return false
		}
	}
	return true
}

var (
	// jobTitleHash matches a commit or digest hash: 7+ hex characters as one
	// word. Words without a digit ("deadbeef", "facade") are left alone.
	jobTitleHash = regexp.MustCompile(`\b[0-9a-f]{7,64}\b`)
	// jobTitleNumber matches a version, date or counter that starts a token
	// ("v3.3.14", "2026-11-16", "#42"), but not digits inside a name such as
	// "web3" or "python3", which identify the dependency.
	jobTitleNumber = regexp.MustCompile(`(^|[^a-z0-9])v?[0-9]+(?:[.\-_:+/][0-9]+)*`)
)

// jobTitle normalises a title to the job it names: lower-cased, whitespace
// collapsed, hashes and versions/dates/counters replaced by "#".
func jobTitle(title string) string {
	t := strings.ToLower(strings.Join(strings.Fields(title), " "))
	t = jobTitleHash.ReplaceAllStringFunc(t, func(s string) string {
		if strings.IndexAny(s, "0123456789") < 0 {
			return s
		}
		return "#"
	})
	return jobTitleNumber.ReplaceAllString(t, "${1}#")
}

func looksLikeBot(author string, extra []string) bool {
	a := strings.TrimSpace(author)
	if a == "" {
		return false
	}
	if strings.HasSuffix(strings.ToLower(a), "[bot]") {
		return true
	}
	for _, e := range extra {
		if strings.EqualFold(strings.TrimSpace(e), a) {
			return true
		}
	}
	return false
}

// gradeConfidence returns ConfidenceIdenticalDiff only when every member
// reports the SAME non-empty diff hash. An unknown hash on any member
// downgrades the whole cluster: "we could not check" must never render as "we
// checked and they match".
func gradeConfidence(members []PR, identity bool) Confidence {
	if identity {
		return ConfidenceFindingIdentity
	}
	first := members[0].DiffHash
	if first == "" {
		for _, m := range members[1:] {
			if m.DiffHash != "" {
				return ConfidenceSameFiles
			}
		}
		return ConfidenceUnknown
	}
	for _, m := range members[1:] {
		if m.DiffHash == "" || m.DiffHash != first {
			return ConfidenceSameFiles
		}
	}
	return ConfidenceIdenticalDiff
}

// IdenticalTo returns the numbers of the other cluster members whose diff is
// byte-identical to pr's. This is the per-pair form of the cluster-wide grade:
// in a three-PR cluster where two are identical and the third is a superset,
// the cluster grades as same-files but the identical pair is still worth
// naming, because it is the pair a human can collapse without reading code.
func (c Cluster) IdenticalTo(pr PR) []int {
	if pr.DiffHash == "" {
		return nil
	}
	var out []int
	for _, m := range c.Members() {
		if m.Number == pr.Number || m.DiffHash != pr.DiffHash {
			continue
		}
		out = append(out, m.Number)
	}
	sort.Ints(out)
	return out
}

// normalizeFiles sorts, trims and de-duplicates paths so two PRs listing the
// same files in different order fingerprint identically.
func normalizeFiles(files []string) []string {
	seen := make(map[string]struct{}, len(files))
	out := make([]string, 0, len(files))
	for _, f := range files {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if _, ok := seen[f]; ok {
			continue
		}
		seen[f] = struct{}{}
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

// normalizeUpstreamRefs de-duplicates the refs a PR carries case-insensitively
// while keeping the first-seen spelling for display. Ordering is by the folded
// key, so the order a body happens to list refs in cannot change the buckets a
// PR joins or the rendered evidence.
func normalizeUpstreamRefs(refs []string) []string {
	seen := make(map[string]struct{}, len(refs))
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		key := normalizeUpstreamRef(ref)
		if key == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, strings.TrimSpace(ref))
	}
	sort.Slice(out, func(i, j int) bool { return normalizeUpstreamRef(out[i]) < normalizeUpstreamRef(out[j]) })
	return out
}

// normalizeUpstreamRef folds case and surrounding whitespace into the bucket
// key. GitHub repo names, SHAs and GHSA ids are all case-insensitive as
// identities, so the same advisory written with different casing must light up
// one bucket; the original spelling is kept separately for the rendered text.
func normalizeUpstreamRef(ref string) string {
	return strings.ToLower(strings.TrimSpace(ref))
}

// fingerprint hashes a normalized path list. The separator is "\n", a byte no
// git path can contain, so no two distinct lists can collide by concatenation.
func fingerprint(files []string) string {
	sum := sha256.Sum256([]byte(strings.Join(files, "\n")))
	return hex.EncodeToString(sum[:])[:16]
}

// DiffFingerprint hashes a PR's (path, patch) pairs into the value that
// belongs in PR.DiffHash. Exported so the GitHub-facing sweep and its tests
// compute it the same way.
//
// The path is included, not just the patch, so two PRs applying the same hunk
// to different files do not collide. Pairs are sorted, so the order GitHub
// happens to return files in cannot change the hash.
func DiffFingerprint(patchByPath map[string]string) string {
	if len(patchByPath) == 0 {
		return ""
	}
	paths := make([]string, 0, len(patchByPath))
	for p := range patchByPath {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	h := sha256.New()
	for _, p := range paths {
		fmt.Fprintf(h, "%s\x00%s\x00", p, patchByPath[p])
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}
