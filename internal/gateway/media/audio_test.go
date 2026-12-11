package media_test

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/gateway/account"
	"github.com/dimaskiddo/rllmx/internal/gateway/media"
	"github.com/dimaskiddo/rllmx/internal/llm/media/mux"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/store"
	"github.com/dimaskiddo/rllmx/tests/usage"
)

func audioRig(t *testing.T, entry string, answer func(w http.ResponseWriter, r *http.Request)) (*media.Pipeline, *usage.Sink) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(answer))
	t.Cleanup(srv.Close)
	reg, err := upstream.Load(fstest.MapFS{"data/openai.json": {Data: []byte(strings.ReplaceAll(entry, "@", srv.URL))}}, "data")
	if err != nil {
		t.Fatal(err)
	}
	st := store.Migrated(t)
	if _, err := st.Connections().Create(context.Background(), repository.ConnInput{
		Provider: "openai", AuthType: "apikey", Name: "k", Fields: map[string]string{"apiKey": `"KEY"`},
	}, nil); err != nil {
		t.Fatal(err)
	}
	sink := &usage.Sink{}
	p := media.New(media.Deps{
		Registry: reg, Adapters: mux.New(mux.Options{}), Client: media.HTTP{Client: srv.Client()},
		Selector: account.NewSelector(account.SelectorOptions{Conns: st.Connections(), Settings: st.Settings()}),
		Reporter: account.NewReporter(st.Connections(), &tests.Log{}, nil),
		Usage:    sink, Now: time.Now,
	})
	return p, sink
}

const openAIAudio = `{"id":"openai","category":"apikey","display":{"name":"OpenAI"},
"media":{"serviceKinds":["tts","stt"],
  "ttsConfig":{"baseUrl":"@/v1/audio/speech","authType":"apikey","authHeader":"bearer","defaultModel":"gpt-4o-mini-tts","models":[{"id":"tts-1","name":"TTS-1"}]},
  "sttConfig":{"baseUrl":"@/v1/audio/transcriptions","authType":"apikey","authHeader":"bearer"}},
"models":[{"id":"tts-1","name":"TTS-1","kind":"tts"},{"id":"whisper-1","name":"Whisper","kind":"stt"}]}`

func TestSpeechAnswersAudioOrJSON(t *testing.T) {
	audio := strings.Repeat("a", 200)
	p, sink := audioRig(t, openAIAudio, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write([]byte(audio))
	})
	out := p.Speech(context.Background(), media.Input{Path: "/v1/audio/speech", Body: []byte(`{"model":"openai/tts-1/nova","input":"hello"}`)})
	if out.Status != 200 || string(out.Body) != audio || out.Header["Content-Type"] != "audio/mpeg" {
		t.Fatalf("%d %v", out.Status, out.Header)
	}
	if row := sink.All(); len(row) != 1 || row[0].Endpoint != "/v1/audio/speech" {
		t.Fatalf("%+v", row)
	}
	js := p.Speech(context.Background(), media.Input{Path: "/v1/audio/speech", ResponseFormat: "json", Body: []byte(`{"model":"openai/tts-1/nova","input":"hello"}`)})
	if js.Status != 200 || js.Header["Content-Type"] != "application/json" {
		t.Fatalf("%d %v", js.Status, js.Header)
	}
	got, err := base64.StdEncoding.DecodeString(gjson.GetBytes(js.Body, "audio").String())
	if err != nil || string(got) != audio || gjson.GetBytes(js.Body, "format").String() != "mp3" {
		t.Fatalf("%s %v", js.Body, err)
	}
}

func TestTranscriptionsTakesTheForm(t *testing.T) {
	p, _ := audioRig(t, openAIAudio, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"text":"hello there"}`))
	})
	form := &media.Form{Audio: []byte("audio"), Filename: "a.mp3", ContentType: "audio/mpeg",
		Fields: map[string]string{"model": "whisper-1"}}
	out := p.Transcriptions(context.Background(), media.Input{Path: "/v1/audio/transcriptions", Form: form})
	if out.Status != 200 || gjson.GetBytes(out.Body, "text").String() != "hello there" {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
}

func TestAnOversizedUploadIsRefused(t *testing.T) {
	p, _ := audioRig(t, openAIAudio, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"text":"x"}`))
	})
	form := &media.Form{Audio: make([]byte, media.MaxAudioBytes+1), Filename: "a.wav",
		Fields: map[string]string{"model": "whisper-1"}}
	if out := p.Transcriptions(context.Background(), media.Input{Form: form}); out.Status != http.StatusBadRequest {
		t.Fatalf("%d", out.Status)
	}
}

