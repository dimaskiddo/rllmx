package tests

import (
	"os"
	"path"
	"regexp"
	"strings"
	"testing"
)

var (
	amd64Level = regexp.MustCompile(`GOAMD64=(v\d)`)
	goreleaser = regexp.MustCompile(`(?m)^\s+goamd64:\s*\n((?:\s+-\s+\S+\n?)+)`)
)

// An amd64 build compiled for a newer level than v1 dies with SIGILL on a CPU
// without AVX2, and an environment override would do it silently. Every place
// that builds the release pins the baseline.
func TestTheBuildPinsTheBaselineCPU(t *testing.T) {
	for _, name := range []string{"../Makefile", "../Dockerfile"} {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), "GOAMD64=") {
			t.Errorf("%s does not pin GOAMD64", name)
		}
		for _, m := range amd64Level.FindAllStringSubmatch(string(raw), -1) {
			if m[1] != "v1" {
				t.Errorf("%s builds for GOAMD64=%s, want v1", name, m[1])
			}
		}
	}
	if raw, err := os.ReadFile("../Makefile"); err == nil && !strings.Contains(string(raw), "BUILD_GOAMD64      := v1") {
		t.Error("the Makefile's BUILD_GOAMD64 is not v1")
	}

	raw, err := os.ReadFile("../.goreleaser.yml")
	if err != nil {
		t.Fatal(err)
	}
	m := goreleaser.FindStringSubmatch(string(raw))
	if m == nil {
		t.Fatal(".goreleaser.yml sets no goamd64")
	}
	if levels := strings.Fields(strings.ReplaceAll(m[1], "-", " ")); len(levels) != 1 || levels[0] != "v1" {
		t.Errorf(".goreleaser.yml goamd64 is %v, want [v1]", levels)
	}
}

// hidesProfile reports whether an ignore rule matches the profile itself, so the
// scratch directories `make pgo` creates can stay ignored.
func hidesProfile(rule string) bool {
	rule = strings.Trim(rule, "/")
	for _, name := range []string{"default.pgo", "cmd/rllmx/default.pgo", "cmd/rllmx", "cmd"} {
		if ok, _ := path.Match(rule, name); ok {
			return true
		}
	}
	return false
}

// default.pgo is read by `go build` only when it exists and reaches the build
// context, so a rule that ignores it turns the optimization off without a word.
func TestTheProfileReachesTheBuild(t *testing.T) {
	for _, name := range []string{"../.gitignore", "../.dockerignore"} {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "!") {
				continue
			}
			if hidesProfile(line) {
				t.Errorf("%s has %q, which can hide cmd/rllmx/default.pgo", name, line)
			}
		}
	}
	if info, err := os.Stat("../cmd/rllmx/default.pgo"); err != nil || info.Size() == 0 {
		t.Errorf("cmd/rllmx/default.pgo is missing or empty (make pgo writes it): %v", err)
	}
}
