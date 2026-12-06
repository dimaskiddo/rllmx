// Package quota gives the quota reading tests a stub provider answer and the
// reader built over it.
package quota

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// Now is the instant a reading sees, so a reset time compares predictably.
var Now = time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)

// Stub answers the calls a reading makes, by host and path, and keeps what it
// was asked.
type Stub struct {
	mu      sync.Mutex
	status  map[string]int
	bodies  map[string]string
	headers map[string]http.Header
	calls   []string
}

// NewStub builds an empty stub.
func NewStub() *Stub {
	return &Stub{status: map[string]int{}, bodies: map[string]string{}, headers: map[string]http.Header{}}
}

// On answers host+path with body.
func (s *Stub) On(host, path, body string) *Stub {
	s.bodies[host+path] = body
	return s
}

// Code answers host+path with status.
func (s *Stub) Code(host, path string, status int) *Stub {
	s.status[host+path] = status
	return s
}

func (s *Stub) RoundTrip(r *http.Request) (*http.Response, error) {
	key := r.URL.Host + r.URL.Path
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, key)
	s.headers[key] = r.Header.Clone()
	status := s.status[key]
	if status == 0 {
		status = http.StatusOK
	}
	body, ok := s.bodies[key]
	if !ok {
		body = "{}"
	}
	return &http.Response{
		StatusCode: status, Status: http.StatusText(status),
		Header: http.Header{"Content-Type": {"application/json"}},
		Body:   io.NopCloser(strings.NewReader(body)), Request: r,
	}, nil
}

// Calls is every host+path asked, in order.
func (s *Stub) Calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

// Counted is how often host+path was asked.
func (s *Stub) Counted(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.calls {
		if c == key {
			n++
		}
	}
	return n
}

// Header is a header the last call to host+path carried.
func (s *Stub) Header(key, name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.headers[key].Get(name)
}

// Conn builds the connection a reading is asked for.
func Conn(provider, authType, data string) repository.Connection {
	d := `{"providerSpecificData":{}}`
	if data != "" {
		d = data
	}
	return repository.Connection{ID: "c1", Provider: provider, AuthType: authType, Data: d}
}

// Reader builds a reading over the stub, presenting token.
func Reader(s *Stub, conn repository.Connection, token string) *quota.Reader {
	reg, err := upstream.Default()
	if err != nil {
		panic(err)
	}
	return &quota.Reader{
		Reg:    reg,
		Client: &http.Client{Transport: s},
		Access: func(context.Context, repository.Connection) (quota.Access, error) {
			return quota.Access{Token: token, Conn: conn}, nil
		},
		Now: func() time.Time { return Now },
	}
}
