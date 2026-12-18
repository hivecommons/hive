package github

import (
	"context"
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// Plain-words requests for a workflow command (hivecommons/hive#20978).
//
// A person who writes `/hive would like you to run the verification again`
// on a PR in a state where the bound model offers `/verify` is asking for
// that command. The drafter cannot run it, so the request must not reach the
// drafter as review feedback: an authorised commenter's request hands off
// exactly as the literal command does, and anyone else, or an unclear
// request, is answered with the exact command to type.

// WorkflowCommandKind says how a workflow command is carried out.
type WorkflowCommandKind string

const (
	// WorkflowCommandDispatch is a profile's reply (`/verify`): a person's
	// comment starts the profile.
	WorkflowCommandDispatch WorkflowCommandKind = "dispatch"
	// WorkflowCommandReply is a model reply verb (`/hive approve`).
	WorkflowCommandReply WorkflowCommandKind = "reply"
)

// WorkflowCommand is one command the item's current model state offers.
type WorkflowCommand struct {
	// Text is the exact command to type, such as "/verify" or "/hive approve".
	Text  string
	Kind  WorkflowCommandKind
	words []string
}

// WorkflowCommandsFor lists the commands the bound model offers for d's
// state: the profile reply that starts the state's agent, and the model's
// `/hive <verb>` replies for the item's stage labels.
func WorkflowCommandsFor(p *workflowmodel.Profile, d WorkflowDispatch, labels []string) []WorkflowCommand {
	var out []WorkflowCommand
	seen := map[string]bool{}
	add := func(text string, kind WorkflowCommandKind, name string) {
		key := strings.ToLower(text)
		words := commandWords(name)
		if len(words) == 0 || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, WorkflowCommand{Text: text, Kind: kind, words: words})
	}
	if r := strings.TrimSpace(d.Target.Reply); r != "" {
		add(r, WorkflowCommandDispatch, strings.TrimLeft(r, "/"))
	}
	for _, v := range modelReplyVerbs(p, labels) {
		add(unparkCommandPrefix+" "+v, WorkflowCommandReply, v)
	}
	return out
}

func commandWords(name string) []string {
	return strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return r == ' ' || r == '-' || r == '_' || r == '\t'
	})
}

// WorkflowRequestVerdict is what a `/hive <text>` request turned out to be.
type WorkflowRequestVerdict int

const (
	// WorkflowRequestNone: not a command request; ordinary feedback.
	WorkflowRequestNone WorkflowRequestVerdict = iota
	// WorkflowRequestMatch: the request asks for exactly one command.
	WorkflowRequestMatch
	// WorkflowRequestAmbiguous: it names more than one command.
	WorkflowRequestAmbiguous
)

// workflowRequestMaxWords bounds a request that can be read as a command: a
// longer comment is review feedback that happens to mention a verb.
const workflowRequestMaxWords = 10

// workflowRequestMinStem is the shortest word prefix that stands for a verb
// ("verif" for verify/verification/verifier); shorter verbs match whole.
const workflowRequestMinStem = 4

var workflowRequestNegations = map[string]bool{
	"not": true, "dont": true, "don't": true, "no": true, "never": true, "without": true, "stop": true, "skip": true, "cancel": true,
}

// ClassifyWorkflowRequest reads the first line of a `/hive <text>` comment
// against cmds. It returns the matched command (Match) or every command the
// text names (Ambiguous). Text that opens with a literal command verb is
// not a plain-words request and is left to the command's own handler.
func ClassifyWorkflowRequest(body string, cmds []WorkflowCommand) (WorkflowRequestVerdict, []WorkflowCommand) {
	if len(cmds) == 0 {
		return WorkflowRequestNone, nil
	}
	line := firstNonEmptyLine(body)
	if line == "" || strings.HasPrefix(line, ">") || strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
		return WorkflowRequestNone, nil
	}
	fields := strings.Fields(line)
	if len(fields) < 2 || !strings.EqualFold(fields[0], unparkCommandPrefix) {
		return WorkflowRequestNone, nil
	}
	rest := fields[1:]
	if len(rest) > workflowRequestMaxWords {
		return WorkflowRequestNone, nil
	}
	if _, literal := parseModelReplyCommand(line, replyVerbsOf(cmds)); literal {
		return WorkflowRequestNone, nil
	}
	tokens := make([]string, 0, len(rest))
	for _, f := range rest {
		t := strings.Trim(strings.ToLower(f), ".,:;!?\"'()`*")
		if t == "" {
			continue
		}
		if workflowRequestNegations[t] || strings.HasSuffix(t, "n't") {
			return WorkflowRequestNone, nil
		}
		tokens = append(tokens, t)
	}
	var hits []WorkflowCommand
	for _, cmd := range cmds {
		if commandNamed(cmd, tokens) {
			hits = append(hits, cmd)
		}
	}
	switch len(hits) {
	case 0:
		return WorkflowRequestNone, nil
	case 1:
		return WorkflowRequestMatch, hits
	}
	return WorkflowRequestAmbiguous, hits
}

