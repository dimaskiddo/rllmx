package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestInitNeedsSetupOnlyForAnEmptyStore(t *testing.T) {
	for _, tc := range []struct {
		name  string
		count func(context.Context) (int64, error)
		want  string
	}{
		{name: "empty", count: func(context.Context) (int64, error) { return 0, nil }, want: `"needsSetup":true`},
		{name: "configured", count: func(context.Context) (int64, error) { return 2, nil }, want: `"needsSetup":false`},
		{name: "unreadable", count: func(context.Context) (int64, error) { return 0, errors.New("closed") }, want: `"needsSetup":false`},
		{name: "no counter", count: nil, want: `"needsSetup":false`},
	} {
		rec := serve(t, "/api/init", NewInit(tc.count).Index, http.MethodGet)
		body := strings.TrimSpace(rec.Body.String())
		if rec.Code != 200 || !strings.Contains(body, `"initialized":true`) || !strings.Contains(body, tc.want) {
			t.Errorf("%s: %d %q", tc.name, rec.Code, body)
		}
	}
}
