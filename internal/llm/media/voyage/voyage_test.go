package voyage

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/media"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

func voyageReq(body string) media.Request {
	cfg := &upstream.MediaConfig{BaseURL: "https://api.voyageai.com/v1/embeddings", AuthType: "apikey", AuthHeader: "bearer"}
	entry := upstream.Entry{
		ID: "voyage-ai",
		Models: []upstream.Model{
			{ID: "voyage-4", OutputDimensions: []int{256, 512, 1024, 2048}},
			{ID: "voyage-law-2"},
		},
	}
	return media.Request{Kind: upstream.KindEmbedding, Provider: "voyage-ai", WireModel: "voyage-4", Config: cfg, Entry: entry, Credential: "KEY", Body: []byte(body)}
}

func TestVoyageBuildShapesTheEmbeddingBody(t *testing.T) {
	r := voyageReq(`{"model":"ignored","input":["a","b"],"input_type":" QUERY ","dimensions":"512","encoding_format":"base64","user":"u","extra":1}`)
	call, err := (Embeddings{}).Build(context.Background(), r, nil)
	if err != nil {
		t.Fatal(err)
	}
	if call.URL != "https://api.voyageai.com/v1/embeddings" || call.Header["Authorization"] != "Bearer KEY" || call.Header["Content-Type"] != "application/json" {
		t.Fatalf("%s %v", call.URL, call.Header)
	}
	body := gjson.ParseBytes(call.Body)
	if body.Get("model").String() != "voyage-4" || body.Get("input_type").String() != "query" ||
		body.Get("encoding_format").String() != "base64" || body.Get("output_dimension").Int() != 512 {
		t.Fatalf("%s", call.Body)
	}
	for _, absent := range []string{"user", "extra"} {
		if body.Get(absent).Exists() {
			t.Errorf("%s was forwarded: %s", absent, call.Body)
		}
	}
}

func TestVoyageBuildOmitsDefaultFloatAndFixedDimension(t *testing.T) {
	call, err := (Embeddings{}).Build(context.Background(), voyageReq(`{"input":"x","encoding_format":"float","dimensions":1024}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	body := gjson.ParseBytes(call.Body)
	if body.Get("encoding_format").Exists() || body.Get("output_dimension").Int() != 1024 {
		t.Fatalf("defaults were sent: %s", call.Body)
	}
	r := voyageReq(`{"input":"x","dimensions":1024}`)
	r.WireModel = "voyage-law-2"
	call, err = (Embeddings{}).Build(context.Background(), r, nil)
	if err != nil {
		t.Fatal(err)
	}
	if gjson.GetBytes(call.Body, "output_dimension").Exists() {
		t.Fatalf("fixed model sent a dimension: %s", call.Body)
	}
	r.WireModel = "voyage-law-2"
	r.Body = []byte(`{"input":"x","dimensions":512}`)
	if _, err := (Embeddings{}).Build(context.Background(), r, nil); err == nil {
		t.Fatal("fixed model accepted 512")
	}
	call, err = (Embeddings{}).Build(context.Background(), voyageReq(`{"input":"x","dimensions":"","encoding_format":"","input_type":null}`), nil)
	if err != nil || gjson.GetBytes(call.Body, "output_dimension").Exists() || gjson.GetBytes(call.Body, "encoding_format").Exists() || gjson.GetBytes(call.Body, "input_type").Exists() {
		t.Fatalf("empty optional values were sent: %s %v", call.Body, err)
	}
}

func TestVoyageBuildValidatesInputAndOptions(t *testing.T) {
	cases := []string{
		`{"input":[]}`,
		`{"input":[1,2]}`,
		`{"input":["x"],"input_type":"search"}`,
		`{"input":"x","input_type":5}`,
		`{"input":"x","encoding_format":"binary"}`,
		`{"input":"x","dimensions":777}`,
		`{"input":"x","dimensions":"abc"}`,
	}
	for _, body := range cases {
		if _, err := (Embeddings{}).Build(context.Background(), voyageReq(body), nil); err == nil {
			t.Errorf("%s was accepted", body)
		}
	}
	big := `{"input":[` + strings.Repeat(`"x",`, 1000) + `"y"]}`
	if _, err := (Embeddings{}).Build(context.Background(), voyageReq(big), nil); err == nil {
		t.Fatal("1001 inputs were accepted")
	}
}

func TestVoyageNormalizesTotalTokensUsage(t *testing.T) {
	r := voyageReq(`{"input":"x"}`)
	out, err := (Embeddings{}).Parse(context.Background(), r, nil, 200, http.Header{"Content-Type": {"application/json"}}, []byte(`{"data":[{"embedding":[0.1]}],"usage":{"total_tokens":5}}`))
	if err != nil {
		t.Fatal(err)
	}
	if gjson.GetBytes(out.Body, "usage.prompt_tokens").Int() != 5 || !out.Usage.Known || out.Usage.Prompt != 5 {
		t.Fatalf("%s %+v", out.Body, out.Usage)
	}
	for name, answer := range map[string]string{
		"prompt present": `{"usage":{"total_tokens":5,"prompt_tokens":5}}`,
		"completion":     `{"usage":{"total_tokens":5,"completion_tokens":1}}`,
		"output tokens":  `{"usage":{"total_tokens":5,"output_tokens":1}}`,
		"input tokens":   `{"usage":{"total_tokens":5,"input_tokens":5}}`,
		"estimated":      `{"usage":{"total_tokens":5,"estimated":true}}`,
		"negative":       `{"usage":{"total_tokens":-1}}`,
		"fraction":       `{"usage":{"total_tokens":1.5}}`,
		"no usage":       `{"data":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			out, err := (Embeddings{}).Parse(context.Background(), r, nil, 200, nil, []byte(answer))
			if err != nil {
				t.Fatal(err)
			}
			if gjson.GetBytes(out.Body, "usage.prompt_tokens").Exists() != (name == "prompt present") {
				t.Fatalf("body %s", out.Body)
			}
		})
	}
	if _, err := (Embeddings{}).Parse(context.Background(), r, nil, 200, nil, []byte(`{"usage":{"total_tokens":5}}`)); err != nil {
		t.Fatal(err)
	}
}

func TestVoyageRefusesBadAnswers(t *testing.T) {
	r := voyageReq(`{"input":"x"}`)
	var pe *media.ProviderError
	if _, err := (Embeddings{}).Parse(context.Background(), r, nil, 400, nil, []byte(`{"error":"bad"}`)); !errors.As(err, &pe) || pe.Status != 400 {
		t.Fatalf("err %v", err)
	}
	if _, err := (Embeddings{}).Parse(context.Background(), r, nil, 200, nil, []byte(`not json`)); !errors.As(err, &pe) || pe.Status != http.StatusBadGateway {
		t.Fatalf("err %v", err)
	}
}
