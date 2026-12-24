package pipeline

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/gateway/account"
	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/internal/llm/executor/mux"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// accountField reads one text field of an account's provider specific data.
func accountField(conn repository.Connection) func(string) string {
	psd, _ := conn.Doc().GetRaw("providerSpecificData")
	email, _ := conn.Doc().GetString("email")
	return func(name string) string {
		if v := gjson.Get(psd, name).String(); v != "" {
			return v
		}
		switch name {
		case "email":
			return email
		case "connectionId":
			return conn.ID
		case "projectId":
			p, _ := conn.Doc().GetString("projectId")
			return p
		}
		return ""
	}
}

func credential(conn repository.Connection) string {
	d := conn.Doc()
	if k, _ := d.GetString("apiKey"); k != "" {
		return k
	}
	k, _ := d.GetString("accessToken")
	return k
}

// antigravityID is the provider the quota gate serves.
const antigravityID = "antigravity"

// try runs the request on one account. It returns either the final answer or
// the failure to report; the answer may itself be an error that is not the
// account's fault.
func (c *call) try(ctx context.Context, conn repository.Connection) (Output, *accountFail) {
	conn, err := c.ready(ctx, conn)
	if err != nil {
		return Output{}, &accountFail{expired: true}
	}
	c.attemptStart = c.p.d.Now()
	if !c.upStream {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.p.d.BodyTimeout)
		defer cancel()
	}
	key, fail := c.keyFor(ctx, conn)
	if fail != nil {
		return Output{}, fail
	}
	conn, fail = c.withProject(ctx, conn, key)
	if fail != nil {
		return Output{}, fail
	}
	resp, err := c.send(ctx, conn, key)
	if err != nil {
		return c.executeFailed(ctx, err)
	}
	if c.retryable(conn, resp.Status) {
		first := executor.ReadError(resp.Status, resp.Body)
		_ = resp.Body.Close()
		if account.Refusal(first.Status, first.Message) {
			// A policy block says nothing of the token, and a renewed one would
			// send the same refused prompt a second time.
			return Output{}, &accountFail{status: first.Status, text: first.Message, resetAt: first.ResetAt}
		}
		fresh, newKey, rerr := c.renew(ctx, conn, key)
		switch {
		case errors.Is(rerr, oauth.ErrExpired):
			return Output{}, &accountFail{expired: true}
		case rerr != nil:
			c.logRefresh(rerr)
			return Output{}, &accountFail{status: first.Status, text: first.Message, resetAt: first.ResetAt}
		}
		if resp, err = c.send(ctx, fresh, newKey); err != nil {
			return c.executeFailed(ctx, err)
		}
	}
	c.row.TTFBMs = c.p.d.Now().Sub(c.attemptStart).Milliseconds()
	if resp.Status >= http.StatusBadRequest {
		e := executor.ReadErrorHeaders(resp.Status, resp.Header, resp.Body)
		_ = resp.Body.Close()
		// A thinking block the router restored may be the very thing Anthropic
		// refused: the client sent no signature, so it is sent once more without it.
		if c.withoutRestoredThinking(e) {
			resp, err = c.send(ctx, conn, key)
			if err != nil {
				return c.executeFailed(ctx, err)
			}
			if resp.Status < http.StatusBadRequest {
				return c.respond(ctx, resp)
			}
			e = executor.ReadErrorHeaders(resp.Status, resp.Header, resp.Body)
			_ = resp.Body.Close()
		}
		fail := &accountFail{status: e.Status, text: e.Message, resetAt: e.ResetAt, via: c.passedOn(e, resp.Header)}
		if c.claudeLogin(conn) {
			scope, reset := account.ClaudeVerdict(e.Status, resp.Header, c.p.d.Now())
			fail.scope = scope
			if scope == account.ScopeQuota && !reset.IsZero() {
				fail.resetAt = reset
			}
		}
		c.gate(ctx, conn, key, fail)
		return Output{}, fail
	}
	return c.respond(ctx, resp)
}

// passedOn is the upstream's own error answer, kept for a Claude client in native
// scope to read as sent. Only a JSON object qualifies: a page from a proxy in
// front of the upstream is never passed on, and a 401 or 403 stays the router's
// 502 so the client does not discard a good router key.
func (c *call) passedOn(e executor.UpstreamError, h http.Header) *upstreamAnswer {
	if !c.nativeScope() || e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden || !translate.ValidObject(e.Raw) {
		return nil
	}
	return &upstreamAnswer{status: e.Status, header: c.answerHeaders(h), body: e.Raw}
}

