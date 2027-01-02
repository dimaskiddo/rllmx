package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/gateway/account"
	"github.com/dimaskiddo/rllmx/internal/gateway/media"
	"github.com/dimaskiddo/rllmx/internal/llm/media/mux"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/store"
	"github.com/dimaskiddo/rllmx/tests/usage"
)

const retiredImageNotice = "This image API was retired. Select a different image provider."

func TestARetiredImageProviderAnswersGoneThroughTheHandler(t *testing.T) {
	entry := `{"id":"openai","category":"apikey","display":{"name":"M"},
"media":{"serviceKinds":["image"],
  "imageConfig":{"baseUrl":"https://x.example/v1/images","authType":"apikey","authHeader":"bearer",
  "retiredMessage":"` + retiredImageNotice + `","models":[{"id":"gpt-image-1","name":"Image"}]}}}`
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
	m := &Media{ImagesPipe: func() (*media.Pipeline, error) { return pipe, nil }}
	r := tests.NewEngine(t)
	r.POST("/v1/images/generations", func(c *gin.Context) {
		server.WithCaller(c, identity.Caller{ID: "k1", Name: "ci"})
	}, m.Images)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations",
		strings.NewReader(`{"model":"gpt-image-1","prompt":"a cat"}`))
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusGone {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), retiredImageNotice) {
		t.Fatalf("the notice did not reach the client: %s", rec.Body)
	}
}
