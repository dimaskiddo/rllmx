package redactor

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/platform/text"
)

// Handler is the slog handler every sink sits behind: it scrubs the message and
// each field, cuts the message, and writes the line in the format the dated file
// and the console ring have always carried.
func (o *Output) Handler() slog.Handler { return &handler{out: o} }

type handler struct {
	out    *Output
	fields []string
}

func (h *handler) Enabled(_ context.Context, level slog.Level) bool {
	return h.out.enabled(levelOf(level))
}

func (h *handler) Handle(_ context.Context, r slog.Record) error {
	message := text.CutBytes(Scrub(r.Message), maxMessage)
	fields := h.fields
	if r.NumAttrs() > 0 {
		fields = make([]string, 0, len(h.fields)+r.NumAttrs())
		fields = append(fields, h.fields...)
		r.Attrs(func(a slog.Attr) bool {
			fields = append(fields, attrText(a))
			return true
		})
	}
	if len(fields) > 0 {
		message += " " + strings.Join(fields, " ")
	}
	h.out.write(levelOf(r.Level), message)
	return nil
}

func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	fields := make([]string, 0, len(h.fields)+len(attrs))
	fields = append(fields, h.fields...)
	for _, a := range attrs {
		fields = append(fields, attrText(a))
	}
	return &handler{out: h.out, fields: fields}
}

func (h *handler) WithGroup(string) slog.Handler { return h }

func attrText(a slog.Attr) string {
	return a.Key + "=" + Scrub(fmt.Sprint(a.Value.Any()))
}

func levelOf(l slog.Level) Level {
	switch {
	case l < slog.LevelInfo:
		return LevelDebug
	case l < slog.LevelWarn:
		return LevelInfo
	case l < slog.LevelError:
		return LevelWarning
	}
	return LevelError
}

func slogLevel(l Level) slog.Level {
	switch l {
	case LevelDebug:
		return slog.LevelDebug
	case LevelWarning:
		return slog.LevelWarn
	case LevelError:
		return slog.LevelError
	}
	return slog.LevelInfo
}