func replyVerbsOf(cmds []WorkflowCommand) []string {
	var out []string
	for _, c := range cmds {
		if c.Kind == WorkflowCommandReply {
			out = append(out, strings.Join(c.words, "-"))
		}
	}
	return out
}

// commandNamed reports whether every word of cmd is stood for by some token.
func commandNamed(cmd WorkflowCommand, tokens []string) bool {
	for _, w := range cmd.words {
		found := false
		for _, t := range tokens {
			if wordStands(w, t) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return len(cmd.words) > 0
}

func wordStands(word, token string) bool {
	if token == word {
		return true
	}
	stem := word
	if len(word) > workflowRequestMinStem+1 {
		stem = strings.TrimRight(word, "ey")
	}
	return len(stem) >= workflowRequestMinStem && strings.HasPrefix(token, stem)
}

// WorkflowCommandRequest is a `/hive <text>` comment that asks for a workflow
// command in plain words. It is not review feedback.
type WorkflowCommandRequest struct {
	Item     FeedbackItem
	Verdict  WorkflowRequestVerdict
	Commands []WorkflowCommand
	// Dispatched is true when the commenter may run the command and it is
	// the profile reply the dispatch pass hands off on: no reply is needed.
	Dispatched bool
}

// HintReply is the one comment that answers a request the hive did not run
// itself: it names the exact command, and carries the handled marker so the
// request is not routed anywhere else.
func (r WorkflowCommandRequest) HintReply() string {
	if r.Dispatched || len(r.Commands) == 0 {
		return ""
	}
	var b strings.Builder
	if r.Verdict == WorkflowRequestMatch {
		fmt.Fprintf(&b, "This reads as a request for `%s`. The hive does not run a workflow command from a sentence: post `%s` on its own line to do it. Only people with write access can run it.", r.Commands[0].Text, r.Commands[0].Text)
	} else {
		b.WriteString("This could mean more than one workflow command. Post the one you want on its own line:")
		for _, c := range r.Commands {
			fmt.Fprintf(&b, "\n- `%s`", c.Text)
		}
	}
	b.WriteString("\n\n" + FeedbackHandledMarker([]string{r.Item.ID}))
	return b.String()
}

// splitWorkflowCommandRequests removes plain-words command requests from
// items. An unbound repository or a state without commands returns items
// unchanged and costs no API call; a permission lookup is made only for a
// request that names a profile reply.
func (c *Client) splitWorkflowCommandRequests(ctx context.Context, repo string, number int, draft bool, labels []string, items []FeedbackItem) ([]FeedbackItem, []WorkflowCommandRequest, error) {
	p := c.WorkflowModelFor(repo)
	if p == nil || len(items) == 0 {
		return items, nil, nil
	}
	d, _ := c.WorkflowDispatchForPR(PullRequest{Repo: repo, Number: number, Labels: labels, Draft: draft})
	cmds := WorkflowCommandsFor(p, d, labels)
	if len(cmds) == 0 {
		return items, nil, nil
	}
	owner, name := c.splitRepo(repo)
	var kept []FeedbackItem
	var reqs []WorkflowCommandRequest
	for _, it := range items {
		if it.Kind != PRCommentConversation {
			kept = append(kept, it)
			continue
		}
		verdict, hits := ClassifyWorkflowRequest(it.Body, cmds)
		if verdict == WorkflowRequestNone {
			kept = append(kept, it)
			continue
		}
		req := WorkflowCommandRequest{Item: it, Verdict: verdict, Commands: hits}
		if verdict == WorkflowRequestMatch && hits[0].Kind == WorkflowCommandDispatch {
			allowed, err := c.commenterMayUnpark(ctx, owner, name, it.Author, false)
			if err != nil {
				return nil, nil, err
			}
			req.Dispatched = allowed
		}
		reqs = append(reqs, req)
	}
	return kept, reqs, nil
}
