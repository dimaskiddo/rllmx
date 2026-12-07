package translate

import (
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// SanitizeClaude drops the parameter combinations Anthropic's own API answers
// with a 400, on the finished body so a translated request and a Claude one are
// treated alike:
//   - a forced tool choice while thinking is on: a model that cannot turn thinking
//     off, or that refuses a forced choice, gets "auto" (a parallel-use switch is
//     kept); any other loses thinking and its effort for this turn;
//   - top_k, which current models refuse;
//   - top_p below 0.95 while thinking is on, or beside temperature.
//
// A body that is not an object comes back as it was.
func SanitizeClaude(body []byte, caps upstream.Capability) []byte {
	if !gjson.ValidBytes(body) || !IsObject(body) {
		return body
	}
	out := body
	thinking := thinkingActive(out)
	if forcedToolChoice(gjson.GetBytes(out, "tool_choice")) && (caps.RelaxToolChoice || thinking) {
		if caps.RelaxToolChoice || !caps.ThinkingCanOff {
			out = autoToolChoice(out)
		} else {
			out = dropThinking(out)
			thinking = false
		}
	}
	out = deleteTop(out, "top_k")
	if p := gjson.GetBytes(out, "top_p"); p.Exists() {
		low := p.Type != gjson.Number || p.Float() < 0.95
		if (thinking && low) || gjson.GetBytes(out, "temperature").Exists() {
			out = deleteTop(out, "top_p")
		}
	}
	return out
}

func thinkingActive(body []byte) bool {
	t := gjson.GetBytes(body, "thinking.type").String()
	return t == "enabled" || t == "adaptive"
}

func forcedToolChoice(tc gjson.Result) bool {
	if tc.Type == gjson.String {
		return tc.String() == "any"
	}
	t := tc.Get("type").String()
	return t == "any" || t == "tool"
}

func autoToolChoice(body []byte) []byte {
	choice := `{"type":"auto"}`
	if p := gjson.GetBytes(body, "tool_choice.disable_parallel_tool_use"); p.Exists() {
		choice = `{"type":"auto","disable_parallel_tool_use":` + p.Raw + `}`
	}
	out, err := sjson.SetRawBytes(body, "tool_choice", []byte(choice))
	if err != nil {
		return body
	}
	return out
}

// dropThinking removes the thinking block and the effort beside it, and the
// output config itself when nothing else is left in it.
func dropThinking(body []byte) []byte {
	out := deleteTop(body, "thinking")
	if gjson.GetBytes(out, "output_config.effort").Exists() {
		out = deleted(out, "output_config.effort")
		if oc := gjson.GetBytes(out, "output_config"); oc.IsObject() && len(oc.Map()) == 0 {
			out = deleteTop(out, "output_config")
		}
	}
	return out
}
