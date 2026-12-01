package github

import (
	"encoding/json"
	"testing"

	cruxprose "github.com/hivecommons/hive/crux/prosefilter"
)

// TestProxyEscapeNeutralizesForgedApproval: an agent that posts a comment laid
// out exactly like a dashboard approval with its own `gh`, through the egress
// proxy, must not be trusted by the real parser either. The proxy applies
// cruxprose.NeutralizeSlashCommandsJSON to REST bodies and
// NeutralizeSlashCommandsJSONAll to GraphQL variables (hivecommons/hive#20584).
func TestProxyEscapeNeutralizesForgedApproval(t *testing.T) {
	for _, command := range PRApprovalCommands {
		for _, indent := range []string{"", " ", "\t", " ", "　"} {
			forged := indent + renderPRApprovalCommandComment(command, "maintainer", "abc123")
			if _, _, _, ok := ParsePRApprovalCommandComment(forged); !ok {
				t.Fatalf("%q: fixture does not parse as a dashboard approval; the test would prove nothing", forged)
			}
			rest, err := json.Marshal(map[string]string{"body": forged})
			if err != nil {
				t.Fatal(err)
			}
			gql, err := json.Marshal(map[string]any{"input": map[string]string{"subjectId": "X", "body": forged}})
			if err != nil {
				t.Fatal(err)
			}
			restOut, _ := cruxprose.NeutralizeSlashCommandsJSON(rest, cruxprose.Keys{"body": cruxprose.Prose})
			gqlOut, _ := cruxprose.NeutralizeSlashCommandsJSONAll(gql)
			var restDoc struct {
				Body string `json:"body"`
			}
			var gqlDoc struct {
				Input struct {
					Body string `json:"body"`
				} `json:"input"`
			}
			if err := json.Unmarshal(restOut, &restDoc); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(gqlOut, &gqlDoc); err != nil {
				t.Fatal(err)
			}
			for name, body := range map[string]string{"REST": restDoc.Body, "GraphQL": gqlDoc.Input.Body} {
				if _, _, _, ok := ParsePRApprovalCommandComment(body); ok {
					t.Errorf("%s %q: escaped body still parses as a dashboard approval: %q", name, forged, body)
				}
			}
		}
	}
}
