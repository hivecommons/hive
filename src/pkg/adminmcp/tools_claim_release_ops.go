package adminmcp

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// repository.item_claim_release: an owner releases another person's issue
// claim (hivecommons/hive#24823). It sends the request `hivectl unclaim
// --force` and the dashboard's Release claim button send, DELETE
// /api/claims/{owner}/{repo}/{number} with force, so the release posts the
// ledger line, removes the claimed-by label and updates the stage exactly as
// a holder's own release does, and the endpoint writes the claim_release
// audit row with the caller, the previous holder and the reason. The endpoint
// refuses a forced release from anyone but a hive owner.
//
// The preview reads the claim through claims_list (owner, repo and number
// select the one claim) and shows its holder, kind, since and expiry;
// write_confirm reads it again and refuses when the claim changed, so a
// confirmation never releases a claim someone took after the preview.
const (
	WriteOpRepositoryItemClaimRelease = "repository.item_claim_release"
	claimReleaseMaxReason             = 500
)

type itemClaimReleaseOp struct{}

func claimReleaseWriteOps() []WriteOp { return []WriteOp{itemClaimReleaseOp{}} }

// ClaimsListReadPath is the request claims_list makes: the whole list, or
// with owner, repo and number the one issue's claim (GET
// /api/claims/{owner}/{repo}/{number}, which answers {"held": false} when
// nobody holds it).
func ClaimsListReadPath(args map[string]any) (string, error) {
	if stringArg(args, "owner") == "" && stringArg(args, "repo") == "" && args["number"] == nil {
		path, _ := ReadPath(ToolClaimsList, LimitFromArgs(args))
		return path, nil
	}
	owner, repo, number, err := itemTargetArgs(args)
	if err != nil {
		return "", fmt.Errorf("claims_list reads one claim with owner, repo and number together: %w", err)
	}
	return claimPath(owner, repo, number), nil
}

func claimPath(owner, repo string, number int) string {
	return "/api/claims/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/" + strconv.Itoa(number)
}

func (itemClaimReleaseOp) Name() string { return WriteOpRepositoryItemClaimRelease }
func (itemClaimReleaseOp) Description() string {
	return "Release the issue claim someone else holds on one issue through DELETE /api/claims/{owner}/{repo}/{number} with force, the request `hivectl unclaim --force` and the dashboard's Release claim button send. Owner only: the endpoint refuses anyone else. reason is required and is recorded in the claim ledger comment and the audit log with you as the actor and the previous holder. The preview shows the current holder, kind, since and expiry; write_confirm is refused if the claim changed after the preview. The issue is free for the next pass once released."
}
func (itemClaimReleaseOp) InputSchema() map[string]any {
	return itemSchema(map[string]any{"reason": map[string]any{"type": "string", "minLength": 1, "maxLength": claimReleaseMaxReason}}, "reason")
}
func (op itemClaimReleaseOp) Preview(ctx context.Context, args map[string]any) (WritePreview, error) {
	return op.PreviewWithProvider(ctx, args, nil)
}

// ConfirmGuard reads the claim again at write_confirm: a different holder, or
// the same holder's claim taken again, refuses the confirmation.
func (op itemClaimReleaseOp) ConfirmGuard(ctx context.Context, args map[string]any, provider Provider) (string, error) {
	preview, err := op.PreviewWithProvider(ctx, args, provider)
	if err != nil {
		return "", fmt.Errorf("write_confirm reads the claim again before releasing it, and that check refused this change; preview it again: %w", err)
	}
	return preview.StateFingerprint, nil
}

func (itemClaimReleaseOp) PreviewWithProvider(ctx context.Context, args map[string]any, provider Provider) (WritePreview, error) {
	owner, repo, number, err := itemTargetArgs(args)
	if err != nil {
		return WritePreview{}, err
	}
	reason, err := requiredString(args, "reason")
	if err != nil {
		return WritePreview{}, err
	}
	reason = strings.TrimSpace(reason)
	if len(reason) > claimReleaseMaxReason {
		return WritePreview{}, fmt.Errorf("reason exceeds %d characters", claimReleaseMaxReason)
	}
	target := itemRef(owner, repo, number)
	request := WriteRequest{Method: http.MethodDelete, Path: claimPath(owner, repo, number), Body: map[string]any{"force": true, "reason": reason}}
	details := map[string]any{"owner": owner, "repo": repo, "number": number, "reason": reason}
	preview := WritePreview{
		Operation:           WriteOpRepositoryItemClaimRelease,
		Summary:             "Release the claim on " + target,
		Target:              target,
		Request:             request,
		WideningDisclosure:  "No widening: this operation releases exactly one issue's claim. The issue becomes free for agents, relays and people on the next pass.",
		ConfirmationMessage: "Confirm releasing the claim on " + target + ".",
		Details:             details,
	}
	if provider == nil {
		// ConfirmWrite re-runs Preview without a provider only to compare
		// the method and path; ConfirmGuard reads the claim itself.
		return preview, nil
	}
	data, err := provider.Read(ctx, ToolClaimsList, map[string]any{"owner": owner, "repo": repo, "number": number})
	if err != nil {
		return WritePreview{}, fmt.Errorf("the claim on %s could not be read, so the preview cannot name its holder; nothing was previewed: %v", target, err)
	}
	body, _ := data.(map[string]any)
	if body == nil {
		return WritePreview{}, fmt.Errorf("the claim on %s could not be read: claims_list returned no object; nothing was previewed", target)
	}
	claim, _ := body["claim"].(map[string]any)
	if held, _ := body["held"].(bool); !held || claim == nil {
		return WritePreview{}, fmt.Errorf("nobody holds a claim on %s; there is nothing to release", target)
	}
	holder, kind := stringField(claim, "holder"), stringField(claim, "kind")
	since, expires := stringField(claim, "claimed_at"), stringField(claim, "expires_at")
	details["holder"] = holder
	details["kind"] = kind
	details["since"] = since
	details["expires_at"] = expires
	if hive := stringField(claim, "hive"); hive != "" {
		details["hive"] = hive
	}
	preview.Summary = fmt.Sprintf("Release %s's claim (%s) on %s", holder, kind, target)
	preview.Effects = []string{
		fmt.Sprintf("Releases the claim %s (%s) has held on %s since %s, due to expire at %s, as an owner override.", holder, kind, target, since, expires),
		"The claim ledger comment on the issue records the release with your reason, the hive/claimed-by label comes off and the issue's stage is updated, as when the holder releases it.",
		"The audit log records claim_release with you as the actor, the previous holder and your reason.",
	}
	preview.StateFingerprint = strings.Join([]string{holder, kind, stringField(claim, "holder_id"), since}, "|")
	return preview, nil
}
