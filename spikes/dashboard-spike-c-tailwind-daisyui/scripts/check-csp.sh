#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
JS="$ROOT/app.js"

count() {
  local pattern="$1"
  grep -Eo "$pattern" "$JS" | wc -l | tr -d '[:space:]'
}

printf 'eval(: %s\n' "$(count '(^|[^[:alnum:]_])eval[[:space:]]*\(')"
printf 'new Function: %s\n' "$(count 'new[[:space:]]+Function([[:space:]]|\()')"
printf 'insertRule: %s\n' "$(count '\.insertRule')"
printf 'createElement("style"): %s\n' "$(count 'createElement\(["'\'']style["'\'']\)')"
printf 'style.cssText: %s\n' "$(count '\.style\.cssText')"
# No trailing `\)` here on purpose: a real inline-style write is the two-argument
# form setAttribute('style', value), whose first argument is followed by a comma,
# not a closing paren. Matching the prefix keeps both quote conventions visible.
printf 'setAttribute("style"): %s\n' "$(count 'setAttribute\(["'\'']style["'\'']')"
printf '.style.<prop> =: %s\n' "$(count '\.style\.[[:alpha:]_][[:alnum:]_]*[[:space:]]*=')"
