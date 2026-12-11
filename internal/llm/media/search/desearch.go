package search

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/media"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// desearchMaxStart is the furthest result the provider pages to.
const desearchMaxStart = 100

// Desearch searches the web through Desearch, which takes the key as it is in the
// Authorization header and pages by the result it starts at.
type Desearch struct{}

// Kind is the service it serves.
func (Desearch) Kind() string { return upstream.KindSearch }

// Build makes the search call.
func (Desearch) Build(_ context.Context, r media.Request, _ media.Client) (media.Call, error) {
	q := url.Values{"query": {field(r, "query")}}
	if offset := count(r, "offset"); offset > desearchMaxStart {
		return media.Call{}, media.BadRequestf("the provider pages to result 100")
	} else if offset > 0 {
		q.Set("start", strconv.Itoa(offset))
	}
	return call(http.MethodGet, base(r, "https://api.desearch.ai/web")+"?"+q.Encode(), headers(r, nil), nil)
}

// Parse reads what Desearch answered. It reports no total, so none is made up.
func (Desearch) Parse(_ context.Context, r media.Request, _ media.Client, status int, _ http.Header, raw []byte) (media.Response, error) {
	if status < 200 || status > 299 {
		return media.Response{}, refused(status)
	}
	limit := count(r, "max_results")
	out := []result{}
	// A hit with no address is nothing a client can open, and a scalar where the
	// list should be is one element with no address, so neither makes a result.
	for _, v := range gjson.GetBytes(raw, "data").Array() {
		if len(out) >= limit {
			break
		}
		if link := v.Get("link").String(); link != "" {
			out = append(out, item("desearch", len(out)+1, v.Get("title").String(), link).withSnippet(v.Get("snippet").String()))
		}
	}
	return reply("desearch", field(r, "query"), out, nil, usage{QueriesUsed: 1, SearchCost: cost(r)}, nil, nil)
}
