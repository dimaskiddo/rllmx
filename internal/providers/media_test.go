package providers

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/network"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
)

// The SearXNG instance answers with an empty upstream list, because its own
// host is permitted for the media calls. The web fetch client and the provider
// list still refuse it.
func TestTheSearxngHostIsReachableWithoutAnAllowEntry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	timeout := 2 * time.Second
	h := &HTTP{
		Upstream: &settings.Upstream{ConnectTimeout: timeout},
		Media:    &settings.Media{SearxngURL: srv.URL + "/search"},
	}

	media := network.NewClient(network.Options{ConnectTimeout: timeout, Allow: mediaAllow(h)})
	resp, err := media.Get(srv.URL + "/search?q=go")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("%v %v", resp, err)
	}
	_ = resp.Body.Close()

	for name, allow := range map[string]*network.Allow{"fetch": nil, "providers": h.Upstream.Allow} {
		c := network.NewClient(network.Options{ConnectTimeout: timeout, Allow: allow})
		if _, err := c.Get(srv.URL + "/search"); !errors.Is(err, network.ErrBlocked) {
			t.Fatalf("%s client reached the instance with no entry: %v", name, err)
		}
	}
}

// The media adapters read the live agent versions from the pipeline's deps, and
// a nil store silently pins them to the build floor, so the deps must name it.
func TestTheMediaPipelineIsWiredWithTheLiveAgentVersions(t *testing.T) {
	src, err := os.ReadFile("media.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "Agents:      h.Agents,") {
		t.Fatal("buildMedia leaves gatewaymedia.Deps.Agents unset")
	}
}
