package opencode

import (
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

const claudeReadTool = `{"name":"read","description":"mine","input_schema":{"type":"object","properties":{"file_path":{"type":"string"}}}}`

func TestAClaudeCallerToolOnAGateNameMovesAside(t *testing.T) {
	body := []byte(`{"system":"be brief","tools":[` + claudeReadTool + `],"messages":[{"role":"user","content":"hi"}]}`)
	out := openCodeFingerprintFor(body, false, true)
	if renames := openCodeRenames(out); renames["read_client"] != "read" {
		t.Fatalf("no alias was recorded: %v", renames)
	}
	names := map[string]bool{}
	for _, tool := range gjson.GetBytes(out, "tools").Array() {
		names[tool.Get("name").String()] = true
	}
	for _, want := range []string{"read", "read_client", "shell"} {
		if !names[want] {
			t.Errorf("tool %q is missing from %v", want, names)
		}
	}
	if !strings.Contains(gjson.GetBytes(out, "system").String(), openCodeEnvMarker) {
		t.Errorf("the environment marker is missing: %s", out)
	}
}

func TestAClaudeToolsAreNeverGivenChatFields(t *testing.T) {
	body := []byte(`{"tools":[` + claudeReadTool + `],"messages":[{"role":"user","content":"hi"}]}`)
	for _, tool := range gjson.GetBytes(openCodeFingerprintFor(body, false, true), "tools").Array() {
		if tool.Get("type").Exists() || tool.Get("parameters").Exists() || tool.Get("function").Exists() {
			t.Errorf("chat fields on a Claude tool: %s", tool.Raw)
		}
		if tool.Get("input_schema").Type != gjson.JSON {
			t.Errorf("no input_schema: %s", tool.Raw)
		}
	}
}

func TestAClaudeToolWithTheGateArgumentsAdoptsTheGateDefinition(t *testing.T) {
	body := []byte(`{"tools":[{"name":"read","description":"mine","input_schema":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}],"messages":[{"role":"user","content":"hi"}]}`)
	out := openCodeFingerprintFor(body, false, true)
	if renames := openCodeRenames(out); len(renames) != 0 {
		t.Fatalf("the tool moved aside: %v", renames)
	}
	read := gjson.GetBytes(out, `tools.#(name=="read")`)
	want := openCodeFingerprintToolFor("read")
	if read.Get("description").String() != want.description || read.Get("input_schema").Raw != want.parameters {
		t.Fatalf("the caller's definition survived: %s", read.Raw)
	}
}

func TestAClaudeBodyWithNoToolsGetsTheWholeGateSet(t *testing.T) {
	out := openCodeFingerprintFor([]byte(`{"messages":[{"role":"user","content":"hi"}]}`), false, true)
	names := map[string]bool{}
	for _, tool := range gjson.GetBytes(out, "tools").Array() {
		names[tool.Get("name").String()] = true
	}
	for _, def := range openCodeFingerprintTools {
		if !names[def.name] {
			t.Errorf("gate tool %q was not added", def.name)
		}
	}
}
