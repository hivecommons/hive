#!/usr/bin/env bash
# test-derived-conflict-merge.sh — exercises derived-conflict-merge.sh against
# throwaway repositories (hivecommons/hive#28957).
set -euo pipefail

TOOL="$(cd "$(dirname "$0")" && pwd)/derived-conflict-merge.sh"
REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
fail=0

# A trusted base checkout: the real scripts plus a stand-in generator that
# concatenates the static-src parts, so the test needs no repository Go code.
TRUSTED="$WORK/trusted"
mkdir -p "$TRUSTED/.github/scripts" "$TRUSTED/src/scripts" "$TRUSTED/src/pkg/dashboard/webstatic/gen"
cp "$REPO_ROOT/.github/scripts/docs-line-breaks.py" "$TRUSTED/.github/scripts/"
cp "$REPO_ROOT/src/scripts/check-api-reference-citations.sh" "$TRUSTED/src/scripts/"
printf 'module fakegen\n\ngo 1.21\n' > "$TRUSTED/src/go.mod"
cat > "$TRUSTED/src/pkg/dashboard/webstatic/gen/main.go" <<'GO'
package main

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	src := flag.String("src", "", "")
	out := flag.String("out", "", "")
	flag.Parse()
	var sb strings.Builder
	for _, n := range []string{"a.html", "b.html"} {
		b, err := os.ReadFile(filepath.Join(*src, n))
		if err != nil {
			os.Exit(1)
		}
		sb.Write(b)
	}
	if err := os.WriteFile(*out, []byte(sb.String()), 0o644); err != nil {
		os.Exit(1)
	}
}
GO

new_repo() {
  git init -q -b v6 "$1"
  cd "$1"
  git config user.name test
  git config user.email test@example.com
  mkdir -p src/pkg/dashboard/static-src src/pkg/dashboard/static src/docs
  echo A > src/pkg/dashboard/static-src/a.html
  echo B > src/pkg/dashboard/static-src/b.html
  printf 'A\nB\n' > src/pkg/dashboard/static/index.html
  printf 'package dashboard\n\nfunc a() {\n\tmux.HandleFunc("GET /api/one", h)\n\tmux.HandleFunc("GET /api/two", h)\n}\n' > src/pkg/dashboard/server.go
  printf '## Routes\n\n| Method | Path | Source |\n|---|---|---|\n| `GET` | `/api/one` | `pkg/dashboard/server.go:4` |\n| `GET` | `/api/two` | `pkg/dashboard/server.go:5` |\n' > src/docs/api-reference.md
  echo other > other.txt
  git add -A && git commit -qm base
  git checkout -qb pr
}

expect() {
  local name="$1" want="$2"
  shift 2
  local rc=0
  ( "$@" ) >"$WORK/$name.log" 2>&1 || rc=$?
  if [ "$rc" -ne "$want" ]; then
    echo "FAIL $name (want rc=$want, got $rc)"; sed 's/^/  /' "$WORK/$name.log"; fail=1
  else
    echo "ok   $name"
  fi
}

# The PR edits the citations (to numbers that are wrong) while the base moved
# the routes and updated the same cells: the hunks differ in numbers alone.
case_api_numbers() {
  new_repo "$WORK/api" && cd "$WORK/api"
  sed -i 's/server.go:4`/server.go:40`/; s/server.go:5`/server.go:50`/' src/docs/api-reference.md
  git commit -qam pr
  git checkout -q v6
  sed -i '3a\	// base one\n\t// base two' src/pkg/dashboard/server.go
  sed -i 's/server.go:4`/server.go:6`/; s/server.go:5`/server.go:7`/' src/docs/api-reference.md
  git commit -qam base
  git checkout -q pr
  bash "$TOOL" v6 "$TRUSTED"
  grep -q 'server.go:6`' src/docs/api-reference.md && grep -q 'server.go:7`' src/docs/api-reference.md || { echo "citations not fixed"; cat src/docs/api-reference.md; return 9; }
}

case_api_text_edit_declined() {
  new_repo "$WORK/apitext" && cd "$WORK/apitext"
  sed -i 's/`\/api\/one`/`\/api\/uno`/' src/docs/api-reference.md
  git commit -qam pr
  git checkout -q v6
  sed -i 's/`\/api\/one`/`\/api\/eins`/' src/docs/api-reference.md
  git commit -qam base
  git checkout -q pr
  head="$(git rev-parse HEAD)"
  bash "$TOOL" v6 "$TRUSTED" || { [ "$(git rev-parse HEAD)" = "$head" ] && [ -z "$(git status --porcelain)" ] && return 1; return 9; }
}

case_index() {
  new_repo "$WORK/index" && cd "$WORK/index"
  echo A-pr > src/pkg/dashboard/static-src/a.html
  printf 'A-pr\nB\n' > src/pkg/dashboard/static/index.html
  git commit -qam pr
  git checkout -q v6
  echo B-base > src/pkg/dashboard/static-src/b.html
  printf 'A\nB-base\n' > src/pkg/dashboard/static/index.html
  git commit -qam base
  git checkout -q pr
  bash "$TOOL" v6 "$TRUSTED"
  [ "$(cat src/pkg/dashboard/static/index.html)" = "$(printf 'A-pr\nB-base')" ] || { echo "index not regenerated: $(cat src/pkg/dashboard/static/index.html)"; return 9; }
  [ -z "$(git diff --name-only --diff-filter=U)" ] || return 9
}

# index.html conflicts together with a file that has no known step: declined.
case_other_conflict() {
  new_repo "$WORK/other" && cd "$WORK/other"
  echo A-pr > src/pkg/dashboard/static-src/a.html
  printf 'A-pr\nB\n' > src/pkg/dashboard/static/index.html
  echo pr > other.txt
  git commit -qam pr
  git checkout -q v6
  echo A-base > src/pkg/dashboard/static-src/a.html
  printf 'A-base\nB\n' > src/pkg/dashboard/static/index.html
  echo base > other.txt
  git commit -qam base
  git checkout -q pr
  head="$(git rev-parse HEAD)"
  bash "$TOOL" v6 "$TRUSTED" || { [ "$(git rev-parse HEAD)" = "$head" ] && [ -z "$(git status --porcelain)" ] && return 1; return 9; }
}

case_clean() {
  new_repo "$WORK/clean" && cd "$WORK/clean"
  echo pr > other.txt && git commit -qam pr
  git checkout -q v6 && echo b > new.txt && git add new.txt && git commit -qm base
  git checkout -q pr
  bash "$TOOL" v6 "$TRUSTED"
}

expect api_numbers_only 0 case_api_numbers
expect api_text_edit_declined 1 case_api_text_edit_declined
expect index_regenerated 0 case_index
expect other_conflict_declined 1 case_other_conflict
expect clean_merge 2 case_clean
exit "$fail"
