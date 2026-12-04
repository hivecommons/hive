#!/usr/bin/env bash
# Bump the pinned LiteLLM catalog commit and fixture.
#
# Usage: ./scripts/bump-litellm-catalog.sh <full-40-char-SHA>
#
# This script:
# 1. Verifies the SHA exists in BerriAI/litellm via GitHub API
# 2. Fetches the model_prices_and_context_window.json from that commit
# 3. Updates the fixture file in src/pkg/tokens/testdata/
# 4. Updates the LiteLLMCatalogCommit constant in src/pkg/tokens/pricing.go
# 5. Runs the drift report test to show the new baseline
#
# Example:
#   ./scripts/bump-litellm-catalog.sh d9fb72a48650c3688bcaffb7add12a2f057587cc

set -euo pipefail

if [[ $# -ne 1 ]]; then
    echo "Usage: $0 <full-40-char-SHA>"
    echo "Example: $0 d9fb72a48650c3688bcaffb7add12a2f057587cc"
    exit 1
fi

NEW_SHA="$1"
SHORT_SHA="${NEW_SHA:0:7}"
REPO_ROOT="$(git rev-parse --show-toplevel)"
PRICING_GO="$REPO_ROOT/src/pkg/tokens/pricing.go"
FIXTURE_DIR="$REPO_ROOT/src/pkg/tokens/testdata"
OLD_FIXTURE="$FIXTURE_DIR/litellm-catalog-*.json"
NEW_FIXTURE="$FIXTURE_DIR/litellm-catalog-$SHORT_SHA.json"
CATALOG_URL="https://raw.githubusercontent.com/BerriAI/litellm/$NEW_SHA/model_prices_and_context_window.json"
API_URL="https://api.github.com/repos/BerriAI/litellm/commits/$NEW_SHA"

echo "=== Bumping LiteLLM catalog to $NEW_SHA ==="

# 1. Verify SHA exists via GitHub API
echo "Verifying commit exists..."
if ! gh api "$API_URL" --jq '.sha' >/dev/null 2>&1; then
    echo "ERROR: Commit $NEW_SHA not found in BerriAI/litellm"
    exit 1
fi
echo "✓ Commit verified via GitHub API"

# 2. Fetch the catalog
echo "Fetching catalog from $CATALOG_URL ..."
if ! curl -sfL "$CATALOG_URL" -o "$NEW_FIXTURE"; then
    echo "ERROR: Failed to fetch catalog (HTTP error)"
    exit 1
fi
echo "✓ Catalog saved to $NEW_FIXTURE"

# 3. Validate JSON
if ! jq empty "$NEW_FIXTURE" 2>/dev/null; then
    echo "ERROR: Downloaded file is not valid JSON"
    rm -f "$NEW_FIXTURE"
    exit 1
fi
echo "✓ JSON validation passed"

# 4. Remove old fixture(s)
for f in $OLD_FIXTURE; do
    if [[ -f "$f" && "$f" != "$NEW_FIXTURE" ]]; then
        echo "Removing old fixture: $f"
        rm -f "$f"
    fi
done

# 5. Update the constant in pricing.go
echo "Updating LiteLLMCatalogCommit constant in $PRICING_GO ..."
sed -i.bak -E "s/const LiteLLMCatalogCommit = \"[a-f0-9]{40}\"/const LiteLLMCatalogCommit = \"$NEW_SHA\"/" "$PRICING_GO"
rm -f "$PRICING_GO.bak"
echo "✓ Constant updated"

# 6. Verify the change
echo ""
echo "=== Verification ==="
echo "New constant value:"
grep 'const LiteLLMCatalogCommit' "$PRICING_GO"
echo ""
echo "New fixture:"
ls -lh "$NEW_FIXTURE"
echo ""
echo "Running drift report test to show new baseline..."
cd "$REPO_ROOT/src" && go test -run TestLiteLLMPriceDriftReport ./pkg/tokens -v 2>&1 | head -50

echo ""
echo "=== Done ==="
echo "Next steps:"
echo "  1. Review the drift report above"
echo "  2. Run all token tests: go test ./pkg/tokens/..."
echo "  3. Commit changes: git add src/pkg/tokens/pricing.go src/pkg/tokens/testdata/litellm-catalog-$SHORT_SHA.json"
echo "  4. Update any model prices in modelPrices if you want to align with upstream"
