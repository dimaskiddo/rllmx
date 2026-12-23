package translate

import "testing"

type fakeCalls map[string]string

func (f fakeCalls) Get(id string) (string, bool) { s, ok := f[id]; return s, ok }
func (f fakeCalls) Put(id, s string)             { f[id] = s }

func TestARealSignatureIsSentAndAStandInNeverIs(t *testing.T) {
	c := &Ctx{Placeholders: []string{"PLACEHOLDER-AG", "PLACEHOLDER-CLI"}, Calls: fakeCalls{"c1": "REAL-STORED"}}
	for name, tc := range map[string]struct {
		call ToolCall
		want string
	}{
		"a client's real signature is kept":                 {ToolCall{ID: "c1", Signature: "CLIENT-REAL"}, "CLIENT-REAL"},
		"a client placeholder yields to the stored one":     {ToolCall{ID: "c1", Signature: "PLACEHOLDER-AG"}, "REAL-STORED"},
		"another vendor's placeholder yields too":           {ToolCall{ID: "c1", Signature: "PLACEHOLDER-CLI"}, "REAL-STORED"},
		"no signature takes the stored one":                 {ToolCall{ID: "c1"}, "REAL-STORED"},
		"a placeholder with nothing stored is dropped":      {ToolCall{ID: "c2", Signature: "PLACEHOLDER-AG"}, ""},
		"the skip marker is a stand-in too":                 {ToolCall{ID: "c2", Signature: SkipSignature}, ""},
		"nothing at all is nothing":                         {ToolCall{ID: "c2"}, ""},
		"an empty placeholder entry never matches an empty": {ToolCall{ID: "c2", Signature: ""}, ""},
	} {
		if got := c.SignatureFor(tc.call); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	none := &Ctx{}
	if got := none.SignatureFor(ToolCall{ID: "x", Signature: "S"}); got != "S" {
		t.Errorf("with no store a signature is kept: %q", got)
	}
}
