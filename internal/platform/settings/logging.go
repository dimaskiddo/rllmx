package settings

import (
	"fmt"

	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
)

// LogOutput is where a log entry goes: the file, the standard output, or both.
type LogOutput struct {
	File   bool
	Stdout bool
}

// ParseLogOutput reads a LOG_OUTPUT value. Empty means both, the value a
// default install runs with.
func ParseLogOutput(v string) (LogOutput, error) {
	switch v {
	case "file":
		return LogOutput{File: true}, nil
	case "stdout":
		return LogOutput{Stdout: true}, nil
	case "", "both":
		return LogOutput{File: true, Stdout: true}, nil
	}
	return LogOutput{}, fmt.Errorf("settings: LOG_OUTPUT: must be file, stdout or both")
}

// CheckLogging reads LOG_OUTPUT and LOG_LEVEL. Both decide how much is written
// where, not where the program connects or whom it trusts, so an unreadable one
// keeps its default and is reported. The channels are built before this runs,
// so each reader falls back on its own too.
func CheckLogging(env Env, n *Notices) {
	if _, err := ParseLogOutput(env.String("LOG_OUTPUT", "both")); err != nil {
		n.warn("LOG_OUTPUT", "must be file, stdout or both", "both")
	}
	if _, err := redactor.ParseLevel(env.String("LOG_LEVEL", "info")); err != nil {
		n.warn("LOG_LEVEL", "must be debug, info, warning or error", "info")
	}
}
