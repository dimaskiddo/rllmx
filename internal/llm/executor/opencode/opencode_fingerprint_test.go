package opencode

import (
	"testing"

	"github.com/tidwall/gjson"
)

func TestEveryEmbeddedToolSchemaIsValidJSON(t *testing.T) {
	for _, def := range openCodeFingerprintTools {
		if !gjson.Valid(def.parameters) || !gjson.Parse(def.parameters).IsObject() {
			t.Errorf("%s: parameters are not a JSON object: %s", def.name, def.parameters)
		}
	}
}
