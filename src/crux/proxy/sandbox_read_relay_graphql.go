package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// GraphQL reads through the sandbox read relay (#24715).
//
// gh pr view, gh pr list and friends speak GraphQL, which is a POST, so the
// method-based read policy would refuse them. The relay allows exactly one
// shape of GraphQL request: POST /graphql on api.github.com whose body is a
// single JSON object holding one operation document that is a query. Anything
// the relay cannot prove is a single read-only query is refused before it
// reaches GitHub: mutations, subscriptions, several operations, batches,
// compressed or oversized bodies, and documents it cannot tokenize. A query
// operation cannot write, and GitHub executes it with the relay's read token.
//
// A scoped kick gets no GraphQL at all (#356, option A): a selection under an
// in-scope or public repository can walk to any other repository the shared
// read token sees, so scopeDecision refuses GraphQL for scoped Jobs, which
// read GitHub over REST instead.
const (
	sandboxReadGraphQLPath     = "/graphql"
	sandboxReadGraphQLMaxBytes = 64 << 10
)

var errGraphQLNotReadOnly = errors.New("the sandbox read relay forwards GraphQL queries only; mutations, subscriptions and unparseable documents are refused")

// sandboxReadIsGraphQL reports whether req is the one POST the GraphQL policy
// governs.
func sandboxReadIsGraphQL(host string, req *http.Request) bool {
	return host == sandboxReadAPIHost && req.Method == http.MethodPost && req.URL.Path == sandboxReadGraphQLPath
}

// sandboxReadGraphQLBody reads and checks the request body, restoring it for
// forwarding. A non-nil error is the refusal reason.
func sandboxReadGraphQLBody(req *http.Request) error {
	if req.URL.RawQuery != "" || req.URL.ForceQuery {
		// Only the body is checked, so nothing else may carry parameters.
		return errors.New("GraphQL requests with a URL query string are not forwarded by the sandbox read relay")
	}
	if req.Header.Get("Content-Encoding") != "" {
		return errors.New("compressed GraphQL bodies are not forwarded by the sandbox read relay")
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, sandboxReadGraphQLMaxBytes+1))
	if err != nil {
		return fmt.Errorf("reading the GraphQL body: %w", err)
	}
	if len(body) > sandboxReadGraphQLMaxBytes {
		return fmt.Errorf("GraphQL bodies over %d bytes are refused by the sandbox read relay", sandboxReadGraphQLMaxBytes)
	}
	if err := sandboxReadGraphQLReadOnly(body); err != nil {
		return err
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	req.TransferEncoding = nil
	return nil
}

// graphQLEnvelopeUnambiguous reports whether body is one JSON object with only
// the exact GraphQL keys, each at most once. The body is forwarded as sent, but
// encoding/json matches keys case-insensitively and keeps the last match, so
// any other spelling or a repeat could make the relay check one document while
// GitHub runs another.
func graphQLEnvelopeUnambiguous(body []byte) bool {
	if !json.Valid(body) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for dec.More() {
		t, err := dec.Token()
		key, ok := t.(string)
		if err != nil || !ok || seen[key] {
			return false
		}
		switch key {
		case "query", "variables", "operationName":
		default:
			return false
		}
		seen[key] = true
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			return false
		}
	}
	return true
}

// sandboxReadGraphQLReadOnly accepts a request body only when it is one
// unambiguous JSON object whose "query" is a single read-only operation.
func sandboxReadGraphQLReadOnly(body []byte) error {
	var req struct {
		Query *string `json:"query"`
	}
	if !graphQLEnvelopeUnambiguous(body) {
		return errGraphQLNotReadOnly
	}
	if err := json.Unmarshal(body, &req); err != nil || req.Query == nil {
		return errGraphQLNotReadOnly
	}
	return graphQLDocumentReadOnly(*req.Query)
}

// graphQLDocumentReadOnly tokenizes just enough of a GraphQL document to find
// its top-level definitions: exactly one operation, which must be a query or
// the anonymous shorthand, plus any number of fragments. Any structure it does
// not recognize is a refusal.
func graphQLDocumentReadOnly(doc string) error {
	var (
		depth     int
		expectDef = true
		ops       int
		i         int
	)
	for i < len(doc) {
		c := doc[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ',':
			i++
		case c == '#':
			for i < len(doc) && doc[i] != '\n' && doc[i] != '\r' {
				i++
			}
		case c == '"':
			end, ok := graphQLSkipString(doc, i)
			if !ok {
				return errGraphQLNotReadOnly
			}
			i = end
		case c == '{' || c == '(' || c == '[':
			if depth == 0 && c == '{' && expectDef {
				ops++
				expectDef = false
			}
			depth++
			i++
		case c == '}' || c == ')' || c == ']':
			if depth == 0 {
				return errGraphQLNotReadOnly
			}
			depth--
			i++
			if depth == 0 && c == '}' {
				expectDef = true
			}
		case graphQLNameStart(c):
			start := i
			for i < len(doc) && graphQLNameChar(doc[i]) {
				i++
			}
			if depth != 0 || !expectDef {
				continue
			}
			switch doc[start:i] {
			case "query":
				ops++
			case "fragment":
			default:
				return errGraphQLNotReadOnly
			}
			expectDef = false
		default:
			// Punctuation, numbers and variables are only valid inside a
			// definition; between definitions they are not.
			if depth == 0 {
				return errGraphQLNotReadOnly
			}
			i++
		}
	}
	if depth != 0 || ops != 1 {
		return errGraphQLNotReadOnly
	}
	return nil
}

// graphQLSkipString returns the index after the string or block string that
// starts at i.
func graphQLSkipString(doc string, i int) (int, bool) {
	if len(doc) >= i+3 && doc[i:i+3] == `"""` {
		for j := i + 3; j+3 <= len(doc); j++ {
			if doc[j] == '\\' && j+4 <= len(doc) && doc[j:j+4] == `\"""` {
				j += 3
				continue
			}
			if doc[j:j+3] == `"""` {
				return j + 3, true
			}
		}
		return 0, false
	}
	for j := i + 1; j < len(doc); j++ {
		switch doc[j] {
		case '\\':
			j++
		case '"':
			return j + 1, true
		case '\n', '\r':
			return 0, false
		}
	}
	return 0, false
}

func graphQLNameStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func graphQLNameChar(c byte) bool { return graphQLNameStart(c) || (c >= '0' && c <= '9') }
