package handler

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

// A device key is a credential whatever its member names are, so the view of an
// account never shows it, at any depth.
func TestAnAccountsViewNeverShowsItsDeviceKey(t *testing.T) {
	v := maskObject(gjson.Parse(`{"sub":"1234","dpopJwk":{"kty":"EC","crv":"P-256","x":"X","y":"Y","d":"PRIVATE-SCALAR"},"nested":{"deviceJwk":{"d":"ALSO-PRIVATE"}},"orgName":"Acme"}`).Value())
	raw, _ := jsonMarshalForTest(v)
	for _, leak := range []string{"PRIVATE-SCALAR", "ALSO-PRIVATE", `"x":"X"`} {
		if strings.Contains(raw, leak) {
			t.Errorf("%q reached the view: %s", leak, raw)
		}
	}
	if !strings.Contains(raw, `"sub":"1234"`) || !strings.Contains(raw, `"orgName":"Acme"`) {
		t.Fatalf("an ordinary field was masked: %s", raw)
	}
}

func jsonMarshalForTest(v any) (string, error) {
	raw, err := json.Marshal(v)
	return string(raw), err
}
