package tts

import (
	"context"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/media"
)

// Xiaomi speaks MiMo through its chat-completions audio mode.
type Xiaomi struct{}

// Kind is the service it serves.
func (Xiaomi) Kind() string { return kind() }

// Build makes the chat call.
func (Xiaomi) Build(_ context.Context, r media.Request, _ media.Client) (media.Call, error) {
	model, voiceID := voice(r, "mimo-v2.5-tts", "mimo_default", r.Model)
	req := body(r)
	messages := []map[string]string{}
	if language := req.Get("language").String(); language != "" || req.Get("style").String() != "" {
		hint := "Speak in " + language + ". "
		if language == "" {
			hint = ""
		}
		messages = append(messages, map[string]string{"role": "user", "content": hint + req.Get("style").String()})
	}
	messages = append(messages, map[string]string{"role": "assistant", "content": req.Get("input").String()})
	payload, err := jsonBody(map[string]any{
		"model": model, "stream": false, "messages": messages,
		"audio": map[string]string{"format": "wav", "voice": voiceID},
	})
	if err != nil {
		return media.Call{}, err
	}
	base := media.BaseURL(r)
	if base == "" {
		base = "https://api.xiaomimimo.com/v1/chat/completions"
	}
	if !strings.HasSuffix(base, "/chat/completions") {
		base += "/chat/completions"
	}
	return media.Call{Method: http.MethodPost, URL: base, Header: headers(r), Body: payload}, nil
}

// Parse reads the base64 audio of the message.
func (Xiaomi) Parse(_ context.Context, _ media.Request, _ media.Client, status int, _ http.Header, body []byte) (media.Response, error) {
	if status < 200 || status > 299 {
		return media.Response{}, &media.ProviderError{Status: status, Text: "the provider refused the speech"}
	}
	format := gjson.GetBytes(body, "choices.0.message.audio.format").String()
	if format == "" {
		format = "wav"
	}
	return jsonAudio(gjson.GetBytes(body, "choices.0.message.audio.data").String(), format)
}
