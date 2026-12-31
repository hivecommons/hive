package proxy

import (
	"bytes"
	"compress/zlib"
	"crypto/sha1"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func testPackBody(t *testing.T, objs ...[2]any) []byte {
	t.Helper()
	var buf bytes.Buffer
	cmd := "0000000000000000000000000000000000000000 1111111111111111111111111111111111111111 refs/heads/x\x00 report-status"
	fmt.Fprintf(&buf, "%04x%s0000", len(cmd)+4, cmd)
	var pack bytes.Buffer
	pack.WriteString("PACK")
	_ = binary.Write(&pack, binary.BigEndian, uint32(2))
	_ = binary.Write(&pack, binary.BigEndian, uint32(len(objs)))
	for _, o := range objs {
		typ, data := o[0].(int), []byte(o[1].(string))
		size := len(data)
		b := byte(typ<<4) | byte(size&0x0f)
		size >>= 4
		for size > 0 {
			pack.WriteByte(b | 0x80)
			b = byte(size & 0x7f)
			size >>= 7
		}
		pack.WriteByte(b)
		zw := zlib.NewWriter(&pack)
		_, _ = zw.Write(data)
		_ = zw.Close()
	}
	sum := sha1.Sum(pack.Bytes())
	pack.Write(sum[:])
	buf.Write(pack.Bytes())
	return buf.Bytes()
}

func testCommit(author, committer, msg string, parents int) string {
	var sb strings.Builder
	sb.WriteString("tree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\n")
	for i := 0; i < parents; i++ {
		sb.WriteString("parent 2222222222222222222222222222222222222222\n")
	}
	fmt.Fprintf(&sb, "author %s 1700000000 +0000\ncommitter %s 1700000000 +0000\n\n%s\n", author, committer, msg)
	return sb.String()
}

func pushReq(body []byte) *http.Request {
	r, _ := http.NewRequest(http.MethodPost, "https://github.com/o/r.git/git-receive-pack", bytes.NewReader(body))
	return r
}

func TestPushSignoffRefusal(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	lane := "scanner <scanner@hive.kubestellar.io>"
	person := "Andy <andy@example.com>"
	signed := "msg\n\nSigned-off-by: scanner <scanner@hive.kubestellar.io>"
	cases := []struct {
		name    string
		commit  string
		refused bool
	}{
		{"lane own signed", testCommit(lane, lane, signed, 1), false},
		{"lane own unsigned", testCommit(lane, lane, "msg", 1), true},
		{"forged signoff on person commit", testCommit(person, lane, signed, 1), true},
		{"forged signoff author person committer person", testCommit(person, person, signed, 1), true},
		{"person commit unsigned by lane", testCommit(person, person, "msg", 1), false},
		{"lane merge unsigned", testCommit(lane, lane, "merge", 2), false},
		// Committer addresses are forgeable, including GitHub's web address.
		{"github committer with lane signoff", testCommit(person, "GitHub <noreply@github.com>", signed, 1), true},
		{"lookalike github committer", testCommit(person, "GitHub <noreply@github.com.example>", signed, 1), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := testPackBody(t, [2]any{1, tc.commit}, [2]any{3, "blob data"})
			req := pushReq(body)
			_, refused, _ := pushSignoffRefusal(req, "scanner", nil)
			if refused != tc.refused {
				t.Fatalf("refused = %v, want %v", refused, tc.refused)
			}
			got, _ := io.ReadAll(req.Body)
			if !bytes.Equal(got, body) {
				t.Fatalf("body not restored")
			}
		})
	}
}

