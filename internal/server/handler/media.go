package handler

import (
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/gateway/media"
	llmmedia "github.com/dimaskiddo/rllmx/internal/llm/media"
	"github.com/dimaskiddo/rllmx/internal/platform/failure"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/server"
)

// Media serves the non-chat endpoints. Each source builds its
// pipeline on first use, because the stores open after the routes are declared.
type Media struct {
	EmbeddingsPipe func() (*media.Pipeline, error)
	ImagesPipe     func() (*media.Pipeline, error)
	SpeechPipe     func() (*media.Pipeline, error)
	TranscribePipe func() (*media.Pipeline, error)
	VoicesPipe     func() (*media.Pipeline, error)
	VideosPipe     func() (*media.Pipeline, error)
	SearchPipe     func() (*media.Pipeline, error)
	FetchPipe      func() (*media.Pipeline, error)
	Log            redactor.Log
}

// Search answers POST /v1/search: a query, and the provider that searches for it.
func (m *Media) Search(c *gin.Context) {
	r := c.Request
	m.serve(c, m.SearchPipe, func(p *media.Pipeline, in media.Input) media.Output {
		return p.Search(r.Context(), in)
	})
}

// WebFetch answers POST /v1/web/fetch: a URL to read.
func (m *Media) WebFetch(c *gin.Context) {
	r := c.Request
	m.serve(c, m.FetchPipe, func(p *media.Pipeline, in media.Input) media.Output {
		return p.Fetch(r.Context(), in)
	})
}

// VideoGenerations answers POST /v1/videos/generations.
func (m *Media) VideoGenerations(c *gin.Context) {
	m.videos(c, llmmedia.VideoGenerations)
}

// VideoEdits answers POST /v1/videos/edits.
func (m *Media) VideoEdits(c *gin.Context) {
	m.videos(c, llmmedia.VideoEdits)
}

// VideoExtensions answers POST /v1/videos/extensions.
func (m *Media) VideoExtensions(c *gin.Context) {
	m.videos(c, llmmedia.VideoExtensions)
}

func (m *Media) videos(c *gin.Context, action string) {
	r := c.Request
	m.serve(c, m.VideosPipe, func(p *media.Pipeline, in media.Input) media.Output {
		return p.Videos(r.Context(), in, action)
	})
}

// VideoJob answers GET /v1/videos/{id}: a job's status.
func (m *Media) VideoJob(c *gin.Context) {
	r := c.Request
	id := c.Param("id")
	m.serve(c, m.VideosPipe, func(p *media.Pipeline, in media.Input) media.Output {
		return p.VideoJob(r.Context(), in, id)
	})
}

// Speech answers POST /v1/audio/speech.
func (m *Media) Speech(c *gin.Context) {
	r := c.Request
	m.serve(c, m.SpeechPipe, func(p *media.Pipeline, in media.Input) media.Output {
		return p.Speech(r.Context(), in)
	})
}

// Transcriptions answers POST /v1/audio/transcriptions.
func (m *Media) Transcriptions(c *gin.Context) {
	r := c.Request
	w := c.Writer
	caller, ok := server.CallerFrom(c)
	if !ok {
		failure.Write(w, failure.OpenAI, http.StatusUnauthorized, "API key required")
		return
	}
	form, status, msg := parseUpload(r)
	if form == nil {
		failure.Write(w, failure.OpenAI, status, msg)
		return
	}
	p, err := m.TranscribePipe()
	if err != nil || p == nil {
		if err != nil && m.Log != nil {
			m.Log.Warnf("media: pipeline unavailable: %v", err)
		}
		failure.Write(w, failure.OpenAI, http.StatusServiceUnavailable, "")
		return
	}
	out := p.Transcriptions(r.Context(), media.Input{
		Path: r.URL.Path, Form: form, RequestID: server.RequestIDFrom(c),
		APIKeyID: caller.ID, KeyName: caller.Name, Caller: caller,
	})
	for k, v := range out.Header {
		w.Header().Set(k, v)
	}
	w.WriteHeader(out.Status)
	_, _ = w.Write(out.Body)
}

// Voices answers GET /v1/audio/voices.
func (m *Media) Voices(c *gin.Context) {
	r := c.Request
	w := c.Writer
	caller, ok := server.CallerFrom(c)
	if !ok {
		failure.Write(w, failure.OpenAI, http.StatusUnauthorized, "API key required")
		return
	}
	p, err := m.VoicesPipe()
	if err != nil || p == nil {
		failure.Write(w, failure.OpenAI, http.StatusServiceUnavailable, "")
		return
	}
	q := r.URL.Query()
	out := p.Voices(r.Context(), caller, q.Get("provider"), q.Get("lang"))
	for k, v := range out.Header {
		w.Header().Set(k, v)
	}
	w.WriteHeader(out.Status)
	_, _ = w.Write(out.Body)
}

// maxFormValues bounds the form fields one upload may carry, repeats included.
const maxFormValues = 32

