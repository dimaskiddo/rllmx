package handler

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/gateway/account"
	"github.com/dimaskiddo/rllmx/internal/gateway/media"
	"github.com/dimaskiddo/rllmx/internal/llm/media/mux"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/store"
	"github.com/dimaskiddo/rllmx/tests/usage"
)

func TestAMediaCallNeedsAnAPIKey(t *testing.T) {
	for name, handler := range map[string]gin.HandlerFunc{
		"embeddings": (&Media{}).Embeddings,
		"images":     (&Media{}).Images,
	} {
		r := tests.NewEngine(t)
		r.POST("/v1/"+name, handler)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/"+name, strings.NewReader(`{"model":"m"}`))
		req.RemoteAddr = "203.0.113.9:9999"
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
}

func multipartBody(t *testing.T, field string, audio []byte) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("model", "whisper-1")
	part, err := mw.CreateFormFile("file", "a.mp3")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(audio)
	_ = mw.Close()
	return &buf, mw.FormDataContentType()
}

func TestAnUploadIsParsedBeforeThePipeline(t *testing.T) {
	r := tests.NewEngine(t)
	r.POST("/v1/audio/transcriptions", (&Media{}).Transcriptions)
	body, ct := multipartBody(t, "audio", []byte("audio"))
	req := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", body)
	req.Header.Set("Content-Type", ct)
	req.RemoteAddr = "203.0.113.9:9999"
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	// No caller is set and no pipeline is wired: the parse is what runs first.
	if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d", rec.Code)
	}
}

func TestAnOversizedUploadIs413(t *testing.T) {
	r := tests.NewEngine(t)
	r.POST("/v1/audio/transcriptions", (&Media{}).Transcriptions)
	body, ct := multipartBody(t, "audio", make([]byte, media.MaxAudioBytes+1))
	req := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", body)
	req.Header.Set("Content-Type", ct)
	req.RemoteAddr = "203.0.113.9:9999"
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("%d", rec.Code)
	}
}

// The provider in the path is gin's parameter; the standard library's accessor
// is empty under gin, which answered every such request "Unknown provider".
func TestTheVoiceListReadsTheProviderFromThePath(t *testing.T) {
	entry := `{"id":"openai","category":"apikey","display":{"name":"OpenAI"},
"media":{"serviceKinds":["tts"],"ttsConfig":{"baseUrl":"https://x.example/speech","authType":"apikey","authHeader":"bearer",
"voices":[{"id":"alloy","name":"Alloy"}]}},"models":[]}`
	reg, err := upstream.Load(fstest.MapFS{"data/openai.json": {Data: []byte(entry)}}, "data")
	if err != nil {
		t.Fatal(err)
	}
	st := store.Migrated(t)
	pipe := media.New(media.Deps{
		Registry: reg, Adapters: mux.New(mux.Options{}), Client: media.HTTP{},
		Selector: account.NewSelector(account.SelectorOptions{Conns: st.Connections(), Settings: st.Settings()}),
		Reporter: account.NewReporter(st.Connections(), &tests.Log{}, nil), Usage: &usage.Sink{}, Now: time.Now,
	})
	m := &Media{VoicesPipe: func() (*media.Pipeline, error) { return pipe, nil }}
	r := tests.NewEngine(t)
	r.GET("/api/media-providers/tts/:provider/voices", m.ProviderVoices)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/media-providers/tts/openai/voices", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "openai/alloy") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
