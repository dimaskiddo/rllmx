package tts

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/llm/media"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

func req(provider, model, body string, cfg *upstream.MediaConfig) media.Request {
	return media.Request{Kind: upstream.KindTTS, Provider: provider, Model: model, WireModel: model,
		Config: cfg, Credential: "KEY", Body: []byte(body), Account: map[string]string{}}
}

func TestOpenAISpeaksTheSpeechBody(t *testing.T) {
	cfg := &upstream.MediaConfig{BaseURL: "https://api.openai.com/v1/audio/speech"}
	call, err := (OpenAI{}).Build(context.Background(), req("openai", "tts-1/nova", `{"input":"hello"}`, cfg), nil)
	if err != nil {
		t.Fatal(err)
	}
	if call.URL != "https://api.openai.com/v1/audio/speech" || call.Header["Authorization"] != "Bearer KEY" {
		t.Fatalf("%s %v", call.URL, call.Header)
	}
	if gjson.GetBytes(call.Body, "model").String() != "tts-1" || gjson.GetBytes(call.Body, "voice").String() != "nova" {
		t.Fatalf("%s", call.Body)
	}
}

func TestABareVoiceUsesTheDefaultModel(t *testing.T) {
	cfg := &upstream.MediaConfig{BaseURL: "https://api.openai.com", DefaultModel: "gpt-4o-mini-tts"}
	call, err := (OpenAI{}).Build(context.Background(), req("openai", "shimmer", `{"input":"hi"}`, cfg), nil)
	if err != nil {
		t.Fatal(err)
	}
	if gjson.GetBytes(call.Body, "model").String() != "gpt-4o-mini-tts" || gjson.GetBytes(call.Body, "voice").String() != "shimmer" {
		t.Fatalf("%s", call.Body)
	}
}

func TestMiniMaxReadsHexAudio(t *testing.T) {
	cfg := &upstream.MediaConfig{BaseURL: "https://api.minimax.io/v1/t2a_v2"}
	call, err := (MiniMax{}).Build(context.Background(), req("minimax", "speech-2.8-hd/English_expressive_narrator", `{"input":"hi"}`, cfg), nil)
	if err != nil || !strings.HasSuffix(call.URL, "/t2a_v2") {
		t.Fatalf("%s %v", call.URL, err)
	}
	audio := strings.Repeat("ab", 100)
	body, _ := json.Marshal(map[string]any{"data": map[string]string{"audio": hex.EncodeToString([]byte(audio))}, "extra_info": map[string]string{"audio_format": "mp3"}})
	out, err := (MiniMax{}).Parse(context.Background(), media.Request{}, nil, 200, nil, body)
	if err != nil || len(out.Body) != 200 || out.Header["Content-Type"] != "audio/mpeg" {
		t.Fatalf("%d %v", len(out.Body), err)
	}
}

func TestGeminiWrapsPCM(t *testing.T) {
	cfg := &upstream.MediaConfig{BaseURL: "https://generativelanguage.googleapis.com/v1beta/models"}
	call, err := (Gemini{}).Build(context.Background(), req("gemini", "gemini-3.1-flash-tts-preview/Kore", `{"input":"hi"}`, cfg), nil)
	if err != nil || !strings.Contains(call.URL, ":generateContent?key=KEY") {
		t.Fatalf("%s %v", call.URL, err)
	}
	pcm := strings.Repeat("p", 200)
	body, _ := json.Marshal(map[string]any{
		"candidates": []map[string]any{{
			"content": map[string]any{"parts": []map[string]any{{"inlineData": map[string]string{"data": b64(pcm)}}}},
		}},
	})
	out, err := (Gemini{}).Parse(context.Background(), media.Request{}, nil, 200, nil, body)
	if err != nil || len(out.Body) != len(pcm)+44 || string(out.Body[:4]) != "RIFF" {
		t.Fatalf("%d %v", len(out.Body), err)
	}
}

func TestElevenLabsUsesTheVoiceInThePath(t *testing.T) {
	cfg := &upstream.MediaConfig{BaseURL: "https://api.elevenlabs.io/v1/text-to-speech"}
	call, err := (ElevenLabs{}).Build(context.Background(), req("elevenlabs", "eleven_multilingual_v2/abc123", `{"input":"hi"}`, cfg), nil)
	if err != nil || !strings.HasSuffix(call.URL, "/abc123") || call.Header["xi-api-key"] != "KEY" {
		t.Fatalf("%s %v", call.URL, err)
	}
}

func TestAShortAnswerIsRefused(t *testing.T) {
	if _, err := (OpenAI{}).Parse(context.Background(), media.Request{}, nil, 200, nil, []byte("tiny")); err == nil {
		t.Fatal("accepted")
	}
}

