package redactor

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/goravel/framework/contracts/log"

	"rllmx/app/platform/text"
)

// maxMessage bounds one logged line. The router's driver echoes a malformed
// JSON body into its error text, and a body must not reach a sink whole. A
// secret is replaced wholesale by the scrub, so cutting after it cannot leave
// half of one.
const maxMessage = 4096

// Handler is a log.Handler that scrubs an entry and passes it to another
// handler. Every field that can carry text is cleaned, so nothing depends on
// the caller remembering not to log a secret.
type Handler struct {
	next log.Handler
	tee  func(log.Entry)
}

// NewHandler puts the scrub between a caller and the channel that writes.
func NewHandler(next log.Handler) *Handler {
	return &Handler{next: next}
}

// Tee hands every clean entry to fn before the channel writes it, so a second
// reader such as the console ring only ever sees scrubbed text.
func (h *Handler) Tee(fn func(log.Entry)) { h.tee = fn }

// Enabled follows the wrapped handler.
func (h *Handler) Enabled(l log.Level) bool { return h.next.Enabled(l) }

// Handle cleans e and hands the copy to the wrapped handler. A database error
// whose request ended first is dropped: the framework's query logger writes it
// for every poll a browser abandons, and it says nothing about the database.
func (h *Handler) Handle(e log.Entry) error {
	if abandoned(e) {
		return nil
	}
	clean := cleanEntry(e)
	if h.tee != nil {
		h.tee(clean)
	}
	return h.next.Handle(clean)
}

// abandoned reports an error entry written because its own request context
// ended: the context is canceled and the message says so.
func abandoned(e log.Entry) bool {
	if e.Level() != log.LevelError {
		return false
	}
	ctx := e.Context()
	return ctx != nil && errors.Is(ctx.Err(), context.Canceled) && strings.HasSuffix(strings.TrimSpace(e.Message()), "context canceled")
}

// entry is a log.Entry whose fields are already clean. Its context is empty on
// purpose: the framework's file handler prints the values a context carries,
// and a request context can hold a credential.
type entry struct {
	code, domain, hint, message string
	level                       log.Level
	at                          time.Time
	data                        log.Data
	owner, user                 any
	request, response, trace    map[string]any
	tags                        []string
	with                        map[string]any
}

func (s *entry) Code() string             { return s.code }
func (s *entry) Context() context.Context { return context.Background() }
func (s *entry) Data() log.Data           { return s.data }
func (s *entry) Domain() string           { return s.domain }
func (s *entry) Hint() string             { return s.hint }
func (s *entry) Level() log.Level         { return s.level }
func (s *entry) Message() string          { return s.message }
func (s *entry) Owner() any               { return s.owner }
func (s *entry) Request() map[string]any  { return s.request }
func (s *entry) Response() map[string]any { return s.response }
func (s *entry) Tags() []string           { return s.tags }
func (s *entry) Time() time.Time          { return s.at }
func (s *entry) Trace() map[string]any    { return s.trace }
func (s *entry) User() any                { return s.user }
func (s *entry) With() map[string]any     { return s.with }

func cleanEntry(e log.Entry) log.Entry {
	s := &entry{
		code: Scrub(e.Code()), domain: Scrub(e.Domain()), hint: Scrub(e.Hint()), message: text.CutBytes(Scrub(e.Message()), maxMessage),
		level: e.Level(), at: e.Time(),
		owner: Value("owner", e.Owner()), user: Value("user", e.User()),
		request: Map(e.Request()), response: Map(e.Response()), trace: Map(e.Trace()), with: Map(e.With()),
	}
	if d := e.Data(); d != nil {
		s.data = log.Data(Map(d))
	}
	for _, t := range e.Tags() {
		s.tags = append(s.tags, Scrub(t))
	}
	return s
}
