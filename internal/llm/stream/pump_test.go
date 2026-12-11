package stream

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

// fakeClient records frames; failAfter makes the nth write fail.
type fakeClient struct {
	mu        sync.Mutex
	frames    []translate.Frame
	raw       [][]byte
	failAfter int
}

func (f *fakeClient) Frame(fr translate.Frame) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failAfter > 0 && len(f.frames) >= f.failAfter {
		return errors.New("gone")
	}
	f.frames = append(f.frames, fr)
	return nil
}

func (f *fakeClient) Raw(b []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.raw = append(f.raw, b)
	return nil
}

func (f *fakeClient) text() string {
	var b strings.Builder
	for _, fr := range f.frames {
		b.Write(fr.Data)
		b.WriteByte('\n')
	}
	return b.String()
}

func (f *fakeClient) dones() int {
	n := 0
	for _, fr := range f.frames {
		if fr.Done {
			n++
		}
	}
	return n
}

// slowBody delivers its chunks with a pause before each, and closes on demand.
type slowBody struct {
	r      *io.PipeReader
	closed chan struct{}
	once   sync.Once
}

func newSlowBody() (*slowBody, *io.PipeWriter) {
	pr, pw := io.Pipe()
	return &slowBody{r: pr, closed: make(chan struct{})}, pw
}

func (b *slowBody) Read(p []byte) (int, error) { return b.r.Read(p) }
func (b *slowBody) Close() error {
	b.once.Do(func() { close(b.closed) })
	return b.r.CloseWithError(io.ErrClosedPipe)
}

func sseBody(s string) io.ReadCloser { return io.NopCloser(strings.NewReader(s)) }

const openAIStream = "data: {\"id\":\"chatcmpl-abc12345\",\"model\":\"m\",\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"Hi\"}}]}\n\n" +
	"data: {\"choices\":[{\"delta\":{\"content\":\" there\"},\"finish_reason\":\"stop\"}]}\n\n" +
	"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":3}}\n\n" +
	"data: [DONE]\n\n"

func job(body io.ReadCloser, up, down string, c Client) Job {
	return Job{
		Body: body, Source: NewReader(body), UpstreamFormat: up, ClientFormat: down,
		Ctx: translate.NewCtx(down, up), Client: c,
		Timers: Timers{FirstChunk: time.Second, Stall: time.Second, UsageWait: 100 * time.Millisecond},
	}
}

