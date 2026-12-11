package stt

import (
	"context"
	"encoding/base64"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/media"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/network"
	"github.com/dimaskiddo/rllmx/pkg/websocket"
)

const (
	liveChunk    = 16384
	liveSetup    = 10 * time.Second
	liveTurn     = 60 * time.Second
	liveMaxTimer = 300 * time.Second
)

// GeminiLive streams the audio to Gemini's bidi endpoint over a WebSocket.
type GeminiLive struct{}

// Kind is the service it serves.
func (GeminiLive) Kind() string { return kind() }

// liveRate is the sample rate the Live API reads, and liveMIME the type its audio
// frames carry. No container is decoded here, so the audio must already be that.
const (
	liveRate = 16000
	liveMIME = "audio/pcm;rate=16000"
	// liveTranscribeOnly is the model that only transcribes: it takes no
	// instruction and answers in text.
	liveTranscribeOnly = "gemini-3.5-transcribe-live"
	// liveMaxSeconds is the longest audio the adapter sends.
	liveMaxSeconds = 120
	// liveMaxTranscript bounds the text kept from a turn that does not end.
	liveMaxTranscript = 4 << 20
)

// Direct runs the WebSocket exchange.
func (GeminiLive) Direct(ctx context.Context, r media.Request, _ media.Client) (media.Response, error) {
	if r.Upload == nil || len(r.Upload.Audio) == 0 {
		return media.Response{}, media.BadRequestf("the request names no file")
	}
	audio, err := livePCM(r)
	if err != nil {
		return media.Response{}, err
	}
	target, err := liveURL(r)
	if err != nil {
		return media.Response{}, err
	}
	model := liveModel(r)
	gen := map[string]any{"responseModalities": []string{"AUDIO"}}
	setup := map[string]any{"model": "models/" + strings.TrimPrefix(model, "models/"), "inputAudioTranscription": map[string]any{}}
	if strings.HasPrefix(strings.TrimPrefix(model, "models/"), liveTranscribeOnly) {
		gen["responseModalities"] = []string{"TEXT"}
	} else {
		setup["systemInstruction"] = map[string]any{"parts": []map[string]string{{"text": livePrompt(r)}}}
	}
	setup["generationConfig"] = gen
	frame, _ := codec.Marshal(map[string]any{"setup": setup})
	text, err := liveRun(ctx, r, target, frame, audio)
	if err != nil {
		return media.Response{}, err
	}
	return liveAnswer(r, text)
}

// liveModel is the model the Live API names: the resolved id, not the client's
// "gemini/…" form, which the provider does not know.
func liveModel(r media.Request) string { return r.ModelID }

// livePCM is the upload as the raw 16 kHz mono 16-bit samples the endpoint reads:
// raw PCM that says so, or a WAV of that shape with its header taken off. The
// router decodes no container, so anything else is refused before a socket opens.
func livePCM(r media.Request) ([]byte, error) {
	if pcm, ok := wavPCM(r.Upload.Audio, liveRate); ok {
		return pcm, nil
	}
	if liveRawPCM(r.Upload.ContentType) {
		if n := len(r.Upload.Audio); n%2 == 0 && n <= liveMaxSeconds*liveRate*2 {
			return r.Upload.Audio, nil
		}
	}
	return nil, media.BadRequestf("the audio must be raw 16 kHz mono 16-bit PCM (audio/pcm;rate=16000) or a WAV of that shape, no longer than 120 seconds")
}

// liveRawPCM reports a content type that names raw 16 kHz PCM, however it is
// spaced or cased.
func liveRawPCM(contentType string) bool {
	mt, params, err := mime.ParseMediaType(contentType)
	return err == nil && mt == "audio/pcm" && params["rate"] == "16000"
}