func b64(s string) string {
	return base64.StdEncoding.EncodeToString([]byte(s))
}

func xaiCfg() *upstream.MediaConfig {
	return &upstream.MediaConfig{BaseURL: "https://api.x.ai/v1/tts", DefaultModel: "grok-tts", Models: []upstream.MediaModel{{ID: "grok-tts"}}}
}

func xaiBuild(t *testing.T, model, body string) (media.Call, error) {
	t.Helper()
	return (XAI{}).Build(context.Background(), req("xai", model, body, xaiCfg()), nil)
}

func TestXAISpeaksItsSpeechBody(t *testing.T) {
	call, err := xaiBuild(t, "grok-tts/ara", `{"input":"hello","speed":1.2,"language":"en","optimize_streaming_latency":2,"text_normalization":true,"replace":{"a":"b"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if call.URL != "https://api.x.ai/v1/tts" || call.Method != "POST" || call.Header["Authorization"] != "Bearer KEY" || call.Header["Content-Type"] != "application/json" {
		t.Fatalf("%s %s %v", call.Method, call.URL, call.Header)
	}
	b := call.Body
	for path, want := range map[string]string{
		"text": "hello", "voice_id": "ara", "language": "en", "output_format.codec": "mp3",
	} {
		if got := gjson.GetBytes(b, path).String(); got != want {
			t.Errorf("%s = %q, want %q: %s", path, got, want, b)
		}
	}
	if gjson.GetBytes(b, "speed").Float() != 1.2 || gjson.GetBytes(b, "optimize_streaming_latency").Int() != 2 ||
		!gjson.GetBytes(b, "text_normalization").Bool() || gjson.GetBytes(b, "replace.a").String() != "b" {
		t.Errorf("%s", b)
	}
	if gjson.GetBytes(b, "model").Exists() {
		t.Errorf("the model is a path of the address, not a body field: %s", b)
	}
}

// A value the client sent is forwarded as the client wrote it: a number is not
// rounded through a float, and a nested object keeps its own order.
func TestXAIForwardsTheClientsValuesAsWritten(t *testing.T) {
	call, err := xaiBuild(t, "grok-tts", `{"input":"hi","replace":{"b":9007199254740993,"a":1},"output_format":{"sample_rate":24000,"bit_rate":128000}}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := gjson.GetBytes(call.Body, "replace").Raw; got != `{"b":9007199254740993,"a":1}` {
		t.Fatalf("replace was rewritten: %s", got)
	}
	if gjson.GetBytes(call.Body, "output_format.sample_rate").Int() != 24000 || gjson.GetBytes(call.Body, "output_format.codec").String() != "mp3" {
		t.Fatalf("%s", call.Body)
	}
}

func TestXAIWithNoAddressIsARefusalNotACallToAMadeUpHost(t *testing.T) {
	r := req("xai", "grok-tts", `{"input":"hi"}`, &upstream.MediaConfig{})
	var bad *media.BadRequest
	if _, err := (XAI{}).Build(context.Background(), r, nil); !errors.As(err, &bad) {
		t.Fatalf("%v", err)
	}
}

func TestXAIDefaultsTheVoiceAndTheLanguage(t *testing.T) {
	for _, model := range []string{"grok-tts", "grok-tts/"} {
		call, err := xaiBuild(t, model, `{"input":"hi"}`)
		if err != nil {
			t.Fatalf("%q: %v", model, err)
		}
		if gjson.GetBytes(call.Body, "voice_id").String() != "eve" || gjson.GetBytes(call.Body, "language").String() != "auto" {
			t.Errorf("%q: %s", model, call.Body)
		}
	}
}

func TestXAIVoicePrefersTheBodysOwnFields(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"voice_id beats everything": {`{"input":"x","voice_id":"leo","voice":"rex"}`, "leo"},
		"voice beats the model":     {`{"input":"x","voice":"rex"}`, "rex"},
		"the model's own voice":     {`{"input":"x"}`, "ara"},
	} {
		call, err := xaiBuild(t, "grok-tts/ara", tc.body)
		if err != nil {
			t.Fatal(err)
		}
		if got := gjson.GetBytes(call.Body, "voice_id").String(); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

func TestXAICodecComesFromTheClientsFormatOrItsOwnOutputFormat(t *testing.T) {
	build := func(format, body string) media.Call {
		call, err := (XAI{}).Build(context.Background(), req("xai", "grok-tts", withFormat(body, format), xaiCfg()), nil)
		if err != nil {
			t.Fatalf("%s %s: %v", format, body, err)
		}
		return call
	}
	for name, tc := range map[string]struct{ format, body, want string }{
		"no format is mp3":        {"", `{"input":"x"}`, "mp3"},
		"json is mp3":             {"json", `{"input":"x"}`, "mp3"},
		"wav":                     {"wav", `{"input":"x"}`, "wav"},
		"pcm":                     {"pcm", `{"input":"x"}`, "pcm"},
		"mulaw":                   {"mulaw", `{"input":"x"}`, "mulaw"},
		"the client's codec wins": {"mp3", `{"input":"x","output_format":{"codec":"alaw"}}`, "alaw"},
	} {
		got := gjson.GetBytes(build(tc.format, tc.body).Body, "output_format.codec").String()
		if got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	// A client's other output_format fields ride along beside the codec.
	call := build("wav", `{"input":"x","output_format":{"sample_rate":24000,"bit_rate":128000}}`)
	if gjson.GetBytes(call.Body, "output_format.sample_rate").Int() != 24000 || gjson.GetBytes(call.Body, "output_format.codec").String() != "wav" {
		t.Errorf("%s", call.Body)
	}
}

func TestXAIRefusesWhatItCannotServe(t *testing.T) {
	for name, tc := range map[string]struct{ model, format, body string }{
		"another model":      {"grok-tts-2", "", `{"input":"x"}`},
		"an unknown model":   {"gpt-4o-tts", "", `{"input":"x"}`},
		"a lookalike model":  {"grok-ttsx/ara", "", `{"input":"x"}`},
		"opus":               {"grok-tts", "opus", `{"input":"x"}`},
		"flac":               {"grok-tts", "flac", `{"input":"x"}`},
		"an unknown codec":   {"grok-tts", "", `{"input":"x","output_format":{"codec":"ogg"}}`},
		"a non-string codec": {"grok-tts", "", `{"input":"x","output_format":{"codec":5}}`},
		"no input":           {"grok-tts", "", `{}`},
	} {
		_, err := (XAI{}).Build(context.Background(), req("xai", tc.model, withFormat(tc.body, tc.format), xaiCfg()), nil)
		var bad *media.BadRequest
		if err == nil || !errors.As(err, &bad) {
			t.Errorf("%s: %v, want a bad request", name, err)
		}
	}
}

func TestXAIAnswersAudioOrTheTimestampedJSON(t *testing.T) {
	audio := strings.Repeat("a", 200)
	h := http.Header{"Content-Type": {"audio/wav"}}
	out, err := (XAI{}).Parse(context.Background(), req("xai", "grok-tts", `{"input":"x"}`, xaiCfg()), nil, 200, h, []byte(audio))
	if err != nil || string(out.Body) != audio || out.Header["Content-Type"] != "audio/wav" {
		t.Fatalf("%v %v", out.Header, err)
	}
	js := http.Header{"Content-Type": {"application/json"}}
	r := req("xai", "grok-tts", `{"input":"x","with_timestamps":true}`, xaiCfg())
	out, err = (XAI{}).Parse(context.Background(), r, nil, 200, js, []byte(`{"audio":"QQ==","words":[]}`))
	if err != nil || out.Header["Content-Type"] != "application/json" || !strings.Contains(string(out.Body), "words") {
		t.Fatalf("a timestamped answer is JSON, not audio: %v %s %v", out.Header, out.Body, err)
	}
	if _, err := (XAI{}).Parse(context.Background(), r, nil, 429, js, []byte(`{"error":{"message":"slow down"}}`)); err == nil {
		t.Fatal("a refusal was served as audio")
	}
}

// withFormat sets the body's response_format the way the pipeline hands it over.
func withFormat(body, format string) string {
	if format == "" {
		return body
	}
	out, _ := sjson.Set(body, "response_format", format)
	return out
}

func TestXAIForwardsTheTimestampFlagAndRefusesATimestampAnswerThatIsNotJSON(t *testing.T) {
	call, err := xaiBuild(t, "grok-tts", `{"input":"x","with_timestamps":true}`)
	if err != nil || !gjson.GetBytes(call.Body, "with_timestamps").Bool() {
		t.Fatalf("%s %v", call.Body, err)
	}
	r := req("xai", "grok-tts", `{"input":"x","with_timestamps":true}`, xaiCfg())
	js := http.Header{"Content-Type": {"application/json"}}
	if _, err := (XAI{}).Parse(context.Background(), r, nil, 200, js, []byte("not json at all")); err == nil {
		t.Fatal("bytes that are not JSON were passed on as a timestamped answer")
	}
}
