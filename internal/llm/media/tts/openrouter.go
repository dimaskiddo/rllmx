package tts

import (
	"context"
	"net/http"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/llm/media"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// OpenRouter speaks the speech body of its audio route and passes the bytes back.
type OpenRouter struct{}

// Kind is the service it serves.
func (OpenRouter) Kind() string { return kind() }

// Build makes the call. The format the client names goes upstream; json is not a
// wire format, so it is fetched as mp3 and wrapped by the pipeline.
func (OpenRouter) Build(_ context.Context, r media.Request, _ media.Client) (media.Call, error) {
	model, voiceID := openRouterVoice(r)
	format := body(r).Get("response_format").String()
	if format == "" || format == "json" {
		format = "mp3"
	}
	req := map[string]any{"model": model, "input": body(r).Get("input").String(), "response_format": format}
	if voiceID != "" {
		req["voice"] = voiceID
	}
	payload, err := jsonBody(req)
	if err != nil {
		return media.Call{}, err
	}
	return media.Call{Method: http.MethodPost, URL: media.BaseURL(r), Header: headers(r), Body: payload}, nil
}

// Parse passes the audio bytes through.
func (OpenRouter) Parse(ctx context.Context, r media.Request, c media.Client, status int, header http.Header, audio []byte) (media.Response, error) {
	return OpenAI{}.Parse(ctx, r, c, status, header, audio)
}

// openRouterVoice reads the model from the first two segments of the name, as
// every OpenRouter id is vendor/slug, and the voice from what follows. A bare
// name is a voice on the default model. With no voice in the name, the body's
// comes next, then the first one the model lists.
func openRouterVoice(r media.Request) (model, voiceID string) {
	defModel := "openai/gpt-4o-mini-tts"
	if r.Config != nil && r.Config.DefaultModel != "" {
		defModel = r.Config.DefaultModel
	}
	known := defModel
	if vendor, rest, ok := strings.Cut(r.Model, "/"); ok {
		if slug, _, _ := strings.Cut(rest, "/"); vendor != "" && slug != "" {
			known = vendor + "/" + slug
		}
	}
	model, voiceID = media.ParseModelVoice(r.Model, defModel, "", []string{known})
	if voiceID == "" {
		voiceID = body(r).Get("voice").String()
	}
	if voiceID == "" {
		for _, m := range r.Entry.Models {
			if m.Kind == upstream.KindTTS && m.ID == model && len(m.Voices) > 0 {
				voiceID = m.Voices[0].ID
				break
			}
		}
	}
	return model, voiceID
}
