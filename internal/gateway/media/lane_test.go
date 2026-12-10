package media_test

import (
	"context"
	"net/http"
	"testing"
	"testing/fstest"
	"time"

	"github.com/dimaskiddo/rllmx/internal/gateway/account"
	gatewaymedia "github.com/dimaskiddo/rllmx/internal/gateway/media"
	"github.com/dimaskiddo/rllmx/internal/llm/media"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/network"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/store"
	"github.com/dimaskiddo/rllmx/tests/usage"
)

// laneClient is a client that says which lane it belongs to.
type laneClient struct{ name string }

func (c laneClient) Do(context.Context, string, string, map[string]string, []byte) (int, http.Header, []byte, error) {
	return 200, http.Header{}, []byte(`{}`), nil
}

// laneAdapter records the client its Build and its Parse were handed.
type laneAdapter struct{ built, parsed *string }

func (laneAdapter) Kind() string { return upstream.KindImage }
func (a laneAdapter) Build(_ context.Context, _ media.Request, c media.Client) (media.Call, error) {
	*a.built = c.(laneClient).name
	return media.Call{Method: http.MethodPost, URL: "https://x.example/i", Body: []byte(`{}`)}, nil
}
func (a laneAdapter) Parse(_ context.Context, _ media.Request, c media.Client, _ int, _ http.Header, _ []byte) (media.Response, error) {
	*a.parsed = c.(laneClient).name
	return media.Response{Status: 200, Header: map[string]string{"Content-Type": "application/json"}, Body: []byte(`{"created":1,"data":[{"b64_json":"iVBORw0KGgo="}]}`)}, nil
}

func laneEntry(profile string) string {
	tls := ""
	if profile != "" {
		tls = `"tlsProfile":"` + profile + `",`
	}
	return `{"id":"edge","category":"apikey",` + tls + `"display":{"name":"E"},
"media":{"serviceKinds":["image"],"imageConfig":{"baseUrl":"https://x.example/i","authType":"apikey","authHeader":"bearer","models":[{"id":"edge-img"}]}}}`
}

func laneRun(t *testing.T, profile string, browser map[network.Profile]media.Client) (built, parsed string) {
	t.Helper()
	reg, err := upstream.Load(fstest.MapFS{"data/edge.json": {Data: []byte(laneEntry(profile))}}, "data")
	if err != nil {
		t.Fatal(err)
	}
	st := store.Migrated(t)
	if _, err := st.Connections().Create(context.Background(), repository.ConnInput{
		Provider: "edge", AuthType: "apikey", Name: "one", Fields: map[string]string{"apiKey": `"KEY"`},
	}, nil); err != nil {
		t.Fatal(err)
	}
	p := gatewaymedia.New(gatewaymedia.Deps{
		Registry: reg, Adapters: table{"edge": laneAdapter{&built, &parsed}},
		Client: laneClient{"plain"}, Browser: browser,
		Selector: account.NewSelector(account.SelectorOptions{Conns: st.Connections(), Settings: st.Settings()}),
		Reporter: account.NewReporter(st.Connections(), &tests.Log{}, nil),
		Usage:    &usage.Sink{}, Now: time.Now,
	})
	out := p.Images(context.Background(), gatewaymedia.Input{Path: "/v1/images/generations", Body: []byte(`{"model":"edge-img","prompt":"p"}`)})
	if out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	return built, parsed
}

func TestAProfiledMediaLaneUsesItsBrowserClientForTheCallAndTheFollowUp(t *testing.T) {
	browser := map[network.Profile]media.Client{network.ProfileChromeAuto: laneClient{"chrome"}}
	built, parsed := laneRun(t, "chrome_auto", browser)
	if built != "chrome" || parsed != "chrome" {
		t.Fatalf("Build got the %s client and Parse the %s one, want the profiled client for both", built, parsed)
	}
}

func TestAMediaLaneWithNoUsableProfileUsesThePlainClient(t *testing.T) {
	browser := map[network.Profile]media.Client{network.ProfileChromeAuto: laneClient{"chrome"}}
	for _, profile := range []string{"", "none", "edge_auto"} {
		built, parsed := laneRun(t, profile, browser)
		if built != "plain" || parsed != "plain" {
			t.Errorf("%q: Build got the %s client and Parse the %s one, want the plain one", profile, built, parsed)
		}
	}
	if built, parsed := laneRun(t, "chrome_auto", nil); built != "plain" || parsed != "plain" {
		t.Errorf("with fingerprinting off: %s and %s, want the plain client", built, parsed)
	}
}
