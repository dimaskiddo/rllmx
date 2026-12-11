package stt

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/media"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

func req(fields map[string]string, audio []byte) media.Request {
	if fields == nil {
		fields = map[string]string{}
	}
	return media.Request{Kind: upstream.KindSTT, Provider: "p", Model: fields["model"], Credential: "KEY",
		Config: &upstream.MediaConfig{BaseURL: "https://api.example/v1"},
		Upload: &media.Upload{Audio: audio, Filename: "a.mp3", ContentType: "audio/mpeg", Fields: fields}}
}

func TestOpenAISendsTheForm(t *testing.T) {
	r := req(map[string]string{"model": "whisper-1", "language": "en", "temperature": "0"}, []byte("audio"))
	call, err := (OpenAI{}).Build(context.Background(), r, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, params, _ := mime.ParseMediaType(call.Header["Content-Type"])
	form, err := multipart.NewReader(strings.NewReader(string(call.Body)), params["boundary"]).ReadForm(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	if form.Value["model"][0] != "whisper-1" || form.Value["language"][0] != "en" || form.File["file"][0].Filename != "a.mp3" {
		t.Fatalf("%v %v", form.Value, form.File)
	}
}

func TestDeepgramSendsRawAudioAndItsQuery(t *testing.T) {
	r := req(map[string]string{"model": "nova-3"}, []byte("audio"))
	r.Config.BaseURL = "https://api.deepgram.com/v1/listen"
	call, err := (Deepgram{}).Build(context.Background(), r, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(call.URL, "model=nova-3") || !strings.Contains(call.URL, "detect_language=true") ||
		string(call.Body) != "audio" || call.Header["Authorization"] != "Token KEY" {
		t.Fatalf("%s %s %v", call.URL, call.Body, call.Header)
	}
}

func TestElevenLabsAddsTheRequestedFormat(t *testing.T) {
	r := req(map[string]string{"model": "scribe_v1", "response_format": "srt", "diarize": "true"}, []byte("audio"))
	r.Config.ResponseFormats = map[string]string{"subtitles": "srt", "segments": "seg_json"}
	call, err := (ElevenLabs{}).Build(context.Background(), r, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, params, _ := mime.ParseMediaType(call.Header["Content-Type"])
	form, _ := multipart.NewReader(strings.NewReader(string(call.Body)), params["boundary"]).ReadForm(1 << 20)
	if !strings.Contains(form.Value["additional_formats"][0], `"format":"srt"`) || form.Value["diarize"][0] != "true" {
		t.Fatalf("%v", form.Value)
	}
	body, _ := json.Marshal(map[string]any{"text": "full", "additional_formats": []map[string]string{{"format": "srt", "content": "1\n00:00"}}})
	out, err := (ElevenLabs{}).Parse(context.Background(), r, nil, 200, nil, body)
	if err != nil || string(out.Body) != "1\n00:00" || out.Header["Content-Type"] != "text/plain" {
		t.Fatalf("%s %v", out.Body, err)
	}
}

func wavBytes(rate int, channels int) []byte {
	const pcm = 2400
	b := make([]byte, 44+pcm)
	copy(b, "RIFF")
	binary.LittleEndian.PutUint32(b[4:], uint32(36+pcm))
	copy(b[8:], "WAVE")
	copy(b[12:], "fmt ")
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1)
	binary.LittleEndian.PutUint16(b[22:], uint16(channels))
	binary.LittleEndian.PutUint32(b[24:], uint32(rate))
	binary.LittleEndian.PutUint32(b[28:], uint32(rate*channels*2))
	binary.LittleEndian.PutUint16(b[32:], uint16(channels*2))
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], pcm)
	return b
}

func TestCodexTakesOnlyTheWavItNeeds(t *testing.T) {
	if !wav24kMono(wavBytes(24000, 1)) {
		t.Fatal("a 24k mono wav was refused")
	}
	for name, b := range map[string][]byte{
		"a stereo wav": wavBytes(24000, 2),
		"a 48k wav":    wavBytes(48000, 1),
		"not a wav":    []byte("audio"),
		"a short file": wavBytes(24000, 1)[:20],
		"an 8-bit wav": func() []byte {
			b := wavBytes(24000, 1)
			binary.LittleEndian.PutUint16(b[34:], 8)
			return b
		}(),
	} {
		if wav24kMono(b) {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestGeminiLiveBuildsTheBidiAddress(t *testing.T) {
	r := req(map[string]string{"model": "gemini-3.5-transcribe-live"}, nil)
	r.Config.BaseURL = "https://generativelanguage.googleapis.com/v1beta/models"
	target, err := liveURL(r)
	want := "wss://generativelanguage.googleapis.com/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent?key=KEY"
	if err != nil || target != want {
		t.Fatalf("%s %v", target, err)
	}
	// The key is escaped into the query, never spliced in.
	r.Credential = "a&b=c d"
	if target, _ = liveURL(r); !strings.HasSuffix(target, "?key=a%26b%3Dc+d") {
		t.Fatalf("%s", target)
	}
}

func TestATranscriptIsRead(t *testing.T) {
	out, err := textAnswer(200, []byte(`{"text":"hello"}`))
	if err != nil || gjson.GetBytes(out.Body, "text").String() != "hello" {
		t.Fatalf("%s %v", out.Body, err)
	}
	if _, err := textAnswer(401, nil); err == nil {
		t.Fatal("a refusal was read as a transcript")
	}
}

// partsOf returns the form parts of a call in the order they were written, so a
// test can read "the file comes last".
func partsOf(t *testing.T, call media.Call) []struct{ Name, Value string } {
	t.Helper()
	_, params, err := mime.ParseMediaType(call.Header["Content-Type"])
	if err != nil {
		t.Fatal(err)
	}
	r := multipart.NewReader(strings.NewReader(string(call.Body)), params["boundary"])
	var out []struct{ Name, Value string }
	for {
		p, err := r.NextPart()
		if err != nil {
			return out
		}
		b := new(strings.Builder)
		buf := make([]byte, 512)
		for {
			n, err := p.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				break
			}
		}
		out = append(out, struct{ Name, Value string }{p.FormName(), b.String()})
	}
}

func xaiReq(fields map[string]string, repeated map[string][]string) media.Request {
	r := req(fields, []byte("audio"))
	r.Provider = "xai"
	r.Config = &upstream.MediaConfig{BaseURL: "https://api.x.ai/v1/stt"}
	r.Upload.Repeated = repeated
	return r
}

// The address is the service's own; none is made up here, so a provider with no
// address fails like every other adapter does.
func TestXAIWithNoAddressIsARefusalNotACallToAMadeUpHost(t *testing.T) {
	r := xaiReq(map[string]string{"model": "xai/grok-voice-transcribe-2.0"}, nil)
	r.Config = &upstream.MediaConfig{}
	var bad *media.BadRequest
	if _, err := (XAI{}).Build(context.Background(), r, nil); !errors.As(err, &bad) {
		t.Fatalf("%v", err)
	}
	r.Config = &upstream.MediaConfig{BaseURL: "https://api.x.ai/v1/stt/"}
	call, err := (XAI{}).Build(context.Background(), r, nil)
	if err != nil || call.URL != "https://api.x.ai/v1/stt" {
		t.Fatalf("%q %v", call.URL, err)
	}
}

// A long transcript is patched once, not once per word: a body of this size would
// be copied thousands of times by the per-word form.
func TestAVerboseTranscriptOfManyWordsIsNamedInOnePass(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"text":"x","words":[`)
	for i := 0; i < 40000; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"text":"w` + strconv.Itoa(i) + `","start":0,"end":1}`)
	}
	b.WriteString(`]}`)
	done := make(chan media.Response, 1)
	go func() {
		out, _ := (XAI{}).Parse(context.Background(), xaiReq(map[string]string{"model": "grok-voice-transcribe-2.0", "response_format": "verbose_json"}, nil), nil, 200, http.Header{}, []byte(b.String()))
		done <- out
	}()
	select {
	case out := <-done:
		if gjson.GetBytes(out.Body, "words.39999.word").String() != "w39999" || gjson.GetBytes(out.Body, "words.0.word").String() != "w0" {
			t.Fatal("a word was not named")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the transcript was patched word by word")
	}
}

func TestXAITranscribesWithTheFileLastAndTheModelItServes(t *testing.T) {
	r := xaiReq(map[string]string{"model": "xai/grok-voice-transcribe-2.0", "language": "en", "diarize": "true", "vad_threshold": "0.5"},
		map[string][]string{"keyterm": {"alpha", "beta"}, "redact": {"pii", "pci"}})
	call, err := (XAI{}).Build(context.Background(), r, nil)
	if err != nil {
		t.Fatal(err)
	}
	if call.URL != "https://api.x.ai/v1/stt" || call.Header["Authorization"] != "Bearer KEY" {
		t.Fatalf("%s %v", call.URL, call.Header)
	}
	parts := partsOf(t, call)
	if len(parts) == 0 || parts[len(parts)-1].Name != "file" {
		t.Fatalf("the file part must be last: %v", parts)
	}
	got := map[string][]string{}
	for _, p := range parts {
		got[p.Name] = append(got[p.Name], p.Value)
	}
	if got["model"][0] != "grok-voice-transcribe-2.0" || got["language"][0] != "en" || got["diarize"][0] != "true" || got["vad_threshold"][0] != "0.5" {
		t.Fatalf("%v", got)
	}
	if strings.Join(got["keyterm"], ",") != "alpha,beta" || strings.Join(got["redact"], ",") != "pii,pci" {
		t.Fatalf("a repeated field lost a value or its order: %v", got)
	}
	if _, ok := got["response_format"]; ok {
		t.Errorf("response_format is the router's, not the provider's: %v", got)
	}
}

func TestXAIRefusesWhatItCannotServeBeforeAnyCall(t *testing.T) {
	good := map[string]string{"model": "grok-voice-transcribe-2.0"}
	with := func(k, v string) map[string]string {
		m := map[string]string{"model": "grok-voice-transcribe-2.0"}
		m[k] = v
		return m
	}
	for name, tc := range map[string]struct {
		fields   map[string]string
		repeated map[string][]string
	}{
		"srt":                     {with("response_format", "srt"), nil},
		"vtt":                     {with("response_format", "vtt"), nil},
		"a stream":                {with("stream", "true"), nil},
		"line timestamps":         {with("timestamp_granularities", "segment"), nil},
		"a blank single field":    {with("language", "  "), nil},
		"another model":           {map[string]string{"model": "whisper-1"}, nil},
		"a blank repeated value":  {good, map[string][]string{"keyterm": {"ok", " "}}},
		"a repeated single field": {good, map[string][]string{"language": {"en", "fr"}}},
		"a repeated granularity":  {good, map[string][]string{"timestamp_granularities": {"word", "segment"}}},
	} {
		if _, err := (XAI{}).Build(context.Background(), xaiReq(tc.fields, tc.repeated), nil); err == nil {
			t.Errorf("%s: accepted", name)
		} else {
			var bad *media.BadRequest
			if !errors.As(err, &bad) {
				t.Errorf("%s: %v is not a bad request", name, err)
			}
		}
	}
	for _, ok := range []map[string]string{
		with("response_format", "json"), with("response_format", "verbose_json"), with("response_format", "text"),
		with("timestamp_granularities", "word"), good,
	} {
		if _, err := (XAI{}).Build(context.Background(), xaiReq(ok, nil), nil); err != nil {
			t.Errorf("%v: %v", ok, err)
		}
	}
}

func TestXAIOnlyForwardsTheFieldsItsRouteTakes(t *testing.T) {
	r := xaiReq(map[string]string{"model": "grok-voice-transcribe-2.0", "prompt": "p", "temperature": "0.2", "num_speakers": "3", "format": "true"}, nil)
	call, err := (XAI{}).Build(context.Background(), r, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range partsOf(t, call) {
		switch p.Name {
		case "prompt", "temperature", "num_speakers":
			t.Errorf("%s was forwarded to a route that does not take it", p.Name)
		}
	}
}

func TestXAITextAndWordShapes(t *testing.T) {
	answer := `{"text":"hello there","language":"en","words":[{"text":"hello","start":0,"end":0.4},{"text":"there","start":0.5,"end":0.9}]}`
	h := http.Header{"Content-Type": {"application/json"}}
	parse := func(format string) (media.Response, error) {
		f := map[string]string{"model": "grok-voice-transcribe-2.0"}
		if format != "" {
			f["response_format"] = format
		}
		return (XAI{}).Parse(context.Background(), xaiReq(f, nil), nil, 200, h, []byte(answer))
	}
	out, err := parse("json")
	if err != nil || gjson.GetBytes(out.Body, "text").String() != "hello there" || out.Header["Content-Type"] != "application/json" {
		t.Fatalf("%s %v", out.Body, err)
	}
	if gjson.GetBytes(out.Body, "words.0.word").Exists() {
		t.Errorf("a plain answer is handed over as the provider wrote it: %s", out.Body)
	}
	out, err = parse("text")
	if err != nil || string(out.Body) != "hello there" || out.Header["Content-Type"] != "text/plain; charset=utf-8" {
		t.Fatalf("%q %v %v", out.Body, out.Header, err)
	}
	out, err = parse("verbose_json")
	if err != nil || gjson.GetBytes(out.Body, "words.0.word").String() != "hello" || gjson.GetBytes(out.Body, "words.1.word").String() != "there" ||
		gjson.GetBytes(out.Body, "words.0.text").String() != "hello" || gjson.GetBytes(out.Body, "words.1.end").Float() != 0.9 {
		t.Fatalf("a word keeps its fields and gains the name an OpenAI client reads: %s %v", out.Body, err)
	}
	if _, err := (XAI{}).Parse(context.Background(), xaiReq(map[string]string{"model": "grok-voice-transcribe-2.0"}, nil), nil, 200, h, []byte(`{"words":[]}`)); err == nil {
		t.Error("an answer with no transcript was passed on")
	}
	// An error status is a refusal even when its body happens to hold a text field.
	if _, err := (XAI{}).Parse(context.Background(), xaiReq(nil, nil), nil, 500, h, []byte(`{"text":"an error message"}`)); err == nil {
		t.Error("a refusal was passed on as a transcript")
	}
}

func TestXAIRefusesAnEmptyUploadBeforeAnyCall(t *testing.T) {
	for name, r := range map[string]media.Request{
		"no audio": xaiReq(map[string]string{"model": "grok-voice-transcribe-2.0"}, nil),
		"no upload": func() media.Request {
			r := xaiReq(map[string]string{"model": "grok-voice-transcribe-2.0"}, nil)
			r.Upload = nil
			return r
		}(),
	} {
		if r.Upload != nil {
			r.Upload.Audio = nil
		}
		if _, err := (XAI{}).Build(context.Background(), r, nil); err == nil {
			t.Errorf("%s: a call was built with no file", name)
		}
	}
}

func TestXAIFallsBackToTheFormsLastValueWhenTheParserKeptNoList(t *testing.T) {
	r := xaiReq(map[string]string{"model": "grok-voice-transcribe-2.0", "keyterm": "solo"}, nil)
	call, err := (XAI{}).Build(context.Background(), r, nil)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, p := range partsOf(t, call) {
		if p.Name == "keyterm" && p.Value == "solo" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("keyterm written %d times", n)
	}
}