// parseUpload reads one multipart file and its fields, bounded in memory. A name
// an SDK sends with a trailing "[]" is the same field as the bare one.
func parseUpload(r *http.Request) (*media.Form, int, string) {
	reader, err := r.MultipartReader()
	if err != nil {
		return nil, http.StatusBadRequest, "The request is not multipart form data"
	}
	form := &media.Form{Fields: map[string]string{}, Repeated: map[string][]string{}}
	values := 0
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, http.StatusBadRequest, "The upload could not be read"
		}
		if part.FileName() != "" {
			if form.Audio != nil {
				return nil, http.StatusBadRequest, "The request carries more than one file"
			}
			audio, err := io.ReadAll(io.LimitReader(part, media.MaxAudioBytes+1))
			if err != nil || len(audio) == 0 {
				return nil, http.StatusBadRequest, "The upload could not be read"
			}
			if len(audio) > media.MaxAudioBytes {
				return nil, http.StatusRequestEntityTooLarge, "The audio is too large"
			}
			form.Audio, form.Filename, form.ContentType = audio, part.FileName(), part.Header.Get("Content-Type")
			continue
		}
		name := strings.TrimSuffix(part.FormName(), "[]")
		value, err := io.ReadAll(io.LimitReader(part, 1<<20+1))
		if err != nil || len(value) > 1<<20 {
			return nil, http.StatusBadRequest, "A form field is too long"
		}
		// Every value counts, so repeating one name is no way around the bound.
		if values >= maxFormValues {
			return nil, http.StatusBadRequest, "The request carries too many fields"
		}
		values++
		text := string(value)
		form.Fields[name] = text
		form.Repeated[name] = append(form.Repeated[name], text)
	}
	if form.Audio == nil {
		return nil, http.StatusBadRequest, "The request names no file"
	}
	return form, 0, ""
}

// Embeddings answers POST /v1/embeddings.
func (m *Media) Embeddings(c *gin.Context) {
	r := c.Request
	m.serve(c, m.EmbeddingsPipe, func(p *media.Pipeline, in media.Input) media.Output {
		return p.Embeddings(r.Context(), in)
	})
}

// Images answers POST /v1/images/generations.
func (m *Media) Images(c *gin.Context) {
	r := c.Request
	m.serve(c, m.ImagesPipe, func(p *media.Pipeline, in media.Input) media.Output {
		return p.Images(r.Context(), in)
	})
}

func (m *Media) serve(c *gin.Context, source func() (*media.Pipeline, error), call func(*media.Pipeline, media.Input) media.Output) {
	r := c.Request
	w := c.Writer
	caller, ok := server.CallerFrom(c)
	if !ok {
		failure.Write(w, failure.OpenAI, http.StatusUnauthorized, "API key required")
		return
	}
	p, err := source()
	if err != nil || p == nil {
		if err != nil && m.Log != nil {
			m.Log.Warnf("media: pipeline unavailable: %v", err)
		}
		failure.Write(w, failure.OpenAI, http.StatusServiceUnavailable, "")
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		failure.Write(w, failure.OpenAI, failure.ReadStatus(err), "The request could not be read")
		return
	}
	out := call(p, media.Input{
		Path: r.URL.Path, Body: body, RequestID: server.RequestIDFrom(c),
		APIKeyID: caller.ID, KeyName: caller.Name, Caller: caller,
		Binary:         r.URL.Query().Get("response_format") == "binary",
		ResponseFormat: r.URL.Query().Get("response_format"),
		ContentType:    r.Header.Get("Content-Type"),
		IdempotencyKey: r.Header.Get("Idempotency-Key"),
		ConnectionID:   r.Header.Get("x-connection-id"),
		Provider:       r.URL.Query().Get("provider"),
	})
	for k, v := range out.Header {
		w.Header().Set(k, v)
	}
	w.WriteHeader(out.Status)
	_, _ = w.Write(out.Body)
}

// TTSVoices answers the dashboard's voice list for a query provider.
func (m *Media) TTSVoices(c *gin.Context) {
	m.dashboardVoices(c, c.Request.URL.Query().Get("provider"))
}

// ProviderVoices answers the dashboard's voice list for the path provider.
func (m *Media) ProviderVoices(c *gin.Context) {
	m.dashboardVoices(c, c.Param("provider"))
}

func (m *Media) dashboardVoices(c *gin.Context, provider string) {
	r := c.Request
	w := c.Writer
	p, err := m.VoicesPipe()
	if err != nil || p == nil {
		failure.Write(w, failure.OpenAI, http.StatusServiceUnavailable, "")
		return
	}
	if provider == "" {
		provider = r.URL.Query().Get("provider")
	}
	out := p.Voices(r.Context(), identity.Caller{}, provider, r.URL.Query().Get("lang"))
	for k, v := range out.Header {
		w.Header().Set(k, v)
	}
	w.WriteHeader(out.Status)
	_, _ = w.Write(out.Body)
}
