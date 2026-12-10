package middleware

import (
	"net/http"
	"net/netip"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/access/quota"
	"github.com/dimaskiddo/rllmx/internal/platform/failure"
	"github.com/dimaskiddo/rllmx/internal/server"
)

// AdmissionMeter counts what the admission stage does. Nil counts nothing.
type AdmissionMeter interface {
	Admission(scope, reason string)
	AdmissionWait(seconds float64)
}

// Admission holds a client request to the caller's address ceiling and to its
// API key's rate limits, queueing it when the key allows. It runs after the
// guard, so the caller is known and a refused request costs no upstream call.
// The address comes from trust, never from a header the caller can set.
func Admission(gate *quota.Gate, rates *quota.Rates, trust server.Trust, meter AdmissionMeter) gin.HandlerFunc {
	return func(c *gin.Context) {
		r := c.Request
		caller, ok := server.CallerFrom(c)
		if !ok || r.Method != http.MethodPost || caller.Anonymous || caller.ID == "" || caller.ID == identity.Probe().ID || gate == nil {
			c.Next()
			return
		}
		var rate quota.Rate
		if rates != nil {
			all, err := rates.All(r.Context())
			if err != nil {
				if r.Context().Err() != nil {
					c.AbortWithStatus(failure.StatusClientClosed)
					return
				}
				failure.WriteFor(c.Writer, r, http.StatusServiceUnavailable, "")
				c.AbortWithStatus(http.StatusServiceUnavailable)
				return
			}
			rate = all[caller.ID]
		}
		ip := ""
		if addr := trust.ClientAddr(r); gate.Enabled() && !loopback(addr) {
			ip = auth.Key(addr)
		}
		ticket, den := gate.Admit(r.Context(), caller.ID, rate, ip, estimate(r))
		if den != nil {
			refuse(c, den, meter)
			return
		}
		if ticket.Waited > 0 && meter != nil {
			meter.AdmissionWait(ticket.Waited.Seconds())
		}
		remaining(c, ticket)
		// A handler that panics never reaches the settle below: Recover sits
		// outside this stage, and a slot it kept would be held until restart.
		defer ticket.Done(0)
		server.WithSettle(c, ticket.Done)
		c.Next()
		// A handler that settled has already run Done; this covers the one that
		// never reached the pipeline, whose reservation is the caller's to get back.
		if c.Writer.Status() >= http.StatusBadRequest {
			ticket.Done(0)
			return
		}
		ticket.Done(-1)
	}
}

// loopback reports this machine's own address, which is not rate limited by
// address: a local tool is the operator's.
func loopback(addr string) bool {
	a, err := netip.ParseAddr(addr)
	return err == nil && a.Unmap().IsLoopback()
}

// estimate is the tokens a request is expected to use, from the declared body
// size at four bytes a token. A chunked body reserves none and is charged when
// the answer reports its use.
func estimate(r *http.Request) int64 {
	if r.ContentLength <= 0 {
		return 0
	}
	return r.ContentLength / 4
}

func refuse(c *gin.Context, den *quota.Denial, meter AdmissionMeter) {
	if den.Reason == quota.ReasonGone {
		c.AbortWithStatus(failure.StatusClientClosed)
		return
	}
	scope := "key"
	if den.Reason == quota.ReasonIPRPM || den.Reason == quota.ReasonIPConcurrency {
		scope = "ip"
	}
	if meter != nil {
		meter.Admission(scope, trimIP(den.Reason))
	}
	h := http.Header{}
	h.Set("Retry-After", strconv.FormatInt(failure.RetryAfterSeconds(den.RetryAfter), 10))
	failure.WriteWith(c.Writer, failure.ForPath(c.Request.URL.Path), http.StatusTooManyRequests, "", h)
	c.AbortWithStatus(http.StatusTooManyRequests)
}

// trimIP names an address refusal by the limit it hit, so the metric's reason
// set is the same for both scopes.
func trimIP(reason string) string {
	switch reason {
	case quota.ReasonIPRPM:
		return quota.ReasonRPM
	case quota.ReasonIPConcurrency:
		return quota.ReasonConcurrency
	}
	return reason
}

// remaining puts what is left of the key's allowances on the response before the
// pipeline runs, because a stream commits its headers with its first frame. A key
// with no such limit gets no header: there is nothing true to say.
func remaining(c *gin.Context, t *quota.Ticket) {
	requests, tokens := t.Remaining()
	if requests >= 0 {
		c.Header("X-RateLimit-Remaining-Requests", strconv.FormatInt(requests, 10))
	}
	if tokens >= 0 {
		c.Header("X-RateLimit-Remaining-Tokens", strconv.FormatInt(tokens, 10))
	}
}