func TestTranslateOpenAIToClaude(t *testing.T) {
	c := &fakeClient{}
	res := Run(context.Background(), job(sseBody(openAIStream), "openai", "claude", c))
	if res.Err != nil || !res.Wrote || res.Usage.Prompt != 10 || res.Usage.Completion != 3 || res.Finish != "stop" {
		t.Fatalf("%+v", res)
	}
	if res.TTFT <= 0 || res.ContentLen != 8 {
		t.Fatalf("ttft %v len %d", res.TTFT, res.ContentLen)
	}
	got := c.text()
	for _, want := range []string{`"type":"message_start"`, `"text_delta"`, `"stop_reason":"end_turn"`, `"input_tokens":10`, `"type":"message_stop"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s in\n%s", want, got)
		}
	}
	if c.dones() != 0 {
		t.Fatal("a Claude client got a [DONE]")
	}
}

func TestATranslatedStreamPastItsCapEndsWithAnErrorFrame(t *testing.T) {
	var in strings.Builder
	for range 10 {
		in.WriteString("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"content\":\"0123456789\"}}]}\n\n")
	}
	for _, client := range []string{"claude", "openai-responses"} {
		c := &fakeClient{}
		j := job(sseBody(in.String()), "openai", client, c)
		j.MaxBytes = 35
		res := Run(context.Background(), j)
		if !errors.Is(res.Err, ErrCollectedTooLarge) || res.Status != 502 {
			t.Fatalf("%s: err %v status %d", client, res.Err, res.Status)
		}
		if len(c.raw) != 1 || !strings.Contains(string(c.raw[0]), "too large") {
			t.Fatalf("%s: raw frames %q", client, c.raw)
		}
	}
}

func TestATranslatedStreamAtItsCapFinishesNormally(t *testing.T) {
	body := sseBody("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"content\":\"0123456789\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	j := job(body, "openai", "claude", &fakeClient{})
	j.MaxBytes = 10
	if res := Run(context.Background(), j); res.Err != nil {
		t.Fatalf("an answer exactly at the cap failed: %v", res.Err)
	}
}

func TestTranslateEndsWithExactlyOneDone(t *testing.T) {
	c := &fakeClient{}
	Run(context.Background(), job(sseBody(strings.ReplaceAll(openAIStream, "data: [DONE]\n\n", "")), "openai", "openai", c))
	// same-format passthrough: upstream sent no [DONE], the client still gets one.
	if c.dones() != 1 {
		t.Fatalf("%d done markers", c.dones())
	}
	c2 := &fakeClient{}
	Run(context.Background(), job(sseBody(openAIStream), "openai", "openai", c2))
	if c2.dones() != 1 {
		t.Fatalf("%d done markers with an upstream [DONE]", c2.dones())
	}
}

func TestAHeldFinishIsReleasedWhenTheUsageNeverComes(t *testing.T) {
	body, pw := newSlowBody()
	c := &fakeClient{}
	j := job(body, "openai", "claude", c)
	j.Source = NewReader(body)
	go func() {
		_, _ = pw.Write([]byte("data: {\"id\":\"chatcmpl-abc12345\",\"model\":\"m\",\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"x\"},\"finish_reason\":\"stop\"}]}\n\n"))
	}()
	start := time.Now()
	res := Run(context.Background(), j)
	if time.Since(start) > 900*time.Millisecond {
		t.Fatal("waited for the stall instead of the usage wait")
	}
	if res.Err != nil || !strings.Contains(c.text(), `"type":"message_stop"`) {
		t.Fatalf("%+v\n%s", res, c.text())
	}
}

func TestFirstChunkTimeoutIs504AndFramesTheClientError(t *testing.T) {
	body, _ := newSlowBody()
	c := &fakeClient{}
	j := job(body, "openai", "claude", c)
	j.Timers = Timers{FirstChunk: 40 * time.Millisecond, Stall: time.Second}
	res := Run(context.Background(), j)
	if !errors.Is(res.Err, ErrFirstChunk) || res.Status != 504 || res.Wrote && len(c.frames) > 0 {
		t.Fatalf("%+v", res)
	}
	if len(c.raw) != 1 || !bytes.HasPrefix(c.raw[0], []byte("event: error\n")) {
		t.Fatalf("%q", c.raw)
	}
	select {
	case <-body.closed:
	default:
		t.Fatal("the upstream was left open")
	}
}

func TestStallRestartsOnEveryEvent(t *testing.T) {
	body, pw := newSlowBody()
	c := &fakeClient{}
	j := job(body, "openai", "openai", c)
	j.Timers = Timers{FirstChunk: time.Second, Stall: 120 * time.Millisecond}
	go func() {
		for range 4 {
			_, _ = pw.Write([]byte("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n"))
			time.Sleep(60 * time.Millisecond)
		}
	}()
	res := Run(context.Background(), j)
	if !errors.Is(res.Err, ErrStall) || res.Status != 504 || len(c.frames) != 4 {
		t.Fatalf("%+v frames %d", res, len(c.frames))
	}
}

func TestABrokenStreamIs502NotA504(t *testing.T) {
	pr, pw := io.Pipe()
	c := &fakeClient{}
	body := io.NopCloser(pr)
	j := job(body, "openai", "openai", c)
	go func() {
		_, _ = pw.Write([]byte("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n"))
		_ = pw.CloseWithError(errors.New("reset"))
	}()
	res := Run(context.Background(), j)
	if res.Status != 502 || res.Err == nil {
		t.Fatalf("%+v", res)
	}
	if len(c.raw) != 1 || !bytes.Contains(c.raw[0], []byte("[DONE]")) {
		t.Fatalf("an OpenAI client needs the error frame then [DONE]: %q", c.raw)
	}
}

func (f *fakeClient) sawKeepalive() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, b := range f.raw {
		if string(b) == KeepaliveFrame {
			return true
		}
	}
	return false
}

func (f *fakeClient) rawCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.raw)
}

func TestAKeepaliveDoesNotPostponeTheStall(t *testing.T) {
	body, pw := newSlowBody()
	c := &fakeClient{}
	j := job(body, "openai", "claude", c)
	j.Keepalive = 5 * time.Millisecond
	j.Timers.Stall = 40 * time.Millisecond
	done := make(chan Result, 1)
	go func() { done <- Run(context.Background(), j) }()
	if _, err := pw.Write([]byte("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-done:
		if !errors.Is(res.Err, ErrStall) || res.Status != 504 {
			t.Fatalf("%+v", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a keepalive postponed the stall for good")
	}
	if !c.sawKeepalive() {
		t.Fatal("the stream sent no comment before it stalled")
	}
	_ = pw.Close()
}

func TestNoKeepaliveBeforeTheFirstFrame(t *testing.T) {
	body, pw := newSlowBody()
	c := &fakeClient{}
	j := job(body, "openai", "claude", c)
	j.Keepalive = 5 * time.Millisecond
	done := make(chan Result, 1)
	go func() { done <- Run(context.Background(), j) }()
	time.Sleep(30 * time.Millisecond)
	if c.sawKeepalive() || c.rawCount() != 0 {
		t.Fatal("a comment opened a stream that had not started")
	}
	if _, err := pw.Write([]byte("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"content\":\"a\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")); err != nil {
		t.Fatal(err)
	}
	_ = pw.Close()
	if res := <-done; res.Err != nil || !res.Wrote {
		t.Fatalf("%+v", res)
	}
}

func TestAQuietStartOpensTheStreamWhenNoFailoverRemains(t *testing.T) {
	body, pw := newSlowBody()
	c := &fakeClient{}
	j := job(body, "openai", "claude", c)
	j.Keepalive = 5 * time.Millisecond
	j.OpenWhenQuiet = true
	done := make(chan Result, 1)
	go func() { done <- Run(context.Background(), j) }()
	deadline := time.Now().Add(2 * time.Second)
	for !c.sawKeepalive() && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if !c.sawKeepalive() {
		t.Fatal("a quiet start with no failover sent no comment")
	}
	if _, err := pw.Write([]byte("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"content\":\"a\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")); err != nil {
		t.Fatal(err)
	}
	_ = pw.Close()
	if res := <-done; res.Err != nil || !res.Wrote {
		t.Fatalf("%+v", res)
	}
}

func TestAQuietPassthroughStartOpensTheStreamWhenNoFailoverRemains(t *testing.T) {
	body, pw := newSlowBody()
	c := &fakeClient{}
	j := job(body, "openai", "openai", c)
	j.Keepalive = 5 * time.Millisecond
	j.OpenWhenQuiet = true
	done := make(chan Result, 1)
	go func() { done <- Run(context.Background(), j) }()
	deadline := time.Now().Add(2 * time.Second)
	for !c.sawKeepalive() && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if !c.sawKeepalive() {
		t.Fatal("a quiet passthrough start with no failover sent no comment")
	}
	if _, err := pw.Write([]byte("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"content\":\"a\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")); err != nil {
		t.Fatal(err)
	}
	_ = pw.Close()
	if res := <-done; res.Err != nil || !res.Wrote {
		t.Fatalf("%+v", res)
	}
}

func TestASilentOpenStreamSendsAKeepaliveComment(t *testing.T) {
	body, pw := newSlowBody()
	c := &fakeClient{}
	j := job(body, "openai", "claude", c)
	j.Keepalive = 5 * time.Millisecond
	done := make(chan Result, 1)
	go func() { done <- Run(context.Background(), j) }()
	if _, err := pw.Write([]byte("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !c.sawKeepalive() && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	_, _ = pw.Write([]byte("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	_ = pw.Close()
	res := <-done
	if !c.sawKeepalive() {
		t.Fatal("a quiet open stream sent no keepalive")
	}
	if !res.Wrote || res.Err != nil {
		t.Fatalf("%+v", res)
	}
}

func TestNoKeepaliveCommentWithoutTheSetting(t *testing.T) {
	body, pw := newSlowBody()
	c := &fakeClient{}
	done := make(chan Result, 1)
	go func() { done <- Run(context.Background(), job(body, "openai", "claude", c)) }()
	if _, err := pw.Write([]byte("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	_, _ = pw.Write([]byte("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	_ = pw.Close()
	if res := <-done; res.Err != nil {
		t.Fatalf("%+v", res)
	}
	if c.sawKeepalive() {
		t.Fatal("a stream that asked for no keepalive sent one")
	}
}

func TestAClientThatLeavesStopsTheUpstream(t *testing.T) {
	body, pw := newSlowBody()
	c := &fakeClient{failAfter: 1}
	j := job(body, "openai", "claude", c)
	go func() {
		for range 20 {
			if _, err := pw.Write([]byte("data: {\"id\":\"chatcmpl-abc12345\",\"model\":\"m\",\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"a\"}}]}\n\n")); err != nil {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	res := Run(context.Background(), j)
	if !errors.Is(res.Err, ErrClientGone) {
		t.Fatalf("%+v", res)
	}
	select {
	case <-body.closed:
	case <-time.After(time.Second):
		t.Fatal("the upstream kept running")
	}
	if len(c.raw) != 0 {
		t.Fatal("an error frame was written to a client that left")
	}
}

func TestContextCancelStopsTheStream(t *testing.T) {
	body, _ := newSlowBody()
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(30 * time.Millisecond); cancel() }()
	j := job(body, "openai", "openai", &fakeClient{})
	j.Timers = Timers{FirstChunk: 5 * time.Second}
	c := j.Client.(*fakeClient)
	res := Run(ctx, j)
	if !errors.Is(res.Err, ErrClientGone) {
		t.Fatalf("%+v", res)
	}
	if len(c.raw) != 0 {
		t.Fatalf("a client that left got a frame: %q", c.raw)
	}
}

func TestAWriteErrorStopsAtTheFirstFailedFrame(t *testing.T) {
	c := &fakeClient{failAfter: 2}
	body := sseBody(strings.Repeat("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n", 10))
	res := Run(context.Background(), job(body, "openai", "openai", c))
	if !errors.Is(res.Err, ErrClientGone) || len(c.frames) != 2 {
		t.Fatalf("%+v frames %d", res, len(c.frames))
	}
}

func TestAPassthroughErrorEventIsNotForwarded(t *testing.T) {
	c := &fakeClient{}
	body := sseBody("data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n" +
		"event: error\ndata: {\"error\":{\"type\":\"throttlingException\",\"message\":\"throttled\"},\"upstreamOnly\":\"xyz\"}\n\n")
	res := Run(context.Background(), job(body, "claude", "claude", c))
	if res.Status != 502 || !errors.Is(res.Err, ErrUpstream) {
		t.Fatalf("%+v", res)
	}
	if len(c.raw) != 1 || !bytes.Contains(c.raw[0], []byte("throttlingException: throttled")) || !bytes.Contains(c.raw[0], []byte("event: error")) {
		t.Fatalf("the client's frame: %q", c.raw)
	}
	if strings.Contains(c.text(), "upstreamOnly") {
		t.Fatalf("the upstream event was forwarded as it came: %s", c.text())
	}
}

func TestACutPassthroughStreamIsNotFinished(t *testing.T) {
	c := &fakeClient{}
	res := Run(context.Background(), job(sseBody("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n"), "openai", "openai", c))
	if !errors.Is(res.Err, ErrTruncated) || res.Status != 502 {
		t.Fatalf("%+v", res)
	}
	if len(c.raw) != 1 || bytes.Contains(c.raw[0], []byte("[DONE]\n\n")) && !bytes.Contains(c.raw[0], []byte("error")) {
		t.Fatalf("%q", c.raw)
	}
}

func TestACutClaudePassthroughStreamIsNotFinished(t *testing.T) {
	c := &fakeClient{}
	body := sseBody("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":3}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n")
	res := Run(context.Background(), job(body, "claude", "claude", c))
	if !errors.Is(res.Err, ErrTruncated) || res.Status != 502 {
		t.Fatalf("%+v", res)
	}
}

func TestAFinishedClaudePassthroughStreamIsNotCut(t *testing.T) {
	c := &fakeClient{}
	body := sseBody("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":3}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n")
	res := Run(context.Background(), job(body, "claude", "claude", c))
	if res.Err != nil || res.Finish != "stop" {
		t.Fatalf("%+v", res)
	}
}

func TestACutToolCallPassthroughStreamIsNotFinished(t *testing.T) {
	c := &fakeClient{}
	body := sseBody("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"f\",\"arguments\":\"{\\\"a\\\"\"}}]}}]}\n\n")
	res := Run(context.Background(), job(body, "openai", "openai", c))
	if !errors.Is(res.Err, ErrTruncated) || c.dones() != 0 {
		t.Fatalf("%+v dones %d", res, c.dones())
	}
}

func TestACutReasoningPassthroughStreamIsNotFinished(t *testing.T) {
	c := &fakeClient{}
	body := sseBody("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"reasoning\":\"thinking\"}}]}\n\n")
	j := job(body, "openai", "openai", c)
	res := Run(context.Background(), j)
	if !errors.Is(res.Err, ErrTruncated) {
		t.Fatalf("%+v", res)
	}
}

func TestAnEmptyPassthroughStreamIsAnEmptyAnswer(t *testing.T) {
	c := &fakeClient{}
	res := Run(context.Background(), job(sseBody("data: [DONE]\n\n"), "openai", "openai", c))
	if res.Err != nil || res.Wrote || c.dones() != 0 {
		t.Fatalf("%+v dones %d", res, c.dones())
	}
}

func TestARoleOnlyPassthroughStreamStillEndsWithDone(t *testing.T) {
	c := &fakeClient{}
	body := sseBody("data: {\"id\":\"chatcmpl-abc12345\",\"model\":\"gpt-x\",\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\ndata: [DONE]\n\n")
	res := Run(context.Background(), job(body, "openai", "openai", c))
	if res.Err != nil || !res.Wrote || c.dones() != 1 {
		t.Fatalf("%+v dones %d", res, c.dones())
	}
}

func TestAPassthroughStreamThatEndsWithoutAFinishGetsOne(t *testing.T) {
	c := &fakeClient{}
	body := sseBody("data: {\"id\":\"chatcmpl-abc12345\",\"model\":\"gpt-x\",\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\ndata: [DONE]\n\n")
	res := Run(context.Background(), job(body, "openai", "openai", c))
	if res.Err != nil || res.Finish != "stop" || c.dones() != 1 {
		t.Fatalf("%+v dones %d", res, c.dones())
	}
	out := c.text()
	if !strings.Contains(out, `"finish_reason":"stop"`) {
		t.Fatalf("the client got no finish: %s", out)
	}
	if !strings.Contains(out, `"id":"chatcmpl-abc12345"`) || !strings.Contains(out, `"model":"gpt-x"`) {
		t.Fatalf("the finish does not carry the stream's own id and model: %s", out)
	}
}

func TestAPassthroughToolCallWithoutAFinishEndsAsToolCalls(t *testing.T) {
	c := &fakeClient{}
	body := sseBody("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"f\",\"arguments\":\"{}\"}}]}}]}\n\ndata: [DONE]\n\n")
	res := Run(context.Background(), job(body, "openai", "openai", c))
	if res.Err != nil || res.Finish != "tool_calls" {
		t.Fatalf("%+v", res)
	}
	if !strings.Contains(c.text(), `"finish_reason":"tool_calls"`) {
		t.Fatalf("the client got no tool-call finish: %s", c.text())
	}
}

func TestAnUpstreamFinishIsNeverRepeated(t *testing.T) {
	c := &fakeClient{}
	body := sseBody("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"content\":\"a\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n")
	res := Run(context.Background(), job(body, "openai", "openai", c))
	if res.Err != nil || res.Finish != "length" || c.dones() != 1 {
		t.Fatalf("%+v dones %d", res, c.dones())
	}
	if got := strings.Count(c.text(), "finish_reason"); got != 1 {
		t.Fatalf("%d finishes for one answer: %s", got, c.text())
	}
}

func TestAnUpstreamErrorEventCarriesItsOwnWords(t *testing.T) {
	c := &fakeClient{}
	body := sseBody("event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n")
	res := Run(context.Background(), job(body, "claude", "openai-responses", c))
	if res.Status != 502 || res.Err == nil {
		t.Fatalf("%+v", res)
	}
	if len(c.raw) != 1 || !bytes.HasPrefix(c.raw[0], []byte("event: response.failed")) ||
		!bytes.Contains(c.raw[0], []byte("overloaded_error: Overloaded")) {
		t.Fatalf("%q", c.raw)
	}
}

func TestAnUpstreamErrorCannotPutMarkupInTheFrame(t *testing.T) {
	c := &fakeClient{}
	body := sseBody("data: {\"error\":{\"message\":\"<b>bad</b><script>alert(1)</script>\"}}\n\n")
	res := Run(context.Background(), job(body, "openai", "openai", c))
	if res.Status != 502 {
		t.Fatalf("%+v", res)
	}
	if len(c.raw) == 0 || bytes.Contains(c.raw[0], []byte("<script")) || !bytes.Contains(c.raw[0], []byte("bad")) {
		t.Fatalf("%q", c.raw)
	}
}

func TestAStreamThatStopsWithoutAFinishIsCut(t *testing.T) {
	c := &fakeClient{}
	res := Run(context.Background(), job(sseBody("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n"), "openai", "claude", c))
	if !errors.Is(res.Err, ErrTruncated) || res.Status != 502 {
		t.Fatalf("%+v", res)
	}
	if len(c.raw) != 1 || !bytes.Contains(c.raw[0], []byte("event: error")) {
		t.Fatalf("a cut answer must be told, not closed as finished: %q", c.raw)
	}
}

func TestADoneMarkerEndsAStreamWithNoFinish(t *testing.T) {
	c := &fakeClient{}
	res := Run(context.Background(), job(sseBody("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\ndata: [DONE]\n\n"), "openai", "claude", c))
	if res.Err != nil || !res.Wrote {
		t.Fatalf("%+v", res)
	}
}

func TestAnEmptyStreamIsNotCut(t *testing.T) {
	c := &fakeClient{}
	res := Run(context.Background(), job(sseBody("data: [DONE]\n\n"), "openai", "claude", c))
	if res.Err != nil || res.Wrote {
		t.Fatalf("%+v", res)
	}
}

func TestEstimateIsFlaggedWhenTheUpstreamReportsNothing(t *testing.T) {
	c := &fakeClient{}
	body := sseBody("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"content\":\"abcdefgh\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	j := job(body, "openai", "claude", c)
	j.RequestBytes = 400
	res := Run(context.Background(), j)
	if !res.Usage.Estimated || res.Usage.Prompt != 100 || res.Usage.Completion != 2 {
		t.Fatalf("%+v", res.Usage)
	}
	empty := Run(context.Background(), job(sseBody("data: [DONE]\n\n"), "openai", "claude", &fakeClient{}))
	if empty.Usage.Estimated || empty.Usage.Prompt != 0 {
		t.Fatalf("an empty stream was estimated: %+v", empty.Usage)
	}
}

func TestTheClientBufferNeverReachesTheRow(t *testing.T) {
	c := &fakeClient{}
	j := job(sseBody(openAIStream), "openai", "claude", c)
	j.Buffer = true
	res := Run(context.Background(), j)
	if res.Usage.Prompt != 10 || !strings.Contains(c.text(), `"input_tokens":2010`) {
		t.Fatalf("row %d\n%s", res.Usage.Prompt, c.text())
	}
}

func TestPassthroughRepairsOpenAIChunks(t *testing.T) {
	c := &fakeClient{}
	body := sseBody("data: {\"id\":\"chat\",\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"x\",\"tool_calls\":[]}}],\"prompt_filter_results\":[1]}\n\n" +
		"data: not json\n\n" +
		"data: {\"id\":\"chat\",\"choices\":[{\"delta\":{\"content\":\"\"}}]}\n\n" +
		"data: {\"id\":\"chat\",\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":2,\"function\":{\"name\":\"f\",\"arguments\":\"{}\"}}]}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":1}}\n\n")
	res := Run(context.Background(), job(body, "openai", "openai", c))
	if res.Err != nil || res.Usage.Prompt != 4 || res.Finish != "tool_calls" || c.dones() != 1 {
		t.Fatalf("%+v dones %d", res, c.dones())
	}
	got := c.text()
	if strings.Contains(got, "not json") || strings.Contains(got, "prompt_filter_results") || strings.Contains(got, `"tool_calls":[]`) {
		t.Fatalf("not repaired:\n%s", got)
	}
	if strings.Contains(got, `"id":"chat"`) || !strings.Contains(got, `"object":"chat.completion.chunk"`) || !strings.Contains(got, `"id":"call_stream_2"`) {
		t.Fatalf("ids or fields missing:\n%s", got)
	}
	if len(c.frames) != 4 {
		t.Fatalf("%d frames:\n%s", len(c.frames), got)
	}
}

func TestAnUpstreamDoneMarkerIsNeverForwardedAsData(t *testing.T) {
	c := &fakeClient{}
	Run(context.Background(), job(sseBody(openAIStream), "openai", "openai", c))
	for _, f := range c.frames {
		if !f.Done && strings.Contains(string(f.Data), "DONE") {
			t.Fatalf("the marker went out as data: %q", f.Data)
		}
	}
}

func TestPassthroughKeepsEventNamesAndFailsAnUnfinishedResponsesStream(t *testing.T) {
	c := &fakeClient{}
	body := sseBody("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r\"}}\n\n")
	res := Run(context.Background(), job(body, "openai-responses", "openai-responses", c))
	if len(c.frames) < 1 || c.frames[0].Event != "response.created" {
		t.Fatalf("%+v", c.frames)
	}
	if res.Err == nil || len(c.raw) != 1 || !bytes.HasPrefix(c.raw[0], []byte("event: response.failed")) || c.dones() != 1 {
		t.Fatalf("%+v raw %q dones %d", res, c.raw, c.dones())
	}
	ok := &fakeClient{}
	Run(context.Background(), job(sseBody("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":2,\"output_tokens\":1}}}\n\n"),
		"openai-responses", "openai-responses", ok))
	if len(ok.raw) != 0 || ok.dones() != 1 {
		t.Fatalf("a finished stream was failed: raw %q", ok.raw)
	}
}

func TestAResponsesStreamEndedByItsTerminalEventIsNotCut(t *testing.T) {
	c := &fakeClient{}
	body := sseBody("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":2,\"output_tokens\":1}}}\n\n")
	res := Run(context.Background(), job(body, "openai-responses", "openai-responses", c))
	if res.Err != nil || !res.Wrote || len(c.raw) != 0 {
		t.Fatalf("%+v raw %q", res, c.raw)
	}
}

func TestPassthroughOfGeminiAndClaudeWritesNoDone(t *testing.T) {
	for _, format := range []string{"gemini", "claude", "ollama"} {
		c := &fakeClient{}
		body := sseBody("data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"a\"}]}}],\"type\":\"x\",\"done\":false}\n\n")
		Run(context.Background(), job(body, format, format, c))
		if c.dones() != 0 || len(c.frames) != 1 {
			t.Errorf("%s: %d frames %d dones", format, len(c.frames), c.dones())
		}
	}
}

func TestTrackerMergesAndEstimates(t *testing.T) {
	tr := NewTracker("claude")
	tr.Feed([]byte(`{"type":"message_start","message":{"usage":{"input_tokens":10,"cache_read_input_tokens":5,"output_tokens":1}}}`))
	tr.Feed([]byte(`{"type":"message_delta","usage":{"output_tokens":20}}`))
	u := tr.Final(0)
	if u.Prompt != 15 || u.Cached != 5 || u.Completion != 20 || u.Estimated {
		t.Fatalf("%+v", u)
	}
}

func TestAddClientBufferPerFormat(t *testing.T) {
	cases := []struct{ format, in, want string }{
		{"openai", `{"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`, `{"usage":{"prompt_tokens":2010,"completion_tokens":5,"total_tokens":2015}}`},
		{"openai", `{"usage":{"prompt_tokens":0,"completion_tokens":5,"total_tokens":5}}`, `{"usage":{"prompt_tokens":0,"completion_tokens":5,"total_tokens":5}}`},
		{"claude", `{"type":"message_start","message":{"usage":{"input_tokens":7}}}`, `{"type":"message_start","message":{"usage":{"input_tokens":2007}}}`},
		{"claude", `{"type":"message_delta","usage":{"input_tokens":7,"output_tokens":2}}`, `{"type":"message_delta","usage":{"input_tokens":2007,"output_tokens":2}}`},
		{"openai-responses", `{"response":{"usage":{"input_tokens":3,"total_tokens":4}}}`, `{"response":{"usage":{"input_tokens":2003,"total_tokens":2004}}}`},
		{"gemini", `{"usageMetadata":{"promptTokenCount":3,"totalTokenCount":9}}`, `{"usageMetadata":{"promptTokenCount":2003,"totalTokenCount":2009}}`},
		{"ollama", `{"done":true,"prompt_eval_count":6,"eval_count":1}`, `{"done":true,"prompt_eval_count":2006,"eval_count":1}`},
		{"ollama", `{"done":false,"prompt_eval_count":6}`, `{"done":false,"prompt_eval_count":6}`},
		{"openai", `{"choices":[]}`, `{"choices":[]}`},
		{"openai", `not json`, `not json`},
	}
	for _, c := range cases {
		if got := string(AddClientBuffer(c.format, []byte(c.in))); got != c.want {
			t.Errorf("%s %s\n got  %s\n want %s", c.format, c.in, got, c.want)
		}
	}
}

func TestCollectAddsAStreamUpIntoOneAnswer(t *testing.T) {
	body := sseBody("data: {\"id\":\"chatcmpl-abc12345\",\"model\":\"m\",\"choices\":[{\"delta\":{\"role\":\"assistant\",\"reasoning_content\":\"hmm \",\"content\":\"Hel\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"lo\",\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"f\",\"arguments\":\"{\\\"a\\\"\"}}]}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\":1}\"}}]},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":4}}\n\n" +
		"data: [DONE]\n\n")
	got, err := Collect(context.Background(), body, NewReader(body), "openai", translate.NewCtx("openai", "openai"), Timers{FirstChunk: time.Second, Stall: time.Second}, 0)
	if err != nil {
		t.Fatal(err)
	}
	m := got.Response.Message
	if m.Text() != "Hello" || m.Reasoning != "hmm " || len(m.ToolCalls) != 1 || m.ToolCalls[0].Arguments != `{"a":1}` || m.ToolCalls[0].ID != "c1" {
		t.Fatalf("%+v", m)
	}
	if got.Finish != "tool_calls" || got.Usage.Prompt != 9 || got.Response.ID != "chatcmpl-abc12345" {
		t.Fatalf("%+v", got)
	}
	codec, _ := translate.Lookup(translate.FormatClaude)
	enc, err := codec.WriteResponse(&got.Response, translate.NewCtx("claude", "openai"))
	if err != nil || !strings.Contains(string(enc), `"tool_use"`) {
		t.Fatalf("%s %v", enc, err)
	}
}

