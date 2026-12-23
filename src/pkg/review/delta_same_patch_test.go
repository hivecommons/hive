package review

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The diff-based carry (hivecommons/hive#25873): when a new head's three-dot
// diff against its base is identical to a head that already carries a
// complete verdict, the verdict answers the same effective change and is
// carried. These tests pin the safety conditions the planner enforces:
//
//   - an identical patch with a complete approve bundle carries, and the
//     record names the source head and when it was recorded;
//   - a changes_requested patch carries as changes_requested, never approve;
//   - a bundle missing a configured perspective does not carry;
//   - a head whose patch actually changed is reviewed, not carried.

// samePatchPR is a PR at sha2 whose diff against its base is identical to the
// reviewed head sha1's.
func samePatchPR() PullRequest {
	pr := dispatchPR("sha2")
	// planDelta reads the prior verdict under the qualified repo name.
	pr.Repo = "acme/hive"
	pr.DeltaDiff = &DeltaDiff{
		PreviousHead: "sha1",
		Known:        true,
		SamePRPatch:  true,
		// The compare from sha1 to sha2 is a rebase: every commit shows up.
		// The planner must ignore this size and carry on SamePRPatch.
		Files:          []DeltaFile{{Path: "src/a.go", Additions: 40, Deletions: 40}},
		BaseDeltaFiles: []string{"src/docs/guide.md"},
	}
	return pr
}

func TestPlanDeltaSamePatchCarrySafety(t *testing.T) {
	tests := []struct {
		name       string
		verdict    Verdict
		drop       Perspective
		samePatch  bool
		withAsk    bool
		wantMode   deltaMode
		wantCarry  bool
		wantVerdic Verdict
	}{
		{
			name: "identical patch and complete approve carries",
			// priorAggregate covers every default perspective.
			verdict: VerdictApprove, samePatch: true,
			wantMode: deltaModeTrivial, wantCarry: true, wantVerdic: VerdictApprove,
		},
		{
			name:    "identical patch and changes_requested stays changes_requested",
			verdict: VerdictChangesRequested, samePatch: true, withAsk: true,
			wantMode: deltaModeTrivial, wantCarry: true, wantVerdic: VerdictChangesRequested,
		},
		{
			name:    "changes_requested with nothing readable is not carried",
			verdict: VerdictChangesRequested, samePatch: true, withAsk: false,
			wantMode: deltaModeDelta, wantCarry: false,
		},
		{
			name:    "a bundle missing a configured perspective is not carried",
			verdict: VerdictApprove, drop: PerspectiveSecurity, samePatch: true,
			wantMode: deltaModeDelta, wantCarry: false,
		},
		{
			name:    "a patch that changed is reviewed, not carried",
			verdict: VerdictApprove, samePatch: false,
			wantMode: deltaModeDelta, wantCarry: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			prior := priorAggregate("sha1", tc.verdict, deltaNow.Add(-time.Hour))
			if tc.withAsk {
				prior.Findings = append(prior.Findings, flagged("src/a.go", 12, "nil deref"))
			}
			if tc.drop != "" {
				delete(prior.Perspectives, tc.drop)
			}
			pr := samePatchPR()
			pr.DeltaDiff.SamePRPatch = tc.samePatch
			mode, ctx, gotPrior := planDelta(pr, Artifact{Items: []Aggregate{prior}}, DispatchState{}, deltaOpts(reviewer("r1")), deltaNow)
			if mode != tc.wantMode {
				t.Fatalf("mode = %v, want %v", mode, tc.wantMode)
			}
			if !tc.wantCarry {
				if ctx != nil && ctx.SamePatch {
					t.Fatal("a non-carrying head was marked SamePatch")
				}
				return
			}
			if ctx == nil || !ctx.SamePatch || len(ctx.Files) != 0 {
				t.Fatalf("carry context = %+v, want SamePatch with no delta files", ctx)
			}
			agg := restampAggregate(gotPrior, pr, *ctx, deltaNow)
			if agg.Verdict != tc.wantVerdic {
				t.Fatalf("carried verdict = %q, want %q", agg.Verdict, tc.wantVerdic)
			}
			if agg.Verdict == VerdictApprove && tc.verdict != VerdictApprove {
				t.Fatal("a negative verdict was converted into an approval")
			}
			if agg.Delta == nil || !agg.Delta.SamePatch || !agg.Delta.Trivial {
				t.Fatalf("carry record = %+v, want SamePatch and Trivial", agg.Delta)
			}
			if agg.Delta.PreviousHead != "sha1" {
				t.Fatalf("carry record previous head = %q, want sha1", agg.Delta.PreviousHead)
			}
			if !agg.Delta.PreviousRecordedAt.Equal(deltaNow.Add(-time.Hour)) {
				t.Fatalf("carry record source time = %v, want %v", agg.Delta.PreviousRecordedAt, deltaNow.Add(-time.Hour))
			}
			if !agg.Delta.CarriedAt.Equal(deltaNow) || !agg.RecordedAt.Equal(deltaNow) {
				t.Fatalf("carry time = %v / recorded = %v, want %v", agg.Delta.CarriedAt, agg.RecordedAt, deltaNow)
			}
			if len(agg.Delta.BaseDelta) != 1 || agg.Delta.BaseDelta[0] != "src/docs/guide.md" {
				t.Fatalf("carry base delta = %v, want the moved base path", agg.Delta.BaseDelta)
			}
			if agg.CarriedWithoutReading() {
				t.Fatal("a same-patch carry was treated as an unread carry and would be dropped")
			}

			// The PR note is visible and names the source head and times.
			body, ok := CarriedReviewNotice(DeltaRestamp{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, PreviousHead: "sha1", Aggregate: agg})
			if !ok {
				t.Fatal("same-patch carry produced no PR notice")
			}
			for _, want := range []string{"sha1", "sha2", "src/docs/guide.md", "No reviewer read this head"} {
				if !strings.Contains(body, want) {
					t.Fatalf("notice does not mention %q:\n%s", want, body)
				}
			}
		})
	}
}

