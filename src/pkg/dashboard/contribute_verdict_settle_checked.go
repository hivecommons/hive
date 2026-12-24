package dashboard

import "strings"

// alreadyDoneCheckedTextMax is how many refused references the unverified
// already-done comment names.
const alreadyDoneCheckedTextMax = 3

// alreadyDoneCheckedText renders the cited references the hive checked and
// refused, each "<reference>: <the verifier's reason>", for the unverified
// already-done comment. At most alreadyDoneCheckedTextMax are named. Each one
// goes in a code span, with any backtick replaced, so GitHub makes no link,
// cross-reference or mention out of text that began in a contributor's report.
// It is empty when nothing was refused.
func alreadyDoneCheckedText(refused []string) string {
	if len(refused) > alreadyDoneCheckedTextMax {
		refused = refused[:alreadyDoneCheckedTextMax]
	}
	parts := make([]string, 0, len(refused))
	for _, r := range refused {
		r = strings.TrimSpace(strings.ReplaceAll(r, "`", "'"))
		if r == "" {
			continue
		}
		parts = append(parts, "`"+r+"`")
	}
	return strings.Join(parts, "; ")
}
