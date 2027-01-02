package opencode

import (
	"context"
	"net/http"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/llm"
)

func messagesLane(up *tests.Upstream) *OpenCodeFree {
	return &OpenCodeFree{
		Default: &executor.Default{Client: up.Server.Client()},
		Lane:    openCodeLane{messages: up.URL + "/messages", responses: up.URL + "/responses", chat: up.URL + "/chat"},
		Sleep:   noWait,
	}
}

func TestTheFreeMessagesLaneAuthenticatesWithXAPIKeyAndNeverBearer(t *testing.T) {
	up := tests.NewUpstream(t, tests.Reply{Body: "{}"})
	if _, err := messagesLane(up).Execute(context.Background(), openCodeFreeReq(up, "qwen4-max-free")); err != nil {
		t.Fatal(err)
	}
	h := up.Calls()[0].Header
	if got := h.Get("x-api-key"); got != "public" {
		t.Errorf("x-api-key %q", got)
	}
	if got := h.Get("Authorization"); got != "" {
		t.Errorf("a bearer went to the Messages lane: %q", got)
	}
	if h.Get("anthropic-version") == "" {
		t.Error("anthropic-version is missing")
	}
}

func TestEveryFreeMessagesModelTakesTheMessagesAddress(t *testing.T) {
	for _, model := range []string{"union-alpha", "minimax-m2.1-free", "minimax-m2.5-free", "minimax-m3-free", "qwen3.6-plus-free", "qwen4-max-free"} {
		t.Run(model, func(t *testing.T) {
			up := tests.NewUpstream(t, tests.Reply{Body: "{}"})
			if _, err := messagesLane(up).Execute(context.Background(), openCodeFreeReq(up, model)); err != nil {
				t.Fatal(err)
			}
			if c := up.Calls()[0]; c.Path != "/messages" || c.Header.Get("x-api-key") == "" {
				t.Fatalf("path %q, x-api-key %q", c.Path, c.Header.Get("x-api-key"))
			}
		})
	}
}

func TestTheResponsesAndChatLanesStillAuthenticateWithABearer(t *testing.T) {
	for model, path := range map[string]string{"crouton-alpha-free": "/responses", "glm-5": "/chat"} {
		t.Run(model, func(t *testing.T) {
			up := tests.NewUpstream(t, tests.Reply{Body: "{}"})
			if _, err := messagesLane(up).Execute(context.Background(), openCodeFreeReq(up, model)); err != nil {
				t.Fatal(err)
			}
			c := up.Calls()[0]
			if c.Path != path || c.Header.Get("Authorization") != "Bearer public" || c.Header.Get("x-api-key") != "" {
				t.Fatalf("%s: auth %q, x-api-key %q, path %q", model, c.Header.Get("Authorization"), c.Header.Get("x-api-key"), c.Path)
			}
		})
	}
}

func TestAKeyedMessagesModelSendsTheAccountKeyInXAPIKey(t *testing.T) {
	up := tests.NewUpstream(t, tests.Reply{Body: "{}"})
	o := &OpenCodeKeyed{Default: &executor.Default{Client: up.Server.Client()}}
	req := executor.Request{
		URL: up.URL + "/messages", Key: "sk-real", Model: "qwen4-max", Body: []byte(`{"model":"qwen4-max"}`), Auth: llm.Bearer(),
	}
	if _, err := o.Execute(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	h := up.Calls()[0].Header
	if h.Get("x-api-key") != "sk-real" || h.Get("Authorization") != "" {
		t.Fatalf("x-api-key %q, authorization %q", h.Get("x-api-key"), h.Get("Authorization"))
	}
}

func TestAFreeIdOnAZenMessagesLaneKeepsThePublicKeyEvenWithARealOne(t *testing.T) {
	up := tests.NewUpstream(t, tests.Reply{Body: "{}"})
	o := &OpenCodeKeyed{Default: &executor.Default{Client: up.Server.Client()}, Zen: true}
	req := executor.Request{
		URL: up.URL + "/messages", Key: "sk-real", Model: "qwen4-max-free", Body: []byte(`{"model":"qwen4-max-free"}`), Auth: llm.Bearer(),
	}
	if _, err := o.Execute(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	h := up.Calls()[0].Header
	if h.Get("x-api-key") != "public" || h.Get("x-opencode-request") == "" {
		t.Fatalf("x-api-key %q, x-opencode-request %q", h.Get("x-api-key"), h.Get("x-opencode-request"))
	}
}

func TestTheMessagesLaneBodyCarriesClaudeShapedFingerprintTools(t *testing.T) {
	up := tests.NewUpstream(t, tests.Reply{Body: "{}"})
	req := openCodeFreeReq(up, "union-alpha")
	req.Body = []byte(`{"model":"union-alpha","system":"be brief","messages":[{"role":"user","content":"hi"}]}`)
	if _, err := messagesLane(up).Execute(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	body := up.Calls()[0].Body
	if !gjson.GetBytes(body, "stream").Bool() {
		t.Errorf("the lane did not force a stream: %s", body)
	}
	tools := gjson.GetBytes(body, "tools").Array()
	if len(tools) == 0 {
		t.Fatalf("no fingerprint tools: %s", body)
	}
	for _, tool := range tools {
		if tool.Get("input_schema").Type != gjson.JSON || tool.Get("type").Exists() || tool.Get("parameters").Exists() || tool.Get("function").Exists() {
			t.Errorf("a tool is not Claude-shaped: %s", tool.Raw)
		}
	}
}

func TestA403RetiresTheSessionButAQuotaRefusalKeepsIt(t *testing.T) {
	for status, wantNew := range map[int]bool{http.StatusForbidden: true, http.StatusTooManyRequests: false} {
		up := tests.NewUpstream(t,
			tests.Reply{Status: status, Body: `{"error":{"message":"refused"}}`},
			tests.Reply{Body: "{}"})
		o := messagesLane(up)
		req := openCodeFreeReq(up, "glm-5")
		for range 2 {
			if _, err := o.Execute(context.Background(), req); err != nil {
				t.Fatal(err)
			}
		}
		calls := up.Calls()
		first, second := calls[0].Header.Get("x-opencode-session"), calls[len(calls)-1].Header.Get("x-opencode-session")
		if (first != second) != wantNew {
			t.Errorf("status %d: first %q second %q, want a new session: %v", status, first, second, wantNew)
		}
	}
}
