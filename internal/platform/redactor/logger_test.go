package redactor

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newFileLogger(t *testing.T) (*Logger, string) {
	t.Helper()
	dir := t.TempDir()
	out, err := NewOutput(Options{Dir: dir, File: "rllmx", Level: LevelDebug})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.Close() })
	return out.Logger(), dir
}

func readLines(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.log"))
	if err != nil || len(files) != 1 {
		t.Fatalf("files = %v, err = %v", files, err)
	}
	b, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func TestALongMessageIsCutBeforeTheSink(t *testing.T) {
	l, dir := newFileLogger(t)
	l.Infof("%s", strings.Repeat("x", maxMessage+100))
	lines := readLines(t, dir)
	if len(lines) != 1 {
		t.Fatalf("%d lines", len(lines))
	}
	_, msg, ok := strings.Cut(lines[0], ": ")
	if !ok || len(msg) != maxMessage {
		t.Fatalf("a %d-byte message reached the sink as %d bytes", maxMessage+100, len(msg))
	}
}

func TestTheLoggerScrubsASecretAndDropsALineBelowTheLevel(t *testing.T) {
	out, err := NewOutput(Options{Dir: t.TempDir(), File: "rllmx", Level: LevelInfo})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.Close() })
	l := out.Logger()
	l.Infof("hello sk-abcdefghijkl world")
	l.Debugf("a debug line")
	lines := readLines(t, out.dir)
	if len(lines) != 1 {
		t.Fatalf("lines = %q", lines)
	}
	if strings.Contains(lines[0], "sk-abcdefghij") || !strings.Contains(lines[0], "hello") {
		t.Fatalf("line = %q", lines[0])
	}
}

func TestWithCarriesAFieldAndScrubsIt(t *testing.T) {
	l, dir := newFileLogger(t)
	l.With("token", "sk-abcdefghijkl").Infof("m")
	lines := readLines(t, dir)
	if len(lines) != 1 || strings.Contains(lines[0], "sk-abcdefghij") || !strings.Contains(lines[0], "token=") {
		t.Fatalf("lines = %q", lines)
	}
}

// A module that logs through the standard library reaches the same handler, so
// a token it prints is scrubbed before it lands in the file.
func TestAStandardLibraryLineReachesTheSameScrubber(t *testing.T) {
	dir := t.TempDir()
	out, err := NewOutput(Options{Dir: dir, File: "rllmx", Level: LevelInfo})
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	stdlog := slog.NewLogLogger(out.Handler(), slog.LevelInfo)
	stdlog.Print("upstream said: Authorization: Bearer sk-abcdefgh1234")
	line := strings.Join(readLines(t, dir), "\n")
	if strings.Contains(line, "sk-abcdefgh1234") || strings.Contains(line, "Bearer sk-") {
		t.Fatalf("a token reached the file: %q", line)
	}
	if !strings.Contains(line, Redacted) {
		t.Fatalf("the line was not scrubbed: %q", line)
	}
}

func TestLogLinesCarryTheLevelAndNeverASecret(t *testing.T) {
	dir := t.TempDir()
	var tee []string
	out, err := NewOutput(Options{
		Dir: dir, File: "rllmx", Level: LevelInfo, Env: "production",
		Tee: func(level string, at time.Time, message string) { tee = append(tee, message) },
	})
	if err != nil {
		t.Fatal(err)
	}
	l := out.Logger()
	l.Infof("hello key sk-abcdefghijklmnop end")
	l.Debugf("a debug line is dropped")
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries = %v, err = %v", entries, err)
	}
	b, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	line := string(b)
	if !strings.Contains(line, "production.INFO:") || strings.Contains(line, "sk-abcdefghij") {
		t.Fatalf("line = %q", line)
	}
	if strings.Contains(line, "debug line") {
		t.Fatal("a line below the level reached the file")
	}
	if len(tee) != 1 || strings.Contains(tee[0], "sk-abcdefghij") {
		t.Fatalf("the console ring saw %q", tee)
	}
}
