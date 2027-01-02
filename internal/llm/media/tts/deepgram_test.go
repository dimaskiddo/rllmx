package tts

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/media"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

func deepgramCfg() *upstream.MediaConfig {
	return &upstream.MediaConfig{
		BaseURL:       "https://api.deepgram.com/v2/speak",
		AuraURL:       "https://api.deepgram.com/v1/speak",
		AuthType:      "apikey",
		AuthHeader:    "token",
		Format:        "deepgram",
		MaxCharacters: 2000,
	}
}

func deepgramReq(model, body string) media.Request {
	r := req("deepgram", model, body, deepgramCfg())
	r.WireModel = model
	return r
}

func TestDeepgramFluxBuildsTheV2Call(t *testing.T) {
	call, err := (Deepgram{}).Build(context.Background(), deepgramReq("flux-sienna-en", `{"input":" hello ","speed":1.25,"expressivity":2,"normalize_volume":true}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(call.URL)
	if err != nil || u.Scheme+"://"+u.Host+u.Path != "https://api.deepgram.com/v2/speak" {
		t.Fatalf("url %s %v", call.URL, err)
	}
	q := u.Query()
	for k, want := range map[string]string{"model": "flux-sienna-en", "encoding": "mp3", "speed": "1.25", "expressivity": "2", "normalize_volume": "true"} {
		if q.Get(k) != want {
			t.Errorf("%s = %q, want %q (%s)", k, q.Get(k), want, call.URL)
		}
	}
	if q.Get("container") != "" || call.Header["Authorization"] != "Token KEY" || call.Header["Content-Type"] != "application/json" {
		t.Fatalf("headers %v url %s", call.Header, call.URL)
	}
	if gjson.GetBytes(call.Body, "text").String() != "hello" || gjson.GetBytes(call.Body, "input").Exists() {
		t.Fatalf("body %s", call.Body)
	}
}

func TestDeepgramAuraAndWavURLs(t *testing.T) {
	call, err := (Deepgram{}).Build(context.Background(), deepgramReq("aura-2-thalia-en", `{"input":"hello"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(call.URL)
	if u.Path != "/v1/speak" || u.Query().Get("encoding") != "mp3" {
		t.Fatalf("aura url %s", call.URL)
	}
	call, err = (Deepgram{}).Build(context.Background(), deepgramReq("flux-sienna-en", `{"input":"hello","response_format":"wav"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	u, _ = url.Parse(call.URL)
	if u.Query().Get("encoding") != "linear16" || u.Query().Get("container") != "wav" {
		t.Fatalf("wav url %s", call.URL)
	}
	call, err = (Deepgram{}).Build(context.Background(), deepgramReq("flux-sienna-en", `{"input":"hello","response_format":"json"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	u, _ = url.Parse(call.URL)
	if u.Query().Get("encoding") != "mp3" || u.Query().Get("container") != "" {
		t.Fatalf("json url %s", call.URL)
	}
}

func TestDeepgramRefusesUnsupportedOptions(t *testing.T) {
	cases := map[string]struct {
		model string
		body  string
	}{
		"bad model":          {"nova-3", `{"input":"x"}`},
		"voice mismatch":     {"flux-sienna-en", `{"input":"x","voice":"flux-camille-fr"}`},
		"stream":             {"flux-sienna-en", `{"input":"x","stream":true}`},
		"bad format":         {"flux-sienna-en", `{"input":"x","response_format":"opus"}`},
		"pause on aura":      {"aura-asteria-en", `{"input":"x","speed":1}`},
		"speed wrong range":  {"flux-camille-fr", `{"input":"x","speed":0.8}`},
		"speed not step":     {"flux-sienna-en", `{"input":"x","speed":1.13}`},
		"speed string":       {"flux-sienna-en", `{"input":"x","speed":"1"}`},
		"expressivity range": {"flux-sienna-en", `{"input":"x","expressivity":3}`},
		"expressivity float": {"flux-sienna-en", `{"input":"x","expressivity":0.5}`},
		"normalize not bool": {"flux-sienna-en", `{"input":"x","normalize_volume":"yes"}`},
		"blank text":         {"flux-sienna-en", `{"input":"   "}`},
		"too many chars":     {"flux-sienna-en", `{"input":"` + strings.Repeat("a", 2001) + `"}`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := (Deepgram{}).Build(context.Background(), deepgramReq(tc.model, tc.body), nil); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	r := deepgramReq("flux-sienna-en", `{"input":"x"}`)
	r.Credential = ""
	if _, err := (Deepgram{}).Build(context.Background(), r, nil); err == nil {
		t.Fatal("a call without a key was accepted")
	}
	// Aura has no character limit or Flux-only options.
	if _, err := (Deepgram{}).Build(context.Background(), deepgramReq("aura-asteria-en", `{"input":"`+strings.Repeat("a", 2001)+`"}`), nil); err != nil {
		t.Fatalf("aura long text: %v", err)
	}
}

func TestDeepgramParseChecksAudio(t *testing.T) {
	out, err := (Deepgram{}).Parse(context.Background(), deepgramReq("flux-sienna-en", `{"input":"x"}`), nil, 200, http.Header{"Content-Type": {"audio/mpeg; charset=binary"}}, []byte("audio"))
	if err != nil || string(out.Body) != "audio" || out.Header["Content-Type"] != "audio/mpeg" {
		t.Fatalf("mp3: %+v %v", out, err)
	}
	out, err = (Deepgram{}).Parse(context.Background(), deepgramReq("flux-sienna-en", `{"input":"x","response_format":"wav"}`), nil, 200, http.Header{"Content-Type": {"audio/x-wav"}}, []byte("wav"))
	if err != nil || out.Header["Content-Type"] != "audio/wav" {
		t.Fatalf("wav: %+v %v", out, err)
	}
	var pe *media.ProviderError
	if _, err := (Deepgram{}).Parse(context.Background(), deepgramReq("flux-sienna-en", `{"input":"x"}`), nil, 200, http.Header{"Content-Type": {"application/json"}}, []byte(`{}`)); !errors.As(err, &pe) || pe.Status != http.StatusBadGateway {
		t.Fatalf("wrong type: %v", err)
	}
	if _, err := (Deepgram{}).Parse(context.Background(), deepgramReq("flux-sienna-en", `{"input":"x"}`), nil, 200, http.Header{"Content-Type": {"audio/mpeg"}}, nil); !errors.As(err, &pe) || pe.Status != http.StatusBadGateway {
		t.Fatalf("empty: %v", err)
	}
	if _, err := (Deepgram{}).Parse(context.Background(), deepgramReq("flux-sienna-en", `{"input":"x"}`), nil, 400, http.Header{"Content-Type": {"application/json"}}, []byte(`{}`)); !errors.As(err, &pe) || pe.Status != 400 {
		t.Fatalf("refusal: %v", err)
	}
}