// liveURL is the bidi address: the provider's host, the service's own path and the
// key as a query value.
func liveURL(r media.Request) (string, error) {
	base := media.BaseURL(r)
	if base == "" {
		return "", media.BadRequestf("the provider names no address")
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return "", media.BadRequestf("the provider names no address")
	}
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	u.Path = "/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent"
	q := url.Values{}
	if r.Credential != "" {
		q.Set("key", r.Credential)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// livePrompt is the instruction: the caller's own, else the reference default.
func livePrompt(r media.Request) string {
	if v := field(r, "system_instruction"); v != "" {
		return v
	}
	prompt := field(r, "prompt")
	if prompt == "" {
		prompt = "Transcribe the spoken audio verbatim."
	}
	if language := field(r, "language"); language != "" {
		prompt += " Language: " + language + "."
	}
	return prompt
}

// liveRun speaks the exchange: setup, wait for its acknowledgement, the audio,
// the end of the stream, then the transcript until the turn completes.
func liveRun(ctx context.Context, r media.Request, target string, setup, audio []byte) (string, error) {
	guard := network.NewDialer(r.Network.ConnectTimeout, r.Network.Allow)
	conn, err := websocket.Dial(ctx, target, http.Header{"User-Agent": {network.EdgeUserAgent()}}, websocket.Options{
		Dial: guard.DialContext, TLSConfig: network.NewTransport(r.Network).TLSClientConfig, Timeout: r.Network.ConnectTimeout,
	})
	if err != nil {
		return "", &media.ProviderError{Status: http.StatusBadGateway, Text: "the provider could not be reached"}
	}
	defer conn.Close()
	// A cancelled request closes the socket, which unblocks every read and write.
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	setupWait := liveTimer(r, "setup_timeout_ms", liveSetup)
	turnWait := liveTimer(r, "turn_timeout_ms", liveTurn)
	_ = conn.SetDeadline(time.Now().Add(setupWait))
	if err := conn.WriteText(setup); err != nil {
		return "", &media.ProviderError{Status: http.StatusBadGateway, Text: "the stream failed"}
	}
	var text strings.Builder
	for ready := false; !ready; {
		frame, err := conn.ReadText()
		if err != nil {
			return "", liveStopped(ctx, "the provider did not set up the stream")
		}
		if gjson.GetBytes(frame, "error").Exists() {
			return "", &media.ProviderError{Status: http.StatusBadGateway, Text: "the provider refused the stream"}
		}
		ready = gjson.GetBytes(frame, "setupComplete").Exists()
	}
	_ = conn.SetDeadline(time.Now().Add(turnWait))
	for off := 0; off < len(audio); off += liveChunk {
		end := min(off+liveChunk, len(audio))
		chunk, _ := codec.Marshal(map[string]any{"realtimeInput": map[string]any{
			"audio": map[string]string{"mimeType": liveMIME, "data": base64.StdEncoding.EncodeToString(audio[off:end])},
		}})
		if err := conn.WriteText(chunk); err != nil {
			return "", liveStopped(ctx, "the stream failed while the audio was sent")
		}
	}
	end, _ := codec.Marshal(map[string]any{"realtimeInput": map[string]any{"audioStreamEnd": true}})
	if err := conn.WriteText(end); err != nil {
		return "", liveStopped(ctx, "the stream failed before the audio ended")
	}
	for {
		frame, err := conn.ReadText()
		if err != nil {
			// A close with the normal code after some words is the end of the turn;
			// anything else is a stream that broke.
			if websocket.CloseCode(err) == 1000 && strings.TrimSpace(text.String()) != "" {
				return text.String(), nil
			}
			return "", liveStopped(ctx, "the provider did not finish transcribing")
		}
		if gjson.GetBytes(frame, "error").Exists() {
			return "", &media.ProviderError{Status: http.StatusBadGateway, Text: "the provider refused the stream"}
		}
		text.WriteString(gjson.GetBytes(frame, "serverContent.inputTranscription.text").String())
		if text.Len() > liveMaxTranscript {
			return "", &media.ProviderError{Status: http.StatusBadGateway, Text: "the provider sent too much text"}
		}
		if gjson.GetBytes(frame, "serverContent.turnComplete").Bool() {
			if strings.TrimSpace(text.String()) == "" {
				return "", &media.ProviderError{Status: http.StatusBadGateway, Text: "the provider answered no transcript"}
			}
			return text.String(), nil
		}
	}
}

// liveStopped is the failure of a stream that ended before its answer: the
// request's own cancel when that is what ended it, else a provider that went quiet.
func liveStopped(ctx context.Context, text string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return &media.ProviderError{Status: http.StatusGatewayTimeout, Text: text}
}

func liveTimer(r media.Request, name string, fallback time.Duration) time.Duration {
	v := field(r, name)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return fallback
	}
	d := time.Duration(n) * time.Millisecond
	if d > liveMaxTimer {
		return liveMaxTimer
	}
	return d
}

func liveAnswer(r media.Request, text string) (media.Response, error) {
	if field(r, "response_format") == "verbose_json" {
		raw, _ := codec.Marshal(map[string]any{
			"text": text, "segments": []map[string]string{{"id": "0", "text": text}},
		})
		return media.Response{Status: http.StatusOK, Header: map[string]string{"Content-Type": "application/json"}, Body: raw}, nil
	}
	raw, _ := codec.Marshal(map[string]string{"text": text})
	return media.Response{Status: http.StatusOK, Header: map[string]string{"Content-Type": "application/json"}, Body: raw}, nil
}

// Build is unused: Direct runs the whole exchange.
func (GeminiLive) Build(context.Context, media.Request, media.Client) (media.Call, error) {
	return media.Call{}, media.BadRequestf("this adapter runs its own exchange")
}

// Parse is unused.
func (GeminiLive) Parse(context.Context, media.Request, media.Client, int, http.Header, []byte) (media.Response, error) {
	return media.Response{}, media.BadRequestf("this adapter runs its own exchange")
}
