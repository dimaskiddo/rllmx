package stream

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

// swapper restores <<RLLMX_SECRET_n>> from a fixed table, as the request vault does.
type swapper map[string]string

func (s swapper) Replace(text string) string {
	for tok, v := range s {
		text = strings.ReplaceAll(text, tok, v)
	}
	return text
}
func (s swapper) ReplaceArgs(text string) string {
	for tok, v := range s {
		text = strings.ReplaceAll(text, tok, strings.ReplaceAll(v, `"`, `\"`))
	}
	return text
}
func (swapper) Prefix() string { return "<<RLLMX_" }
func (swapper) MaxToken() int  { return len("<<RLLMX_SECRET_") + 4 + 2 }

var secrets = swapper{"<<RLLMX_SECRET_1>>": "ghp_realvalue1", "<<RLLMX_SECRET_12>>": "p@ss\"word"}

func feedAll(h *holdback, parts []string) (string, int) {
	var out strings.Builder
	most := 0
	for _, p := range parts {
		ch := translate.Chunk{Text: p}
		h.apply(&ch)
		out.WriteString(ch.Text)
		most = max(most, len(h.text))
	}
	rest, _ := h.rest()
	out.WriteString(rest.Text)
	return out.String(), most
}

func TestAPlaceholderSplitAnywhereIsRestoredAndHeldBriefly(t *testing.T) {
	whole := "use <<RLLMX_SECRET_1>> and <<RLLMX_SECRET_12>> now, also << and <<RLLMX_ and <<RLLMX_SECRET_9>> end <<RLLMX_SECRET_"
	want := secrets.Replace(whole)
	for step := 1; step <= len(whole); step++ {
		var parts []string
		for i := 0; i < len(whole); i += step {
			parts = append(parts, whole[i:min(len(whole), i+step)])
		}
		got, most := feedAll(newHoldback(secrets), parts)
		if got != want {
			t.Fatalf("step %d:\n got %q\nwant %q", step, got, want)
		}
		if most > secrets.MaxToken() {
			t.Fatalf("step %d held %d bytes, over %d", step, most, secrets.MaxToken())
		}
	}
}

func TestOrdinaryTextIsNotHeldBack(t *testing.T) {
	h := newHoldback(secrets)
	ch := translate.Chunk{Text: "plain answer, nothing to hold. a < b"}
	h.apply(&ch)
	if ch.Text != "plain answer, nothing to hold. a < b" || h.text != "" {
		t.Errorf("%q held %q", ch.Text, h.text)
	}
}

func TestToolCallArgumentsAreRestoredEscapedAndTheTailIsFlushedAtTheFinish(t *testing.T) {
	h := newHoldback(secrets)
	var got strings.Builder
	for _, part := range []string{`{"pw":"<<RLLMX_SEC`, `RET_12>>"}`, `<<RLLMX_SEC`} {
		ch := translate.Chunk{ToolCalls: []translate.ToolCallDelta{{Index: 0, Arguments: part}}}
		h.apply(&ch)
		got.WriteString(ch.ToolCalls[0].Arguments)
	}
	fin := translate.Chunk{FinishReason: "tool_calls"}
	h.apply(&fin)
	for _, d := range fin.ToolCalls {
		got.WriteString(d.Arguments)
	}
	if got.String() != `{"pw":"p@ss\"word"}<<RLLMX_SEC` {
		t.Errorf("%q", got.String())
	}
}

func FuzzStreamUnmask(f *testing.F) {
	f.Add("use <<RLLMX_SECRET_1>> now", 3)
	f.Add("<<<<RLLMX_SECRET_12>>>>", 1)
	f.Add("<<RLLMX_SECRET_1", 2)
	f.Fuzz(func(t *testing.T, whole string, step int) {
		if step < 1 {
			step = 1
		}
		var parts []string
		for i := 0; i < len(whole); i += step {
			parts = append(parts, whole[i:min(len(whole), i+step)])
		}
		want := strings.Join(parts, "")
		got, most := feedAll(newHoldback(secrets), parts)
		if most > secrets.MaxToken() {
			t.Fatalf("held %d", most)
		}
		if got != secrets.Replace(want) {
			t.Fatalf("got %q want %q", got, secrets.Replace(want))
		}
	})
}

// A masked request's answer goes through the codecs even when the client and
// the upstream speak one format, and a placeholder split byte by byte still
// comes back whole.
func TestRunRestoresAPlaceholderSplitByteByByteInSameFormatAndOtherFormatStreams(t *testing.T) {
	text := "key <<RLLMX_SECRET_1>> ok"
	for _, down := range []string{"openai", "claude"} {
		t.Run(down, func(t *testing.T) {
			var b strings.Builder
			for i := 0; i < len(text); i++ {
				fmt.Fprintf(&b, "data: {\"id\":\"chatcmpl-abc12345\",\"model\":\"m\",\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", text[i:i+1])
			}
			b.WriteString("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			c := &fakeClient{}
			j := job(sseBody(b.String()), "openai", down, c)
			j.Restore = secrets
			res := Run(context.Background(), j)
			if res.Err != nil {
				t.Fatal(res.Err)
			}
			got := c.text()
			if strings.Contains(got, "RLLMX") || strings.Contains(got, "<<") {
				t.Fatalf("a placeholder reached the client:\n%s", got)
			}
			var joined strings.Builder
			for _, fr := range c.frames {
				joined.WriteString(textOf(fr.Data))
			}
			if joined.String() != "key ghp_realvalue1 ok" {
				t.Errorf("text = %q\n%s", joined.String(), got)
			}
		})
	}
}

// textOf pulls the text deltas out of one frame of either format.
func textOf(data []byte) string {
	s := string(data)
	var out strings.Builder
	for _, key := range []string{`"content":"`, `"text":"`} {
		for {
			i := strings.Index(s, key)
			if i < 0 {
				break
			}
			s = s[i+len(key):]
			j := strings.IndexByte(s, '"')
			out.WriteString(s[:j])
		}
		s = string(data)
		if out.Len() > 0 {
			break
		}
	}
	return out.String()
}

func TestACustomToolCallIsRestoredAsRawTextNotAsJSON(t *testing.T) {
	h := newHoldback(swapper{"<<RLLMX_SECRET_3>>": "say \"hi\""})
	var got strings.Builder
	// Only the first delta of a custom call says it is one.
	for i, part := range []string{"*** Begin <<RLLMX_SEC", "RET_3>> end"} {
		ch := translate.Chunk{ToolCalls: []translate.ToolCallDelta{{Index: 0, Arguments: part, Custom: i == 0}}}
		h.apply(&ch)
		got.WriteString(ch.ToolCalls[0].Arguments)
	}
	fin := translate.Chunk{FinishReason: "tool_calls"}
	h.apply(&fin)
	for _, d := range fin.ToolCalls {
		got.WriteString(d.Arguments)
	}
	if got.String() != "*** Begin say \"hi\" end" {
		t.Errorf("%q", got.String())
	}
}
