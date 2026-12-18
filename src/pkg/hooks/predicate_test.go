package hooks

import "testing"

// TestPRTransitionPredicatesReadEveryDocumentedAttribute is the CEL half of the
// PR transition contract: every attribute key the catalog and src/docs/hooks.md
// document must be readable from a `when:` predicate, for the transition that
// carries it. A key that compiled but never matched would be the "hook you
// believe is armed" failure the closed catalog exists to prevent, so each case
// also proves the predicate goes false when the attributes are absent.
func TestPRTransitionPredicatesReadEveryDocumentedAttribute(t *testing.T) {
	const (
		testRepo = "hivecommons/hive"
		testPR   = "25210"
		testTime = "2026-12-18T17:15:00Z"
	)
	cases := []struct {
		name       string
		transition Transition
		when       string
		attrs      map[string]string
	}{
		{
			name:       "pr_stage_changed reads repo, number, title, url, author, author_kind, from_stage, to_stage, observed_at",
			transition: TransitionPRStageChanged,
			when: `t.repo == "hivecommons/hive" &&
				attr(t.attrs, "number") == "25210" &&
				attr(t.attrs, "title") == "Add PR hook transitions" &&
				attr(t.attrs, "url") == "https://github.com/hivecommons/hive/pull/25210" &&
				attr(t.attrs, "author") == "clubanderson" &&
				attr(t.attrs, "author_kind") == "human" &&
				attr(t.attrs, "from_stage") == "needs-author" &&
				attr(t.attrs, "to_stage") == "returned-to-contributor" &&
				attr(t.attrs, "observed_at") == "2026-12-18T17:15:00Z"`,
			attrs: map[string]string{
				"number":      testPR,
				"title":       "Add PR hook transitions",
				"url":         "https://github.com/hivecommons/hive/pull/25210",
				"author":      "clubanderson",
				"author_kind": "human",
				"from_stage":  "needs-author",
				"to_stage":    "returned-to-contributor",
				"observed_at": testTime,
			},
		},
		{
			name:       "pr_merged reads repo, number, title, url, author, author_kind, observed_at, merged_by, merge_path",
			transition: TransitionPRMerged,
			when: `t.repo == "hivecommons/hive" &&
				attr(t.attrs, "number") == "25210" &&
				attr(t.attrs, "title") == "Add PR hook transitions" &&
				attr(t.attrs, "url") != "" &&
				attr(t.attrs, "author") == "clubanderson" &&
				attr(t.attrs, "author_kind") == "clanker" &&
				attr(t.attrs, "observed_at") == "2026-12-18T17:15:00Z" &&
				attr(t.attrs, "merged_by") == "clubanderson" &&
				attr(t.attrs, "merge_path") == "sweep"`,
			attrs: map[string]string{
				"number":      testPR,
				"title":       "Add PR hook transitions",
				"url":         "https://github.com/hivecommons/hive/pull/25210",
				"author":      "clubanderson",
				"author_kind": "clanker",
				"observed_at": testTime,
				"merged_by":   "clubanderson",
				"merge_path":  "sweep",
			},
		},
		{
			name:       "pr_closed reads repo, number, title, url, author, author_kind, observed_at, closed_by",
			transition: TransitionPRClosed,
			when: `t.repo == "hivecommons/hive" &&
				attr(t.attrs, "number") == "25210" &&
				attr(t.attrs, "title") == "Add PR hook transitions" &&
				attr(t.attrs, "url") != "" &&
				attr(t.attrs, "author") == "clubanderson" &&
				attr(t.attrs, "author_kind") == "hive" &&
				attr(t.attrs, "observed_at") == "2026-12-18T17:15:00Z" &&
				attr(t.attrs, "closed_by") == "clubanderson"`,
			attrs: map[string]string{
				"number":      testPR,
				"title":       "Add PR hook transitions",
				"url":         "https://github.com/hivecommons/hive/pull/25210",
				"author":      "clubanderson",
				"author_kind": "hive",
				"observed_at": testTime,
				"closed_by":   "clubanderson",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pred, err := compilePredicate(tc.when)
			if err != nil {
				t.Fatalf("predicate did not compile: %v", err)
			}
			payload := Payload{Transition: tc.transition, Repo: testRepo, Attrs: tc.attrs}
			if !pred.matches(payload, nil) {
				t.Error("predicate should match a payload carrying every documented attribute")
			}

			// Absent attrs read as "" via attr(), so the predicate must decline
			// rather than raise and be treated as a silent no-match forever.
			payload.Attrs = nil
			if pred.matches(payload, nil) {
				t.Error("predicate must not match a payload with no attrs")
			}
		})
	}
}

// TestPRStageChangedIsRawAndUnsettled pins the documented behaviour: the
// transition fires for every observed move, so a predicate cannot expect a
// settle window to have been applied. A flap between two stages is two
// distinct payloads, and both match the same plain stage predicate.
func TestPRStageChangedIsRawAndUnsettled(t *testing.T) {
	pred, err := compilePredicate(`t.transition == "pr_stage_changed" && attr(t.attrs, "to_stage") == "needs-author"`)
	if err != nil {
		t.Fatalf("predicate did not compile: %v", err)
	}
	for _, from := range []string{"fixing", "needs-author", "returned-to-contributor"} {
		payload := Payload{
			Transition: TransitionPRStageChanged,
			Repo:       "hivecommons/hive",
			Attrs:      map[string]string{"from_stage": from, "to_stage": "needs-author"},
		}
		if !pred.matches(payload, nil) {
			t.Errorf("from_stage %q: every move into needs-author must match the raw transition", from)
		}
	}
}
