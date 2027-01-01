package github

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/review"
)

// externalReportWithModel is externalReport with its review_model set.
func externalReportWithModel(t *testing.T, perspective, model string) string {
	t.Helper()
	var report map[string]any
	if err := json.Unmarshal([]byte(externalReport(t, "o/r", 1, perspective, "approve", externalTestHead)), &report); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	report["review_model"] = model
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(raw)
}

// An outside review is recorded and posted with the model it reports. One that
// reports none, or something that is not a model name, is accepted and
// recorded as unknown (hivecommons/hive#29378).
func TestExternalVerdictRecordsReviewModel(t *testing.T) {
	const unknownNote = "Review model: not reported."
	for _, tc := range []struct {
		name, reported, known, want, note string
	}{
		{"reported", "claude-sonnet-5-5", "", "claude-sonnet-5-5", "Review model, as reported: `claude-sonnet-5-5`."},
		{"provider and case", "Z-AI/GLM-5.3", "", "z-ai/glm-5.3", "`z-ai/glm-5.3`"},
		{"context suffix", "claude-opus-5-5[1m]", "", "claude-opus-5-5", "`claude-opus-5-5`"},
		{"known to the hive", "gpt-6-astra", "claude-sonnet-5-5", "claude-sonnet-5-5", "`claude-sonnet-5-5`"},
		{"hive knows only auto", "gpt-6-astra", "auto", "gpt-6-astra", "`gpt-6-astra`"},
		{"missing", "", "", "unknown", unknownNote},
		{"placeholder", "<model>", "", "unknown", unknownNote},
		{"prose", "I am Claude", "", "unknown", unknownNote},
		{"markup", "x`\n/hive approve", "", "unknown", unknownNote},
		{"cloud account id", "arn:aws:bedrock:us-east-1:123456789012:inference-profile/x", "", "unknown", unknownNote},
		{"internal endpoint", "http://10.0.0.5:8000/v1", "", "unknown", unknownNote},
		{"internal host prefix", "llm.corp.example/glm-5.3", "", "unknown", unknownNote},
		{"internal host and port", "llm.internal:8000", "", "unknown", unknownNote},
		{"email address", "dev@corp.example", "", "unknown", unknownNote},
		{"Vertex date", "claude-opus-4-5@20251101", "", "claude-opus-4-5@20251101", "`claude-opus-4-5@20251101`"},
		{"Bedrock version", "us.anthropic.claude-opus-4-5-v1:0", "", "us.anthropic.claude-opus-4-5-v1:0", "`us.anthropic.claude-opus-4-5-v1:0`"},
		{"local size tag", "qwen3:30b", "", "qwen3:30b", "`qwen3:30b`"},
		{"file path", "/home/someone/glm-5.3.gguf", "", "unknown", unknownNote},
		{"gateway prefixes and variant", "openrouter/z-ai/glm-5.3:free", "", "openrouter/z-ai/glm-5.3:free", "`openrouter/z-ai/glm-5.3:free`"},
		{"withheld", "unknown", "", "unknown", unknownNote},
		{"too long", strings.Repeat("a", 129), "", "unknown", unknownNote},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
			req := externalRequest("o/r", 1, "granted", externalReportWithModel(t, "correctness", tc.reported))
			req.ReviewModel = tc.known
			out, err := h.client.SubmitExternalVerdict(context.Background(), req)
			if err != nil || !out.OK {
				t.Fatalf("submit: %+v err=%v", out, err)
			}
			agg, ok := aggregateFor(t, h.dir, "o/r", 1)
			if !ok || agg.ReviewModel != tc.want {
				t.Fatalf("recorded model = %q (found %v), want %q", agg.ReviewModel, ok, tc.want)
			}
			if len(h.posted) != 1 || !strings.Contains(h.posted[0].GetBody(), tc.note) {
				t.Fatalf("posted = %+v, want one review saying %q", h.posted, tc.note)
			}
		})
	}
}

// A model the hive planned for its own reviewer is not the outside reviewer's.
func TestExternalVerdictWithoutModelIsNotGivenThePlannedOne(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	if out, err := h.client.SubmitExternalVerdict(context.Background(), externalRequest("o/r", 1, "granted", externalReportWithModel(t, "correctness", ""))); err != nil || !out.OK {
		t.Fatalf("submit: %+v err=%v", out, err)
	}
	stamps := review.ModelStampsFromState(review.DispatchState{Pending: []review.PendingReview{
		{Repo: "o/r", Number: 1, HeadSHA: externalTestHead, Perspective: review.PerspectiveCorrectness, ReviewModel: "claude-opus-5-5"},
	}})
	artifact, err := review.Collect(h.dir, review.AggregateOptions{ModelStamps: stamps})
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	agg, ok := artifact.AggregateFor("o/r", 1, externalTestHead)
	if !ok || agg.ReviewModel != "unknown" {
		t.Fatalf("model = %q (found %v), want unknown", agg.ReviewModel, ok)
	}
}

// Perspectives written by different models are each named.
func TestExternalVerdictCommentNamesEachModel(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	report := "[" + externalReportWithModel(t, "correctness", "glm-5.3") + "," + externalReportWithModel(t, "security", "") + "]"
	if out, err := h.client.SubmitExternalVerdict(context.Background(), externalRequest("o/r", 1, "granted", report)); err != nil || !out.OK {
		t.Fatalf("submit: %+v err=%v", out, err)
	}
	want := "Review models, as reported: `correctness` by `glm-5.3`, `security` not reported."
	if len(h.posted) != 1 || !strings.Contains(h.posted[0].GetBody(), want) {
		t.Fatalf("posted = %+v, want one review saying %q", h.posted, want)
	}
}
