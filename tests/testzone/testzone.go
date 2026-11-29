// Package testzone pins the process clock for packages whose stored fixtures
// and expected strings were written in UTC.
package testzone

import (
	"os"
	"testing"
	"time"
)

// Main pins time.Local to UTC and runs the tests. A test that exercises another
// zone swaps time.Local itself and restores it, so the pin is only the default.
func Main(m *testing.M) {
	time.Local = time.UTC
	os.Exit(m.Run())
}
