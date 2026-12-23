package openai

import (
	"net/http"
	"testing"

	"github.com/tidwall/gjson"
)

func TestOnlyA400ThatNamesAnEncryptedItemIsARejectedReasoning(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   bool
	}{
		"code":              {400, `{"error":{"code":"invalid_encrypted_content"}}`, true},
		"upper case code":   {400, `{"error":{"code":"INVALID_ENCRYPTED_CONTENT"}}`, true},
		"could not verify":  {400, `The encrypted content could not be verified.`, true},
		"could not decrypt": {400, `encrypted item could not be decrypted`, true},
		"another caller":    {400, `The encrypted content was not issued to this caller`, true},
		"encrypted alone":   {400, `encrypted`, false},
		"other 400":         {400, `{"error":{"message":"bad input"}}`, false},
		"a 500 with code":   {500, `invalid_encrypted_content`, false},
		"a 429 with code":   {http.StatusTooManyRequests, `invalid_encrypted_content`, false},
	} {
		if got := rejectedReasoning(tc.status, []byte(tc.body)); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestEncryptedReasoningItemsAreRemovedAndTheRestKeepsItsOrder(t *testing.T) {
	body := []byte(`{"model":"m","input":[` +
		`{"type":"message","role":"user","content":"a"},` +
		`{"type":"reasoning","encrypted_content":"BLOB","summary":[]},` +
		`{"type":"reasoning","summary":[{"text":"plain"}]},` +
		`{"type":"function_call","name":"run"}]}`)
	got := gjson.ParseBytes(withoutEncryptedReasoning(body))
	items := got.Get("input").Array()
	if len(items) != 3 || items[0].Get("role").String() != "user" || items[1].Get("summary.0.text").String() != "plain" || items[2].Get("name").String() != "run" {
		t.Fatalf("%s", got.Raw)
	}
	if got.Get("model").String() != "m" {
		t.Errorf("another field changed: %s", got.Raw)
	}
}

func TestABodyWithNoEncryptedItemOrNoInputListIsNotRewritten(t *testing.T) {
	for _, body := range []string{
		`{"input":[{"type":"message","content":"a"}]}`,
		`{"input":"text"}`,
		`{"model":"m"}`,
	} {
		if got := string(withoutEncryptedReasoning([]byte(body))); got != body {
			t.Errorf("%s became %s", body, got)
		}
	}
}

func TestIncludeKeepsWhatTheClientAskedForAndAddsTheValueOnce(t *testing.T) {
	const want = "reasoning.encrypted_content"
	for name, tc := range map[string]struct {
		body string
		list []string
	}{
		"no list":       {`{"model":"m"}`, []string{want}},
		"not a list":    {`{"include":"x"}`, []string{want}},
		"empty list":    {`{"include":[]}`, []string{want}},
		"another entry": {`{"include":["file_search_call.results"]}`, []string{"file_search_call.results", want}},
		"already there": {`{"include":["` + want + `","other"]}`, []string{want, "other"}},
	} {
		got := gjson.ParseBytes(withInclude([]byte(tc.body), want)).Get("include").Array()
		if len(got) != len(tc.list) {
			t.Errorf("%s: %v", name, got)
			continue
		}
		for i, v := range tc.list {
			if got[i].String() != v {
				t.Errorf("%s: %v, want %v", name, got, tc.list)
			}
		}
	}
}
