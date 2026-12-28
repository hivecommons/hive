package github

import (
	"context"
	"strings"
)

// PersonAppliedLabel reports the first label of labels whose newest
// `labeled` event on repo#number was not made by one of the hive's own
// accounts (its App bot, an additional hive bot login, or the configured
// ai_author): a person's park, or a label the timeline cannot attribute to
// the hive at all. It is "" when every label was last applied by the hive.
// A label the hive removed and somebody re-added counts as that person's:
// the newest event decides, the rule the `/hive approve` release and the
// claim reconciler already read (hivecommons/hive#26216,
// hivecommons/hive#25982). A label with no labeled event in the timeline is
// not the hive's either — a caller that must not act over a person's label
// must not act over one it cannot attribute (the same fail-closed rule as
// HiveAppliedStageLabels). A timeline that cannot be read returns the error.
func (c *Client) PersonAppliedLabel(ctx context.Context, repo string, number int, labels []string) (string, error) {
	if c == nil || c.client == nil {
		return "", ErrNoGitHubClient
	}
	want := make([]string, 0, len(labels))
	for _, l := range labels {
		if l = strings.TrimSpace(l); l != "" {
			want = append(want, l)
		}
	}
	if len(want) == 0 || number <= 0 {
		return "", nil
	}
	owner, name := c.splitRepo(repo)
	events, err := c.listIssueLabelEvents(ctx, owner, name, number)
	if err != nil {
		return "", err
	}
	actor := map[string]string{}
	for _, ev := range events {
		if ev.Event == "labeled" {
			actor[strings.ToLower(strings.TrimSpace(ev.Label))] = safeGetLogin(ev.Actor)
		}
	}
	for _, label := range want {
		if who, ok := actor[strings.ToLower(label)]; !ok || !c.IsOwnAccountLogin(who) {
			return label, nil
		}
	}
	return "", nil
}