func TestVoicesComeFromTheProviderData(t *testing.T) {
	entry := `{"id":"openai","category":"apikey","display":{"name":"OpenAI"},
"media":{"serviceKinds":["tts"],"ttsConfig":{"baseUrl":"https://x.example/speech","authType":"apikey","authHeader":"bearer",
"voices":[{"id":"alloy","name":"Alloy"},{"id":"nova","name":"Nova","lang":"en-US"}]}},"models":[]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer srv.Close()
	reg, err := upstream.Load(fstest.MapFS{"data/openai.json": {Data: []byte(entry)}}, "data")
	if err != nil {
		t.Fatal(err)
	}
	st := store.Migrated(t)
	p := media.New(media.Deps{
		Registry: reg, Adapters: mux.New(mux.Options{}), Client: media.HTTP{Client: srv.Client()},
		Selector: account.NewSelector(account.SelectorOptions{Conns: st.Connections(), Settings: st.Settings()}),
		Reporter: account.NewReporter(st.Connections(), &tests.Log{}, nil), Usage: &usage.Sink{}, Now: time.Now,
	})
	out := p.Voices(context.Background(), identity.Caller{}, "openai", "")
	if out.Status != 200 || len(gjson.GetBytes(out.Body, "data").Array()) != 2 ||
		gjson.GetBytes(out.Body, "data.0.model").String() != "openai/alloy" {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	filtered := p.Voices(context.Background(), identity.Caller{}, "openai", "en-US")
	if len(gjson.GetBytes(filtered.Body, "data").Array()) != 1 {
		t.Fatalf("%s", filtered.Body)
	}
	if out := p.Voices(context.Background(), identity.Caller{}, "nope", ""); out.Status != http.StatusBadRequest {
		t.Fatalf("%d", out.Status)
	}
}

// The adapter parses the name after the provider, so an upstream receives the
// model and the voice the client named and never the provider's own prefix.
func TestSpeechHandsTheUpstreamTheModelAndVoiceNotTheProviderPrefix(t *testing.T) {
	var got string
	p, _ := audioRig(t, openAIAudio, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write([]byte(strings.Repeat("a", 200)))
	})
	out := p.Speech(context.Background(), media.Input{Path: "/v1/audio/speech", Body: []byte(`{"model":"openai/tts-1/nova","input":"hello"}`)})
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if gjson.Get(got, "model").String() != "tts-1" || gjson.Get(got, "voice").String() != "nova" {
		t.Fatalf("the upstream received %s, want model tts-1 and voice nova", got)
	}
}

func TestAdapterModelChangesOnlyASpeechNameWithAResolvedModel(t *testing.T) {
	// A kind that is not speech keeps the name the client sent.
	for _, kind := range []string{"image", "embedding", "stt", "video", "search"} {
		if got := media.AdapterModel(kind, "openai/gpt-image-1", "gpt-image-1"); got != "openai/gpt-image-1" {
			t.Errorf("%s: %q", kind, got)
		}
	}
	for asked, resolved := range map[string]string{
		"openai/tts-1/nova": "tts-1", "tts-1/nova": "tts-1", "xai/grok-tts/ara": "grok-tts", "grok-tts/ara": "grok-tts",
	} {
		want := asked[strings.Index(asked, resolved):]
		if got := media.AdapterModel("tts", asked, resolved); got != want {
			t.Errorf("speech %q: %q, want %q", asked, got, want)
		}
	}
	// A resolved model that is not in the asked name falls back to itself.
	if got := media.AdapterModel("tts", "alias", "real-model"); got != "real-model" {
		t.Errorf("an alias: %q", got)
	}
	// A speech name that resolved to nothing keeps what the client sent.
	if got := media.AdapterModel("tts", "nova", ""); got != "nova" {
		t.Errorf("an unresolved speech name: %q", got)
	}
}

const xaiAudio = `{"id":"openai","category":"apikey","display":{"name":"xAI"},
"media":{"serviceKinds":["tts"],
  "ttsConfig":{"baseUrl":"@/v1/tts","authType":"apikey","keyOnly":true,"authHeader":"bearer","defaultModel":"grok-tts","models":[{"id":"grok-tts","name":"Grok TTS"}]}},
"models":[]}`

// A speech route that bills an API key must not be served by a login of the same
// provider, which carries a token for chat and would be refused here.
func TestAServiceThatBillsAKeyIsNeverServedByALogin(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write([]byte(strings.Repeat("a", 200)))
	}))
	t.Cleanup(srv.Close)
	reg, err := upstream.Load(fstest.MapFS{"data/openai.json": {Data: []byte(strings.ReplaceAll(xaiAudio, "@", srv.URL))}}, "data")
	if err != nil {
		t.Fatal(err)
	}
	st := store.Migrated(t)
	ctx := context.Background()
	// The login comes first by priority, so a selector that ignored the kind would pick it.
	if _, err := st.Connections().Create(ctx, repository.ConnInput{
		Provider: "openai", AuthType: "oauth", Name: "login", Fields: map[string]string{"accessToken": `"LOGIN-TOKEN"`},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Connections().Create(ctx, repository.ConnInput{
		Provider: "openai", AuthType: "apikey", Name: "key", Fields: map[string]string{"apiKey": `"THE-KEY"`},
	}, nil); err != nil {
		t.Fatal(err)
	}
	p := media.New(media.Deps{
		Registry: reg, Adapters: mux.New(mux.Options{}), Client: media.HTTP{Client: srv.Client()},
		Selector: account.NewSelector(account.SelectorOptions{Conns: st.Connections(), Settings: st.Settings()}),
		Reporter: account.NewReporter(st.Connections(), &tests.Log{}, nil), Usage: &usage.Sink{}, Now: time.Now,
	})
	out := p.Speech(ctx, media.Input{Path: "/v1/audio/speech", Body: []byte(`{"model":"openai/tts-1/nova","input":"hello"}`)})
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if auth != "Bearer THE-KEY" {
		t.Fatalf("the upstream was called with %q: a login served a key-billed service", auth)
	}
}

func TestAServiceThatBillsAKeyWithOnlyALoginReportsNoCredential(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("the upstream was called with a login's token")
	}))
	t.Cleanup(srv.Close)
	reg, err := upstream.Load(fstest.MapFS{"data/openai.json": {Data: []byte(strings.ReplaceAll(xaiAudio, "@", srv.URL))}}, "data")
	if err != nil {
		t.Fatal(err)
	}
	st := store.Migrated(t)
	if _, err := st.Connections().Create(context.Background(), repository.ConnInput{
		Provider: "openai", AuthType: "oauth", Name: "login", Fields: map[string]string{"accessToken": `"LOGIN-TOKEN"`},
	}, nil); err != nil {
		t.Fatal(err)
	}
	p := media.New(media.Deps{
		Registry: reg, Adapters: mux.New(mux.Options{}), Client: media.HTTP{Client: srv.Client()},
		Selector: account.NewSelector(account.SelectorOptions{Conns: st.Connections(), Settings: st.Settings()}),
		Reporter: account.NewReporter(st.Connections(), &tests.Log{}, nil), Usage: &usage.Sink{}, Now: time.Now,
	})
	out := p.Speech(context.Background(), media.Input{Path: "/v1/audio/speech", Body: []byte(`{"model":"openai/tts-1","input":"hello"}`)})
	if out.Status == 200 {
		t.Fatalf("a login answered for a key-billed service: %s", out.Body)
	}
}

// A service that does not say keyOnly keeps serving a login, as every provider
// that holds both did before the flag existed.
func TestAServiceThatDoesNotSayKeyOnlyStillTakesTheFirstAccountByPriority(t *testing.T) {
	var auth string
	entry := strings.ReplaceAll(xaiAudio, `"keyOnly":true,`, "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write([]byte(strings.Repeat("a", 200)))
	}))
	t.Cleanup(srv.Close)
	reg, err := upstream.Load(fstest.MapFS{"data/openai.json": {Data: []byte(strings.ReplaceAll(entry, "@", srv.URL))}}, "data")
	if err != nil {
		t.Fatal(err)
	}
	st := store.Migrated(t)
	ctx := context.Background()
	if _, err := st.Connections().Create(ctx, repository.ConnInput{
		Provider: "openai", AuthType: "oauth", Name: "login", Fields: map[string]string{"accessToken": `"LOGIN-TOKEN"`},
	}, nil); err != nil {
		t.Fatal(err)
	}
	p := media.New(media.Deps{
		Registry: reg, Adapters: mux.New(mux.Options{}), Client: media.HTTP{Client: srv.Client()},
		Selector: account.NewSelector(account.SelectorOptions{Conns: st.Connections(), Settings: st.Settings()}),
		Reporter: account.NewReporter(st.Connections(), &tests.Log{}, nil), Usage: &usage.Sink{}, Now: time.Now,
	})
	if out := p.Speech(ctx, media.Input{Path: "/v1/audio/speech", Body: []byte(`{"model":"openai/tts-1/nova","input":"hello"}`)}); out.Status != 200 || auth != "Bearer LOGIN-TOKEN" {
		t.Fatalf("%d %q", out.Status, auth)
	}
}

// The real xAI data and the real adapters: both spellings of a Grok voice reach
// the speech route with the voice in the body and no model.
func TestGrokSpeechIsServedUnderBothSpellingsOfItsName(t *testing.T) {
	var bodies []string
	var auths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		auths = append(auths, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write([]byte(strings.Repeat("a", 200)))
	}))
	t.Cleanup(srv.Close)
	reg, err := upstream.Default()
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := reg.ByID("xai")
	if !ok || entry.Media == nil || entry.Media.TTS == nil {
		t.Fatal("xai declares no speech config")
	}
	entry.Media.TTS.BaseURL = srv.URL + "/v1/tts"
	st := store.Migrated(t)
	ctx := context.Background()
	for _, c := range []repository.ConnInput{
		{Provider: "xai", AuthType: "oauth", Name: "login", Fields: map[string]string{"accessToken": `"LOGIN"`}},
		{Provider: "xai", AuthType: "apikey", Name: "key", Fields: map[string]string{"apiKey": `"XKEY"`}},
	} {
		if _, err := st.Connections().Create(ctx, c, nil); err != nil {
			t.Fatal(err)
		}
	}
	p := media.New(media.Deps{
		Registry: reg, Adapters: mux.New(mux.Options{}), Client: media.HTTP{Client: srv.Client()},
		Selector: account.NewSelector(account.SelectorOptions{Conns: st.Connections(), Settings: st.Settings()}),
		Reporter: account.NewReporter(st.Connections(), &tests.Log{}, nil), Usage: &usage.Sink{}, Now: time.Now,
	})
	for _, name := range []string{"xai/grok-tts/ara", "grok-tts/ara"} {
		out := p.Speech(ctx, media.Input{Path: "/v1/audio/speech", Body: []byte(`{"model":"` + name + `","input":"hello"}`)})
		if out.Status != 200 {
			t.Fatalf("%s: %d %s", name, out.Status, out.Body)
		}
	}
	if len(bodies) != 2 {
		t.Fatalf("%d upstream calls", len(bodies))
	}
	for i, b := range bodies {
		if gjson.Get(b, "voice_id").String() != "ara" || gjson.Get(b, "text").String() != "hello" || gjson.Get(b, "model").Exists() {
			t.Errorf("call %d: %s", i, b)
		}
		if auths[i] != "Bearer XKEY" {
			t.Errorf("call %d went out with %q", i, auths[i])
		}
	}
}

func grokPipeline(t *testing.T, answer func(w http.ResponseWriter, r *http.Request)) *media.Pipeline {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(answer))
	t.Cleanup(srv.Close)
	reg, err := upstream.Default()
	if err != nil {
		t.Fatal(err)
	}
	entry, _ := reg.ByID("xai")
	entry.Media.TTS.BaseURL = srv.URL + "/v1/tts"
	st := store.Migrated(t)
	if _, err := st.Connections().Create(context.Background(), repository.ConnInput{
		Provider: "xai", AuthType: "apikey", Name: "key", Fields: map[string]string{"apiKey": `"XKEY"`},
	}, nil); err != nil {
		t.Fatal(err)
	}
	return media.New(media.Deps{
		Registry: reg, Adapters: mux.New(mux.Options{}), Client: media.HTTP{Client: srv.Client()},
		Selector: account.NewSelector(account.SelectorOptions{Conns: st.Connections(), Settings: st.Settings()}),
		Reporter: account.NewReporter(st.Connections(), &tests.Log{}, nil), Usage: &usage.Sink{}, Now: time.Now,
	})
}

// A timestamped answer is JSON the provider wrote. It is neither audio nor a
// thing to wrap as audio, whatever response_format the client sent.
func TestATimestampedGrokAnswerIsHandedOnAsJSONUnderEveryResponseFormat(t *testing.T) {
	answer := `{"audio":"QUFB","words":[{"word":"hi","start":0,"end":0.4}]}`
	p := grokPipeline(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(answer))
	})
	for _, format := range []string{"", "json", "mp3"} {
		out := p.Speech(context.Background(), media.Input{
			Path: "/v1/audio/speech", ResponseFormat: format,
			Body: []byte(`{"model":"xai/grok-tts/ara","input":"hello","with_timestamps":true}`),
		})
		if out.Status != 200 || out.Header["Content-Type"] != "application/json" || string(out.Body) != answer {
			t.Errorf("format %q: %d %v %s", format, out.Status, out.Header, out.Body)
		}
	}
}

func TestAGrokAnswerInAMuLawCodecIsServedWithItsOwnType(t *testing.T) {
	var sent string
	p := grokPipeline(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		sent = string(raw)
		w.Header().Set("Content-Type", "audio/basic")
		_, _ = w.Write([]byte(strings.Repeat("u", 200)))
	})
	out := p.Speech(context.Background(), media.Input{Path: "/v1/audio/speech", ResponseFormat: "mulaw", Body: []byte(`{"model":"xai/grok-tts","input":"hello"}`)})
	if out.Status != 200 || out.Header["Content-Type"] != "audio/basic" {
		t.Fatalf("%d %v", out.Status, out.Header)
	}
	// The query's format is the one asked for, so it is the one the provider writes,
	// over the body's own.
	if got := gjson.Get(sent, "output_format.codec").String(); got != "mulaw" {
		t.Fatalf("the provider was asked for %q: %s", got, sent)
	}
	_ = p.Speech(context.Background(), media.Input{Path: "/v1/audio/speech", ResponseFormat: "wav", Body: []byte(`{"model":"xai/grok-tts","input":"hello","response_format":"mp3"}`)})
	if got := gjson.Get(sent, "output_format.codec").String(); got != "wav" {
		t.Fatalf("the query did not win over the body: %q", got)
	}
}

func grokSTT(t *testing.T, answer func(w http.ResponseWriter, r *http.Request)) *media.Pipeline {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(answer))
	t.Cleanup(srv.Close)
	reg, err := upstream.Default()
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := reg.ByID("xai")
	if !ok || entry.Media == nil || entry.Media.STT == nil {
		t.Fatal("xai declares no transcription config")
	}
	entry.Media.STT.BaseURL = srv.URL + "/v1/stt"
	st := store.Migrated(t)
	ctx := context.Background()
	for _, c := range []repository.ConnInput{
		{Provider: "xai", AuthType: "oauth", Name: "login", Fields: map[string]string{"accessToken": `"LOGIN"`}},
		{Provider: "xai", AuthType: "apikey", Name: "key", Fields: map[string]string{"apiKey": `"XKEY"`}},
	} {
		if _, err := st.Connections().Create(ctx, c, nil); err != nil {
			t.Fatal(err)
		}
	}
	return media.New(media.Deps{
		Registry: reg, Adapters: mux.New(mux.Options{}), Client: media.HTTP{Client: srv.Client()},
		Selector: account.NewSelector(account.SelectorOptions{Conns: st.Connections(), Settings: st.Settings()}),
		Reporter: account.NewReporter(st.Connections(), &tests.Log{}, nil), Usage: &usage.Sink{}, Now: time.Now,
	})
}

func grokForm(fields map[string]string, repeated map[string][]string) *media.Form {
	return &media.Form{Audio: []byte("audio"), Filename: "a.wav", ContentType: "audio/wav", Fields: fields, Repeated: repeated}
}

func TestGrokTranscriptionCarriesItsFieldsRepeatedOnesAndTheKeyNotTheLogin(t *testing.T) {
	var auth, ct string
	var raw []byte
	p := grokSTT(t, func(w http.ResponseWriter, r *http.Request) {
		auth, ct = r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		raw, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"text":"hello","words":[{"text":"hello","start":0,"end":0.3}]}`))
	})
	out := p.Transcriptions(context.Background(), media.Input{Path: "/v1/audio/transcriptions", Form: grokForm(
		map[string]string{"model": "xai/grok-voice-transcribe-2.0", "language": "en", "diarize": "true", "response_format": "verbose_json", "keyterm": "b", "timestamp_granularities": "word"},
		map[string][]string{"keyterm": {"a", "b"}, "model": {"xai/grok-voice-transcribe-2.0"}, "language": {"en"}, "diarize": {"true"}, "response_format": {"verbose_json"}, "timestamp_granularities": {"word"}},
	)})
	if out.Status != 200 || gjson.GetBytes(out.Body, "words.0.word").String() != "hello" {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if auth != "Bearer XKEY" {
		t.Fatalf("the call carried %q: a login served a key-billed route", auth)
	}
	if !strings.HasPrefix(ct, "multipart/form-data") || strings.Count(string(raw), `name="keyterm"`) != 2 {
		t.Fatalf("%q %d keyterm parts", ct, strings.Count(string(raw), `name="keyterm"`))
	}
	if strings.Contains(string(raw), `name="response_format"`) || strings.Contains(string(raw), `name="timestamp_granularities"`) {
		t.Errorf("fields that belong to the router reached the provider: %s", raw)
	}
}

