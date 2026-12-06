package redactor

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// maxMessage bounds one logged line before the sink sees it. A body echoed
// into an error must not reach a file whole, and a secret is replaced
// wholesale, so cutting after it cannot leave half of one.
const maxMessage = 4096

// Log is the logger a package takes. A test passes the recording fake.
type Log interface {
	Debugf(format string, args ...any)
	Infof(format string, args ...any)
	Warnf(format string, args ...any)
	Errorf(format string, args ...any)
	Debug(args ...any)
	Info(args ...any)
	Warn(args ...any)
	Error(args ...any)
	// With returns a logger that writes one more field on every line.
	With(key string, value any) Log
	// In names the module the line comes from.
	In(module string) Log
}

// Level is the least severe line a sink writes.
type Level int

// The levels LOG_LEVEL names. Order is severity.
const (
	LevelDebug Level = iota
	LevelInfo
	LevelWarning
	LevelError
)

func (l Level) name() string {
	switch l {
	case LevelDebug:
		return "DEBUG"
	case LevelWarning:
		return "WARNING"
	case LevelError:
		return "ERROR"
	}
	return "INFO"
}

// ParseLevel reads LOG_LEVEL. An unknown value is an error, so a typo is
// reported rather than guessed at.
func ParseLevel(raw string) (Level, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return LevelDebug, nil
	case "info", "":
		return LevelInfo, nil
	case "warning", "warn":
		return LevelWarning, nil
	case "error":
		return LevelError, nil
	}
	return LevelInfo, fmt.Errorf("redactor: %q is not a log level", raw)
}

// Options is the sinks one output writes to.
type Options struct {
	// Dir and File are where the dated file goes: Dir/File-YYYY-MM-DD.log. An
	// empty Dir turns the file sink off.
	Dir  string
	File string
	// Stdout writes the same line to os.Stdout.
	Stdout bool
	// Level is the least severe line either sink writes.
	Level Level
	// Env is the one word before the level, keeping the line shape of earlier
	// builds.
	Env string
	// Tee sees every clean line before it is written, for the console ring.
	Tee func(level string, at time.Time, message string)
	// KeepDays is how many dated files are kept.
	KeepDays int
}

// Output is the one writer every logger shares. The lock covers formatting and
// the sink write, so a line is never split across two goroutines.
type Output struct {
	mu       sync.Mutex
	dir      string
	file     string
	stdout   io.Writer
	level    Level
	env      string
	tee      func(string, time.Time, string)
	keepDays int
	day      string
	sink     *os.File
	now      func() time.Time
}

// NewOutput opens the file sink. A file that cannot be opened is an error the
// start prints as one line.
func NewOutput(o Options) (*Output, error) {
	if o.Level < LevelDebug || o.Level > LevelError {
		o.Level = LevelInfo
	}
	if o.KeepDays < 1 {
		o.KeepDays = 7
	}
	out := &Output{
		dir: o.Dir, file: o.File, level: o.Level, env: o.Env, tee: o.Tee,
		keepDays: o.KeepDays, now: time.Now,
	}
	if o.Stdout {
		out.stdout = os.Stdout
	}
	if o.Dir != "" {
		if err := os.MkdirAll(o.Dir, 0o700); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Close closes the open file.
func (o *Output) Close() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.sink == nil {
		return nil
	}
	err := o.sink.Close()
	o.sink = nil
	return err
}

// Logger returns a logger over this output with no fields yet.
func (o *Output) Logger() *Logger { return &Logger{log: slog.New(o.Handler())} }

// NewDiscard returns a logger with no sinks, for the calls a process makes
// before one is installed.
func NewDiscard() *Logger {
	return &Logger{log: slog.New(&handler{out: &Output{now: time.Now, level: LevelError + 1}})}
}

// Logger is one call site's view of the slog handler behind it.
type Logger struct {
	log *slog.Logger
}

func (l *Logger) Debugf(format string, args ...any) { l.logf(LevelDebug, format, args...) }
func (l *Logger) Infof(format string, args ...any)  { l.logf(LevelInfo, format, args...) }
func (l *Logger) Warnf(format string, args ...any) {
	l.logf(LevelWarning, format, args...)
}
func (l *Logger) Errorf(format string, args ...any) { l.logf(LevelError, format, args...) }
func (l *Logger) Debug(args ...any)                 { l.message(LevelDebug, fmt.Sprint(args...)) }
func (l *Logger) Info(args ...any)                  { l.message(LevelInfo, fmt.Sprint(args...)) }
func (l *Logger) Warn(args ...any)                  { l.message(LevelWarning, fmt.Sprint(args...)) }
func (l *Logger) Error(args ...any)                 { l.message(LevelError, fmt.Sprint(args...)) }

// With returns a logger that carries key=value on each line. The value is
// scrubbed like any other text, so a caller cannot log a secret through a
// field either.
func (l *Logger) With(key string, value any) Log {
	return &Logger{log: l.log.With(key, Scrub(fmt.Sprint(value)))}
}

// In names the module a line comes from.
func (l *Logger) In(module string) Log { return l.With("module", module) }

// logf formats only a line the handler would write, so a debug line costs no
// allocation when the level is above it.
func (l *Logger) logf(level Level, format string, args ...any) {
	if l == nil || l.log == nil || !l.log.Enabled(context.Background(), slogLevel(level)) {
		return
	}
	l.log.Log(context.Background(), slogLevel(level), fmt.Sprintf(format, args...))
}

func (l *Logger) message(level Level, message string) {
	if l == nil || l.log == nil {
		return
	}
	l.log.Log(context.Background(), slogLevel(level), message)
}

func (o *Output) enabled(level Level) bool { return level >= o.level }

// write formats one line and hands it to every sink. The sinks are written
// under the lock, so two goroutines cannot interleave a line.
func (o *Output) write(level Level, message string) {
	now := o.now()
	if o.tee != nil {
		o.tee(level.name(), now, message)
	}
	line := "[" + now.Format("2006-01-02 15:04:05.000") + "] " + o.env + "." + level.name() + ": " + message + "\n"
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.stdout != nil {
		_, _ = io.WriteString(o.stdout, line)
	}
	if o.dir != "" {
		f, err := o.fileFor(now)
		if err != nil {
			return
		}
		_, _ = io.WriteString(f, line)
	}
}

// fileFor opens today's file, rotating and pruning when the day changes. The
// caller holds the lock.
func (o *Output) fileFor(now time.Time) (*os.File, error) {
	day := now.Format("2006-01-02")
	if o.sink != nil && day == o.day {
		return o.sink, nil
	}
	if o.sink != nil {
		_ = o.sink.Close()
		o.sink = nil
	}
	name := filepath.Join(o.dir, o.file+"-"+day+".log")
	f, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	o.sink, o.day = f, day
	o.prune(now)
	return f, nil
}

// prune removes dated files past KeepDays. It runs once per rotation, not per
// line.
func (o *Output) prune(now time.Time) {
	entries, err := os.ReadDir(o.dir)
	if err != nil {
		return
	}
	cutoff := now.AddDate(0, 0, -o.keepDays)
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, o.file+"-") || !strings.HasSuffix(name, ".log") {
			continue
		}
		day, err := time.ParseInLocation("2006-01-02", strings.TrimSuffix(strings.TrimPrefix(name, o.file+"-"), ".log"), now.Location())
		if err != nil || !day.Before(cutoff) {
			continue
		}
		_ = os.Remove(filepath.Join(o.dir, name))
	}
}
