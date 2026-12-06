package tests

import (
	"fmt"
	"sync"

	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
)

// Log keeps what the logger writes, for a test that asserts on a line. It has
// the methods redactor.Log declares, by shape, so it needs no import of it.
type Log struct {
	mu    sync.Mutex
	lines []string
}

func (l *Log) add(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, s)
}

// Lines returns a copy of everything logged so far.
func (l *Log) Lines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

func (l *Log) Debug(args ...any)            { l.add(fmt.Sprint(args...)) }
func (l *Log) Info(args ...any)             { l.add(fmt.Sprint(args...)) }
func (l *Log) Warn(args ...any)             { l.add(fmt.Sprint(args...)) }
func (l *Log) Error(args ...any)            { l.add(fmt.Sprint(args...)) }
func (l *Log) Debugf(f string, args ...any) { l.add(fmt.Sprintf(f, args...)) }
func (l *Log) Infof(f string, args ...any)  { l.add(fmt.Sprintf(f, args...)) }
func (l *Log) Warnf(f string, args ...any)  { l.add(fmt.Sprintf(f, args...)) }
func (l *Log) Errorf(f string, args ...any) { l.add(fmt.Sprintf(f, args...)) }

// With carries the field into the line, so a test reading Lines still sees it.
func (l *Log) With(key string, value any) redactor.Log {
	l.add(key + "=" + fmt.Sprint(value))
	return l
}

// In names no module here: the fake records the line as it came.
func (l *Log) In(module string) redactor.Log { return l }
