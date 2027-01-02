package tts

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/media"
)

var deepgramVoice = regexp.MustCompile(`^(flux|aura(?:-2)?)-[a-z0-9]+-[a-z]{2,3}$`)

// Deepgram serves Deepgram's batch speech endpoints for Flux and Aura voices.
type Deepgram struct{}

// Kind is the service it serves.
func (Deepgram) Kind() string { return kind() }

// Build makes the speech call.
func (Deepgram) Build(_ context.Context, r media.Request, _ media.Client) (media.Call, error) {
	model := r.WireModel
	if model == "" {
		model = r.Model
	}
	if r.Credential == "" {
		return media.Call{}, media.BadRequestf("A Deepgram API key is required")
	}
	if !deepgramVoice.MatchString(model) {
		return media.Call{}, media.BadRequestf("Expected a Deepgram voice model")
	}
	in := body(r)
	if v := in.Get("voice"); v.Exists() && (v.Type != gjson.String || v.String() != model) {
		return media.Call{}, media.BadRequestf("Select the voice in the Deepgram model ID")
	}
	if v := in.Get("stream"); v.Exists() && truthy(v) {
		return media.Call{}, media.BadRequestf("Use batch mode for Deepgram speech")
	}
	responseFormat := "mp3"
	if v := in.Get("response_format"); v.Exists() && v.Type != gjson.Null {
		if v.Type != gjson.String {
			return media.Call{}, media.BadRequestf("Expected mp3, wav or json")
		}
		responseFormat = strings.ToLower(strings.TrimSpace(v.String()))
		if responseFormat == "" {
			responseFormat = "mp3"
		}
	}
	if responseFormat != "mp3" && responseFormat != "wav" && responseFormat != "json" {
		return media.Call{}, media.BadRequestf("Expected mp3, wav or json")
	}
	text := strings.TrimSpace(in.Get("input").String())
	if text == "" {
		return media.Call{}, media.BadRequestf("the request names no input")
	}
	flux := strings.HasPrefix(model, "flux-")
	if flux {
		maxChars := 2000
		if r.Config != nil && r.Config.MaxCharacters > 0 {
			maxChars = r.Config.MaxCharacters
		}
		if utf8.RuneCountInString(text) > maxChars {
			return media.Call{}, media.BadRequestf("Flux accepts up to " + strconv.Itoa(maxChars) + " characters")
		}
	}

	q := url.Values{}
	q.Set("model", model)
	wav := responseFormat == "wav"
	if wav {
		q.Set("encoding", "linear16")
		q.Set("container", "wav")
	} else {
		q.Set("encoding", "mp3")
	}
	if v := in.Get("speed"); v.Exists() {
		speed, ok := v.Float(), v.Type == gjson.Number && !math.IsNaN(v.Float()) && !math.IsInf(v.Float(), 0)
		if ok && flux && validDeepgramSpeed(speed, strings.HasSuffix(model, "-en")) {
			q.Set("speed", strconv.FormatFloat(speed, 'f', -1, 64))
		} else {
			return media.Call{}, media.BadRequestf("Invalid speed for this Deepgram voice")
		}
	}
	if v := in.Get("expressivity"); v.Exists() {
		if !flux || v.Type != gjson.Number || v.Float() != math.Trunc(v.Float()) || math.Abs(v.Float()) > 2 {
			return media.Call{}, media.BadRequestf("Invalid Flux expressivity")
		}
		q.Set("expressivity", strconv.FormatInt(int64(v.Float()), 10))
	}
	if v := in.Get("normalize_volume"); v.Exists() {
		if !flux || (v.Type != gjson.True && v.Type != gjson.False) {
			return media.Call{}, media.BadRequestf("Invalid Flux normalize_volume")
		}
		q.Set("normalize_volume", strconv.FormatBool(v.Bool()))
	}

	var base string
	if r.Config != nil {
		if flux {
			base = r.Config.BaseURL
		} else {
			base = r.Config.AuraURL
		}
	}
	base = strings.TrimRight(base, "/")
	if base == "" {
		return media.Call{}, media.BadRequestf("the provider names no address")
	}
	raw, err := jsonBody(map[string]string{"text": text})
	if err != nil {
		return media.Call{}, err
	}
	h := media.Headers(r, url.Values{})
	h["Content-Type"] = "application/json"
	return media.Call{Method: http.MethodPost, URL: media.WithQuery(base, q), Header: h, Body: raw}, nil
}

func validDeepgramSpeed(speed float64, english bool) bool {
	min, max := 0.85, 1.15
	if english {
		min, max = 0.5, 1.5
	}
	return speed >= min && speed <= max && math.Abs(speed*20-math.Round(speed*20)) < 1e-9
}

func truthy(v gjson.Result) bool {
	switch v.Type {
	case gjson.True:
		return true
	case gjson.False, gjson.Null:
		return false
	case gjson.String:
		return v.String() != ""
	case gjson.Number:
		return v.Float() != 0
	}
	return false
}

// Parse reads the audio answer and enforces the response format.
func (Deepgram) Parse(_ context.Context, r media.Request, _ media.Client, status int, header http.Header, audio []byte) (media.Response, error) {
	responseFormat := "mp3"
	if v := body(r).Get("response_format"); v.Type == gjson.String && strings.TrimSpace(v.String()) != "" {
		responseFormat = strings.ToLower(strings.TrimSpace(v.String()))
	}
	expected := []string{"audio/mpeg", "audio/mp3"}
	if responseFormat == "wav" {
		expected = []string{"audio/wav", "audio/x-wav"}
	}
	ct := strings.ToLower(strings.TrimSpace(strings.Split(header.Get("Content-Type"), ";")[0]))
	okType := slices.Contains(expected, ct)
	if status < 200 || status > 299 || !okType {
		code := http.StatusBadGateway
		if status >= 400 {
			code = status
		}
		return media.Response{}, &media.ProviderError{Status: code, Text: "Deepgram did not return speech audio"}
	}
	if len(audio) == 0 {
		return media.Response{}, &media.ProviderError{Status: http.StatusBadGateway, Text: "Deepgram returned empty audio"}
	}
	return media.Response{Status: http.StatusOK, Header: map[string]string{"Content-Type": expected[0]}, Body: audio}, nil
}
