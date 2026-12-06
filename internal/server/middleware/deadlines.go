package middleware

import (
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/server"
)

const (
	// APIDefaultRead bounds how long a dashboard API call may take to send its
	// body, and APIDefaultWrite the whole answer, which is always small.
	APIDefaultRead  = 30 * time.Second
	APIDefaultWrite = 60 * time.Second
	// ClientDefaultRead bounds an upload to the client API, which carries images
	// and audio. A client API answer has no write deadline: a stream runs for
	// minutes.
	ClientDefaultRead = 10 * time.Minute
)

// Deadlines sets the socket deadlines once, at entry. A read deadline exists to
// bound the upload of a body, so it is set only for a request that has one and
// is lifted when the body ends: net/http watches the socket for a hangup while
// the handler runs, and a deadline still armed there fails that read and cancels
// the request context, and the upstream call or the stream with it. A zero
// duration takes the default.
func Deadlines(apiRead, apiWrite, clientRead time.Duration) gin.HandlerFunc {
	return func(c *gin.Context) {
		r := c.Request
		rc := http.NewResponseController(c.Writer)
		now := time.Now()

		switch {
		case server.IsDashboardAPI(r.URL.Path):
			boundRead(rc, r, now.Add(first(apiRead, APIDefaultRead)))
			// A feed and the provider tests run longer than any dashboard answer;
			// each of those handlers bounds its own work.
			if !server.IsLongDashboardCall(r.URL.Path) {
				_ = rc.SetWriteDeadline(now.Add(first(apiWrite, APIDefaultWrite)))
			}
		case server.IsClientAPI(r.URL.Path) && r.Body != nil && r.Body != http.NoBody:
			boundRead(rc, r, now.Add(first(clientRead, ClientDefaultRead)))
		}
		c.Next()
	}
}

func first(d, fallback time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return fallback
}

// boundRead arms the read deadline for a request with a body and lifts it when
// the body is read to its end or closed. A request without a body has nothing
// to bound.
func boundRead(rc *http.ResponseController, r *http.Request, at time.Time) {
	if r.Body == nil || r.Body == http.NoBody {
		return
	}
	if rc.SetReadDeadline(at) != nil {
		return
	}
	r.Body = &liftOnEnd{ReadCloser: r.Body, lift: func() { _ = rc.SetReadDeadline(time.Time{}) }}
}

// liftOnEnd calls lift once, when the body ends or is closed.
type liftOnEnd struct {
	io.ReadCloser
	lift func()
	done bool
}

func (b *liftOnEnd) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.release()
	}
	return n, err
}

func (b *liftOnEnd) Close() error {
	b.release()
	return b.ReadCloser.Close()
}

func (b *liftOnEnd) release() {
	if !b.done {
		b.done = true
		b.lift()
	}
}
