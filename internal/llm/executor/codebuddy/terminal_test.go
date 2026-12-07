package codebuddy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/tests"
)

func readAll(t *testing.T, body io.ReadCloser) string {
	t.Helper()
	out, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	_ = body.Close()
	return string(out)
}

func TestAStreamThatStopsWithoutAFinishGetsOne(t *testing.T) {
	for name, tc := range map[string]struct {
		stream string
		want   string
	}{
		"a tool call still open": {
			"data: {\"id\":\"c1\",\"model\":\"m\",\"created\":7,\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"t1\",\"function\":{\"name\":\"a\",\"arguments\":\"{}\"}}]}}]}\n\ndata: [DONE]\n\n",
			"tool_calls",
		},
		"text only": {
			"data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n",
			"stop",
		},
	} {
		out := readAll(t, finishOnDone(io.NopCloser(strings.NewReader(tc.stream))))
		if !strings.Contains(out, `"finish_reason":"`+tc.want+`"`) || !strings.HasSuffix(out, "data: [DONE]\n\n") {
			t.Errorf("%s: %q", name, out)
		}
		lines := strings.Split(strings.TrimSpace(out), "\n")
		var closing bool
		for _, l := range lines {
			if strings.Contains(l, tc.want) && strings.Contains(l, "\"delta\":{}") {
				closing = true
			}
		}
		if !closing {
			t.Errorf("%s: no terminal frame: %q", name, out)
		}
	}
}

func TestNoTerminalFrameWhereOneDoesNotBelong(t *testing.T) {
	for name, stream := range map[string]string{
		"already finished": "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
		"an error event":   "event: error\ndata: {\"error\":{\"message\":\"x\"}}\n\ndata: [DONE]\n\n",
		"an error chunk":   "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\ndata: {\"error\":{\"message\":\"x\"}}\n\ndata: [DONE]\n\n",
		"nothing at all":   "data: [DONE]\n\n",
	} {
		out := readAll(t, finishOnDone(io.NopCloser(strings.NewReader(stream))))
		if strings.Contains(out, `"delta":{},"finish_reason"`) || strings.Contains(out, `"delta": {}})`) {
			t.Errorf("%s: a terminal frame was added: %q", name, out)
		}
		if !strings.HasSuffix(out, "data: [DONE]\n\n") {
			t.Errorf("%s: the end marker moved: %q", name, out)
		}
	}
}

func TestTheTerminalFrameCarriesTheLastUsageAndIdentity(t *testing.T) {
	stream := "data: {\"id\":\"c9\",\"model\":\"mm\",\"created\":42,\"choices\":[{\"index\":0,\"delta\":{\"content\":\"a\"}}],\"usage\":{\"prompt_tokens\":3}}\n\n" +
		"data: {\"id\":\"c9\",\"model\":\"mm\",\"created\":42,\"choices\":[{\"index\":0,\"delta\":{}}]}\n\ndata: [DONE]\n\n"
	out := readAll(t, finishOnDone(io.NopCloser(strings.NewReader(stream))))
	var frame string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, `"delta":{}`) {
			frame = strings.TrimPrefix(l, "data: ")
		}
	}
	g := gjson.Parse(frame)
	if g.Get("id").String() != "c9" || g.Get("model").String() != "mm" || g.Get("created").Int() != 42 ||
		g.Get("usage.prompt_tokens").Int() != 3 || g.Get("choices.0.finish_reason").String() != "stop" {
		t.Fatalf("%s", frame)
	}
}

func TestTheExecutorWrapsOnlyASuccessfulEventStream(t *testing.T) {
	stream := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n"
	up := tests.NewUpstream(t, tests.Reply{ContentType: "text/event-stream", Body: stream}, tests.Reply{ContentType: "application/json", Body: `{}`})
	g := &CodeBuddy{Default: &executor.Default{Client: http.DefaultClient}}
	req := func(stream bool) executor.Request {
		return executor.Request{URL: up.URL, Body: []byte(`{"messages":[]}`), Key: "TOK", Stream: stream,
			Auth: &upstream.Auth{Scheme: upstream.SchemeBearer, Header: "Authorization"}}
	}
	resp, err := g.Execute(context.Background(), req(true))
	if err != nil {
		t.Fatal(err)
	}
	if out := readAll(t, resp.Body); !strings.Contains(out, `"finish_reason":"stop"`) {
		t.Fatalf("a stream was not closed: %q", out)
	}
	resp, err = g.Execute(context.Background(), req(false))
	if err != nil {
		t.Fatal(err)
	}
	if out := readAll(t, resp.Body); out != `{}` {
		t.Fatalf("a buffered answer was rewritten: %q", out)
	}
	_ = http.StatusOK
}

func TestALineWithNoEndStopsTheStreamInsteadOfGrowingWithoutBound(t *testing.T) {
	huge := io.NopCloser(io.LimitReader(zeroReader{}, maxStreamLine+(1<<20)))
	out, err := io.ReadAll(finishOnDone(huge))
	if !errors.Is(err, executor.ErrLineTooLong) {
		t.Fatalf("err %v after %d bytes", err, len(out))
	}
	if len(out) > maxStreamLine {
		t.Fatalf("%d bytes were passed on", len(out))
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}
