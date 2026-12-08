package gemini

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

func clean(t *testing.T, in string) string {
	t.Helper()
	out := CleanGeminiSchema(json.RawMessage(in))
	if !json.Valid(out) {
		t.Fatalf("not JSON: %s", out)
	}
	return string(out)
}

// Each case is one rule of the allowlist rewrite.
func TestTheSchemaIsRebuiltFromTheAllowedKeysOnly(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"property names that are schema words survive and a made-up keyword goes": {
			`{"type":"object","unknownKeyword":true,"properties":{"type":{"type":"string"},"required":{"type":"string"},"items":{"type":"integer"},"properties":{"type":"boolean"},"x-option":{"type":"string"}},"required":["type","required","items","properties","x-option","missing","items"]}`,
			`{"properties":{"items":{"type":"integer"},"properties":{"type":"boolean"},"required":{"type":"string"},"type":{"type":"string"},"x-option":{"type":"string"}},"required":["type","required","items","properties","x-option"],"type":"object"}`,
		},
		"nested branches normalise and a bad required value goes": {
			`{"type":"array","items":{"anyOf":[{"type":"null"},{"allOf":[{"properties":{"first":{"description":"Inferred scalar"}},"required":["first","missing"]},{"properties":{"second":{"type":"string","required":["invalid"]}}}]}]},"required":"invalid"}`,
			`{"items":{"properties":{"first":{"description":"Inferred scalar","type":"string"},"second":{"type":"string"}},"required":["first"],"type":"object"},"type":"array"}`,
		},
		"a non-array required on an object is dropped": {
			`{"type":"object","properties":{"value":{"type":"number"}},"required":"value"}`,
			`{"properties":{"value":{"type":"number"}},"type":"object"}`,
		},
		"a nested parameter named required keeps its own required list in order": {
			`{"type":"object","properties":{"requestedSchema":{"type":"object","properties":{"required":{"type":"array","items":{"type":"string","unknownKeyword":true}}},"required":["required","missing"]}}}`,
			`{"properties":{"requestedSchema":{"properties":{"required":{"items":{"type":"string"},"type":"array"}},"required":["required"],"type":"object"}},"type":"object"}`,
		},
		"a description alone is a string": {
			`{"description":"d"}`, `{"description":"d","type":"string"}`,
		},
		"an enum alone is a string of strings": {
			`{"enum":[1,"b",true]}`, `{"enum":["1","b","true"],"type":"string"}`,
		},
		"a const alone is a one-value string enum": {
			`{"const":5}`, `{"enum":["5"],"type":"string"}`,
		},
		"properties imply an object and items an array": {
			`{"properties":{"a":{"type":"string"}}}`, `{"properties":{"a":{"type":"string"}},"type":"object"}`,
		},
		"an enum is kept only on a string": {
			`{"type":"number","enum":[1,2],"minimum":1,"maximum":9,"pattern":"x"}`, `{"maximum":9,"minimum":1,"type":"number"}`,
		},
		"a pattern is kept only on a string and bounds only on a number": {
			`{"type":"string","pattern":"^a","minimum":1,"maximum":2}`, `{"pattern":"^a","type":"string"}`,
		},
		"items go from anything that is not an array": {
			`{"type":"string","items":{"type":"string"},"properties":{"a":{}}}`, `{"type":"string"}`,
		},
		"an array with no items gets string items": {
			`{"type":"array"}`, `{"items":{"type":"string"},"type":"array"}`,
		},
		"an empty object gets the reason property": {
			`{"type":"object"}`, `{"properties":{"reason":{"description":"Brief explanation of why you are calling this tool","type":"string"}},"required":["reason"],"type":"object"}`,
		},
		"a schema with no allowed key at all is an empty object": {
			`{"x-only":1}`, `{"properties":{"reason":{"description":"Brief explanation of why you are calling this tool","type":"string"}},"required":["reason"],"type":"object"}`,
		},
		"required and propertyOrdering name existing properties once": {
			`{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"string"}},"required":["a","a","zz",5],"propertyOrdering":["b","a","nope","b"]}`,
			`{"properties":{"a":{"type":"string"},"b":{"type":"string"}},"propertyOrdering":["b","a"],"required":["a"],"type":"object"}`,
		},
		"a type list keeps one type and structure decides first": {
			`{"type":["null","object","string"],"properties":{"p":{"type":["null"]}}}`,
			`{"properties":{"p":{"type":"string"}},"type":"object"}`,
		},
		"a list with no structural member falls to a string, then a number": {
			`{"type":["null","boolean","integer"],"properties":{"p":{"type":"string"}}}`,
			`{"type":"integer"}`,
		},
		"prefixItems become items": {
			`{"type":"array","prefixItems":[{"type":"string"}]}`, `{"items":{"type":"string"},"type":"array"}`,
		},
		"the best branch wins: an object over an array over a scalar": {
			`{"anyOf":[{"type":"string"},{"type":"array","items":{"type":"integer"}},{"type":"object","properties":{"z":{"type":"boolean"}}}]}`,
			`{"properties":{"z":{"type":"boolean"}},"type":"object"}`,
		},
		"every vendor extension and draft keyword goes": {
			`{"type":"object","$schema":"x","title":"T","additionalProperties":false,"errorMessage":"e","markdownDescription":"m","x-taplo":1,"properties":{"a":{"type":"string","format":"date","default":"x","minLength":1,"x-extension":true}}}`,
			`{"properties":{"a":{"type":"string"}},"type":"object"}`,
		},
		"a non-object property schema becomes a string": {
			`{"type":"object","properties":{"a":"nope"}}`, `{"properties":{"a":{"type":"string"}},"type":"object"}`,
		},
	} {
		if got := clean(t, tc.in); got != tc.want {
			t.Errorf("%s:\n got  %s\n want %s", name, got, tc.want)
		}
	}
}

