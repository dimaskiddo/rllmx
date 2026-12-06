package settings

import (
	"os"
	"strconv"
	"strings"
)

// Env is where a setting is read: the process environment first, then the
// values of the env file. A value that is set but empty counts as unset, so the
// default applies.
type Env struct {
	file map[string]string
}

// NewEnv reads the process environment over the env file a start loaded.
func NewEnv(file map[string]string) Env { return Env{file: file} }

// FixedEnv returns exactly the values it is given, ignoring the process
// environment. A test uses it, and so does anything that has already resolved
// its values.
func FixedEnv(vars map[string]string) Env { return Env{file: vars} }

// Lookup returns the value of a variable and whether it is set.
func (e Env) Lookup(name string) (string, bool) {
	if e.file == nil {
		v, ok := os.LookupEnv(name)
		return v, ok && v != ""
	}
	if v, ok := os.LookupEnv(name); ok && v != "" {
		return v, true
	}
	v, ok := e.file[name]
	return v, ok && v != ""
}

// String returns a variable, or def when it is unset.
func (e Env) String(name, def string) string {
	if v, ok := e.Lookup(name); ok {
		return v
	}
	return def
}

// Int returns a variable as an integer, or def when it is unset or unreadable.
func (e Env) Int(name string, def int) int {
	v, ok := e.Lookup(name)
	if !ok {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return def
	}
	return n
}