func TestPushSignoffRefusalFailClosedAndSkips(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	if _, refused, _ := pushSignoffRefusal(pushReq([]byte("0000garbage")), "scanner", nil); !refused {
		t.Fatal("unparseable push must be refused")
	}
	body := testPackBody(t, [2]any{1, testCommit("scanner <scanner@hive.kubestellar.io>", "scanner <scanner@hive.kubestellar.io>", "msg", 1)})
	if _, refused, _ := pushSignoffRefusal(pushReq(body), "", nil); refused {
		t.Fatal("unnamed agent must not be inspected")
	}
	get, _ := http.NewRequest(http.MethodGet, "https://github.com/o/r.git/info/refs", nil)
	if _, refused, _ := pushSignoffRefusal(get, "scanner", nil); refused {
		t.Fatal("non-push must pass")
	}
}

func packObjBytes(typ int, extra []byte, payload []byte) []byte {
	var out bytes.Buffer
	size := len(payload)
	b := byte(typ<<4) | byte(size&0x0f)
	size >>= 4
	for size > 0 {
		out.WriteByte(b | 0x80)
		b = byte(size & 0x7f)
		size >>= 7
	}
	out.WriteByte(b)
	out.Write(extra)
	zw := zlib.NewWriter(&out)
	_, _ = zw.Write(payload)
	_ = zw.Close()
	return out.Bytes()
}

func deltaVarintBytes(n int) []byte {
	var out []byte
	for {
		b := byte(n & 0x7f)
		n >>= 7
		if n > 0 {
			out = append(out, b|0x80)
			continue
		}
		return append(out, b)
	}
}

// insertOnlyDelta builds a delta that rewrites base into target with literals.
func insertOnlyDelta(baseLen int, target string) []byte {
	d := append(deltaVarintBytes(baseLen), deltaVarintBytes(len(target))...)
	for t := []byte(target); len(t) > 0; {
		n := min(len(t), 127)
		d = append(d, byte(n))
		d = append(d, t[:n]...)
		t = t[n:]
	}
	return d
}

func wrapPack(objs ...[]byte) []byte {
	var pack bytes.Buffer
	pack.WriteString("PACK")
	_ = binary.Write(&pack, binary.BigEndian, uint32(2))
	_ = binary.Write(&pack, binary.BigEndian, uint32(len(objs)))
	for _, o := range objs {
		pack.Write(o)
	}
	sum := sha1.Sum(pack.Bytes())
	pack.Write(sum[:])
	return pack.Bytes()
}

func pktCmd(caps string) []byte {
	cmd := "0000000000000000000000000000000000000000 1111111111111111111111111111111111111111 refs/heads/x\x00" + caps
	return []byte(fmt.Sprintf("%04x%s0000", len(cmd)+4, cmd))
}

func TestPushSignoffRefusalDeltifiedCommit(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	lane := "scanner <scanner@hive.kubestellar.io>"
	signed := "msg\n\nSigned-off-by: scanner <scanner@hive.kubestellar.io>"
	base := testCommit(lane, lane, signed, 1)
	bad := testCommit(lane, lane, "unsigned", 1)
	good := testCommit(lane, lane, signed+"\n\nmore", 1)
	for _, tc := range []struct {
		name    string
		target  string
		refused bool
	}{{"unsigned delta commit", bad, true}, {"signed delta commit", good, false}} {
		t.Run(tc.name, func(t *testing.T) {
			baseObj := packObjBytes(1, nil, []byte(base))
			// OFS offset encoding of len(baseObj) (git big-endian varint).
			n := len(baseObj)
			off := []byte{byte(n & 0x7f)}
			for n >>= 7; n > 0; n >>= 7 {
				n--
				off = append([]byte{byte(n&0x7f) | 0x80}, off...)
			}
			deltaObj := packObjBytes(6, off, insertOnlyDelta(len(base), tc.target))
			body := append(pktCmd(" report-status"), wrapPack(baseObj, deltaObj)...)
			if _, refused, _ := pushSignoffRefusal(pushReq(body), "scanner", nil); refused != tc.refused {
				t.Fatalf("refused = %v, want %v", refused, tc.refused)
			}
		})
	}
}