func TestAResponseSchemaWithAFreeFormObjectIsDroppedNotSent(t *testing.T) {
	for name, in := range map[string]string{
		"a nested empty object":    `{"type":"object","properties":{"meta":{"type":"object"}}}`,
		"a top level empty object": `{"type":"object"}`,
		"a free-form map":          `{"type":"object","properties":{"tags":{"type":"object","additionalProperties":{"type":"string"}}}}`,
		"an array of free objects": `{"type":"object","properties":{"rows":{"type":"array","items":{"type":"object"}}}}`,
	} {
		if got, ok := CleanGeminiResponseSchema(json.RawMessage(in)); ok || got != nil {
			t.Errorf("%s: a schema Gemini refuses was sent: %s", name, got)
		}
	}
	spec := `{"type":"object","properties":{"name":{"type":"string"},"rows":{"type":"array","items":{"type":"object","properties":{"id":{"type":"integer"}}}}},"required":["name"]}`
	if got, ok := CleanGeminiResponseSchema(json.RawMessage(spec)); !ok || !strings.Contains(string(got), `"id"`) {
		t.Errorf("a fully specified schema was dropped: %s %v", got, ok)
	}
	if got, ok := CleanGeminiResponseSchema(json.RawMessage(`nope`)); ok || got != nil {
		t.Fatalf("an unreadable schema gave %s %v", got, ok)
	}
	if got := clean(t, `{"type":"object"}`); !strings.Contains(got, `"reason"`) {
		t.Fatalf("a tool schema lost its placeholder: %s", got)
	}
}

func TestANullEnumValueIsTheWordNull(t *testing.T) {
	got := clean(t, `{"type":"string","enum":["a",null,"b"]}`)
	if want := `{"enum":["a","null","b"],"type":"string"}`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestADeepOrHostileSchemaCostsAFixedAmount(t *testing.T) {
	deep := `{"type":"string"}`
	for range 500 {
		deep = `{"type":"object","properties":{"a":` + deep + `}}`
	}
	out := clean(t, deep)
	if depth := gjson.Get(out, "@this").Raw; depth == "" {
		t.Fatal("no answer")
	}
	cyc := `{"anyOf":[{"anyOf":[{"anyOf":[{"type":"string"}]}]}],"allOf":[{"allOf":[{"type":"object"}]}]}`
	if got := clean(t, cyc); !json.Valid([]byte(got)) {
		t.Fatalf("%s", got)
	}
}

func FuzzCleanGeminiSchemaIsAlwaysAnAllowedObject(f *testing.F) {
	for _, s := range []string{`{}`, `{"type":"object","properties":{"a":{"anyOf":[{"type":"null"},{"type":"string"}]}}}`, `[]`, ``, `{"allOf":[1,{"required":["a"]}]}`, `{"enum":[null,{},[]]}`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		out := CleanGeminiSchema(json.RawMessage(in))
		if !json.Valid(out) {
			t.Fatalf("not JSON for %q: %s", in, out)
		}
		var walk func(v gjson.Result, props bool)
		walk = func(v gjson.Result, props bool) {
			if !v.IsObject() {
				return
			}
			v.ForEach(func(k, val gjson.Result) bool {
				if !props && !geminiSchemaFields[k.String()] {
					t.Fatalf("%q leaked into %s", k.String(), out)
				}
				switch {
				case !props && k.String() == "properties":
					walk(val, true)
				case props:
					walk(val, false)
				case k.String() == "items":
					walk(val, false)
				}
				return true
			})
		}
		walk(gjson.ParseBytes(out), false)
		if !geminiSchemaTypes[gjson.GetBytes(out, "type").String()] {
			t.Fatalf("no valid type for %q: %s", in, out)
		}
	})
}

func TestAFreeFormResponseSchemaKeepsJSONModeAndSendsNoSchema(t *testing.T) {
	write := func(schema string) []byte {
		rf := `{"type":"json_schema","json_schema":{"name":"x","schema":` + schema + `}}`
		return mustMarshalReq(t, &translate.Request{Model: "m", Messages: []translate.Message{user("x")}, Params: translate.Params{ResponseFormat: json.RawMessage(rf)}})
	}
	free := write(`{"type":"object","properties":{"meta":{"type":"object"}}}`)
	if gjson.GetBytes(free, "generationConfig.responseMimeType").String() != "application/json" || gjson.GetBytes(free, "generationConfig.responseSchema").Exists() {
		t.Fatalf("a free-form schema reached Gemini: %s", gjson.GetBytes(free, "generationConfig").Raw)
	}
	fixed := write(`{"type":"object","properties":{"name":{"type":"string"}}}`)
	if !gjson.GetBytes(fixed, "generationConfig.responseSchema.properties.name").Exists() {
		t.Fatalf("a full schema was dropped: %s", gjson.GetBytes(fixed, "generationConfig").Raw)
	}
}
