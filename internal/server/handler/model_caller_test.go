package handler

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/gateway/media"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/tests"
)

// withCaller stands in for the guard: it records who the request acts as, then
// runs the handler.
func withCaller(c identity.Caller, h gin.HandlerFunc) gin.HandlerFunc {
	return func(g *gin.Context) {
		server.WithCaller(g, c)
		h(g)
	}
}

func TestNoCallerIsAnsweredWithAPIKeyRequired(t *testing.T) {
	chat := &Chat{}
	media := &Media{}
	routes := map[string]gin.HandlerFunc{
		"/v1/chat/completions":      chat.Serve,
		"/v1/messages/count_tokens": chat.CountTokens,
		"/v1/embeddings":            media.Embeddings,
		"/v1/images/generations":    media.Images,
		"/v1/audio/speech":          media.Speech,
		"/v1/audio/transcriptions":  media.Transcriptions,
		"/v1/audio/voices":          media.Voices,
		"/v1/videos/generations":    media.VideoGenerations,
		"/v1/videos/edits":          media.VideoEdits,
		"/v1/videos/extensions":     media.VideoExtensions,
		"/v1/search":                media.Search,
		"/v1/web/fetch":             media.WebFetch,
	}
	for path, handler := range routes {
		t.Run(path, func(t *testing.T) {
			r := tests.NewEngine(t)
			r.POST(path, handler)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"m"}`))
			req.RemoteAddr = "203.0.113.9:9999"
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestARestrictedKeyReachesThePipelineRatherThanBeingRefusedWholesale(t *testing.T) {
	// The list is enforced by the pipeline now, so the handler lets a
	// restricted key through; with no pipeline wired the answer is 503, not 403.
	restricted := identity.Caller{ID: "k1", Restricted: true, Allow: []string{"openai/gpt-4o"}}
	r := tests.NewEngine(t)
	down := func() (*media.Pipeline, error) { return nil, errors.New("stores not open") }
	r.POST("/v1/embeddings", withCaller(restricted, (&Media{EmbeddingsPipe: down}).Embeddings))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(`{"model":"m"}`))
	req.RemoteAddr = "203.0.113.9:9999"
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("a restricted key was refused by the handler: %d %s", rec.Code, rec.Body.String())
	}
}

func TestCountTokensIsCheckedAgainstTheList(t *testing.T) {
	body := `{"model":"` + chatModel + `","max_tokens":50,"messages":[{"role":"user","content":"hi"}]}`
	cases := []struct {
		name string
		key  identity.Caller
		want int
	}{
		{"listed", identity.Caller{ID: "k1", Restricted: true, Allow: []string{chatModel}}, http.StatusOK},
		{"unlisted", identity.Caller{ID: "k1", Restricted: true, Allow: []string{"openai/gpt-4o"}}, http.StatusForbidden},
		{"unrestricted", identity.Caller{ID: "k1"}, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newChatRigFor(t, tc.key, 1<<20)
			rec := r.postTo(t.Context(), "/v1/messages/count_tokens", body, nil)
			if rec.Code != tc.want {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
			if tc.want == http.StatusForbidden && !strings.Contains(rec.Body.String(), chatModel) {
				t.Fatalf("the refusal does not name the requested model: %s", rec.Body.String())
			}
			// Counting spends nothing: no provider was called whatever the answer.
			if calls := len(r.up.Calls()); calls != 0 {
				t.Fatalf("%d upstream calls", calls)
			}
		})
	}
}