// TestRecordDeltaRestampsMarksHeadReviewed proves the record the queue reads:
// a same-patch carry is a settled aggregate for the new head, so the reviewer
// lane's reviewed=true, review_incomplete=false predicate withholds it. It
// also pins the note-posted round trip (the aggregate is recorded before the
// PR note is posted, then re-recorded with NotePosted once it landed) and the
// carry times' omitzero encoding.
func TestRecordDeltaRestampsMarksHeadReviewed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "review-verdicts.json")
	prior := priorAggregate("sha1", VerdictApprove, deltaNow.Add(-time.Hour))
	pr := samePatchPR()
	ctx := DeltaContext{PreviousHead: "sha1", DiffKnown: true, SamePatch: true, BaseDelta: []string{"src/docs/guide.md"}}
	agg := restampAggregate(prior, pr, ctx, deltaNow)
	if _, err := RecordDeltaRestamps(path, []DeltaRestamp{{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, PreviousHead: "sha1", Aggregate: agg}}, deltaNow); err != nil {
		t.Fatalf("RecordDeltaRestamps: %v", err)
	}
	artifact, err := LoadArtifact(path)
	if err != nil {
		t.Fatalf("LoadArtifact: %v", err)
	}
	got, ok := artifact.AggregateFor(prior.Repo, pr.Number, pr.HeadSHA)
	if !ok {
		t.Fatal("the carried head has no aggregate after recording")
	}
	if got.Verdict != VerdictApprove || got.Verdict == VerdictIncomplete {
		t.Fatalf("carried aggregate verdict = %q, want a settled approve", got.Verdict)
	}
	if got.Delta == nil || got.Delta.PreviousHead != "sha1" || !got.Delta.SamePatch {
		t.Fatalf("record lost its carry metadata: %+v", got.Delta)
	}
	if got.Delta.NotePosted {
		t.Fatal("record claims the carry note was posted before anything posted it")
	}
	// The re-record after a successful post sets NotePosted on the same
	// entry, so a reader (the stage tracker) can claim the note only once it
	// is on the PR.
	posted := got
	posted.Delta.NotePosted = true
	if _, err := RecordDeltaRestamps(path, []DeltaRestamp{{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, PreviousHead: "sha1", Aggregate: posted}}, deltaNow.Add(time.Minute)); err != nil {
		t.Fatalf("RecordDeltaRestamps (posted): %v", err)
	}
	if artifact, err = LoadArtifact(path); err != nil {
		t.Fatalf("LoadArtifact (posted): %v", err)
	}
	if got, ok = artifact.AggregateFor(prior.Repo, pr.Number, pr.HeadSHA); !ok || !got.Delta.NotePosted {
		t.Fatalf("posted carry record = %+v", got.Delta)
	}
	// A record with no carry times (a carry built outside restampAggregate,
	// such as the scoped delta carry, where CarriedAt and PreviousRecordedAt
	// are zero) must not serialize a zero time: omitempty on time.Time never
	// drops one, which is why the carry times use omitzero.
	plain := prior
	plain.HeadSHA = pr.HeadSHA
	plain.Delta = &DeltaReviewInfo{PreviousHead: "sha1", Trivial: true, ChangedLines: 3, Note: "re-stamped from sha1: identical tree"}
	plainPath := filepath.Join(t.TempDir(), "plain-restamp.json")
	if _, err := RecordDeltaRestamps(plainPath, []DeltaRestamp{{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, PreviousHead: "sha1", Aggregate: plain}}, deltaNow); err != nil {
		t.Fatalf("RecordDeltaRestamps (plain): %v", err)
	}
	raw, err := os.ReadFile(plainPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if bytes.Contains(raw, []byte("0001-01-01")) {
		t.Fatalf("a restamp without carry times serializes a zero time:\n%s", raw)
	}
}