func TestPushSignoffRefusalThinDeltaStartingCommit(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	lane := "scanner <scanner@hive.kubestellar.io>"
	target := testCommit(lane, lane, "unsigned", 1)
	deltaObj := packObjBytes(7, make([]byte, 20), insertOnlyDelta(10, target))
	body := append(pktCmd(" report-status"), wrapPack(deltaObj)...)
	if _, refused, _ := pushSignoffRefusal(pushReq(body), "scanner", nil); !refused {
		t.Fatal("thin delta that inserts a commit header must be refused")
	}
	blob := packObjBytes(7, make([]byte, 20), insertOnlyDelta(10, "plain file text"))
	body = append(pktCmd(" report-status"), wrapPack(blob)...)
	if _, refused, _ := pushSignoffRefusal(pushReq(body), "scanner", nil); refused {
		t.Fatal("thin blob delta must pass")
	}
}

func TestPushSignoffRefusalPushOptions(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	lane := "scanner <scanner@hive.kubestellar.io>"
	pack := packObjBytes(1, nil, []byte(testCommit(lane, lane, "msg\n\nSigned-off-by: scanner <scanner@hive.kubestellar.io>", 1)))
	opt := "ci.skip"
	body := append(pktCmd(" report-status push-options"), []byte(fmt.Sprintf("%04x%s0000", len(opt)+4, opt))...)
	body = append(body, wrapPack(pack)...)
	if reason, refused, _ := pushSignoffRefusal(pushReq(body), "scanner", nil); refused {
		t.Fatalf("push with push-options must be inspected, not refused: %s", reason)
	}
}

func TestPushSignoffRefusalShallowPushOptions(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	lane := "scanner <scanner@hive.kubestellar.io>"
	pack := packObjBytes(1, nil, []byte(testCommit(lane, lane, "unsigned", 1)))
	// A shallow clone sends "shallow <oid>" lines before the first command,
	// so the capabilities are not on pkt-line 0.
	shallow := "shallow 2222222222222222222222222222222222222222\n"
	body := []byte(fmt.Sprintf("%04x%s", len(shallow)+4, shallow))
	body = append(body, pktCmd(" report-status push-options")...)
	opt := "ci.skip"
	body = append(body, []byte(fmt.Sprintf("%04x%s0000", len(opt)+4, opt))...)
	body = append(body, wrapPack(pack)...)
	reason, refused, _ := pushSignoffRefusal(pushReq(body), "scanner", nil)
	if !refused || strings.Contains(reason, "no packfile") {
		t.Fatalf("shallow push with push-options must be parsed and its unsigned lane commit refused, got refused=%v reason=%q", refused, reason)
	}
}

func TestPushSignoffRefusalOversizeClosesConnection(t *testing.T) {
	body := append(pktCmd(" report-status"), make([]byte, maxPushSignoffBody+1)...)
	_, refused, closeConn := pushSignoffRefusal(pushReq(body), "scanner", nil)
	if !refused || !closeConn {
		t.Fatalf("oversize push: refused=%v closeConn=%v, want both true", refused, closeConn)
	}
}

// A commit's size comes from the pusher-controlled pack header; one above
// maxPushDelta must be refused before it is inflated into memory.
func TestPushSignoffRefusalOversizeCommitObject(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	obj := packObjBytes(1, nil, make([]byte, maxPushDelta+1))
	body := append(pktCmd(" report-status"), wrapPack(obj)...)
	reason, refused, _ := pushSignoffRefusal(pushReq(body), "scanner", nil)
	if !refused || !strings.Contains(reason, "too large to check") {
		t.Fatalf("oversize commit object: refused=%v reason=%q, want refused as too large", refused, reason)
	}
}