func TestGrokTranscriptionAnswersWhatItCannotServeAsABadRequestAndLocksNothing(t *testing.T) {
	calls := 0
	p := grokSTT(t, func(w http.ResponseWriter, _ *http.Request) { calls++ })
	for name, fields := range map[string]map[string]string{
		"srt":    {"model": "xai/grok-voice-transcribe-2.0", "response_format": "srt"},
		"stream": {"model": "xai/grok-voice-transcribe-2.0", "stream": "true"},
	} {
		if out := p.Transcriptions(context.Background(), media.Input{Form: grokForm(fields, nil)}); out.Status != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, out.Status, out.Body)
		}
	}
	if calls != 0 {
		t.Fatalf("%d calls reached the provider", calls)
	}
}

func TestAGrokTimeoutIsTheClientsAndLocksNoAccount(t *testing.T) {
	var hits int
	p := grokSTT(t, func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.WriteHeader(http.StatusGatewayTimeout)
		_, _ = w.Write([]byte(`{"error":"timed out"}`))
	})
	for i := 0; i < 3; i++ {
		out := p.Transcriptions(context.Background(), media.Input{Form: grokForm(map[string]string{"model": "xai/grok-voice-transcribe-2.0"}, nil)})
		if out.Status != http.StatusGatewayTimeout {
			t.Fatalf("request %d: %d %s", i, out.Status, out.Body)
		}
	}
	// A locked account would answer "no account" without calling the provider.
	if hits != 3 {
		t.Fatalf("the provider was reached %d times in 3 requests: a timeout locked the account", hits)
	}
}

// Only the statuses a service names are the request's own. Any other failure is
// still the account's, so it is locked as before.
func TestAGrokServerErrorOutsideTheNamedStatusesStillLocksTheAccount(t *testing.T) {
	var hits int
	p := grokSTT(t, func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"slow down"}`))
	})
	for i := 0; i < 3; i++ {
		p.Transcriptions(context.Background(), media.Input{Form: grokForm(map[string]string{"model": "xai/grok-voice-transcribe-2.0"}, nil)})
	}
	if hits >= 3 {
		t.Fatalf("the provider was reached %d times: a 429 locked nothing", hits)
	}
}

func TestAClientErrorTheServiceNamesIsReturnedAsItWasAndNotRetriedOnAnotherAccount(t *testing.T) {
	var hits int
	p := grokSTT(t, func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"error":"bad audio"}`))
	})
	out := p.Transcriptions(context.Background(), media.Input{Form: grokForm(map[string]string{"model": "xai/grok-voice-transcribe-2.0"}, nil)})
	if out.Status != http.StatusUnprocessableEntity || hits != 1 {
		t.Fatalf("%d after %d calls", out.Status, hits)
	}
}