func TestCollectStopsPastItsCap(t *testing.T) {
	frame := func(delta string) string {
		return "data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":" + delta + "}]}\n\n"
	}
	cases := map[string]string{
		"text": frame(`{"content":"0123456789"}`) + frame(`{"content":"0123456789"}`),
		"args": frame(`{"tool_calls":[{"index":0,"id":"c","function":{"name":"f","arguments":"0123456789"}}]}`) +
			frame(`{"tool_calls":[{"index":0,"function":{"arguments":"0123456789"}}]}`),
	}
	for name, in := range cases {
		body := sseBody(in)
		_, err := collectUpTo(context.Background(), body, NewReader(body), "openai", translate.NewCtx("", "openai"), Timers{}, 0, 15)
		if !errors.Is(err, ErrCollectedTooLarge) {
			t.Errorf("%s: err %v, want ErrCollectedTooLarge", name, err)
		}
		if got := ReasonText(err); got != "The upstream answer is too large" {
			t.Errorf("%s: reason %q", name, got)
		}
	}
	body := sseBody(cases["text"] + "data: [DONE]\n\n")
	if _, err := collectUpTo(context.Background(), body, NewReader(body), "openai", translate.NewCtx("", "openai"), Timers{}, 0, 20); err != nil {
		t.Fatalf("an answer exactly at the cap failed: %v", err)
	}
}

