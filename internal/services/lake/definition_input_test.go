package lake

import (
	"os"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestPipelineDefinitionInput(t *testing.T) {
	t.Parallel()
	doc, err := os.ReadFile("../../../examples/lake-pipelines/order-drops.json")
	if err != nil {
		t.Fatal(err)
	}
	mutate := func(original, replacement string) string {
		t.Helper()
		if !strings.Contains(string(doc), original) {
			t.Fatal("missing fixture member")
		}
		return strings.Replace(string(doc), original, replacement, 1)
	}
	for name, raw := range map[string]string{
		"top level secret":                          mutate(`"formatVersion":`, `"api-key":"fixture-private", "formatVersion":`),
		"nested credential":                         mutate(`"kind":`, `"options":{"client_Secret":"fixture-private"}, "kind":`),
		"escaped secret":                            mutate(`"kind":`, `"options":{"\u0070assword":"fixture-private"}, "kind":`),
		"unknown projection type":                   mutate(`"order_id": "long"`, `"token":"fixture-private"`),
		"credential nested under a fake projection": mutate(`"kind":`, `"options":{"requiredFields":{"token":"string"}}, "kind":`),
		"nullable input":                            mutate(`"kind":`, `"options":null, "kind":`),
		"invalid source ID":                         mutate(`"lpc_o1b2j3e4c5t6"`, `"prj_o1b2j3e4c5t6"`),
		"absent budget":                             mutate(`"budget":`, `"estimate":`),
	} {
		t.Run(name, func(t *testing.T) {
			m := pipelineModel{Definition: types.StringValue(raw)}
			_, _, err := m.document()
			if err == nil || strings.Contains(err.Error(), "fixture-private") {
				t.Fatal("accepted invalid input or returned its value")
			}
		})
	}
	projected := mutate(`"order_id": "long"`, `"password":"string","token":"long","api_key":"decimal(18,2)"`)
	m := pipelineModel{Definition: types.StringValue(projected)}
	raw, _, err := m.document()
	if err != nil || string(raw) != projected {
		t.Fatal("a typed projection column was treated as a credential")
	}
}
