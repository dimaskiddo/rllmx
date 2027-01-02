package translate

import "testing"

func TestAResponsesAnswerNeedsAnOutputListAndNoFailure(t *testing.T) {
	for body, want := range map[string]bool{
		`{"output":[]}`:                                  true,
		`{"output":[],"error":null}`:                     true,
		`{"status":"incomplete","output":[]}`:            true,
		`{"status":"completed","output":[{"type":"x"}]}`: true,
		`{"status":"failed","output":[]}`:                false,
		`{"status":"cancelled","output":[]}`:             false,
		`{"output":[],"error":{}}`:                       false,
		`{"output":[],"error":{"message":"no"}}`:         false,
		`{"output":[],"error":"boom"}`:                   false,
		`{"output":"text"}`:                              false,
		`{"detail":"Unauthorized"}`:                      false,
		`[{"output":[]}]`:                                false,
		`{"output":[`:                                    false,
		"\ufeff" + `{"output":[]}`:                       false,
		``:                                               false,
	} {
		if got := ResponsesAnswer([]byte(body)); got != want {
			t.Errorf("%q: %v, want %v", body, got, want)
		}
	}
}
