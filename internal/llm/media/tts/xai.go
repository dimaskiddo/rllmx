package tts

import (
	"context"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/llm/media"
)

// xaiModel is the one speech model; a voice follows it as "grok-tts/<voice>".
const (
	xaiModel = "grok-tts"
	xaiVoice = "eve"
)

// xaiCodecs are the codecs the provider writes. The audio type each is served as
// comes from media.AudioMIME.
var xaiCodecs = map[string]bool{"mp3": true, "wav": true, "pcm": true, "mulaw": true, "ulaw": true, "alaw": true}

// XAI speaks the xAI speech route, which takes the voice in the body and no
// model, and writes the codec the client's format or its own output_format names.
type XAI struct{}

// Kind is the service it serves.
func (XAI) Kind() string { return kind() }

// Build makes the call.
func (XAI) Build(_ context.Context, r media.Request, _ media.Client) (media.Call, error) {
	in := body(r)
	model, rest, _ := strings.Cut(r.Model, "/")
	if model != xaiModel {
		return media.Call{}, media.BadRequestf("the model is not a Grok speech model")
	}
	text := in.Get("input").String()
	if text == "" {
		return media.Call{}, media.BadRequestf("the request names no input")
	}
	codec, err := xaiCodec(in)
	if err != nil {
		return media.Call{}, err
	}
	raw := []byte(`{}`)
	for _, f := range []struct{ path, value string }{
		{"text", text},
		{"voice_id", firstOf(in.Get("voice_id").String(), in.Get("voice").String(), rest, xaiVoice)},
		{"language", firstOf(in.Get("language").String(), "auto")},
	} {
		if raw, err = sjson.SetBytes(raw, f.path, f.value); err != nil {
			return media.Call{}, media.BadRequestf("the request cannot be built")
		}
	}
	// The client's own output_format is kept as written, with the codec set over it.
	if of := in.Get("output_format"); of.IsObject() {
		raw, err = sjson.SetRawBytes(raw, "output_format", []byte(of.Raw))
	}
	if err == nil {
		raw, err = sjson.SetBytes(raw, "output_format.codec", codec)
	}
	for _, k := range []string{"speed", "optimize_streaming_latency", "text_normalization", "with_timestamps", "replace"} {
		if v := in.Get(k); v.Exists() && err == nil {
			raw, err = sjson.SetRawBytes(raw, k, []byte(v.Raw))
		}
	}
	if err != nil {
		return media.Call{}, media.BadRequestf("the request cannot be built")
	}
	base := media.BaseURL(r)
	if base == "" {
		return media.Call{}, media.BadRequestf("the provider names no address")
	}
	return media.Call{Method: http.MethodPost, URL: base, Header: headers(r), Body: raw}, nil
}

// xaiCodec is the codec the answer is written in: the client's own output_format
// codec, else its response_format ("json" asks for the JSON wrapper around mp3).
func xaiCodec(in gjson.Result) (string, error) {
	// A codec that is not a string reads as its text, which no codec is named.
	codec := strings.ToLower(strings.TrimSpace(in.Get("output_format.codec").String()))
	if codec == "" {
		codec = strings.ToLower(strings.TrimSpace(in.Get("response_format").String()))
		if codec == "" || codec == "json" {
			codec = "mp3"
		}
	}
	if !xaiCodecs[codec] {
		return "", media.BadRequestf("the provider does not write that audio format")
	}
	return codec, nil
}

func firstOf(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// Parse passes the audio through, or the JSON the provider answers when the client
// asked for timestamps, which is not audio and is never wrapped as audio.
func (XAI) Parse(_ context.Context, r media.Request, _ media.Client, status int, header http.Header, audio []byte) (media.Response, error) {
	in := body(r)
	if status >= 200 && status <= 299 && in.Get("with_timestamps").Bool() {
		if !gjson.ValidBytes(audio) {
			return media.Response{}, &media.ProviderError{Status: http.StatusBadGateway, Text: "the provider returned no timestamps"}
		}
		return media.Response{Status: http.StatusOK, Header: map[string]string{"Content-Type": "application/json"}, Body: audio}, nil
	}
	codec, _ := xaiCodec(in)
	return audioAnswer(status, header, audio, codec)
}
