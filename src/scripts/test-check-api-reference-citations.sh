#!/usr/bin/env bash
# test-check-api-reference-citations.sh — exercises
# check-api-reference-citations.sh against a small throwaway fixture tree:
# citations whose cited file registers the route, a row no cited file
# registers, a line-number citation, an over-long route row and a duplicate
# row (hivecommons/hive#6628, #15299, #22720, #28954).
set -u -o pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHECKER_SRC="${HERE}/check-api-reference-citations.sh"
TMP_ROOT="${HERE}/../.test-tmp"
mkdir -p "$TMP_ROOT"
TMP="$(mktemp -d "$TMP_ROOT/api-reference-citations.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

fail=0
pass() { echo "  ok: $*"; }
bad()  { echo "  FAIL: $*"; fail=1; }

# Fixture tree: src/scripts/check-api-reference-citations.sh (a copy of the
# real checker, so it resolves SRC_ROOT the same way it does in the repo)
# alongside src/docs/api-reference.md, src/pkg/widget/routes.go and the
# pkg/hub package its package-qualified constant lives in.
FIXTURE_SRC="${TMP}/src"
mkdir -p "${FIXTURE_SRC}/scripts" "${FIXTURE_SRC}/docs" "${FIXTURE_SRC}/pkg/widget" "${FIXTURE_SRC}/pkg/hub"
cp "$CHECKER_SRC" "${FIXTURE_SRC}/scripts/check-api-reference-citations.sh"
chmod +x "${FIXTURE_SRC}/scripts/check-api-reference-citations.sh"
CHECKER="${FIXTURE_SRC}/scripts/check-api-reference-citations.sh"
DOC="${FIXTURE_SRC}/docs/api-reference.md"
ROUTES="${FIXTURE_SRC}/pkg/widget/routes.go"

cat > "$ROUTES" <<'EOF'
package widget

// Legacy route note: "GET /api/widgets/legacy" is kept for backwards compat.
func (s *Server) register() {
	s.mux.HandleFunc("GET /api/widgets", s.handleList)
	s.mux.HandleFunc("POST /api/widgets", s.handleCreate)
	s.mux.Handle("GET /api/widgets/legacy", s.legacyHandler)
	s.mux.HandleFunc("GET "+hub.WidgetStatus, s.handleStatus)
}
EOF
cat > "${FIXTURE_SRC}/pkg/hub/paths.go" <<'EOF'
package hub

// WidgetStatus is cited from pkg/widget by package-qualified name.
const WidgetStatus = "/api/widgets/status"
EOF

