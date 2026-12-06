package config

import (
	"os"
	"testing"
)

// TestMain keeps a test start from making a log folder in the package directory.
func TestMain(m *testing.M) {
	_ = os.Setenv("LOG_OUTPUT", "stdout")
	os.Exit(m.Run())
}