// Lanes on App-authored hives commit as the App bot's noreply address
// (agentGitIdentity), not <lane>@HIVE_GIT_BOT_EMAIL_DOMAIN; the check must
// treat both as the lane's own identity.
func TestPushSignoffRefusalAcceptsBothLaneIdentities(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	appBot := func() (int64, string) { return 280983584, "hivecommons-hive[bot]" }
	domainLane := "scanner <scanner@hive.kubestellar.io>"
	appLane := "scanner <280983584+hivecommons-hive[bot]@users.noreply.github.com>"
	person := "Andy <andy@example.com>"
	signedBy := func(ident string) string { return "msg\n\nSigned-off-by: " + ident }
	cases := []struct {
		name    string
		appBot  pushAppBotIdentity
		commit  string
		refused bool
	}{
		{"domain identity signed", appBot, testCommit(domainLane, domainLane, signedBy(domainLane), 1), false},
		{"domain identity unsigned", appBot, testCommit(domainLane, domainLane, "msg", 1), true},
		// Shaped like db007d0: author, committer and sign-off are the App noreply.
		{"app identity signed", appBot, testCommit(appLane, appLane, signedBy(appLane), 1), false},
		{"app identity unsigned", appBot, testCommit(appLane, appLane, "msg", 1), true},
		{"app identity forged on person commit", appBot, testCommit(person, appLane, signedBy(appLane), 1), true},
		{"app signoff on github committer", appBot, testCommit(person, "GitHub <noreply@github.com>", signedBy(appLane), 1), true},
		{"app identity unsigned without app bot", nil, testCommit(appLane, appLane, "msg", 1), false},
		{"app identity unsigned with unresolved app bot", func() (int64, string) { return 0, "" }, testCommit(appLane, appLane, "msg", 1), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := testPackBody(t, [2]any{1, tc.commit})
			reason, refused, _ := pushSignoffRefusal(pushReq(body), "scanner", tc.appBot)
			if refused != tc.refused {
				t.Fatalf("refused = %v (%s), want %v", refused, reason, tc.refused)
			}
		})
	}
}

func TestGitHubProxyAppBotIdentityFunc(t *testing.T) {
	p := &GitHubProxy{}
	if p.pushAppBotIdentity() != nil {
		t.Fatal("no App bot identity is installed by default")
	}
	p.SetAppBotIdentityFunc(func() (int64, string) { return 7, "bot[bot]" })
	if id, login := p.pushAppBotIdentity()(); id != 7 || login != "bot[bot]" {
		t.Fatalf("pushAppBotIdentity = %d, %q", id, login)
	}
	p.SetAppBotIdentityFunc(nil)
	if p.pushAppBotIdentity() != nil {
		t.Fatal("nil must clear the App bot identity")
	}
}

// The sign-off guard is wired for GitHub hosts only (#19297): Forgejo lane
// identities are not modelled, so a Forgejo push must not reach it.
func TestPushSignoffGuardGitHubHostsOnly(t *testing.T) {
	if !IsGitHubHost("github.com") {
		t.Fatal("github.com must be a GitHub host so in-pod pushes are checked")
	}
	if IsGitHubHost("forgejo.example.com") {
		t.Fatal("a Forgejo host must not be treated as a GitHub host")
	}
}

// The object count comes from the pusher-controlled pack header; a pack that
// claims more than maxPushPackObjects is refused before any object is walked.
func TestPushSignoffRefusalTooManyPackObjects(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	lane := "scanner <scanner@hive.kubestellar.io>"
	pack := wrapPack(packObjBytes(1, nil, []byte(testCommit(lane, lane, "msg\n\nSigned-off-by: "+lane, 1))))
	binary.BigEndian.PutUint32(pack[8:12], maxPushPackObjects+1)
	body := append(pktCmd(" report-status"), pack...)
	reason, refused, _ := pushSignoffRefusal(pushReq(body), "scanner", nil)
	if !refused || !strings.Contains(reason, "objects") {
		t.Fatalf("pack over the object cap: refused=%v reason=%q, want refused", refused, reason)
	}
}

