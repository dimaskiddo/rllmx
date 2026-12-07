package fetch

import (
	"cmp"
	"context"
	"net/http"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/media"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
)

// Firecrawl reads a page through Firecrawl's scrape API.
type Firecrawl struct{}

// Kind is the service it serves.
func (Firecrawl) Kind() string { return upstream.KindFetch }

// Build makes the scrape call. The v2 scrape reads markdown or html; plain text
// is not a format it takes, so it is refused here rather than upstream.
func (Firecrawl) Build(_ context.Context, r media.Request, _ media.Client) (media.Call, error) {
	if format(r) == "text" {
		return media.Call{}, media.BadRequestf("firecrawl cannot return plain text; ask for markdown or html")
	}
	raw, err := codec.Marshal(map[string]any{"url": target(r), "formats": []string{format(r)}})
	if err != nil {
		return media.Call{}, media.BadRequestf("the request cannot be built")
	}
	h := media.Headers(r, nil)
	h["Content-Type"] = "application/json"
	return media.Call{Method: http.MethodPost, URL: address(r, "https://api.firecrawl.dev/v2/scrape"), Header: h, Body: raw}, nil
}

// Parse reads what Firecrawl extracted.
func (Firecrawl) Parse(_ context.Context, r media.Request, _ media.Client, status int, _ http.Header, raw []byte) (media.Response, error) {
	if status < 200 || status > 299 {
		return media.Response{}, refused(status)
	}
	data := gjson.GetBytes(raw, "data")
	text := cmp.Or(data.Get("markdown").String(), data.Get("html").String())
	return reply("firecrawl", target(r), format(r), data.Get("metadata.title").String(), text, nil, limit(r), cost(r))
}
