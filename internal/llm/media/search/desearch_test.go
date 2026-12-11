package search

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/media"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

func desearchCfg() *upstream.MediaConfig {
	return &upstream.MediaConfig{
		BaseURL: "https://api.desearch.ai/web", AuthType: "apikey", AuthHeader: "authorization",
		DefaultResults: 5, MaxResults: 20, CostPerQuery: 0.001,
	}
}

func desearchBuild(t *testing.T, body string) (media.Call, error) {
	t.Helper()
	return (Desearch{}).Build(context.Background(), req("desearch", body, desearchCfg(), upstream.Entry{}), nil)
}

func TestDesearchAsksTheWebRouteWithTheKeyAsItIs(t *testing.T) {
	call, err := desearchBuild(t, `{"query":"hello world & more","max_results":5,"search_type":"web"}`)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(call.URL)
	if err != nil || u.Host != "api.desearch.ai" || u.Path != "/web" || call.Method != http.MethodGet {
		t.Fatalf("%s %s %v", call.Method, call.URL, err)
	}
	if u.Query().Get("query") != "hello world & more" {
		t.Fatalf("the query was spliced in rather than escaped: %s", call.URL)
	}
	if call.Header["Authorization"] != "KEY" {
		t.Fatalf("the key goes in Authorization with no scheme: %v", call.Header)
	}
	if call.Header["Accept"] != "application/json" || len(call.Body) != 0 {
		t.Fatalf("%v %q", call.Header, call.Body)
	}
	if u.Query().Has("start") {
		t.Errorf("no offset asked, none sent: %s", call.URL)
	}
}

func TestDesearchOffsetIsTheStartOfThePage(t *testing.T) {
	for offset, want := range map[string]string{"0": "", "1": "1", "40": "40", "100": "100"} {
		call, err := desearchBuild(t, `{"query":"q","max_results":5,"offset":`+offset+`}`)
		if err != nil {
			t.Fatalf("offset %s: %v", offset, err)
		}
		u, _ := url.Parse(call.URL)
		if got := u.Query().Get("start"); got != want {
			t.Errorf("offset %s: start %q, want %q", offset, got, want)
		}
	}
	for _, offset := range []string{"101", "5000", "10000"} {
		_, err := desearchBuild(t, `{"query":"q","max_results":5,"offset":`+offset+`}`)
		var bad *media.BadRequest
		if !errors.As(err, &bad) {
			t.Errorf("offset %s: %v, want a refusal: the provider pages to 100", offset, err)
		}
	}
}

func TestDesearchDoesNotRedirectOrEchoTheKeyInTheAddress(t *testing.T) {
	call, err := desearchBuild(t, `{"query":"q","max_results":5}`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(call.URL, "KEY") {
		t.Fatalf("the key is in the address: %s", call.URL)
	}
}

func TestDesearchReadsItsResults(t *testing.T) {
	answer := `{"data":[{"title":"A","link":"https://a.example/x","snippet":"first"},{"title":"B","link":"https://b.example/y"},{"link":"https://c.example/z","snippet":"no title"}]}`
	out, err := (Desearch{}).Parse(context.Background(), req("desearch", `{"query":"q","max_results":2}`, desearchCfg(), upstream.Entry{}), nil, 200, nil, []byte(answer))
	if err != nil {
		t.Fatal(err)
	}
	rs := gjson.GetBytes(out.Body, "results").Array()
	if len(rs) != 2 {
		t.Fatalf("%d results, want the 2 asked for: %s", len(rs), out.Body)
	}
	if rs[0].Get("title").String() != "A" || rs[0].Get("url").String() != "https://a.example/x" || rs[0].Get("snippet").String() != "first" || rs[0].Get("position").Int() != 1 {
		t.Fatalf("%s", rs[0].Raw)
	}
	if rs[1].Get("position").Int() != 2 || rs[1].Get("snippet").String() != "" {
		t.Fatalf("%s", rs[1].Raw)
	}
	if gjson.GetBytes(out.Body, "provider").String() != "desearch" || gjson.GetBytes(out.Body, "query").String() != "q" {
		t.Fatalf("%s", out.Body)
	}
	if out.Cost != 0.001 {
		t.Errorf("cost %v", out.Cost)
	}
	if gjson.GetBytes(out.Body, "metrics.total_results").Exists() && gjson.GetBytes(out.Body, "metrics.total_results").Type != gjson.Null {
		t.Errorf("the provider reports no total, so none is invented: %s", out.Body)
	}
}

func TestDesearchAnswerShapesThatAreNotResults(t *testing.T) {
	r := req("desearch", `{"query":"q","max_results":5}`, desearchCfg(), upstream.Entry{})
	for name, body := range map[string]string{"an empty list": `{"data":[]}`, "no data": `{}`, "data that is not a list": `{"data":"x"}`, "null": `null`} {
		out, err := (Desearch{}).Parse(context.Background(), r, nil, 200, nil, []byte(body))
		if err != nil || len(gjson.GetBytes(out.Body, "results").Array()) != 0 {
			t.Errorf("%s: %s %v", name, out.Body, err)
		}
	}
}

func TestDesearchRefusalsCarryNoProviderText(t *testing.T) {
	r := req("desearch", `{"query":"q","max_results":5}`, desearchCfg(), upstream.Entry{})
	for _, status := range []int{401, 403, 429, 500} {
		_, err := (Desearch{}).Parse(context.Background(), r, nil, status, nil, []byte(`{"error":"the key KEY is not valid"}`))
		var pe *media.ProviderError
		if !errors.As(err, &pe) || pe.Status != status || strings.Contains(pe.Text, "KEY") {
			t.Errorf("%d: %v", status, err)
		}
	}
}

func TestDesearchSkipsAHitWithNoAddressAndKeepsTheRanksOfTheRest(t *testing.T) {
	answer := `{"data":[{"title":"no link"},{"title":"A","link":"https://a.example/x"},{"link":""},{"title":"B","link":"https://b.example/y"}]}`
	out, err := (Desearch{}).Parse(context.Background(), req("desearch", `{"query":"q","max_results":5}`, desearchCfg(), upstream.Entry{}), nil, 200, nil, []byte(answer))
	if err != nil {
		t.Fatal(err)
	}
	rs := gjson.GetBytes(out.Body, "results").Array()
	if len(rs) != 2 || rs[0].Get("title").String() != "A" || rs[0].Get("position").Int() != 1 || rs[1].Get("title").String() != "B" || rs[1].Get("position").Int() != 2 {
		t.Fatalf("%s", out.Body)
	}
}

func TestDesearchLimitCountsTheHitsItKeeps(t *testing.T) {
	answer := `{"data":[{"link":""},{"link":"https://a.example/1"},{"link":"https://a.example/2"},{"link":"https://a.example/3"}]}`
	out, err := (Desearch{}).Parse(context.Background(), req("desearch", `{"query":"q","max_results":2}`, desearchCfg(), upstream.Entry{}), nil, 200, nil, []byte(answer))
	if err != nil || len(gjson.GetBytes(out.Body, "results").Array()) != 2 {
		t.Fatalf("%s %v", out.Body, err)
	}
}
