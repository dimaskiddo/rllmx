package pipeline

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/dimaskiddo/rllmx/internal/gateway/account"
	"github.com/dimaskiddo/rllmx/internal/llm/catalog"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/platform/failure"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// serve walks the provider's accounts until one answers, the failure belongs to
// the request, or none is left.
func (c *call) serve(ctx context.Context) Output {
	out, _ := c.serveFail(ctx)
	return out
}

// attempted runs one attempt with the account counted as serving the request
// until the answer, a stream included, is finished.
func (c *call) attempted(ctx context.Context, sel account.Selection) (Output, *accountFail) {
	ctx, sp := c.span(ctx, "attempt", Attr{attrProvider, c.dest.provider}, Attr{attrModel, c.dest.model}, Attr{attrAttempt, c.attempt})
	out, fail := c.attemptedInflight(ctx, sel)
	if fail != nil {
		sp.Fail(attemptClass(fail))
	} else {
		sp.Set(Attr{attrStatusClass, statusClass(out.Status)})
	}
	sp.End()
	return out, fail
}

// attemptClass names why an attempt failed without repeating the upstream's text.
func attemptClass(f *accountFail) string {
	switch {
	case f.empty:
		return "empty"
	case f.firstToken:
		return "first_token"
	case f.class != "":
		return f.class
	case f.expired:
		return "expired"
	case f.gated:
		return "gated"
	}
	return statusClass(f.status)
}

func (c *call) attemptedInflight(ctx context.Context, sel account.Selection) (Output, *accountFail) {
	release := sel.Release
	if release == nil {
		if c.p.d.Inflight == nil {
			return c.try(ctx, sel.Conn)
		}
		release = c.p.d.Inflight.Start(c.dest.provider, c.dest.model, sel.Conn.ID)
	}
	failed := false
	// Deferred so a panic in the attempt cannot leave the slot counted for good.
	defer func() { release(failed) }()
	out, fail := c.try(ctx, sel.Conn)
	failed = fail != nil
	return out, fail
}

// beginAttempt books one attempt on the row. A later attempt of the same model
// is a move to another account, whatever ends it: a failure that stops the
// request never reaches the next one. The count is this model's own, so a
// combo's next member is not one.
func (c *call) beginAttempt(connID string, movedOn bool) {
	c.attempt++
	c.row.Attempt = c.attempt
	c.row.ConnectionID = connID
	if movedOn {
		c.failover()
	}
}

// noAuthConn is the virtual account of a provider that needs no credential: it
// is never stored, so no counter, lock or failure report touches it.
func (c *call) noAuthConn() *repository.Connection {
	if c.p == nil || c.p.d.Registry == nil {
		return nil
	}
	e, ok := c.p.d.Registry.ByID(c.dest.provider)
	if !ok || !e.NoAuth {
		return nil
	}
	return &repository.Connection{ID: "noauth", Provider: e.ID, Name: "Public", IsActive: true}
}

