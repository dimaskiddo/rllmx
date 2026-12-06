// Package logx holds the process logger. The configuration builds it once at
// start; every package reads it through here rather than passing it down
// through constructors, because a log call must never fail for want of a
// parameter.
package logx

import (
	"sync/atomic"

	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
)

var current atomic.Pointer[redactor.Logger]

// Set installs the process logger. It runs once, before any runner starts.
func Set(l *redactor.Logger) { current.Store(l) }

// L returns the process logger. Before Set, or in a test that never installed
// one, it discards every line.
func L() *redactor.Logger {
	if l := current.Load(); l != nil {
		return l
	}
	return discard
}

// discard is the logger used before one is installed. It has no sinks, so its
// calls format nothing.
var discard = redactor.NewDiscard()
