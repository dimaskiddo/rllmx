package gemini

import (
	"testing"

	"github.com/tidwall/gjson"
)

func TestUnsignedThoughtPartsAreDroppedAndEverythingElseStays(t *testing.T) {
	body := []byte(`{"contents":[` +
		`{"role":"user","parts":[{"text":"hi"}]},` +
		`{"role":"model","parts":[` +
		`{"thought":true,"text":"bare"},` +
		`{"thought":true,"text":"signed","thoughtSignature":"S1"},` +
		`{"thought":true,"text":"snake","thought_signature":"S2"},` +
		`{"thought":true,"functionCall":{"name":"run","args":{}}},` +
		`{"text":"answer"}]},` +
		`{"role":"model"}]}`)
	got := gjson.ParseBytes(dropUnsignedThoughtParts(body))
	parts := got.Get("contents.1.parts").Array()
	var texts []string
	for _, p := range parts {
		texts = append(texts, p.Get("text").String())
	}
	want := []string{"signed", "snake", "", "answer"}
	if len(texts) != len(want) {
		t.Fatalf("%v, want %v", texts, want)
	}
	for i := range want {
		if texts[i] != want[i] {
			t.Fatalf("%v, want %v", texts, want)
		}
	}
	if got.Get("contents.0.parts.0.text").String() != "hi" || !got.Get("contents.2").Exists() {
		t.Errorf("other turns changed: %s", got.Raw)
	}
}

func TestABodyWithNothingToDropComesBackAsItWas(t *testing.T) {
	body := []byte(`{"contents":[{"role":"model","parts":[{"thought":true,"thoughtSignature":"S","text":"t"}]}]}`)
	if got := string(dropUnsignedThoughtParts(body)); got != string(body) {
		t.Errorf("%s", got)
	}
	empty := []byte(`{"model":"m"}`)
	if got := string(dropUnsignedThoughtParts(empty)); got != string(empty) {
		t.Errorf("%s", got)
	}
}

func TestATurnLeftWithNoPartsKeepsAnEmptyList(t *testing.T) {
	got := gjson.ParseBytes(dropUnsignedThoughtParts([]byte(`{"contents":[{"role":"model","parts":[{"thought":true,"text":"x"}]}]}`)))
	if p := got.Get("contents.0.parts"); !p.IsArray() || len(p.Array()) != 0 {
		t.Errorf("%s", got.Raw)
	}
}