// A normal multi-commit pack, with trees, blobs and a delta of a commit mixed
// in, still parses through the shared inflater and is judged per commit.
func TestPushSignoffRefusalMultiCommitPack(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	lane := "scanner <scanner@hive.kubestellar.io>"
	person := "Andy <andy@example.com>"
	signed := "msg\n\nSigned-off-by: " + lane
	for _, tc := range []struct {
		name    string
		last    string
		refused bool
	}{
		{"all signed", testCommit(lane, lane, signed+"\n\nthird", 1), false},
		{"last unsigned", testCommit(lane, lane, "unsigned", 1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := testCommit(lane, lane, signed, 1)
			objs := [][]byte{
				packObjBytes(1, nil, []byte(base)),
				packObjBytes(2, nil, []byte("tree payload")),
				packObjBytes(3, nil, []byte("blob payload")),
				packObjBytes(1, nil, []byte(testCommit(person, person, "person msg", 1))),
			}
			// OFS delta of the first commit, as git emits for a commit series.
			n := 0
			for _, o := range objs {
				n += len(o)
			}
			off := []byte{byte(n & 0x7f)}
			for n >>= 7; n > 0; n >>= 7 {
				n--
				off = append([]byte{byte(n&0x7f) | 0x80}, off...)
			}
			objs = append(objs, packObjBytes(6, off, insertOnlyDelta(len(base), tc.last)))
			body := append(pktCmd(" report-status"), wrapPack(objs...)...)
			commits, err := parsePushCommits(body)
			if err != nil || len(commits) != 3 {
				t.Fatalf("parsePushCommits = %d commits, err %v; want 3 commits", len(commits), err)
			}
			if reason, refused, _ := pushSignoffRefusal(pushReq(body), "scanner", nil); refused != tc.refused {
				t.Fatalf("refused = %v (%s), want %v", refused, reason, tc.refused)
			}
		})
	}
}

// Commits and resolved commit deltas are held until the pack is parsed, so
// their total is capped: a chain of tiny OFS deltas that each copy a ~1 MiB
// commit is refused once the retained bytes pass maxPushSignoffBody.
func TestPushSignoffRefusalTooManyRetainedCommitBytes(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	lane := "scanner <scanner@hive.kubestellar.io>"
	msg := "msg\n\nSigned-off-by: " + lane + "\n\n"
	head := testCommit(lane, lane, msg, 1)
	base := testCommit(lane, lane, msg+strings.Repeat("x", maxPushDelta-1000-len(head)), 1)
	objs := [][]byte{packObjBytes(1, nil, []byte(base))}
	n := len(objs[0])
	// Copy the whole base: offset 0 (no offset bytes), 3-byte length.
	delta := append(deltaVarintBytes(len(base)), deltaVarintBytes(len(base))...)
	delta = append(delta, 0x80|0x10|0x20|0x40, byte(len(base)), byte(len(base)>>8), byte(len(base)>>16))
	for len(objs)*len(base) <= maxPushSignoffBody {
		off := n
		enc := []byte{byte(off & 0x7f)}
		for off >>= 7; off > 0; off >>= 7 {
			off--
			enc = append([]byte{byte(off&0x7f) | 0x80}, enc...)
		}
		o := packObjBytes(6, enc, delta)
		objs = append(objs, o)
		n += len(o)
	}
	body := append(pktCmd(" report-status"), wrapPack(objs...)...)
	reason, refused, _ := pushSignoffRefusal(pushReq(body), "scanner", nil)
	if !refused || !strings.Contains(reason, "commits over") {
		t.Fatalf("pack over the retained commit cap: refused=%v reason=%q, want refused", refused, reason)
	}
}

// packObjHeader encodes a pack object header for typ claiming size, whatever
// the zlib stream that follows it inflates to.
func packObjHeader(typ int, size int64) []byte {
	var out []byte
	b := byte(typ<<4) | byte(size&0x0f)
	size >>= 4
	for size > 0 {
		out = append(out, b|0x80)
		b = byte(size & 0x7f)
		size >>= 7
	}
	return append(out, b)
}

func zlibStream(t *testing.T, payload []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	_, _ = zw.Write(payload)
	_ = zw.Close()
	return buf.Bytes()
}

