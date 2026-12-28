package tests

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// Call is one request the fake upstream received. Body and Header are copies.
type Call struct {
	Method string
	Path   string
	Query  string
	Header http.Header
	Body   []byte
}

// Reply is one scripted answer. A zero Status is 200.
type Reply struct {
	Status      int
	ContentType string
	Body        string
	// Untyped sends no Content-Type at all, where net/http would guess one.
	Untyped bool
	// Chunks, when set, are written as separate flushed pieces with Pause
	// between them, instead of Body.
	Chunks []string
	Pause  time.Duration
	// Hang holds the connection open until the test ends, before any header.
	Hang bool
	// Silent sends the status and headers, then holds the body open and quiet.
	Silent bool
	// ThenSilent holds the body open and quiet after the chunks, so a test can
	// watch what a stream sends while the upstream is still thinking.
	ThenSilent bool
	// Abort drops the connection after what was written, the way an edge that
	// gives up on a request does.
	Abort bool
	// Header adds response headers.
	Header map[string]string
	// Match, when set, picks this reply for a request: steps are tried in
	// order and only the first one whose Match accepts the call is used.
	Match func(Call) bool
}

// Upstream is an httptest server that answers from a script, one Reply per
// request, and keeps the last Reply for any request after the script ends.
type Upstream struct {
	*httptest.Server

	mu    sync.Mutex
	calls []Call
	next  int
	steps []Reply
	used  []bool
	done  chan struct{}
}

// NewUpstream starts a fake upstream that serves steps in order.
func NewUpstream(t testing.TB, steps ...Reply) *Upstream {
	t.Helper()
	u := &Upstream{steps: steps, done: make(chan struct{})}
	u.Server = httptest.NewServer(http.HandlerFunc(u.serve))
	t.Cleanup(func() {
		close(u.done)
		u.Server.Close()
	})
	return u
}

// Calls returns the requests received so far.
func (u *Upstream) Calls() []Call {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]Call(nil), u.calls...)
}

// Reset replaces the script and forgets earlier calls.
func (u *Upstream) Reset(steps ...Reply) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.steps, u.used, u.next, u.calls = steps, nil, 0, nil
}

func (u *Upstream) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	call := Call{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Header: r.Header.Clone(), Body: body}
	u.mu.Lock()
	u.calls = append(u.calls, call)
	var rep Reply
	if len(u.steps) > 0 {
		if len(u.used) != len(u.steps) {
			u.used = make([]bool, len(u.steps))
		}
		picked := -1
		for i := range u.steps {
			if u.used[i] || u.steps[i].Match != nil && !u.steps[i].Match(call) {
				continue
			}
			picked = i
			break
		}
		if picked < 0 {
			// Nothing left for this call: the last step answers it.
			picked = len(u.steps) - 1
		} else {
			u.used[picked] = true
		}
		rep = u.steps[picked]
		u.next++
	}
	u.mu.Unlock()

	if rep.Hang {
		select {
		case <-u.done:
		case <-r.Context().Done():
		}
		return
	}
	if rep.ContentType != "" {
		w.Header().Set("Content-Type", rep.ContentType)
	}
	if rep.Untyped {
		w.Header()["Content-Type"] = nil
	}
	for k, v := range rep.Header {
		w.Header().Set(k, v)
	}
	status := rep.Status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	if rep.Silent {
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-u.done:
		case <-r.Context().Done():
		}
		return
	}
	if len(rep.Chunks) == 0 {
		_, _ = io.WriteString(w, rep.Body)
		if rep.Abort {
			panic(http.ErrAbortHandler)
		}
		return
	}
	f, _ := w.(http.Flusher)
	for _, c := range rep.Chunks {
		if _, err := io.WriteString(w, c); err != nil {
			return
		}
		if f != nil {
			f.Flush()
		}
		if rep.Pause > 0 {
			select {
			case <-time.After(rep.Pause):
			case <-r.Context().Done():
				return
			}
		}
	}
	if rep.Abort {
		panic(http.ErrAbortHandler)
	}
	if rep.ThenSilent {
		select {
		case <-u.done:
		case <-r.Context().Done():
		}
	}
}
