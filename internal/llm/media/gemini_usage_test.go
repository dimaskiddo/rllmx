package media

import "testing"

func TestGeminiImageUsageCountsThoughtsAsCompletion(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want Usage
	}{
		"plain":                           {`{"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":20}}`, Usage{Prompt: 10, Completion: 20, Known: true}},
		"thoughts add to completion":      {`{"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":20,"thoughtsTokenCount":5}}`, Usage{Prompt: 10, Completion: 25, Known: true}},
		"wrapped envelope":                {`{"response":{"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":4}}}`, Usage{Prompt: 3, Completion: 4, Known: true}},
		"top level wins over the wrapper": {`{"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":2},"response":{"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":9}}}`, Usage{Prompt: 1, Completion: 2, Known: true}},
		"zero counts are known":           {`{"usageMetadata":{"promptTokenCount":0,"candidatesTokenCount":0}}`, Usage{Known: true}},
		"missing candidates":              {`{"usageMetadata":{"promptTokenCount":10}}`, Usage{}},
		"string counts":                   {`{"usageMetadata":{"promptTokenCount":"10","candidatesTokenCount":"20"}}`, Usage{}},
		"no usage":                        {`{}`, Usage{}},
		"not json":                        {`nope`, Usage{}},
	} {
		if got := GeminiImageUsageOf([]byte(tc.body)); got != tc.want {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}
