package adminmcp

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/hivecommons/hive/pkg/prnotice"
)

// pr_follow_set: the caller's own watch list (hivecommons/hive#25217). It
// sends the POST the Activity monitor's Watch / Unwatch action sends and never
// touches another operator's record.

type prFollowSetOp struct{}

func (prFollowSetOp) Name() string { return WriteOpPRFollowSet }
func (prFollowSetOp) Description() string {
	return "Watch or unwatch one pull request for yourself through POST /api/pr-follow, the endpoint the Activity monitor's Watch / Unwatch action sends. Needs read-write or above; the watch list is always the caller's own. A watched PR notifies you on every event you enabled, through to merge or close, regardless of your repo, stage and author filters. The preview reads your watch list and refuses a change that is already in effect; write_confirm is refused if the list changed after the preview."
}
func (prFollowSetOp) InputSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{
		"repo":     map[string]any{"type": "string", "minLength": 1, "description": "owner/name, or a bare name the hive qualifies with project.org."},
		"number":   map[string]any{"type": "integer", "minimum": 1, "description": "The pull request number."},
		"watching": map[string]any{"type": "boolean", "description": "true to watch the PR, false to unwatch it."},
	}, "required": []string{"repo", "number", "watching"}, "additionalProperties": false}
}

// Preview checks the arguments only: ConfirmWrite re-runs it without a
// provider to compare the method and path.
func (op prFollowSetOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	repo, number, watching, err := parsePRFollowArgs(args)
	if err != nil {
		return WritePreview{}, err
	}
	return WritePreview{
		Operation:           WriteOpPRFollowSet,
		Summary:             "Watch or unwatch a pull request",
		Target:              fmt.Sprintf("%s#%d", repo, number),
		Request:             WriteRequest{Method: http.MethodPost, Path: prFollowPath, Body: map[string]any{"repo": repo, "number": number, "watching": watching}},
		WideningDisclosure:  "No widening: this changes your own watch list only.",
		ConfirmationMessage: "Preview this change through write_preview to see what it would do.",
	}, nil
}

func parsePRFollowArgs(args map[string]any) (string, int, bool, error) {
	if err := rejectUnknownKeys(args, WriteOpPRFollowSet, "repo", "number", "watching"); err != nil {
		return "", 0, false, err
	}
	repo := stringArg(args, "repo")
	if repo == "" {
		return "", 0, false, fmt.Errorf("%s.repo is required (owner/name, or a bare name)", WriteOpPRFollowSet)
	}
	number, err := positiveIntArg(args, "number")
	if err != nil {
		return "", 0, false, fmt.Errorf("%s.number must be a positive pull request number", WriteOpPRFollowSet)
	}
	watching, ok := boolArg(args, "watching")
	if !ok {
		return "", 0, false, fmt.Errorf("%s.watching is required: true to watch the PR, false to unwatch it", WriteOpPRFollowSet)
	}
	return repo, number, watching, nil
}

func (op prFollowSetOp) ConfirmGuard(ctx context.Context, args map[string]any, provider Provider) (string, error) {
	return confirmGuardFingerprint(op.PreviewWithProvider(ctx, args, provider))
}

func (op prFollowSetOp) PreviewWithProvider(ctx context.Context, args map[string]any, provider Provider) (WritePreview, error) {
	repo, number, watching, err := parsePRFollowArgs(args)
	if err != nil {
		return WritePreview{}, err
	}
	state, err := readPRNotificationsState(ctx, provider)
	if err != nil {
		return WritePreview{}, err
	}
	follows, ok := prSectionPart(state, "follows")
	if !ok {
		return WritePreview{}, prSectionPartRefusal(state, "follows", "your watch list needs a signed-in caller and this hive's notice store")
	}
	prefs, ok := prSectionPart(state, "prefs")
	if !ok {
		return WritePreview{}, prSectionPartRefusal(state, "prefs", "watching a PR needs read-write or above")
	}
	options, ok := prPrefsOptionsFrom(prefs)
	if !ok {
		return WritePreview{}, fmt.Errorf("the repositories this hive watches could not be read: the prefs answer carries no options; nothing was previewed")
	}
	canonical, err := prQualifyRepo(repo, options.repos)
	if err != nil {
		return WritePreview{}, err
	}
	canonical = strings.ToLower(canonical)
	key := prnotice.PRKey(canonical, number)
	watches, _ := stringsField(follows, "watches")
	already := false
	for _, w := range watches {
		if strings.EqualFold(strings.TrimSpace(w), key) {
			already = true
		}
	}
	if already == watching {
		if watching {
			return WritePreview{}, fmt.Errorf("you already watch %s; %s changes nothing", key, WriteOpPRFollowSet)
		}
		return WritePreview{}, fmt.Errorf("you do not watch %s; %s changes nothing", key, WriteOpPRFollowSet)
	}
	fingerprint, err := stateFingerprint(watches)
	if err != nil {
		return WritePreview{}, err
	}
	effects := []string{
		"Adds " + key + " to your watch list.",
		"From the next event on, " + key + " notifies you for every event you have enabled, through to merge or close, whatever your repo, stage and author filters say.",
	}
	summary := "Watch " + key
	confirmation := "Confirm watching " + key + "."
	if !watching {
		effects = []string{
			"Removes " + key + " from your watch list.",
			"From the next event on, " + key + " notifies you only when it matches the filters of an event you enabled.",
		}
		summary = "Unwatch " + key
		confirmation = "Confirm unwatching " + key + "."
	}
	effects = append(effects, "The change is recorded as your own operator action; nobody else's watch list or preferences change.")
	return WritePreview{
		Operation:           WriteOpPRFollowSet,
		Summary:             summary,
		Target:              key,
		Request:             WriteRequest{Method: http.MethodPost, Path: prFollowPath, Body: map[string]any{"repo": canonical, "number": number, "watching": watching}},
		Effects:             effects,
		WideningDisclosure:  "No widening: this changes your own watch list only. A watch never enables an event and never sends to a channel you did not choose.",
		ConfirmationMessage: confirmation,
		Details:             map[string]any{"pr": key, "repo": canonical, "number": number, "watching": watching},
		StateFingerprint:    fingerprint,
	}, nil
}
