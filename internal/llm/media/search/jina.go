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

// Jina searches through Jina's reader search endpoint.
type Jina struct{}

// Kind is the service it serves.
func (Jina) Kind() string { return upstream.KindSearch }

// jinaLimit is the requested result count, or 5 when it is missing or over 20.
func jinaLimit(r media.Request) int {
	if n := count(r, "max_results"); n > 0 && n <= 20 {
		return n
	}
	return 5
}

// Build makes the search call. The no-content header skips page bodies; the
// domain filter sends only its includes, because the endpoint takes sites to
// search, not sites to skip.
func (Jina) Build(_ context.Context, r media.Request, _ media.Client) (media.Call, error) {
	limit := jinaLimit(r)
	includes, _ := domainFilter(r)
	q := url.Values{"num": {strconv.Itoa(limit)}}
	for _, d := range includes {
		q.Add("site", d)
	}
	if field(r, "search_type") == "news" {
		q.Set("type", "news")
	}
	if v := field(r, "country"); v != "" {
		q.Set("gl", v)
	}
	if v := field(r, "language"); v != "" {
		q.Set("hl", v)
	}
	h := headers(r, nil)
	h["Accept"] = "application/json"
	h["X-Respond-With"] = "no-content"
	target := base(r, "https://s.jina.ai") + "/" + url.PathEscape(field(r, "query")) + "?" + q.Encode()
	return call(http.MethodGet, target, h, nil)
}

// Parse reads what Jina answered: hits without an address are dropped.
func (Jina) Parse(_ context.Context, r media.Request, _ media.Client, status int, _ http.Header, raw []byte) (media.Response, error) {
	if status < 200 || status > 299 {
		return media.Response{}, refused(status)
	}
	limit := jinaLimit(r)
	out := []result{}
	for _, v := range gjson.GetBytes(raw, "data").Array() {
		link := v.Get("url").String()
		if link == "" {
			continue
		}
		if len(out) >= limit {
			break
		}
		out = append(out, item("jina-reader", len(out)+1, v.Get("title").String(), link).
			withSnippet(v.Get("description").String()).
			withPublished(v.Get("date").String()))
	}
	total := len(out)
	return reply("jina-reader", field(r, "query"), out, nil, usage{QueriesUsed: 1, SearchCost: cost(r)}, &total, nil)
}
