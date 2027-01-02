package openai

import (
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

func TestAnAssistantMessageReadsReasoningUnderEveryNameProvidersUse(t *testing.T) {
	for name, tc := range map[string]struct{ message, want string }{
		"reasoning_content wins over an alias": {`{"role":"assistant","content":"x","reasoning_content":"c","reasoning":"r"}`, "c"},
		"an empty reasoning_content yields":    {`{"role":"assistant","content":"x","reasoning_content":"","reasoning":"r"}`, "r"},
		"a string reasoning":                   {`{"role":"assistant","content":"x","reasoning":"r"}`, "r"},
		"reasoning_details objects":            {`{"role":"assistant","reasoning_details":[{"type":"reasoning.text","text":"a"},{"content":"b"}]}`, "ab"},
		"reasoning_details strings":            {`{"role":"assistant","reasoning_details":["x",{"text":"y"}]}`, "xy"},
		"a Mistral thinking part":              {`{"role":"assistant","content":[{"type":"thinking","thinking":"hm"}],"reasoning_content":""}`, "hm"},
		"no reasoning at all":                  {`{"role":"assistant","content":"x"}`, ""},
		"a non-string reasoning is ignored":    {`{"role":"assistant","content":"x","reasoning":{"a":1}}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := ReadOpenAIMessage(gjson.Parse(tc.message)).Reasoning; got != tc.want {
				t.Fatalf("reasoning %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAReplyKeepsItsReasoningBesideTheAnswerWhateverTheUpstreamCalledIt(t *testing.T) {
	for name, field := range map[string]string{
		"reasoning":         `"reasoning":"step"`,
		"reasoning_details": `"reasoning_details":[{"type":"reasoning.text","text":"st"},{"text":"ep"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			body := `{"id":"x","model":"m","choices":[{"message":{"role":"assistant","content":"answer",` + field + `},"finish_reason":"stop"}]}`
			resp, err := (OpenAICodec{}).ReadResponse([]byte(body), ctx())
			if err != nil {
				t.Fatal(err)
			}
			if resp.Message.Reasoning != "step" || resp.Message.Text() != "answer" {
				t.Fatalf("read back: %+v", resp.Message)
			}
			out, err := (OpenAICodec{}).WriteResponse(resp, ctx())
			if err != nil {
				t.Fatal(err)
			}
			if got := gjson.GetBytes(out, "choices.0.message.reasoning_content").String(); got != "step" {
				t.Errorf("reasoning_content %q in %s", got, out)
			}
			if got := gjson.GetBytes(out, "choices.0.message.content").String(); got != "answer" {
				t.Errorf("content %q in %s", got, out)
			}
			if strings.Contains(string(out), "reasoning_details") {
				t.Errorf("the vendor field leaked to the client: %s", out)
			}
		})
	}
}

func TestAStreamDeltaReadsReasoningUnderEveryNameProvidersUse(t *testing.T) {
	for name, tc := range map[string]struct{ delta, want string }{
		"reasoning_content wins": {`{"reasoning_content":"c","reasoning":"r"}`, "c"},
		"a string alias":         {`{"reasoning":"r"}`, "r"},
		"details in order":       {`{"reasoning_details":[{"text":"a"},{"content":"b"}]}`, "ab"},
		"only content":           {`{"content":"text"}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := translate.ReasoningText(gjson.Parse(tc.delta)); got != tc.want {
				t.Fatalf("%q, want %q", got, tc.want)
			}
		})
	}
}