func TestCollectJoinsManySmallArgumentFragments(t *testing.T) {
	var in strings.Builder
	in.WriteString("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c\",\"function\":{\"name\":\"f\",\"arguments\":\"[\"}}]}}]}\n\n")
	for range 500 {
		in.WriteString("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"1,\"}}]}}]}\n\n")
	}
	in.WriteString("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"2]\"}}]}}]}\n\ndata: [DONE]\n\n")
	body := sseBody(in.String())
	got, err := Collect(context.Background(), body, NewReader(body), "openai", translate.NewCtx("", "openai"), Timers{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := "[" + strings.Repeat("1,", 500) + "2]"
	if a := got.Response.Message.ToolCalls[0].Arguments; a != want {
		t.Fatalf("arguments %d bytes, want %d", len(a), len(want))
	}
}

func TestCollectKeepsToolCallsInTheirOrder(t *testing.T) {
	body := sseBody("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":2,\"id\":\"c2\",\"function\":{\"name\":\"third\",\"arguments\":\"{}\"}}]}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c0\",\"function\":{\"name\":\"first\",\"arguments\":\"{}\"}}]}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":1,\"id\":\"c1\",\"function\":{\"name\":\"second\"}}]}}]}\n\ndata: [DONE]\n\n")
	got, err := Collect(context.Background(), body, NewReader(body), "openai", translate.NewCtx("", "openai"), Timers{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range got.Response.Message.ToolCalls {
		names = append(names, c.Name)
		if c.Arguments == "" {
			t.Fatalf("%s has no arguments", c.Name)
		}
	}
	if strings.Join(names, ",") != "first,second,third" {
		t.Fatalf("%v", names)
	}
}

func TestCollectFailsOnAStreamThatStopsWithoutAFinish(t *testing.T) {
	body := sseBody("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"content\":\"half\"}}]}\n\n")
	if _, err := Collect(context.Background(), body, NewReader(body), "openai", translate.NewCtx("", "openai"), Timers{}, 0); !errors.Is(err, ErrTruncated) {
		t.Fatalf("err %v, want ErrTruncated", err)
	}
	done := sseBody("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"content\":\"all\"}}]}\n\ndata: [DONE]\n\n")
	if _, err := Collect(context.Background(), done, NewReader(done), "openai", translate.NewCtx("", "openai"), Timers{}, 0); err != nil {
		t.Fatalf("a stream closed by [DONE] was failed: %v", err)
	}
	empty := sseBody("")
	if _, err := Collect(context.Background(), empty, NewReader(empty), "openai", translate.NewCtx("", "openai"), Timers{}, 0); err != nil {
		t.Fatalf("an empty stream is the caller's to judge: %v", err)
	}
}

func TestCollectFailsOnAnErrorEventAndOnATimeout(t *testing.T) {
	body := sseBody("data: {\"error\":{\"message\":\"x\"}}\n\n")
	if _, err := Collect(context.Background(), body, NewReader(body), "openai", translate.NewCtx("", "openai"), Timers{}, 0); !errors.Is(err, ErrStreamFailed) {
		t.Fatalf("err %v", err)
	}
	slow, _ := newSlowBody()
	if _, err := Collect(context.Background(), slow, NewReader(slow), "openai", translate.NewCtx("", "openai"), Timers{FirstChunk: 30 * time.Millisecond}, 0); !errors.Is(err, ErrFirstChunk) {
		t.Fatalf("err %v", err)
	}
}

// runWithin fails the test, rather than hanging it, when Run outlives limit.
func runWithin(t *testing.T, limit time.Duration, j Job) Result {
	t.Helper()
	done := make(chan Result, 1)
	go func() { done <- Run(context.Background(), j) }()
	select {
	case r := <-done:
		return r
	case <-time.After(limit):
		_ = j.Body.Close()
		t.Fatalf("Run did not return within %v", limit)
		return Result{}
	}
}

func TestASilentUpstreamAfterTheFirstEventIsCutByTheStallTimer(t *testing.T) {
	body, pw := newSlowBody()
	c := &fakeClient{}
	j := job(body, "openai", "openai", c)
	j.Timers = Timers{FirstChunk: time.Second, Stall: 60 * time.Millisecond}
	go func() {
		_, _ = pw.Write([]byte("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n"))
	}()
	res := runWithin(t, 800*time.Millisecond, j)
	if !errors.Is(res.Err, ErrStall) || res.Status != 504 {
		t.Fatalf("%+v", res)
	}
}

func TestTheFirstChunkWaitIsNotTheStallWait(t *testing.T) {
	body, pw := newSlowBody()
	j := job(body, "openai", "openai", &fakeClient{})
	j.Timers = Timers{FirstChunk: 400 * time.Millisecond, Stall: 40 * time.Millisecond}
	go func() {
		time.Sleep(120 * time.Millisecond)
		_, _ = pw.Write([]byte("data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"content\":\"a\"},\"finish_reason\":\"stop\"}]}\n\n"))
		_ = pw.Close()
	}()
	if res := runWithin(t, 2*time.Second, j); res.Err != nil {
		t.Fatalf("a slow start was cut by the stall timer: %+v", res)
	}
}

func TestZeroTimersNeverFire(t *testing.T) {
	body, pw := newSlowBody()
	j := job(body, "openai", "openai", &fakeClient{})
	j.Timers = Timers{}
	go func() {
		time.Sleep(80 * time.Millisecond)
		_, _ = pw.Write([]byte("data: [DONE]\n\n"))
		_ = pw.Close()
	}()
	if res := runWithin(t, 2*time.Second, j); res.Err != nil {
		t.Fatalf("%+v", res)
	}
}

func TestKindOfAndPageTitle(t *testing.T) {
	for in, want := range map[string]Kind{
		"text/event-stream; charset=utf-8": KindSSE, "application/x-ndjson": KindNDJSON, "application/json": KindJSON,
		"application/problem+json": KindJSON, "text/html": KindOther, "": KindOther,
	} {
		if KindOf(in) != want {
			t.Errorf("%q: %v", in, KindOf(in))
		}
	}
	if got := PageTitle([]byte("<html><head><title>502 Bad <b>Gateway</b></title></head><body>" + strings.Repeat("x", 500) + "</body></html>")); got != "502 Bad Gateway" {
		t.Fatalf("%q", got)
	}
	if got := PageTitle([]byte("<html>" + strings.Repeat("x", 500) + "</html>")); got != "" {
		t.Fatalf("%q", got)
	}
	if got := PageTitle([]byte("&lt;script&gt;alert(1)&lt;/script&gt; down")); strings.ContainsAny(got, "<>") {
		t.Fatalf("markup survived: %q", got)
	}
}

func TestTheReasoningAliasIsLiftedInPassthrough(t *testing.T) {
	body := "data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"reasoning\":\"think\"}}]}\n\n" +
		"data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"delta\":{\"reasoning_content\":\"kept\",\"reasoning\":\"ignored\"}}]}\n\n" +
		"data: [DONE]\n\n"
	c := &fakeClient{}
	j := job(sseBody(body), "openai", "openai", c)
	j.ReasoningAliasFields = true
	if res := Run(context.Background(), j); res.Err != nil {
		t.Fatal(res.Err)
	}
	text := c.text()
	if !strings.Contains(text, `"reasoning_content":"think"`) {
		t.Fatalf("the alias was not lifted: %s", text)
	}
	if !strings.Contains(text, `"reasoning_content":"kept"`) || strings.Contains(text, `"reasoning_content":"ignored"`) {
		t.Fatalf("an existing reasoning_content was overwritten: %s", text)
	}
	// Without the quirk the field is passed through untouched.
	c2 := &fakeClient{}
	Run(context.Background(), job(sseBody(body), "openai", "openai", c2))
	if strings.Contains(c2.text(), `"reasoning_content":"think"`) {
		t.Fatalf("lifted without the quirk: %s", c2.text())
	}
}

func TestOnlyASilentUpstreamIsATimeout(t *testing.T) {
	for err, want := range map[error]int{
		ErrStall: 504, ErrFirstChunk: 504, ErrTruncated: 502, ErrUpstream: 502, ErrEventTooLarge: 502, errors.New("boom"): 502,
	} {
		if got := Status(err); got != want {
			t.Errorf("%v: %d, want %d", err, got, want)
		}
	}
}

func TestAPassthroughStreamKeepsTheFilterAnUpstreamEndedItWith(t *testing.T) {
	for name, tc := range map[string]struct{ up, body, want string }{
		"openai":           {"openai", "data: {\"choices\":[{\"delta\":{\"content\":\"a\"},\"finish_reason\":\"content_filter\"}]}\n\ndata: [DONE]\n\n", "content_filter"},
		"gemini block":     {"gemini", "data: {\"promptFeedback\":{\"blockReason\":\"SAFETY\"}}\n\n", "content_filter"},
		"gemini candidate": {"gemini", "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"a\"}]},\"finishReason\":\"SAFETY\"}]}\n\n", "content_filter"},
		"responses filter": {"openai-responses",
			"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n" +
				"event: response.incomplete\ndata: {\"type\":\"response.incomplete\",\"response\":{\"incomplete_details\":{\"reason\":\"content_filter\"}}}\n\n", "content_filter"},
		"responses length": {"openai-responses",
			"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n" +
				"event: response.incomplete\ndata: {\"type\":\"response.incomplete\",\"response\":{\"incomplete_details\":{\"reason\":\"max_output_tokens\"}}}\n\n", "length"},
	} {
		c := &fakeClient{}
		res := Run(context.Background(), job(sseBody(tc.body), tc.up, tc.up, c))
		if res.Err != nil || res.Finish != tc.want {
			t.Errorf("%s: err %v finish %q, want %q", name, res.Err, res.Finish, tc.want)
		}
	}
}

// openingClient is the pipeline's lazy client: it takes no raw bytes until a
// frame has opened the stream.
type openingClient struct {
	fakeClient
	opened bool
}

func (o *openingClient) Frame(f translate.Frame) error {
	o.opened = true
	return o.fakeClient.Frame(f)
}

func (o *openingClient) Raw(b []byte) error {
	if !o.opened {
		return errors.New("not open")
	}
	return o.fakeClient.Raw(b)
}

// A held answer that fails before any content never reaches the client, so the
// caller can still serve it elsewhere.
func TestAnAnswerWithNoContentIsHeldAndNeverOpens(t *testing.T) {
	c := &openingClient{}
	body := sseBody("data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n" +
		"event: error\ndata: {\"error\":{\"message\":\"boom\"}}\n\n")
	j := job(body, "openai", "openai", c)
	j.Peek = time.Minute
	res := Run(context.Background(), j)
	if res.Wrote || len(c.frames) != 0 || !errors.Is(res.Err, ErrUpstream) {
		t.Fatalf("%+v frames=%d raw=%d", res, len(c.frames), len(c.raw))
	}
}

// The held frames are released in order as soon as one carries content.
func TestAHeldAnswerIsReleasedAtTheFirstContent(t *testing.T) {
	c := &fakeClient{}
	body := sseBody("data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n" +
		"data: [DONE]\n\n")
	j := job(body, "openai", "openai", c)
	j.Peek = time.Minute
	res := Run(context.Background(), j)
	got := c.text()
	role, text := strings.Index(got, `"role":"assistant"`), strings.Index(got, `"content":"hello"`)
	if !res.Wrote || role < 0 || text < 0 || role > text {
		t.Fatalf("%+v\n%s", res, got)
	}
}

// A content-filtered answer is the answer: it opens even with no content.
func TestAFinishedFilteredStreamOpens(t *testing.T) {
	c := &fakeClient{}
	body := sseBody("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"content_filter\"}]}\n\n" +
		"data: [DONE]\n\n")
	j := job(body, "openai", "openai", c)
	j.Peek = time.Minute
	res := Run(context.Background(), j)
	if !res.Wrote || !strings.Contains(c.text(), "content_filter") {
		t.Fatalf("%+v\n%s", res, c.text())
	}
}

// An answer the upstream ended is the answer, even with no text in it: a
// Claude turn of reasoning alone, a refusal, or an empty completion is not a
// reason to send the prompt to another model.
func TestAnEmptyAnswerThatFinishedIsServed(t *testing.T) {
	claude := func(stop string) string {
		return "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"usage\":{\"input_tokens\":3}}}\n\n" +
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"hmm\"}}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"" + stop + "\"},\"usage\":{\"output_tokens\":1}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	}
	for name, tc := range map[string]struct{ up, body string }{
		"claude end_turn": {translate.FormatClaude, claude("end_turn")},
		"claude refusal":  {translate.FormatClaude, claude("refusal")},
		"openai stop":     {translate.FormatOpenAI, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"hm\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"},
		"gemini stop":     {translate.FormatGemini, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"\"}]},\"finishReason\":\"STOP\"}]}\n\n"},
	} {
		c := &fakeClient{}
		j := job(sseBody(tc.body), tc.up, tc.up, c)
		j.Peek = time.Minute
		res := Run(context.Background(), j)
		if res.Err != nil || !res.Wrote || len(c.frames) == 0 {
			t.Errorf("%s: %+v frames=%d", name, res, len(c.frames))
		}
	}
}

// A stream that never finished, and the abort the empty hold exists for, are
// not answers: the client stays unopened so the walk can try the next member.
func TestAnAbortedStreamIsNotAnAnswer(t *testing.T) {
	for name, tc := range map[string]struct{ up, body string }{
		"gemini malformed": {translate.FormatGemini, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"\"}]},\"finishReason\":\"MALFORMED_FUNCTION_CALL\"}]}\n\n"},
		"no finish":        {translate.FormatOpenAI, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"hm\"}}]}\n\ndata: [DONE]\n\n"},
	} {
		c := &openingClient{}
		j := job(sseBody(tc.body), tc.up, tc.up, c)
		j.Peek = time.Minute
		res := Run(context.Background(), j)
		if res.Err != nil || res.Wrote || len(c.frames) != 0 {
			t.Errorf("%s: %+v frames=%d", name, res, len(c.frames))
		}
	}
}

// The hold is bounded: a member that reasons for longer than the cap opens the
// stream rather than growing the buffer.
func TestHeldFramesAreBounded(t *testing.T) {
	c := &fakeClient{}
	chunk := "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"" + strings.Repeat("x", 8<<10) + "\"}}]}\n\n"
	body := sseBody(strings.Repeat(chunk, 40) + "data: [DONE]\n\n")
	j := job(body, "openai", "openai", c)
	j.Peek = time.Minute
	res := Run(context.Background(), j)
	if !res.Wrote || len(c.frames) == 0 {
		t.Fatalf("%+v frames=%d", res, len(c.frames))
	}
}

// When the deadline passes, the held answer opens rather than waiting forever.
func TestAPeekDeadlineOpensTheStream(t *testing.T) {
	body, pw := newSlowBody()
	c := &fakeClient{}
	j := job(body, "openai", "openai", c)
	j.Source = NewReader(body)
	j.Peek = 40 * time.Millisecond
	j.Timers = Timers{FirstChunk: time.Second, Stall: 2 * time.Second}
	done := make(chan Result, 1)
	go func() { done <- Run(context.Background(), j) }()
	if _, err := pw.Write([]byte("data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"think\"}}]}\n\n")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	_ = pw.Close()
	res := <-done
	if !res.Wrote || !strings.Contains(c.text(), "think") {
		t.Fatalf("%+v\n%s", res, c.text())
	}
}

// Reasoning is not content: an answer that fails after it never opened.
func TestReasoningDoesNotCountAsContent(t *testing.T) {
	c := &openingClient{}
	body := sseBody("data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"think\"}}]}\n\n" +
		"event: error\ndata: {\"error\":{\"message\":\"boom\"}}\n\n")
	j := job(body, "openai", "openai", c)
	j.Peek = time.Minute
	res := Run(context.Background(), j)
	if res.Wrote || len(c.frames) != 0 || !errors.Is(res.Err, ErrUpstream) {
		t.Fatalf("%+v frames=%d", res, len(c.frames))
	}
}

// A role frame that carries empty or null content fields is not content, in
// any format, and the real thing still is.
func TestContentEventIgnoresEmptyAndNullFields(t *testing.T) {
	cases := []struct {
		format, data string
		want         bool
	}{
		{"openai", `{"choices":[{"delta":{"role":"assistant","content":"","tool_calls":null}}]}`, false},
		{"openai", `{"choices":[{"delta":{"role":"assistant","tool_calls":[]}}]}`, false},
		{"openai", `{"choices":[{"delta":{"content":"hi"}}]}`, true},
		{"openai", `{"choices":[{"delta":{"tool_calls":[{"index":0}]}}]}`, true},
		{"ollama", `{"message":{"role":"assistant","content":"","tool_calls":null}}`, false},
		{"ollama", `{"message":{"role":"assistant","tool_calls":[]}}`, false},
		{"ollama", `{"message":{"content":"hi"}}`, true},
		{"ollama", `{"message":{"tool_calls":[{"function":{"name":"f"}}]}}`, true},
		{"gemini", `{"candidates":[{"content":{"parts":[{"text":""}]}}]}`, false},
		{"gemini", `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"f"}}]}}]}`, true},
		{"claude", `{"type":"message_start","message":{"usage":{"input_tokens":3}}}`, false},
		{"claude", `{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"x"}}`, false},
		{"claude", `{"type":"content_block_delta","delta":{"type":"text_delta","text":"x"}}`, true},
		{"claude", `{"type":"content_block_start","content_block":{"type":"tool_use","id":"t","name":"f","input":{}}}`, true},
		{"claude", `{"type":"content_block_start","content_block":{"type":"text","text":""}}`, false},
		{"claude", `{"type":"content_block_start","content_block":{"type":"thinking","thinking":""}}`, false},
		{"openai-responses", `{"type":"response.output_text.delta","delta":"x"}`, true},
		{"openai-responses", `{"type":"response.reasoning_summary_text.delta","delta":"x"}`, false},
		{"openai-responses", `{"type":"response.output_item.added","item":{"type":"function_call","name":"f"}}`, true},
		{"openai-responses", `{"type":"response.output_item.added","item":{"type":"reasoning"}}`, false},
		{"openai-responses", `{"type":"response.output_text.done","text":"x"}`, true},
	}
	for _, tc := range cases {
		if got := contentEvent(tc.format, []byte(tc.data)); got != tc.want {
			t.Errorf("%s %s: got %v, want %v", tc.format, tc.data, got, tc.want)
		}
	}
}

// brokenBody serves its text and then fails the read, the way a connection the
// far end dropped does.
type brokenBody struct {
	r   *strings.Reader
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

// aTimeout is a read error that reports itself as a deadline.
type aTimeout struct{}

func (aTimeout) Error() string   { return "i/o timeout" }
func (aTimeout) Timeout() bool   { return true }
func (aTimeout) Temporary() bool { return true }

// A body that breaks after it delivered content is a lost connection, told
// apart from an error the upstream reported and from our own timers.
func TestALostConnectionIsItsOwnCause(t *testing.T) {
	const content = "data: {\"choices\":[{\"delta\":{\"content\":\"Hi\"}}]}\n\n"
	cases := []struct {
		err  error
		want string
	}{
		{io.ErrUnexpectedEOF, "closed early"},
		{syscall.ECONNRESET, "reset"},
		{aTimeout{}, "timed out"},
	}
	for _, tc := range cases {
		for _, down := range []string{"openai", "claude"} {
			c := &fakeClient{}
			j := job(&brokenBody{r: strings.NewReader(content), err: tc.err}, "openai", down, c)
			res := Run(context.Background(), j)
			if !errors.Is(res.Err, ErrConnectionLost) || !errors.Is(res.Err, tc.err) {
				t.Fatalf("%s %s→%s: %v", tc.want, "openai", down, res.Err)
			}
			if res.Status != 502 || !res.Wrote {
				t.Fatalf("%s %s→%s: status %d wrote %v", tc.want, "openai", down, res.Status, res.Wrote)
			}
			if !strings.Contains(res.Reason, tc.want) {
				t.Fatalf("%s %s→%s: reason %q", tc.want, "openai", down, res.Reason)
			}
		}
	}
}

func TestAnUpstreamErrorEventThatNamesAClientErrorIsFiledUnderItsStatus(t *testing.T) {
	for _, tt := range []struct {
		errType string
		want    int
	}{
		{"invalid_request_error", 400}, {"permission_error", 403}, {"request_too_large", 413},
		{"overloaded_error", 502}, {"api_error", 502}, {"", 502},
	} {
		c := &fakeClient{}
		body := sseBody("event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"" + tt.errType + "\",\"message\":\"nope\"}}\n\n")
		res := Run(context.Background(), job(body, "claude", "claude", c))
		if res.Status != tt.want || !errors.Is(res.Err, ErrUpstream) || !strings.Contains(res.Reason, "nope") {
			t.Errorf("%q: %+v", tt.errType, res)
		}
	}
}

func TestAnErrorEventOnTheTranslatedPathCarriesTheSameStatus(t *testing.T) {
	c := &fakeClient{}
	body := sseBody("data: {\"error\":{\"type\":\"invalid_request_error\",\"message\":\"refused\"}}\n\n")
	res := Run(context.Background(), job(body, "openai", "claude", c))
	if res.Status != 400 || !errors.Is(res.Err, ErrUpstream) {
		t.Fatalf("%+v", res)
	}
}

func TestCollectKeepsAClientErrorsStatusAndStaysAStreamFailure(t *testing.T) {
	body := sseBody("data: {\"error\":{\"type\":\"invalid_request_error\",\"message\":\"refused\"}}\n\n")
	_, err := Collect(context.Background(), body, NewReader(body), "openai", translate.NewCtx("openai", "openai"), Timers{}, 0)
	if !errors.Is(err, ErrStreamFailed) || Status(err) != 400 || !strings.Contains(ReasonText(err), "refused") {
		t.Fatalf("%v status %d", err, Status(err))
	}
	body = sseBody("data: {\"error\":{\"type\":\"overloaded_error\",\"message\":\"busy\"}}\n\n")
	_, err = Collect(context.Background(), body, NewReader(body), "openai", translate.NewCtx("openai", "openai"), Timers{}, 0)
	if !errors.Is(err, ErrStreamFailed) || Status(err) != 502 {
		t.Fatalf("%v status %d", err, Status(err))
	}
}

// A stream of two signed thinking blocks adds up into one hub message. Each
// signature covers its own block, so the two joined are a value no block ever
// carried, and the message must keep none.
func TestCollectKeepsNoSignatureWhenTwoThinkingBlocksWereSigned(t *testing.T) {
	ev := func(typ, data string) string { return "event: " + typ + "\ndata: " + data + "\n\n" }
	one := ev("message_start", `{"type":"message_start","message":{"id":"m1","model":"claude-opus-5","role":"assistant"}}`) +
		ev("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`) +
		ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"a"}}`) +
		ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"EgE="}}`) +
		ev("content_block_stop", `{"type":"content_block_stop","index":0}`)
	two := ev("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"thinking","thinking":""}}`) +
		ev("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"thinking_delta","thinking":"b"}}`) +
		ev("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"signature_delta","signature":"EgI="}}`) +
		ev("content_block_stop", `{"type":"content_block_stop","index":1}`)
	end := ev("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`) +
		ev("message_stop", `{"type":"message_stop"}`)
	collect := func(s string) translate.Message {
		body := sseBody(s)
		got, err := Collect(context.Background(), body, NewReader(body), "claude", translate.NewCtx("claude", "claude"), Timers{FirstChunk: time.Second, Stall: time.Second}, 0)
		if err != nil {
			t.Fatal(err)
		}
		return got.Response.Message
	}
	if m := collect(one + end); m.Reasoning != "a" || m.ReasoningSignature != "EgE=" {
		t.Errorf("one signed block: %+v", m)
	}
	// One block's signature may arrive in pieces; the pieces are one signature.
	pieces := ev("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`) +
		ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"a"}}`) +
		ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"Eg"}}`) +
		ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"E="}}`) +
		ev("content_block_stop", `{"type":"content_block_stop","index":0}`)
	if m := collect(one[:strings.Index(one, "event: content_block_start")] + pieces + end); m.ReasoningSignature != "EgE=" {
		t.Errorf("a signature that arrived in pieces: %q", m.ReasoningSignature)
	}
	if m := collect(one + two + end); m.ReasoningSignature != "" {
		t.Errorf("two signed blocks kept a signature no block carried: %q", m.ReasoningSignature)
	}
}

func TestAPassedThroughClaudeStreamHandsEverySignedBlockToTheObserver(t *testing.T) {
	ev := func(typ, data string) string { return "event: " + typ + "\ndata: " + data + "\n\n" }
	stream := ev("message_start", `{"type":"message_start","message":{"id":"m1","model":"claude-opus-5","role":"assistant"}}`) +
		ev("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`) +
		ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"he"}}`) +
		ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"llo"}}`) +
		ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"SIG-1"}}`) +
		ev("content_block_stop", `{"type":"content_block_stop","index":0}`) +
		ev("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"DATA"}}`) +
		ev("content_block_stop", `{"type":"content_block_stop","index":1}`) +
		ev("content_block_start", `{"type":"content_block_start","index":2,"content_block":{"type":"thinking","thinking":""}}`) +
		ev("content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"thinking_delta","thinking":"never signed"}}`) +
		ev("content_block_stop", `{"type":"content_block_stop","index":2}`) +
		ev("content_block_start", `{"type":"content_block_start","index":3,"content_block":{"type":"text","text":""}}`) +
		ev("content_block_delta", `{"type":"content_block_delta","index":3,"delta":{"type":"text_delta","text":"hi"}}`) +
		ev("content_block_stop", `{"type":"content_block_stop","index":3}`) +
		ev("content_block_start", `{"type":"content_block_start","index":4,"content_block":{"type":"tool_use","id":"toolu_9","name":"x"}}`) +
		ev("content_block_stop", `{"type":"content_block_stop","index":4}`) +
		ev("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`) +
		ev("message_stop", `{"type":"message_stop"}`)
	var got []translate.ThinkingBlock
	var order []string
	c := &fakeClient{}
	j := job(sseBody(stream), "claude", "claude", c)
	j.OnThinking = func(b translate.ThinkingBlock) { got = append(got, b); order = append(order, "think") }
	j.OnToolUse = func(id string) { order = append(order, "call:"+id) }
	if res := Run(context.Background(), j); res.Err != nil {
		t.Fatal(res.Err)
	}
	want := []translate.ThinkingBlock{
		{Type: "thinking", Text: "hello", Signature: "SIG-1"},
		{Type: "redacted_thinking", Data: "DATA"},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("%+v", got)
	}
	if len(order) != 3 || order[0] != "think" || order[1] != "think" || order[2] != "call:toolu_9" {
		t.Errorf("thinking and calls out of order: %v", order)
	}
	// The observer never changes what the client receives.
	plain := &fakeClient{}
	if res := Run(context.Background(), job(sseBody(stream), "claude", "claude", plain)); res.Err != nil {
		t.Fatal(res.Err)
	}
	if c.text() != plain.text() {
		t.Errorf("the observer changed the client's stream")
	}
}

// A long thought arrives as tens of thousands of small deltas. The tap joins them
// once at the end: appending to a string per delta copies the text so far every
// time, which took ten seconds and eighteen gigabytes for this much thinking.
func TestTheTapJoinsAThoughtOfManyDeltasInOnePass(t *testing.T) {
	const deltas = 60000
	delta := []byte(`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"abcdefghij"}}`)
	var got []translate.ThinkingBlock
	emit := func(b translate.ThinkingBlock) { got = append(got, b) }
	done := make(chan struct{})
	go func() {
		defer close(done)
		var tap thinkingTap
		tap.see([]byte(`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`), emit, nil)
		for i := 0; i < deltas; i++ {
			tap.see(delta, emit, nil)
		}
		tap.see([]byte(`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"SIG"}}`), emit, nil)
		tap.see([]byte(`{"type":"content_block_stop","index":0}`), emit, nil)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the thought was joined one delta at a time")
	}
	if len(got) != 1 || len(got[0].Text) != deltas*10 || got[0].Signature != "SIG" {
		t.Fatalf("%d blocks", len(got))
	}
}