// serveFail is serve that also says why it stopped, for a combo that decides
// whether the next member may answer. A nil fail is a served answer.
func (c *call) serveFail(ctx context.Context) (Output, *accountFail) {
	exclude := map[string]bool{}
	var last *accountFail
	sawExpired := false
	tried := 0
	hurt := false
	noAuth := c.noAuthConn()
	for {
		sel, out, fail, ok := c.nextAccount(ctx, noAuth, exclude, last, sawExpired)
		if !ok {
			return out, fail
		}
		tried++
		c.moreAccounts = sel.More
		c.beginAttempt(sel.Conn.ID, tried > 1)
		c.logRoute()
		if out, fail, ok := c.preSend(ctx, sel); !ok {
			if sel.Release != nil {
				sel.Release(false)
			}
			return out, fail
		}
		out, f := c.attempted(ctx, sel)
		if f == nil {
			return out, nil
		}
		if noAuth != nil {
			// There is no row to lock and no other account to try.
			f.refused = account.Classify(account.Input{Provider: c.dest.provider, Status: f.status, Text: f.text, Scope: f.scope}).RequestScoped
			return c.upstreamFail(f), f
		}
		if f.expired {
			exclude[sel.Conn.ID] = true
			sawExpired = true
			continue
		}
		if f.gated {
			exclude[sel.Conn.ID] = true
			last = f
			continue
		}
		if f.empty {
			// No content is not the account's fault: it ends the request as it
			// always did, and nothing is locked.
			return c.upstreamFail(f), f
		}
		if f.noReport {
			// Not this account's fault, and not another account's fix: pass over it
			// without a stored lock and try the next. An endpoint that cannot be
			// reached is still the provider's trouble, so its breaker hears of it
			// once for the request, however many accounts met it.
			if f.class == "network" && !f.mint && !hurt && c.p.d.Health != nil {
				c.p.d.Health.Record(c.dest.provider, c.dest.model, false, 0)
				hurt = true
			}
			exclude[sel.Conn.ID] = true
			last = f
			continue
		}
		if ctx.Err() != nil {
			// The caller's own deadline ran out, not the account's: a probe or an
			// internal question that gave up locks nothing, and no account is left
			// to try.
			return c.upstreamFail(f), f
		}
		res, err := c.p.d.Reporter.Fail(ctx, account.FailInput{
			ConnID: sel.Conn.ID, Provider: c.dest.provider, Model: c.dest.model,
			Status: f.status, Text: f.text, ResetAt: f.resetAt, Scope: f.scope,
		})
		if err != nil {
			if c.p.d.Log != nil {
				c.p.d.Log.Warnf("pipeline: recording a failed account failed: %v", err)
			}
			return c.upstreamFail(f), f
		}
		if !res.Fallback {
			f.refused = res.RequestScoped
			return c.upstreamFail(f), f
		}
		// Only a failure that moved the request on counts against the provider:
		// a request-scoped answer and an empty one are not its fault.
		if c.p.d.Health != nil {
			c.p.d.Health.Record(c.dest.provider, c.dest.model, false, 0)
		}
		exclude[sel.Conn.ID] = true
		last = f
	}
}

// selectAccount picks the account to try. When every account is locked, it asks
// the provider once whether a lock it left is still real, and picks again if one
// was cleared: a usage reset outside this router frees the window at once, and
// the lock would otherwise turn requests away until its old deadline.
func (c *call) selectAccount(ctx context.Context, exclude map[string]bool) (account.Selection, error) {
	req := account.Request{
		Provider: c.dest.provider, Model: c.dest.model, RequestedModel: c.requested, Exclude: exclude,
		Hold: c.hold(c.dest.provider, c.dest.model), Prefer: c.in.Connection,
	}
	sel, err := c.p.d.Selector.Select(ctx, req)
	if err == nil && len(sel.Locked) > 0 && c.p.d.Recovery != nil {
		c.p.d.Recovery.Hint(ctx, c.dest.provider, c.dest.model, sel.Locked)
	}
	var locked *account.AllLockedError
	if err == nil || c.p.d.Recovery == nil || !errors.As(err, &locked) {
		return sel, err
	}
	if !c.p.d.Recovery.Recover(ctx, c.dest.provider, c.dest.model, sel.Locked) {
		return sel, err
	}
	return c.p.d.Selector.Select(ctx, req)
}

func (c *call) noAccount(ctx context.Context, err error, last *accountFail, sawExpired bool) Output {
	if ctx.Err() != nil {
		return c.stopped(ctx)
	}
	var locked *account.AllLockedError
	switch {
	case last == nil && (sawExpired || errors.Is(err, account.ErrAllExpired)) && !errors.As(err, &locked):
		return c.expired()
	case errors.As(err, &locked):
		msg := fmt.Sprintf("[%s/%s] ", c.dest.provider, c.dest.model)
		if locked.LastError != "" {
			msg += locked.LastError + " "
		}
		msg += "(" + locked.Human + ")"
		body, extra := failure.Unavailable(c.failureFormat(), msg, locked.RetryAt, c.p.d.Now(), nil)
		h := failure.Headers()
		for k, v := range extra {
			h[k] = v
		}
		c.errClass = "no_account"
		return Output{Status: http.StatusServiceUnavailable, Header: h, Body: body}
	case errors.Is(err, account.ErrNoConnections):
		if last != nil {
			return c.upstreamFail(last)
		}
		return c.fail(http.StatusNotFound, "no_account", "No active credentials for provider: "+c.dest.provider)
	}
	return c.internal(ctx, err)
}

