package stt

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/llm/media"
)

const xaiSTTModel = "grok-voice-transcribe-2.0"

// xaiSingle are the fields the route takes once; xaiRepeated the ones it takes
// any number of times.
var (
	xaiSingle   = []string{"language", "format", "multichannel", "channels", "diarize", "filler_words", "vad_threshold", "show_redacted_text"}
	xaiRepeated = []string{"keyterm", "redact"}
	xaiFields   = append(slices.Clone(xaiSingle), xaiRepeated...)
)

// XAI speaks the xAI file transcription route. It takes a fixed set of fields, the
// file after them, and answers a word-timed transcript.
type XAI struct{}

// Kind is the service it serves.
func (XAI) Kind() string { return kind() }

// Build makes the call.
func (XAI) Build(_ context.Context, r media.Request, _ media.Client) (media.Call, error) {
	if r.Upload == nil || len(r.Upload.Audio) == 0 {
		return media.Call{}, media.BadRequestf("the request names no file")
	}
	if _, model, ok := strings.Cut(strings.TrimSpace(field(r, "model")), "/"); (ok && model != xaiSTTModel) || (!ok && field(r, "model") != xaiSTTModel) {
		return media.Call{}, media.BadRequestf("the model is not a Grok transcription model")
	}
	if err := xaiRefusals(r); err != nil {
		return media.Call{}, err
	}
	base := media.BaseURL(r)
	if base == "" {
		return media.Call{}, media.BadRequestf("the provider names no address")
	}
	// The route reads its fields before the file, in this order, and each repeat of
	// a field is a part of its own.
	pairs := [][2]string{{"model", xaiSTTModel}}
	for _, name := range xaiFields {
		for _, v := range values(r, name) {
			pairs = append(pairs, [2]string{name, v})
		}
	}
	return multipartCall(r, base, bearer(r), nil, pairs)
}

// values are every value the client sent for a field, in order, or the one value
// the form holds when the parser kept no list.
func values(r media.Request, name string) []string {
	if all := r.Upload.Repeated[name]; len(all) > 0 {
		return all
	}
	if v, ok := r.Upload.Fields[name]; ok {
		return []string{v}
	}
	return nil
}

// xaiRefusals names what the route cannot serve, before any call is made.
func xaiRefusals(r media.Request) error {
	if f := strings.ToLower(field(r, "response_format")); f != "" && f != "json" && f != "text" && f != "verbose_json" {
		return media.BadRequestf("the provider answers json, text and verbose_json only")
	}
	if strings.EqualFold(field(r, "stream"), "true") {
		return media.BadRequestf("the provider does not stream a file transcription")
	}
	for _, g := range values(r, "timestamp_granularities") {
		if g != "word" {
			return media.BadRequestf("the provider times words only")
		}
	}
	for _, name := range xaiSingle {
		if len(values(r, name)) > 1 {
			return media.BadRequestf("a field was sent more than once")
		}
	}
	for _, name := range xaiFields {
		for _, v := range values(r, name) {
			if strings.TrimSpace(v) == "" {
				return media.BadRequestf("a field was sent empty")
			}
		}
	}
	return nil
}

// Parse answers the transcript in the shape the client asked for: the provider's
// own JSON, its text, or the verbose form whose words also carry the name an
// OpenAI client reads.
func (XAI) Parse(_ context.Context, r media.Request, _ media.Client, status int, _ http.Header, body []byte) (media.Response, error) {
	if status < 200 || status > 299 {
		return media.Response{}, refusal(status, "the provider refused the transcription")
	}
	text := gjson.GetBytes(body, "text")
	if !gjson.ValidBytes(body) || text.Type != gjson.String {
		return media.Response{}, refusal(http.StatusBadGateway, "the provider answered no transcript")
	}
	switch strings.ToLower(field(r, "response_format")) {
	case "text":
		return media.Response{Status: http.StatusOK, Header: map[string]string{"Content-Type": "text/plain; charset=utf-8"}, Body: []byte(text.String())}, nil
	case "verbose_json":
		return media.Response{Status: http.StatusOK, Header: map[string]string{"Content-Type": "application/json"}, Body: withWordNames(body)}, nil
	}
	return media.Response{Status: http.StatusOK, Header: map[string]string{"Content-Type": "application/json"}, Body: body}, nil
}

// withWordNames gives each word the "word" name an OpenAI client reads beside the
// provider's own "text". The array is rebuilt once: patching the whole body per
// word would copy it once for every word of a long transcript.
func withWordNames(body []byte) []byte {
	words := gjson.GetBytes(body, "words")
	if !words.IsArray() {
		return body
	}
	var b bytes.Buffer
	b.WriteByte('[')
	for i, w := range words.Array() {
		if i > 0 {
			b.WriteByte(',')
		}
		raw := []byte(w.Raw)
		if t := w.Get("text"); t.Type == gjson.String {
			if next, err := sjson.SetBytes(raw, "word", t.String()); err == nil {
				raw = next
			}
		}
		b.Write(raw)
	}
	b.WriteByte(']')
	if out, err := sjson.SetRawBytes(body, "words", b.Bytes()); err == nil {
		return out
	}
	return body
}