// A non-commit object's declared size comes from the pusher-controlled pack
// header; one claiming more than maxPushObject is refused before any of it is
// inflated, like a commit over maxPushDelta (#29220).
func TestPushSignoffRefusalOversizeTreeObject(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	obj := append(packObjHeader(2, maxPushObject+1), zlibStream(t, []byte("tree data"))...)
	body := append(pktCmd(" report-status"), wrapPack(obj)...)
	reason, refused, _ := pushSignoffRefusal(pushReq(body), "scanner", nil)
	if !refused || !strings.Contains(reason, "too large to check") {
		t.Fatalf("oversize tree object: refused=%v reason=%q, want refused as too large", refused, reason)
	}
}

// A zlib stream that inflates past its object's declared size is cut off by
// the LimitReader and refused, and so is one that falls short: without the
// bound, a single object inside the 64 MiB body could cost tens of GiB of
// hashing or discarding before the parse finishes (#29220).
func TestPushSignoffRefusalInflationPastDeclaredSize(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	thin := insertOnlyDelta(10, "plain file text far longer than the header claims")
	for _, tc := range []struct {
		name     string
		typ      int
		extra    []byte
		declared int64
		payload  []byte
	}{
		{"blob inflating past its header", 3, nil, 5, []byte("hello world, longer than five bytes")},
		{"blob falling short of its header", 3, nil, 100, []byte("short")},
		{"tree inflating past its header", 2, nil, 4, []byte("tree payload")},
		{"thin delta inflating past its header", 7, make([]byte, 20), 5, thin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := append(packObjHeader(tc.typ, tc.declared), tc.extra...)
			obj = append(obj, zlibStream(t, tc.payload)...)
			body := append(pktCmd(" report-status"), wrapPack(obj)...)
			reason, refused, _ := pushSignoffRefusal(pushReq(body), "scanner", nil)
			if !refused || !strings.Contains(reason, "header said") {
				t.Fatalf("size-dishonest object: refused=%v reason=%q, want refused on size mismatch", refused, reason)
			}
		})
	}
}

// The pack's total inflation is budgeted, not only each object's: a 64 MiB
// body can hide ~64 GiB of zlib inflation across many objects that each stay
// under maxPushObject, so per-object caps alone cannot bound the CPU cost
// (#29220).
func TestPushSignoffRefusalPackInflationBudget(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	// One honest 1 MiB tree, repeated until the repeats alone pass the budget.
	tree := packObjBytes(2, nil, make([]byte, 1<<20))
	objs := make([][]byte, int(maxPushInflation)/(1<<20)+2)
	for i := range objs {
		objs[i] = tree
	}
	body := append(pktCmd(" report-status"), wrapPack(objs...)...)
	reason, refused, _ := pushSignoffRefusal(pushReq(body), "scanner", nil)
	if !refused || !strings.Contains(reason, "inflates past") {
		t.Fatalf("pack over the inflation budget: refused=%v reason=%q, want refused", refused, reason)
	}
}

// A REF_DELTA whose base is an in-pack tree resolves through the tree's sha,
// so the tree's hash must stay exact behind the inflation bound: if it
// drifted, the delta would fall to the thin-push path and be refused for
// visibly starting a commit.
func TestPushSignoffRefusalDeltaOfInPackTree(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	payload := []byte("tree payload")
	tree := packObjBytes(2, nil, payload)
	h := sha1.New()
	fmt.Fprintf(h, "tree %d\x00", len(payload))
	_, _ = h.Write(payload)
	// The delta's literal starts a commit header, so only a resolved base
	// keeps the push unrefused.
	delta := packObjBytes(7, h.Sum(nil), insertOnlyDelta(len(payload), "tree 4b825dc looks like a commit"))
	body := append(pktCmd(" report-status"), wrapPack(tree, delta)...)
	reason, refused, _ := pushSignoffRefusal(pushReq(body), "scanner", nil)
	if refused {
		t.Fatalf("delta of an in-pack tree must resolve by sha and be skipped, not refused: %s", reason)
	}
}