// upstreamFail answers the client with the failure of the last account tried.
func (c *call) upstreamFail(f *accountFail) Output {
	if f.via != nil {
		c.errClass = failure.ClassOf(f.via.status)
		h := failure.Headers()
		for k, v := range f.via.header {
			h[k] = v
		}
		return Output{Status: f.via.status, Header: h, Body: f.via.body}
	}
	status := failure.ClientStatus(f.status)
	if f.refused && f.status == http.StatusForbidden {
		// A 403 here is a policy block on the prompt, not a refused key, so the
		// client is told its request was bad and keeps its credentials.
		status = http.StatusBadRequest
	}
	class := f.class
	if class == "" {
		class = failure.ClassOf(f.status)
	}
	out := c.fail(status, class, f.text)
	// A client that is told when to come back stops guessing, and a provider's
	// own hint is better than a backoff we would invent.
	if at := f.resetAt; retryable(f.status) && at.After(c.p.d.Now()) {
		out.Header.Set("Retry-After", strconv.FormatInt(failure.RetryAfterSeconds(at.Sub(c.p.d.Now())), 10))
	}
	return out
}

// retryable reports the statuses a client may come back from, which are the
// ones a Retry-After speaks to.
func retryable(status int) bool {
	switch status {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// expired answers a request that found only accounts to be reconnected. It is
// a 503 like the all-locked answer, with no retry hint because waiting does not
// help: a 401 would make the client discard a good router key.
func (c *call) expired() Output {
	return c.fail(http.StatusServiceUnavailable, "expired", "["+c.dest.provider+"/"+c.dest.model+"] "+oauth.ReconnectMessage)
}

// nextAccount picks the connection to try, or answers why none is left. A
// provider that needs no credential has one virtual account and no selector.
func (c *call) nextAccount(ctx context.Context, noAuth *repository.Connection, exclude map[string]bool, last *accountFail, sawExpired bool) (account.Selection, Output, *accountFail, bool) {
	if noAuth != nil {
		return account.Selection{Conn: *noAuth}, Output{}, nil, true
	}
	found, err := c.selectAccount(ctx, exclude)
	if err != nil {
		out := c.noAccount(ctx, err, last, sawExpired)
		// A request that found no account did not answer, so a combo moves to its
		// next member rather than treating it as served.
		if last == nil {
			last = &accountFail{status: out.Status, class: "no_account"}
		}
		return account.Selection{}, out, last, false
	}
	if c.in.Connection != "" && found.Conn.ID != c.in.Connection {
		// The pinned connection is not a candidate, and a pinned request never
		// spends on another account.
		if found.Release != nil {
			found.Release(false)
		}
		out := c.fail(http.StatusServiceUnavailable, "no_account",
			"["+c.dest.provider+"/"+c.dest.model+"] The pinned connection is not available")
		return account.Selection{}, out, &accountFail{status: http.StatusServiceUnavailable, class: "no_account"}, false
	}
	return found, Output{}, nil, true
}

// preSend runs the checks that come after the pick and before the send.
func (c *call) preSend(ctx context.Context, sel account.Selection) (Output, *accountFail, bool) {
	// A model the account's own provider does not list is the client's mistake,
	// not the account's: it ends the request here, before a send, so no lock is
	// written and no other account is tried for it.
	if c.p.d.Catalog != nil && c.p.d.Catalog.Known(ctx, c.dest.provider, sel.Conn, c.dest.model) == catalog.Unknown {
		return c.fail(http.StatusBadRequest, "invalid_request", "Model not found"), &accountFail{status: http.StatusBadRequest, class: "invalid_request"}, false
	}
	// Pacing comes after every local check and before the send, so a request
	// that will not go out never takes a slot in the queue.
	if c.p.d.Pacer == nil {
		return Output{}, nil, true
	}
	if err := c.p.d.Pacer.Wait(ctx, sel.Conn.ID); err != nil {
		if ctx.Err() != nil {
			return c.stopped(ctx), nil, false
		}
		if c.p.d.Log != nil {
			c.p.d.Log.Warnf("pipeline: %v", err)
		}
		out := c.fail(http.StatusServiceUnavailable, "capacity", "["+c.dest.provider+"/"+c.dest.model+"] No capacity right now")
		out.Header.Set("Retry-After", "1")
		return out, nil, false
	}
	return Output{}, nil, true
}
