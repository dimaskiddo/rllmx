package media_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/gateway/media"
)

const retiredNotice = "Stability AI retired its image API on December 10, 2026. Select a different image provider."

func retiredEntry() string {
	return strings.Replace(mediaEntry, `"imageConfig":{`, `"imageConfig":{"retiredMessage":"`+retiredNotice+`",`, 1)
}

func imageCall(r *rig) media.Output {
	return r.p.Images(context.Background(), media.Input{
		Path: "/v1/images/generations", Body: []byte(`{"model":"gpt-image-1","prompt":"a cat"}`),
	})
}

func TestARetiredImageProviderAnswersGoneWithItsNotice(t *testing.T) {
	out := imageCall(newRig(t, retiredEntry()))
	if out.Status != http.StatusGone {
		t.Fatalf("status %d: %s", out.Status, out.Body)
	}
	if !strings.Contains(string(out.Body), retiredNotice) {
		t.Fatalf("the notice is missing: %s", out.Body)
	}
}

func TestARetiredImageProviderIsRecordedAndNeverCalled(t *testing.T) {
	r := newRig(t, retiredEntry())
	imageCall(r)
	row := r.last(t)
	if row.Status != http.StatusGone {
		t.Fatalf("row %+v", row)
	}
	if row.PromptTokens != 0 || row.CompletionTokens != 0 {
		t.Fatalf("a call that never left was billed: %+v", row)
	}
}

func TestAProviderWithoutARetirementStillServesImages(t *testing.T) {
	out := imageCall(newRig(t, mediaEntry))
	if out.Status != http.StatusOK || gjson.GetBytes(out.Body, "data.0.b64_json").String() == "" {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
}

func TestRetiringImagesLeavesTheSameProvidersEmbeddingsAlone(t *testing.T) {
	r := newRig(t, retiredEntry())
	out := r.p.Embeddings(context.Background(), media.Input{
		Path: "/v1/embeddings", Body: []byte(`{"model":"text-embedding-3-small","input":"hi"}`),
	})
	if out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
}
