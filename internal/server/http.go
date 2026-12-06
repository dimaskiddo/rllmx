package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
)

const (
	handlerWait = 5 * time.Second
	// DashboardBodyBytes is the cap on a dashboard body. Only the client API has
	// an operator setting, so this one is fixed and covers an imported file.
	DashboardBodyBytes = 16 << 20
)

// Ready tells the server when the data is ready. Wait blocks until it is decided
// or ctx ends, and reports whether the data opened.
type Ready interface {
	Wait(ctx context.Context) bool
}

// HTTP is the runner that owns the http.Server. It is built here rather than
// through gin's default so the header, idle and shutdown timeouts are all set in
// one place.
type HTTP struct {
	settings *settings.Server
	next     http.Handler
	guard    *Guard
	routes   func() gin.RoutesInfo
	log      redactor.Log
	ready    Ready

	grace       time.Duration
	handlerWait time.Duration
	listen      func(addr string) (net.Listener, error)
	signals     func() (<-chan os.Signal, func())
	exit        func(code int)

	inflight atomic.Int64
	mu       sync.Mutex
	srv      *http.Server
	stopped  bool
	// stop is closed by Shutdown, so a wait for the data ends at once.
	stop chan struct{}
}

// NewHTTP builds the runner. handler is what serves requests, normally
// Rewrite(Route()). routes lists the registered routes so the start can refuse
// one that is not in the guard's table.
func NewHTTP(cfg *settings.Server, handler http.Handler, guard *Guard, routes func() gin.RoutesInfo, l redactor.Log) *HTTP {
	return &HTTP{
		settings: cfg, next: handler, guard: guard, routes: routes, log: l,
		grace: cfg.ShutdownGrace, handlerWait: handlerWait,
		listen:  func(addr string) (net.Listener, error) { return net.Listen("tcp", addr) },
		signals: notifySignals,
		exit:    os.Exit,
		stop:    make(chan struct{}),
	}
}

func notifySignals() (<-chan os.Signal, func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	return ch, func() { signal.Stop(ch) }
}

// WaitFor makes Run hold every request until r says the data is ready. The
// socket still opens first, so a port in use stays the first error. Without it
// the server serves at once.
func (s *HTTP) WaitFor(r Ready) { s.ready = r }

// handler counts the requests in flight, so a stop can wait for them, and puts
// the compressed writer below everything the router builds, so both a handler's
// answer and a stream pass through it.
func (s *HTTP) handler() http.Handler {
	next := Compress(s.settings.Compression, s.next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.inflight.Add(1)
		defer s.inflight.Add(-1)
		boundBody(w, r, s.settings.MaxBodyMB)
		next.ServeHTTP(w, r)
	})
}

// boundBody caps what the router may read, before the router sees the request:
// the handler reads its own body, and a read past the cap fails at once.
func boundBody(w http.ResponseWriter, r *http.Request, clientMB int) {
	if r.Body == nil || r.Body == http.NoBody {
		return
	}
	if limit := BodyCap(r.URL.Path, int64(clientMB)<<20); limit > 0 {
		r.Body = http.MaxBytesReader(w, r.Body, limit)
	}
}

// BodyCap is the most a body on path may carry: the operator's client API cap,
// in bytes, and the dashboard cap elsewhere. Zero means no cap.
func BodyCap(path string, clientMax int64) int64 {
	if IsClientAPI(path) {
		return max(clientMax, 0)
	}
	return DashboardBodyBytes
}

func (s *HTTP) build() *http.Server {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	// The plain listener speaks HTTP/2 only when the operator asks: a proxy that
	// multiplexes streams wants it, and anything else is a client that meant
	// HTTP/1.
	protocols.SetUnencryptedHTTP2(s.settings.H2C)
	return &http.Server{
		Handler:           s.handler(),
		ReadHeaderTimeout: s.settings.ReadHeaderTimeout,
		IdleTimeout:       s.settings.IdleTimeout,
		MaxHeaderBytes:    s.settings.HeaderLimitKiB << 10,
		Protocols:         protocols,
		// A stated floor instead of Go's own: TLS 1.2 is the oldest this router
		// answers on, in case a future default moves.
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12},
	}
}

func (s *HTTP) addr() string {
	return net.JoinHostPort(s.settings.Host, strconv.Itoa(s.settings.Port))
}

func (s *HTTP) running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.srv != nil
}

// Run checks the route table, opens the socket and serves until Shutdown. The
// socket opens before anything else could fail, so a port in use is the first
// error. A normal stop returns nil.
func (s *HTTP) Run() error {
	if missing := s.guard.Unclassified(s.routes()); len(missing) > 0 {
		return fmt.Errorf("http: routes outside the guard table: %s", strings.Join(missing, ", "))
	}
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()

	addr := s.addr()
	ln, err := s.listen(addr)
	if err != nil {
		return fmt.Errorf("http: listen on %s: %w", addr, err)
	}
	srv := s.build()
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		_ = ln.Close()
		return nil
	}
	s.srv = srv
	s.mu.Unlock()

	s.log.Infof("startup listen=%s", ln.Addr())
	if s.ready != nil && !s.awaitData(ln) {
		return nil
	}
	if s.settings.CertFile != "" {
		err = srv.ServeTLS(ln, s.settings.CertFile, s.settings.KeyFile)
	} else {
		err = srv.Serve(ln)
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// awaitData holds the open socket until the data is ready. Connections queue
// in the kernel meanwhile and nothing is read from them. It returns false, with
// the socket closed, when the data failed or the server was stopped first; the
// data runner reports the cause, so the server just ends.
func (s *HTTP) awaitData(ln net.Listener) bool {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-s.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	if s.ready.Wait(ctx) && !s.isStopped() {
		return true
	}
	_ = ln.Close()
	s.mu.Lock()
	s.srv = nil
	s.mu.Unlock()
	return false
}

func (s *HTTP) isStopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped
}

// Shutdown stops accepting, lets running requests finish for the grace period,
// then cuts what is left and waits a few seconds for the handlers to return, so
// the runners that stop after this one never close a store under a handler. A
// second interrupt or terminate signal while it works exits with code 1.
func (s *HTTP) Shutdown() error {
	sig, release := s.signals()
	defer release()
	quit := make(chan struct{})
	defer close(quit)
	go func() {
		select {
		case <-sig:
			s.exit(1)
		case <-quit:
		}
	}()

	s.mu.Lock()
	if !s.stopped {
		close(s.stop)
	}
	s.stopped = true
	srv := s.srv
	s.mu.Unlock()
	if srv == nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), s.grace)
	defer cancel()
	err := srv.Shutdown(ctx)
	if err == nil {
		return nil
	}
	_ = srv.Close()
	s.waitForHandlers()
	if errors.Is(err, context.DeadlineExceeded) {
		s.log.Warnf("shutdown: requests still running after the %s grace were cut", s.grace)
		return nil
	}
	return fmt.Errorf("http: shutdown: %w", err)
}

func (s *HTTP) waitForHandlers() {
	deadline := time.Now().Add(s.handlerWait)
	for s.inflight.Load() > 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
}