# The Source column cites route-registration sites as `pkg/<file>.go`, with
# no line number (hivecommons/hive#28954). Every row below verifies against
# the fixture's registrations, including a multi-method row (each Method on
# it is checked on its own) and a row registered through a package-qualified
# constant.
write_clean_doc() {
cat > "$DOC" <<'EOF'
# Fixture API reference

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/widgets` | Public | List widgets | `pkg/widget/routes.go` |
| `POST` | `/api/widgets` | Public | Create widget | `pkg/widget/routes.go` |
| `GET`/`POST` | `/api/widgets` | Public | List and create widgets in one row | `pkg/widget/routes.go` |
| `GET` | `/api/widgets/legacy` | Public | Legacy widget list | `pkg/widget/routes.go` |
| `GET` | `/api/widgets/status` | Public | Status, registered through a package-qualified constant | `pkg/widget/routes.go` |
EOF
}

# The doc line number of the first line containing $1.
line_of() { grep -nF -m1 -- "$1" "$DOC" | cut -d: -f1; }

# Assert the captured checker output contains the fixed string $1, reported
# as $2 on failure with the whole output for context.
expect_line() {
  if printf '%s\n' "$output" | grep -qF -- "$1"; then
    pass "$2"
  else
    bad "$2"
    printf '%s\n' "$output" | sed 's/^/      | /'
  fi
}

# Case 1: every row's cited file registers its route, so a plain run passes.
write_clean_doc

output=$("$CHECKER" "$DOC" 2>&1)
rc=$?

if [ "$rc" -eq 0 ]; then
  pass "checker exits 0 when every cited file registers its route"
else
  bad "expected exit 0 on a clean doc, got ${rc}"
  echo "$output" | sed 's/^/      | /'
fi

if printf '%s\n' "$output" | grep -qF 'api-reference citations: every route row cites a file that registers it.'; then
  pass "success message is printed"
else
  bad "expected the success message on a clean doc"
fi

# Case 2: rows whose cited file does not register the route fail as DRIFT —
# a route registered nowhere, a route cited to a file that is gone, a row
# whose Source cell cites no file at all, and a multi-method row one of
# whose methods is registered nowhere.
cat >> "$DOC" <<'EOF'
| `GET` | `/api/widgets/missing` | Public | Registered nowhere | `pkg/widget/routes.go` |
| `GET` | `/api/widgets/gone` | Public | Cites a file that is gone | `pkg/widget/gone.go` |
| `GET` | `/api/widgets/empty` | Public | No Source cell at all | |
| `PUT`/`DELETE` | `/api/widgets` | Public | Neither method is registered | `pkg/widget/routes.go` |
EOF

output=$("$CHECKER" "$DOC" 2>&1)
rc=$?

if [ "$rc" -eq 1 ]; then
  pass "checker exits 1 on drifted citations"
else
  bad "expected exit 1 on drifted citations, got ${rc}"
  echo "$output" | sed 's/^/      | /'
fi

expect_line "DRIFT api-reference.md:$(line_of '`/api/widgets/missing`') GET /api/widgets/missing -> pkg/widget/routes.go (no cited file registers it)" \
  "a row registered nowhere is reported as DRIFT"
expect_line "DRIFT api-reference.md:$(line_of '`/api/widgets/gone`') GET /api/widgets/gone -> pkg/widget/gone.go (no cited file registers it)" \
  "a citation to a missing file is reported as DRIFT"
expect_line "DRIFT api-reference.md:$(line_of '`/api/widgets/empty`') GET /api/widgets/empty (Source cell cites no pkg/<file>.go)" \
  "a row whose Source cell cites no file is reported as DRIFT"
expect_line "DRIFT api-reference.md:$(line_of '`PUT`/`DELETE`') PUT /api/widgets -> pkg/widget/routes.go (no cited file registers it)" \
  "each method of a multi-method row is checked (PUT)"
expect_line "DRIFT api-reference.md:$(line_of '`PUT`/`DELETE`') DELETE /api/widgets -> pkg/widget/routes.go (no cited file registers it)" \
  "each method of a multi-method row is checked (DELETE)"

# Case 3 (hivecommons/hive#28954): a `pkg/<file>.go:<line>` citation fails
# as LINENO, in a route row or in prose.
cat >> "$DOC" <<'EOF'
| `GET` | `/api/widgets/lineno` | Public | A line-number citation | `pkg/widget/routes.go:2` |

The registration site used to be cited in prose as `pkg/widget/routes.go:4`.
EOF

output=$("$CHECKER" "$DOC" 2>&1)
rc=$?

if [ "$rc" -eq 1 ]; then
  pass "checker exits 1 on a line-number citation"
else
  bad "expected exit 1 on a line-number citation, got ${rc}"
  echo "$output" | sed 's/^/      | /'
fi

expect_line "LINENO api-reference.md:$(line_of '`/api/widgets/lineno`') pkg/widget/routes.go:2 (cite the file without a line number)" \
  "a line-number citation in a route row is reported as LINENO"
expect_line "LINENO api-reference.md:$(line_of 'used to be cited in prose') pkg/widget/routes.go:4 (cite the file without a line number)" \
  "a line-number citation in prose is reported as LINENO"

# Case 4: --fix stays accepted for compatibility and does nothing — the run
# still fails and no page is rewritten.
before="$(cat "$DOC")"
output=$("$CHECKER" --fix "$DOC" 2>&1)
rc=$?

if [ "$rc" -ne 0 ]; then
  pass "--fix still exits non-zero while a drifted citation remains"
else
  bad "--fix exited 0 despite a drifted citation"
fi

if [ "$(cat "$DOC")" = "$before" ]; then
  pass "--fix rewrites nothing"
else
  bad "--fix changed the page"
  diff <(printf '%s\n' "$before") "$DOC" | sed 's/^/      | /'
fi

# Case 5 (hivecommons/hive#28954): a route row over 1,000 characters fails
# as LONGROW; the detail belongs in a `### <METHOD> <path>` section.
{
  printf '| `GET` | `/api/widgets/long` | Public | '
  for _ in 1 2 3 4 5 6 7 8; do
    printf 'This row carries far more detail than any table cell should, because its author never moved the route description into the per-route section the page links to; '
  done
  printf '| `pkg/widget/routes.go` |\n'
} >> "$DOC"
long_line="$(line_of '`/api/widgets/long`')"
long_len="$(awk -v n="$long_line" 'NR == n { print length }' "$DOC")"

output=$("$CHECKER" "$DOC" 2>&1)
rc=$?

if [ "$rc" -eq 1 ]; then
  pass "checker exits 1 on an over-long route row"
else
  bad "expected exit 1 on an over-long route row, got ${rc}"
  echo "$output" | sed 's/^/      | /'
fi

expect_line "LONGROW api-reference.md:${long_line} /api/widgets/long (${long_len} characters; move the detail to a '### <METHOD> <path>' section, one sentence per line)" \
  "an over-long route row is reported as LONGROW with its length"

# Case 6 (hivecommons/hive#15299): with no doc argument the checker walks
# the index page plus every src/docs/api-reference/*.md area page, and names
# the page that drifted.
write_clean_doc
AREA_DIR="${FIXTURE_SRC}/docs/api-reference"
mkdir -p "$AREA_DIR"
cat > "${AREA_DIR}/widgets.md" <<'EOF'
# Widgets

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/widgets/area` | Public | Registered nowhere | `pkg/widget/routes.go` |
EOF
cat > "${AREA_DIR}/legacy.md" <<'EOF'
# Legacy

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/widgets/legacy` | Public | Legacy widget list | `pkg/widget/routes.go` |
EOF
widgets_before="$(cat "${AREA_DIR}/widgets.md")"
legacy_before="$(cat "${AREA_DIR}/legacy.md")"
index_before="$(cat "$DOC")"

output=$(cd "${FIXTURE_SRC}" && "$CHECKER" 2>&1)
rc=$?

if [ "$rc" -ne 0 ]; then
  pass "default run fails when an area page drifted"
else
  bad "expected a non-zero exit from the default run (rc=${rc})"
  echo "$output" | sed 's/^/      | /'
fi

expect_line "DRIFT api-reference/widgets.md:5 GET /api/widgets/area -> pkg/widget/routes.go (no cited file registers it)" \
  "default run walks api-reference/*.md and names the drifted area page"

output=$(cd "${FIXTURE_SRC}" && "$CHECKER" --fix 2>&1)
rc=$?

if [ "$rc" -ne 0 ]; then
  pass "--fix walk still exits non-zero while an area page drifted"
else
  bad "--fix walk exited 0 despite a drifted area page"
fi

if [ "$(cat "${AREA_DIR}/widgets.md")" = "$widgets_before" ] &&
   [ "$(cat "${AREA_DIR}/legacy.md")" = "$legacy_before" ] &&
   [ "$(cat "$DOC")" = "$index_before" ]; then
  pass "--fix walk leaves every page untouched"
else
  bad "--fix walk changed a page"
fi

# Case 7 (hivecommons/hive#22720): a page that lists the same Method and
# Path twice in one section fails, with or without --fix, even when both
# citations verify.
cat > "${AREA_DIR}/widgets.md" <<'EOF'
# Widgets

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/widgets` | Public | List widgets | `pkg/widget/routes.go` |
EOF
cat >> "${AREA_DIR}/widgets.md" <<'EOF'
| `GET` | `/api/widgets` | Public | List widgets (stale forward-merge copy) | `pkg/widget/routes.go` |
EOF

output=$(cd "${FIXTURE_SRC}" && "$CHECKER" 2>&1)
rc=$?

if [ "$rc" -eq 1 ]; then
  pass "a route listed twice in one page fails"
else
  bad "expected exit 1 for a duplicated route row (rc=${rc})"
  echo "$output" | sed 's/^/      | /'
fi

expect_line "DUPLICATE api-reference/widgets.md:6 GET /api/widgets (already listed at line 5; delete the stale copy)" \
  "a route listed twice in one page is reported as DUPLICATE"

output=$(cd "${FIXTURE_SRC}" && "$CHECKER" --fix 2>&1)
rc=$?

if [ "$rc" -ne 0 ]; then
  pass "--fix still exits non-zero while a duplicate row remains"
else
  bad "--fix exited 0 despite a duplicate row"
fi

expect_line "DUPLICATE api-reference/widgets.md:6" \
  "--fix still reports the duplicate"

# The same route on two different pages (index and widgets.md) or under two
# `## ` sections of one page stays allowed.
cat > "${AREA_DIR}/widgets.md" <<'EOF'
# Widgets

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/widgets` | Public | List widgets | `pkg/widget/routes.go` |

## Hub counterpart

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/widgets` | Hub auth | List widgets through the hub | `pkg/widget/routes.go` |
EOF

output=$(cd "${FIXTURE_SRC}" && "$CHECKER" 2>&1)
rc=$?

if [ "$rc" -eq 0 ] && ! printf '%s\n' "$output" | grep -qF 'DUPLICATE'; then
  pass "the same route on two pages or under two sections is not a duplicate"
else
  bad "expected exit 0 with GET /api/widgets on the index and in two widgets.md sections (rc=${rc})"
  echo "$output" | sed 's/^/      | /'
fi

if [ "$fail" -ne 0 ]; then
  echo "api-reference-citations checker tests: FAIL"
  exit 1
fi

echo "api-reference-citations checker tests: PASS"
