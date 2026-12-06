package system_test

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/command/system"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/cli"
)

func settingsFor(t *testing.T, srv *httptest.Server) func() (*settings.Server, error) {
	t.Helper()
	host, portText, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portText)
	return func() (*settings.Server, error) {
		m := tests.ServerValues()
		m["http.host"], m["http.port"] = host, port
		return settings.LoadServer(tests.Config{Values: m}.Env())
	}
}

func TestHealthSucceedsOnAHealthyServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/health" {
			w.WriteHeader(404)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()
	c := &cli.Console{}
	if err := (&system.Health{Settings: settingsFor(t, srv)}).Run(c); err != nil {
		t.Fatalf("a healthy server: %v", err)
	}
	if c.Output() == "" {
		t.Fatal("nothing was printed")
	}
}

func TestHealthFailsOnAnUnhealthyServer(t *testing.T) {
	for _, body := range []string{`{"ok":false}`, `not json`, ``} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, body) }))
		err := (&system.Health{Settings: settingsFor(t, srv)}).Run(&cli.Console{})
		srv.Close()
		if err == nil {
			t.Errorf("body %q counted as healthy", body)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer srv.Close()
	if err := (&system.Health{Settings: settingsFor(t, srv)}).Run(&cli.Console{}); err == nil {
		t.Fatal("a 503 counted as healthy")
	}
}

func TestHealthFailsWhenNothingListens(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	load := settingsFor(t, srv)
	srv.Close()
	if err := (&system.Health{Settings: load}).Run(&cli.Console{}); err == nil {
		t.Fatal("a closed port counted as healthy")
	}
}

func TestHealthFailsOnInvalidSettings(t *testing.T) {
	bad := func() (*settings.Server, error) {
		m := tests.ServerValues()
		m["http.port"] = "0"
		return settings.LoadServer(tests.Config{Values: m}.Env())
	}
	err := (&system.Health{Settings: bad}).Run(&cli.Console{})
	if err == nil || !strings.Contains(err.Error(), "APP_PORT") {
		t.Fatalf("error = %v", err)
	}
}
