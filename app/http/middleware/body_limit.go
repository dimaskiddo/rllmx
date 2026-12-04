package middleware

import (
	nethttp "net/http"
	"strconv"

	contractshttp "github.com/goravel/framework/contracts/http"

	apphttp "rllmx/app/http"
	"rllmx/app/platform/failure"
)

// declaredLength is the length the client announced. The server stage zeroes
// the request's own field so the driver does not read the body, which leaves the
// header the only record of it.
func declaredLength(r *nethttp.Request) int64 {
	if r.ContentLength > 0 {
		return r.ContentLength
	}
	n, err := strconv.ParseInt(r.Header.Get("Content-Length"), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// BodyLimit bounds a request body before the handler reads it. A declared
// length over the cap is refused at once; a chunked body stops at the cap, so
// neither an announced nor a hidden upload can spend unbounded memory. The
// server stage already caps the read, because the router's own request accessor
// reads a JSON body before this middleware runs; the function is shared so the
// two cannot disagree.
type BodyLimit struct {
	// ClientMax is the client API cap in bytes. Zero means no cap.
	ClientMax int64
}

// Signature is how the stack names this middleware.
func (m *BodyLimit) Signature() string {
	return "BodyLimit"
}

// Handle refuses an oversized body and wraps the rest.
func (m *BodyLimit) Handle(ctx contractshttp.Context) {
	r := ctx.Request().Origin()
	limit := apphttp.BodyCap(r.URL.Path, m.ClientMax)
	if limit <= 0 {
		ctx.Request().Next()
		return
	}

	if declaredLength(r) > limit {
		failure.WriteFor(ctx.Response().Writer(), r, nethttp.StatusRequestEntityTooLarge, "")
		ctx.Request().Abort(nethttp.StatusRequestEntityTooLarge)
		return
	}
	if r.Body != nil && r.Body != nethttp.NoBody {
		r.Body = nethttp.MaxBytesReader(ctx.Response().Writer(), r.Body, limit)
	}
	ctx.Request().Next()
}
