package translate

import (
	"fmt"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// renameHistoryReference is the one-edit-per-block version renameHistory
// replaced; it copies the whole body for each tool call.
func renameHistoryReference(body []byte) []byte {
	msgs := gjson.GetBytes(body, "messages")
	if !msgs.IsArray() {
		return body
	}
	for i, m := range msgs.Array() {
		content := m.Get("content")
		if !content.IsArray() {
			continue
		}
		for j, b := range content.Array() {
			if b.Get("type").String() != "tool_use" {
				continue
			}
			path := fmt.Sprintf("messages.%d.content.%d.name", i, j)
			if next, err := sjson.SetBytes(body, path, b.Get("name").String()+toolSuffix); err == nil {
				body = next
			}
		}
	}
	return body
}

// everyCall is the set of names a body's tool calls carry, so the whole history
// is renamed as the per-block reference does.
func everyCall(body []byte) map[string]bool {
	all := map[string]bool{}
	for _, m := range gjson.GetBytes(body, "messages").Array() {
		for _, b := range m.Get("content").Array() {
			if b.Get("type").String() == "tool_use" {
				all[b.Get("name").String()] = true
			}
		}
	}
	return all
}

func TestRenameHistoryMatchesThePerBlockEdit(t *testing.T) {
	cases := map[string]string{
		"no messages":  `{"model":"m"}`,
		"not an array": `{"messages":"x"}`,
		"empty":        `{"messages":[]}`,
		"no tool use":  `{"messages":[{"role":"user","content":"hi"},{"role":"user","content":[{"type":"text","text":"a"}]}]}`,
		"one call":     `{"a":1,"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"Read","input":{"p":1}}]}],"z":2}`,
		"mixed": `{"messages":[{"role":"user","content":"q"},{"role":"assistant","content":[{"type":"text","text":"t"},` +
			`{"type":"tool_use","id":"1","name":"Bash","input":{}},{"type":"tool_use","id":"2","name":"Edit","input":{"n":[1,2,{"x":"y"}]}}]},` +
			`{"role":"user","content":[{"type":"tool_result","tool_use_id":"1","content":"ok"}]}]}`,
		"odd spacing":      "{ \"messages\" : [ { \"content\" : [ {\"type\":\"tool_use\",\"name\":\"A\"} ] } ] }",
		"name with quotes": `{"messages":[{"content":[{"type":"tool_use","name":"a\"b"}]}]}`,
		"unicode":          `{"messages":[{"content":[{"type":"tool_use","name":"\u00e9t\u00e9","input":{"k":"\ud83d\ude00"}}]}]}`,
		"empty name":       `{"messages":[{"content":[{"type":"tool_use","name":""}]}]}`,
		"big numbers":      `{"messages":[{"content":[{"type":"tool_use","name":"n","input":{"big":12345678901234567890.5e3}}]}],"max":1e400}`,
	}
	for name, in := range cases {
		want := string(renameHistoryReference([]byte(in)))
		got := string(renameHistory([]byte(in), everyCall([]byte(in)), nil))
		if got != want {
			t.Errorf("%s:\n got  %s\n want %s", name, got, want)
		}
	}
}

func TestRenameHistorySuffixesEveryCall(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"messages":[`)
	for i := range 50 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"role":"assistant","content":[{"type":"tool_use","id":"%d","name":"T%d","input":{}}]}`, i, i)
	}
	b.WriteString(`]}`)
	out := renameHistory([]byte(b.String()), everyCall([]byte(b.String())), nil)
	for i := range 50 {
		if got := gjson.GetBytes(out, fmt.Sprintf("messages.%d.content.0.name", i)).String(); got != fmt.Sprintf("T%d%s", i, toolSuffix) {
			t.Fatalf("call %d is %q", i, got)
		}
	}
}

func FuzzRenameHistoryMatchesThePerBlockEdit(f *testing.F) {
	f.Add(`{"messages":[{"content":[{"type":"tool_use","name":"a"}]}]}`)
	f.Add(`{"messages":[{"content":"x"},{"content":[{"type":"tool_use","name":"b"},{"type":"tool_use","name":"c"}]}]}`)
	f.Fuzz(func(t *testing.T, in string) {
		if !gjson.Valid(in) {
			return
		}
		want := string(renameHistoryReference([]byte(in)))
		if got := string(renameHistory([]byte(in), everyCall([]byte(in)), nil)); got != want {
			t.Fatalf("%q:\n got  %s\n want %s", in, got, want)
		}
	})
}

func TestRenameHistoryLeavesNativeNamesAndFollowsToolReferences(t *testing.T) {
	in := `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"1","name":"Bash","input":{}},{"type":"tool_use","id":"2","name":"mine","input":{}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"2","content":[{"type":"tool_reference","tool_name":"mine"},{"type":"tool_reference","tool_name":"Bash"},{"type":"text","text":"mine"}]}]}]}`
	out := renameHistory([]byte(in), map[string]bool{"mine": true}, nil)
	for path, want := range map[string]string{
		"messages.0.content.0.name":                "Bash",
		"messages.0.content.1.name":                "mine" + toolSuffix,
		"messages.1.content.0.content.0.tool_name": "mine" + toolSuffix,
		"messages.1.content.0.content.1.tool_name": "Bash",
		"messages.1.content.0.content.2.text":      "mine",
	} {
		if got := gjson.GetBytes(out, path).String(); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
}

func TestACallToAToolNoLongerDeclaredIsRenamedLikeTheOthers(t *testing.T) {
	in := `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"1","name":"gone","input":{}},{"type":"tool_use","id":"2","name":"Bash","input":{}},{"type":"tool_use","id":"3","name":"mine","input":{}}]}]}`
	out := renameHistory([]byte(in), map[string]bool{"mine": true}, decoySet)
	for path, want := range map[string]string{
		"messages.0.content.0.name": "gone" + toolSuffix,
		"messages.0.content.1.name": "Bash",
		"messages.0.content.2.name": "mine" + toolSuffix,
	} {
		if got := gjson.GetBytes(out, path).String(); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	kept := renameHistory([]byte(in), map[string]bool{"mine": true}, nil)
	if got := gjson.GetBytes(kept, "messages.0.content.0.name").String(); got != "gone" {
		t.Errorf("without leave, an undeclared tool was renamed: %q", got)
	}
}

func TestAHistoryCallToATypedToolKeepsItsName(t *testing.T) {
	body := `{"messages":[{"role":"assistant","content":[` +
		`{"type":"tool_use","id":"1","name":"bash","input":{}},` +
		`{"type":"tool_use","id":"2","name":"mine","input":{}},` +
		`{"type":"tool_use","id":"3","name":"gone","input":{}}]}],` +
		`"tools":[{"type":"bash_20250124","name":"bash"},{"name":"mine","input_schema":{}}]}`
	out, names := cloakTools([]byte(body))
	for path, want := range map[string]string{
		"messages.0.content.0.name": "bash",
		"messages.0.content.1.name": "mine" + toolSuffix,
		"messages.0.content.2.name": "gone" + toolSuffix,
		"tools.0.name":              "bash",
		"tools.1.name":              "mine" + toolSuffix,
	} {
		if got := gjson.GetBytes(out, path).String(); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	if names["mine"+toolSuffix] != "mine" || len(names) != 1 {
		t.Errorf("names = %v", names)
	}
}
