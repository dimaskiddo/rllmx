package http

import (
	"encoding/json"
	nethttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"

	contractshttp "github.com/goravel/framework/contracts/http"
	goravelgin "github.com/goravel/gin"

	"rllmx/tests"
)

type checkBody struct {
	Alpha string `json:"alpha"`
	Zulu  string `json:"zulu"`
}

var checkRules = map[string]any{
	"alpha": "bail|required|string|max_bytes:8",
	"zulu":  "bail|required|string|max_bytes:8",
}

// checkRoute mounts a handler that decodes checkBody and runs Check over it.
func checkRoute(t *testing.T) *goravelgin.Route {
	t.Helper()
	r := tests.NewRoute(t)
	r.SetGlobalMiddleware(nil)
	r.Post("/api/check", func(ctx contractshttp.Context) contractshttp.Response {
		var body checkBody
		if err := json.NewDecoder(ctx.Request().Origin().Body).Decode(&body); err != nil {
			return ctx.Response().String(400, "decode")
		}
		if !Check(ctx, &body, checkRules, map[string]string{"alpha": "first value"}) {
			return nil
		}
		return ctx.Response().String(200, "ok")
	})
	return r
}

func postCheck(t *testing.T, r *goravelgin.Route, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(nethttp.MethodPost, "/api/check", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestCheckNamesTheFirstFieldInOrder(t *testing.T) {
	rec := postCheck(t, checkRoute(t), `{"alpha":"","zulu":""}`)
	if rec.Code != 400 {
		t.Fatalf("status %d", rec.Code)
	}
	if got, want := rec.Body.String(), `{"error":"The first value field is required."}`; got != want {
		t.Fatalf("body %s, want %s", got, want)
	}
}

func TestCheckAnswersInTheDashboardShape(t *testing.T) {
	rec := postCheck(t, checkRoute(t), `{"alpha":"`+strings.Repeat("x", 9)+`","zulu":"ok"}`)
	if rec.Code != 400 {
		t.Fatalf("status %d", rec.Code)
	}
	var out map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["error"] != "The first value field is too long." {
		t.Fatalf("%v", out)
	}
}

func TestCheckLetsAValidBodyThrough(t *testing.T) {
	rec := postCheck(t, checkRoute(t), `{"alpha":"a","zulu":"z"}`)
	if rec.Code != 200 || rec.Body.String() != "ok" {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

func TestCheckAnswers500ForARuleTheEngineDoesNotKnow(t *testing.T) {
	r := tests.NewRoute(t)
	r.SetGlobalMiddleware(nil)
	r.Post("/api/check", func(ctx contractshttp.Context) contractshttp.Response {
		if !Check(ctx, &checkBody{}, map[string]any{"alpha": "bail|no_such_rule"}, nil) {
			return nil
		}
		return ctx.Response().String(200, "ok")
	})
	if rec := postCheck(t, r, `{}`); rec.Code != 500 {
		t.Fatalf("a defect in a rule string answered %d, want 500: %s", rec.Code, rec.Body.String())
	}
}