// hold is the selector's view of the quota gate: an account it knows is spent
// for the model is skipped until the gate's time. Only Antigravity has a gate.
// The provider and model are named by the caller, because the pick can come
// before the destination is set.
func (c *call) hold(provider, model string) func(string) (time.Time, bool) {
	if c.p.d.Quota == nil || provider != antigravityID {
		return nil
	}
	return func(id string) (time.Time, bool) { return c.p.d.Quota.Skip(id, model) }
}

// gate asks the quota gate about an Antigravity refusal that means "out of
// quota" (409 or 429). When the gate has an exact time for the account and model,
// the failure is marked gated, so the account is passed over until then without
// a stored lock; otherwise the common rules, with the provider's own hint, apply.
func (c *call) gate(ctx context.Context, conn repository.Connection, access string, fail *accountFail) {
	if c.p.d.Quota == nil || c.dest.provider != antigravityID {
		return
	}
	if fail.status != http.StatusTooManyRequests && fail.status != http.StatusConflict {
		return
	}
	if until, ok := c.p.d.Quota.Refused(ctx, conn.ID, access, c.dest.model); ok {
		fail.gated, fail.resetAt = true, until
	}
}

// withProject gives a Cloud Code account its project before a request goes out.
// The project is stored with the account the first time it is found, so this is
// a lookup only for an account that has none. An account whose project cannot be
// found fails here, with nothing sent.
func (c *call) withProject(ctx context.Context, conn repository.Connection, access string) (repository.Connection, *accountFail) {
	if e := c.dest.entry.Executor; e != upstream.ExecutorGeminiCLI && e != upstream.ExecutorAntigravity {
		return conn, nil
	}
	if p, _ := conn.Doc().GetString("projectId"); p != "" {
		return conn, nil
	}
	if c.p.d.Projects == nil {
		return conn, &accountFail{status: http.StatusUnauthorized, class: "auth", text: "the account has no project"}
	}
	project, err := c.p.d.Projects.Project(ctx, conn, access)
	switch {
	case ctx.Err() != nil:
		return conn, &accountFail{status: http.StatusGatewayTimeout, class: "timeout", text: "The upstream did not answer in time"}
	case oauth.ClassOf(err) == oauth.ClassTransport:
		return conn, &accountFail{status: http.StatusBadGateway, class: "network", text: "The upstream could not be reached"}
	case err != nil:
		return conn, &accountFail{status: http.StatusUnauthorized, class: "auth", text: "the account has no project"}
	}
	conn.Data = withTopLevel(conn.Data, "projectId", project)
	return conn, nil
}

// withTopLevel returns a connection's data text with one string key set.
func withTopLevel(data, key, value string) string {
	out, err := sjson.Set(data, key, value)
	if err != nil {
		return data
	}
	return out
}

// renamed records the tool names a call had to change, so an answer carries the
// caller's own back. A disguise's map wins: it was built for the client already.
func (c *call) renamed(p sent) func(map[string]string) {
	return func(names map[string]string) {
		if p.cloaked {
			return
		}
		c.tctx.ToolName = func(n string) string {
			if back, ok := names[n]; ok {
				return back
			}
			return n
		}
		c.cloakedNames = names
	}
}

