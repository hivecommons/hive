package spekmarker

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	labelsPrefix        = "<!-- spek:labels"
	labelsFormatVersion = 1
)

type labelsEnvelope struct {
	Version int      `json:"version"`
	Labels  []string `json:"labels"`
}

// FormatLabels renders the labels a publish gave an RFC as a hidden block for
// its body, so the release that later files the plan's tasks gives each task
// the same labels instead of none and instead of the RFC's live labels
// (hivecommons/hive#23699). It returns "" when there are no labels.
// json.Marshal escapes `<`, `>` and `&`, so a label cannot close the comment.
func FormatLabels(labels []string) (string, error) {
	if len(labels) == 0 {
		return "", nil
	}
	raw, err := json.Marshal(labelsEnvelope{Version: labelsFormatVersion, Labels: labels})
	if err != nil {
		return "", fmt.Errorf("encoding spek:labels: %w", err)
	}
	return labelsPrefix + "\n" + string(raw) + "\n" + planSuffix, nil
}

// ParseLabels extracts the labels block FormatLabels wrote. found is false
// when the body has no `<!-- spek:labels ... -->` block (an RFC published
// before the block existed); found is true and err is non-nil when a block
// is present but malformed.
func ParseLabels(body string) ([]string, bool, error) {
	rest := body
	for {
		start := strings.Index(rest, labelsPrefix)
		if start < 0 {
			return nil, false, nil
		}
		rest = rest[start+len(labelsPrefix):]
		if rest == "" || !isSpace(rest[0]) {
			continue
		}
		end := strings.Index(rest, planSuffix)
		if end < 0 {
			return nil, true, errors.New("unterminated spek:labels block")
		}
		var env labelsEnvelope
		dec := json.NewDecoder(strings.NewReader(strings.TrimSpace(rest[:end])))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&env); err != nil {
			return nil, true, fmt.Errorf("decoding spek:labels: %w", err)
		}
		if _, err := dec.Token(); !errors.Is(err, io.EOF) {
			return nil, true, errors.New("decoding spek:labels: trailing data")
		}
		if env.Version != labelsFormatVersion {
			return nil, true, fmt.Errorf("unsupported spek:labels version %d", env.Version)
		}
		return env.Labels, true, nil
	}
}
