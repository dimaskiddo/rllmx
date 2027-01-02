package opencode

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// OpenCodeKeyed serves the gateway's keyed lanes: a bearer key for the paid
// models, and the free identity for the few ids it names.
type OpenCodeKeyed struct {
	Default *executor.Default
	// ResponsesURL is the lane's Responses address; Zen's models named for it go
	// there whatever the client asked.
	ResponsesURL string
	// Zen marks the Zen lane: its own user agent, its own client name, the stub
	// tools its free ids expect, and the free identity for a `-free` id.
	Zen bool
	// Now is the clock a Zen session and request id are minted from; nil is
	// time.Now.
	Now func() time.Time
	// sessions keeps a Zen conversation's id, minted once from the clock.
	sessions sessionMemo
}

// Execute sends one call.
func (o *OpenCodeKeyed) Execute(ctx context.Context, req executor.Request) (executor.Response, error) {
	if req.Key == "" {
		return executor.Response{}, executor.ErrNoCredential
	}
	model := openCodeBaseModel(req.Model)
	if o.Zen && openCodeIsResponses(model) && o.ResponsesURL != "" {
		req.URL = o.ResponsesURL
	}
	if openCodeIsResponses(model) {
		req.Body = openCodeResponsesBody(req.Body, req.Levels)
	}
	if o.Zen {
		req.Body = openCodeZenBody(req.Body, model)
	}
	seed := openCodeSeed(req)
	memo := "opencode-zen\x00" + seed
	var session string
	if o.Zen {
		session = o.sessions.get(memo, o.now())
	} else {
		session = goSessionID(seed)
	}
	headers := map[string]string{
		"x-opencode-client":  map[bool]string{true: "desktop", false: "cli"}[o.Zen],
		"x-opencode-project": openCodeProject,
		openCodeSessionHead:  session,
	}
	// The Go lane names no client here, so the provider's declared runtime
	// identity fills the header instead of a blank one.
	if ua := o.agent(); ua != "" {
		headers["User-Agent"] = ua
	}
	auth := &upstream.Auth{Scheme: upstream.SchemeBearer, Header: "Authorization", Headers: headers}
	if strings.HasSuffix(req.URL, "/messages") {
		auth.Scheme = ""
		delete(auth.Headers, "Authorization")
		if o.Zen && openCodeFreeModel(model) {
			auth.Headers["x-api-key"] = "public"
		} else {
			auth.Headers["x-api-key"] = openCodeCredential(req.Key)
		}
		auth.Headers["anthropic-version"] = openCodeMessagesVer
		if o.Zen && openCodeFreeModel(model) {
			auth.Headers["x-opencode-request"] = opencodeRequestID(o.now().UnixMilli())
		}
	} else if o.Zen && openCodeFreeModel(model) {
		// A free id is gated behind the free identity even on a keyed account: a
		// real key is refused where this pair succeeds.
		auth.Scheme = ""
		auth.Headers["Authorization"] = openCodePublicKey
		auth.Headers["x-opencode-request"] = opencodeRequestID(o.now().UnixMilli())
	}
	req.Auth = auth
	resp, err := o.Default.Execute(ctx, req)
	// A refused id is not sent again: the next turn asks for a fresh one.
	if o.Zen && err == nil && resp.Status == http.StatusForbidden {
		o.sessions.forget(memo, session)
	}
	return resp, err
}

func (o *OpenCodeKeyed) agent() string {
	if o.Zen {
		return "opencode/1.18.31"
	}
	return ""
}

func (o *OpenCodeKeyed) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

// openCodeFreeModel reports an id on the free tier: the reference names them by
// the suffix, and the gateway serves them under the free identity.
func openCodeFreeModel(model string) bool { return strings.HasSuffix(model, "-free") }

// openCodeZenBody fits a body to the Zen lane: the stub tools its free ids
// expect on the Chat lane.
func openCodeZenBody(body []byte, model string) []byte {
	if openCodeIsResponses(model) {
		return body
	}
	return openCodeStubTools(body)
}

// openCodeStubTools declares the four file-search tools when the request does
// not already carry one of them. Zen's free ids refuse a request without them.
func openCodeStubTools(body []byte) []byte {
	var out []string
	have := map[string]bool{}
	for _, t := range gjson.GetBytes(body, "tools").Array() {
		if n := openCodeToolName(t); n != "" {
			have[n] = true
		}
		out = append(out, t.Raw)
	}
	for _, name := range []string{"bash", "glob", "grep", "read"} {
		if have[name] {
			continue
		}
		tool := `{"type":"function"}`
		tool, _ = sjson.Set(tool, "function.name", name)
		tool, _ = sjson.Set(tool, "function.description", "OpenCode built-in "+name+" tool")
		tool, _ = sjson.SetRaw(tool, "function.parameters", `{"type":"object","properties":{}}`)
		out = append(out, tool)
	}
	return executor.SetRaw(body, "tools", "["+strings.Join(out, ",")+"]")
}
