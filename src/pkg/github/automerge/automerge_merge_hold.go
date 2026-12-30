package automerge

import (
	"regexp"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

// mergeHoldLabel returns the first label that holds a merge: anything of the
// hold set or the do-not-merge family. The sentinel label is left to the lanes'
// own gate, which lets a trusted author past it.
func (c *Engine) mergeHoldLabel(labels []string) string {
	sentinel := c.sentinelLabelName()
	for _, l := range labels {
		if sentinel != "" && strings.EqualFold(strings.TrimSpace(l), sentinel) {
			continue
		}
		if hgithub.IsDoNotMergeLabel(l) || c.isHeld([]string{l}) {
			return strings.TrimSpace(l)
		}
	}
	return ""
}

// refuseMergeHold is the last word before every merge the engine makes itself,
// on the pull request as GitHub has it now (hivecommons/hive#28402).
func (c *Engine) refuseMergeHold(pr *gh.PullRequest) error {
	if label := c.mergeHoldLabel(labelNames(pr.Labels)); label != "" {
		return &hgithub.MergeHoldError{Label: label, Number: pr.GetNumber()}
	}
	return nil
}

// provenanceHoldLabel is the label whose origin the stage pass reads:
// wornHoldLabel's, else a do-not-merge hold somebody set.
func provenanceHoldLabel(labels []string) string {
	if l := wornHoldLabel(labels); l != "" {
		return l
	}
	for _, l := range []string{"do-not-merge/hold", "do-not-merge"} {
		if hasLabelFold(labels, l) {
			return l
		}
	}
	return ""
}

const (
	// holdCommandSlack is how long before the label a bot may have been asked
	// for it.
	holdCommandSlack = 2 * time.Minute
	holdReasonMax    = 200
)

var holdCommandRE = regexp.MustCompile(`(?mi)^/hold([ \t].*)?\r?$`)

// holdCommandBefore finds who asked the bot that labelled a pull request at
// since for it, with a `/hold` comment, and the reason given there. The bot is
// only the messenger.
func holdCommandBefore(comments []*gh.IssueComment, since time.Time) (by, reason string) {
	for i := len(comments) - 1; i >= 0; i-- {
		cm := comments[i]
		at := cm.GetCreatedAt().Time
		if at.After(since.Add(time.Second)) || at.Before(since.Add(-holdCommandSlack)) {
			continue
		}
		body := cm.GetBody()
		m := holdCommandRE.FindStringSubmatchIndex(body)
		if m == nil {
			continue
		}
		args := ""
		if m[2] >= 0 {
			args = strings.TrimSpace(body[m[2]:m[3]])
		}
		if strings.EqualFold(args, "cancel") {
			continue
		}
		words := strings.Fields(strings.ReplaceAll(args+" "+body[m[1]:], "@", ""))
		text := []rune(strings.Join(words, " "))
		if len(text) > holdReasonMax {
			text = append(text[:holdReasonMax-1], '…')
		}
		return strings.ToLower(hgithub.SafeGetLogin(cm.GetUser())), string(text)
	}
	return "", ""
}