// send makes one upstream call on a connection. The disguise is rebuilt for
// each call, so a retry on the next account never inherits another account's
// names.
func (c *call) send(ctx context.Context, conn repository.Connection, key string) (executor.Response, error) {
	c.forgetHeard()
	if c.p.d.Replay != nil && c.dest.format == translate.FormatKiro {
		c.tctx.Replay = NewReplay(c.p.d.Replay, c.in.Caller.ID, conn.ID)
	}
	// A Kiro or CommandCode body carries the conversation id, which is bound to
	// the account, so that body is written per attempt; every other format keeps
	// the one body written before the account was known.
	if c.dest.format == translate.FormatKiro || c.dest.format == translate.FormatCommandCode {
		c.tctx.Session = c.p.d.Sessions.Bound(c.session(conn), conn.ID)
		if codec, ok := translate.Lookup(c.dest.format); ok {
			rebuild, err := c.writeBody(c.dest, codec)
			if err != nil {
				return executor.Response{}, fmt.Errorf("pipeline: write the body for the account: %w", err)
			}
			c.body = rebuild
		}
	}
	// Anthropic binds a signed thinking block to the account it was issued to, so
	// a request that holds restorable turns is written again for this account.
	if !c.native {
		if err := c.restoreThinking(conn); err != nil {
			return executor.Response{}, fmt.Errorf("pipeline: write the body for the account: %w", err)
		}
	}
	p := c.prepare(ctx, conn)
	c.tctx.ToolName = nil
	if p.cloaked {
		names := p.names
		c.tctx.ToolName = func(n string) string { return translate.Uncloak(n, names, true) }
	}
	c.cloakedNames = p.names
	if p.session != "" {
		c.tctx.Session = p.session
	}
	req := executor.Request{
		URL: p.url, Body: p.body, Stream: c.upStream, Entry: c.dest.entry,
		Key: key, Auth: p.auth, Model: c.dest.model, Account: accountField(conn),
		Session: p.session, Compact: strings.HasSuffix(c.in.Path, "/compact"), MoreAccounts: c.moreAccounts,
		Renamed: c.renamed(p), Timeout: c.dest.entry.Transport.Timeout(), Buffered: !c.clientStream,
	}
	req.Spec, _ = c.p.d.Registry.Model(c.dest.provider, c.dest.model)
	cp := c.p.d.Caps.For(c.dest.provider, c.dest.model)
	req.LongDecode, req.NonStreamingHopTokens = cp.LongDecode, cp.NonStreamingHopTokens
	switch c.dest.entry.Executor {
	case upstream.ExecutorCodex:
		req.Levels = c.p.d.Caps.Levels(c.dest.provider, c.dest.model, req.Spec.Levels)
	case upstream.ExecutorGrokCLI:
		req.Levels = req.Spec.Levels
	}
	var overrides map[string]string
	if c.p.d.Overrides != nil {
		overrides = c.p.d.Overrides.Headers(ctx, c.dest.provider)
	}
	if len(c.rules.Headers) > 0 {
		authHeader := ""
		if p.auth != nil {
			authHeader = p.auth.Header
		}
		overrides = applyRuleHeaders(overrides, c.rules.Headers, authHeader)
	}
	req.Overrides = overrides
	ctx, sp := c.span(ctx, "upstream", Attr{attrProvider, c.dest.provider}, Attr{attrModel, c.dest.model}, Attr{attrUpstreamFmt, c.dest.format})
	if c.p.d.TracePropagate && c.p.d.Tracer != nil && !p.cloaked {
		req.Trace = http.Header{}
		c.p.d.Tracer.Inject(ctx, req.Trace)
	}
	resp, err := c.p.d.Executor.Execute(ctx, req)
	if err != nil {
		sp.Fail(executeClass(ctx, err))
	} else {
		sp.Set(Attr{attrStatusClass, statusClass(resp.Status)})
		if resp.Status >= http.StatusInternalServerError {
			sp.Fail(statusClass(resp.Status))
		}
	}
	sp.End()
	return resp, err
}

// executeClass names why an upstream call returned an error, for the span and
// the usage row alike.
func executeClass(ctx context.Context, err error) string {
	switch {
	case errors.Is(err, executor.ErrBadAccount), errors.Is(err, executor.ErrNoCredential):
		return "auth"
	case errors.Is(err, mux.ErrUnknownExecutor), errors.Is(err, translate.ErrBadBody):
		return "unknown"
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil:
		return "timeout"
	case ctx.Err() != nil:
		return "client_closed"
	}
	return "network"
}

func (c *call) executeFailed(ctx context.Context, err error) (Output, *accountFail) {
	switch {
	case errors.Is(err, executor.ErrBadAccount):
		return Output{}, &accountFail{status: http.StatusUnauthorized, class: "auth", text: "the account's data is missing or invalid"}
	case errors.Is(err, mux.ErrUnknownExecutor), errors.Is(err, translate.ErrBadBody):
		return c.internal(ctx, err), nil
	case errors.Is(err, executor.ErrNoCredential):
		return Output{}, &accountFail{status: http.StatusUnauthorized, class: "auth", text: "no credentials"}
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil:
		return Output{}, &accountFail{status: http.StatusGatewayTimeout, class: "timeout", text: "The upstream did not answer in time"}
	case ctx.Err() != nil:
		return c.stopped(ctx), nil
	}
	// A transport reset on a Claude login says nothing about the account: the
	// next account is tried and nothing is locked.
	return Output{}, &accountFail{status: http.StatusBadGateway, class: "network", text: "The upstream could not be reached", noReport: c.claudeTransport()}
}

// claudeTransport reports the Claude login, whose network failures are never the
// account's.
func (c *call) claudeTransport() bool {
	return c.dest.format == upstream.FormatClaude && c.dest.entry.OAuth != nil && c.dest.entry.OAuth.Disguise
}

// claudeLogin reports a request on a Claude login's token: the one case where the
// unified rate-limit headers describe the account.
func (c *call) claudeLogin(conn repository.Connection) bool {
	return c.signedIn(conn) && c.dest.format == upstream.FormatClaude && c.dest.entry.OAuth.Disguise
}
