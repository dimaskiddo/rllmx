package rtk

import (
	"fmt"
	"regexp"
	"strings"
)

// The passing rows each runner prints once per test, which a passing run makes
// most of the output. Everything else is kept as it came.
var (
	reCargoPass    = regexp.MustCompile(`^test .+ \.\.\. ok$`)
	reCargoIgnored = regexp.MustCompile(`^test .+ \.\.\. ignored$`)
	reJSPass       = regexp.MustCompile(`^(?:\s*[✓✔√] .*|PASS \S.*)$`)
	reMavenPass    = regexp.MustCompile(`^(?:\[INFO\] Running \S+|\[INFO\] Tests run: \d+, Failures: 0, Errors: 0, .* --? in \S+)$`)
)

// collapsePassing replaces each run of passing rows with one count, in place of
// the run. A lone row stays, because its count would be longer and it names the
// test. A block with none comes back as it was.
func collapsePassing(in string, pass func(string) bool, label string) string {
	lines := strings.Split(in, "\n")
	out := make([]string, 0, len(lines))
	var run []string
	flush := func() {
		if len(run) >= minPassRun {
			out = append(out, fmt.Sprintf("... %d %s dropped", len(run), label))
		} else {
			out = append(out, run...)
		}
		run = run[:0]
	}
	for _, line := range lines {
		if pass(line) {
			run = append(run, line)
			continue
		}
		flush()
		out = append(out, line)
	}
	flush()
	if len(out) == len(lines) {
		return in
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n")
}

// cargoTest counts what passed and keeps the rest: every failure line, the
// failures section, a test's own output, every test result line, and the
// progress noise collapsed as a build log does.
func cargoTest(in string) string {
	if !reCargoResult.MatchString(in) && !reCargoRow.MatchString(in) {
		return in
	}
	return buildOutput(collapsePassing(collapsePassing(in, reCargoPass.MatchString, "passing tests"), reCargoIgnored.MatchString, "ignored tests"))
}

// jsTest counts the passing rows of a vitest or jest text report and keeps the
// failures, the failed-test section and both summaries.
func jsTest(in string) string {
	if !reJSSummary.MatchString(in) && !reJestSummary.MatchString(in) && !reJestRow.MatchString(in) {
		return in
	}
	return collapsePassing(in, reJSPass.MatchString, "passing tests")
}

// mavenTest drops the per-class start and the passing class summaries, and
// keeps the failing class, its output, the totals and the reactor summary.
func mavenTest(in string) string {
	if !reMavenTotals.MatchString(in) {
		return in
	}
	return collapsePassing(mavenNoise(in), reMavenPass.MatchString, "passing Maven rows")
}
