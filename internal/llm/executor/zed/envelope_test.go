package zed

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/stream"
)

// unwrapped reads an answer through the adapter and returns what the pipeline
// would see.
func unwrapped(t *testing.T, input string) string {
	t.Helper()
	raw, err := io.ReadAll(newEnvelope(io.NopCloser(strings.NewReader(input))))
	if err != nil {
		t.Fatalf("%v", err)
	}
	return string(raw)
}

// frames splits the adapter's answer into its event payloads.
func frames(t *testing.T, body string) []string {
	t.Helper()
	var out []string
	for _, block := range strings.Split(body, "\n\n") {
		block = strings.TrimSpace(block)
		if block == "" {
			continue
		}
		payload, ok := strings.CutPrefix(block, "data: ")
		if !ok {
			t.Fatalf("a frame carries no data prefix: %q", block)
		}
		out = append(out, payload)
	}
	return out
}

func TestZedUnwrapsItsEventEnvelope(t *testing.T) {
	body := unwrapped(t, `{"event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}}`+"\n")
	got := frames(t, body)
	if len(got) != 1 || gjson.Get(got[0], "delta.text").String() != "hi" {
		t.Fatalf("%q", got)
	}
	if strings.Contains(got[0], `"event"`) {
		t.Fatalf("the envelope reached the codec: %s", got[0])
	}
}

func TestZedEndsOnItsStreamEndedStatus(t *testing.T) {
	body := unwrapped(t, `{"event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}}`+"\n"+
		`{"status":"stream_ended"}`+"\n"+
		`{"event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"late"}}}`+"\n")
	if got := frames(t, body); len(got) != 1 {
		t.Fatalf("frames after the end: %q", got)
	}
}

func TestZedReportsAFailedStatusAsAnErrorEvent(t *testing.T) {
	body := unwrapped(t, `{"status":{"failed":{"message":"boom"}}}`+"\n")
	got := frames(t, body)
	if len(got) != 1 {
		t.Fatalf("%q", got)
	}
	if gjson.Get(got[0], "error.message").String() != "boom" || gjson.Get(got[0], "type").String() != "error" {
		t.Fatalf("the failure was not an error event: %s", got[0])
	}
}

func TestZedTakesALineWrittenWithADataPrefix(t *testing.T) {
	body := unwrapped(t, `data: {"event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}}`+"\n")
	got := frames(t, body)
	if len(got) != 1 || gjson.Get(got[0], "delta.text").String() != "hi" {
		t.Fatalf("%q", got)
	}
}

func TestZedPassesALineWithNoEnvelopeThrough(t *testing.T) {
	line := `{"choices":[{"delta":{"content":"x"}}]}`
	got := frames(t, unwrapped(t, line+"\n"))
	if len(got) != 1 || got[0] != line {
		t.Fatalf("%q", got)
	}
}

func TestZedIgnoresADoneLine(t *testing.T) {
	body := unwrapped(t, `{"event":{"delta":{"text":"hi"}}}`+"\n[DONE]\n")
	if len(frames(t, body)) != 1 {
		t.Fatalf("%q", body)
	}
}

// brokenBody serves its text and then fails the way a reset connection does.
type brokenBody struct {
	r   io.Reader
	err error
}

func (b *brokenBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err == io.EOF {
		return n, b.err
	}
	return n, err
}

func (b *brokenBody) Close() error { return nil }

func TestZedReportsABrokenConnectionAsAnError(t *testing.T) {
	cause := errors.New("connection reset")
	body := &brokenBody{r: strings.NewReader(`{"event":{"delta":{"text":"hi"}}}` + "\n"), err: cause}
	raw, err := io.ReadAll(newEnvelope(body))
	if !errors.Is(err, cause) {
		t.Fatalf("err = %v, want the read failure", err)
	}
	if len(frames(t, string(raw))) != 1 {
		t.Fatalf("the chunk before the break was lost: %q", raw)
	}
}

func TestZedReportsAnOversizedLineAsAnErrorEvent(t *testing.T) {
	huge := `{"event":{"x":"` + strings.Repeat("a", stream.MaxEventBytes) + `"}}` + "\n"
	got := frames(t, unwrapped(t, huge))
	if len(got) != 1 || gjson.Get(got[0], "type").String() != "error" {
		t.Fatalf("%q", got)
	}
}

func FuzzEnvelope(f *testing.F) {
	for _, s := range []string{
		`{"event":{"a":1}}` + "\n", `{"status":"stream_ended"}` + "\n", `{"status":{"failed":{"message":"x"}}}` + "\n",
		"data: {}\n[DONE]\n", "not json\n", `{"event":null}`, "",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		raw, _ := io.ReadAll(newEnvelope(io.NopCloser(bytes.NewReader(in))))
		for _, block := range strings.Split(string(raw), "\n\n") {
			if block == "" {
				continue
			}
			payload, ok := strings.CutPrefix(block, "data: ")
			if !ok || !gjson.Valid(payload) {
				t.Fatalf("a frame is not a data line of JSON: %q", block)
			}
		}
	})
}
