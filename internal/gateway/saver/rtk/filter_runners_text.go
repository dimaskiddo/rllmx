package rtk

import (
	"regexp"
	"strings"
)

var (
	rePytestHead = regexp.MustCompile(`=== test session starts`)
	// rePytestTail is the summary pytest prints last, with or without the header
	// a quiet run never shows.
	rePytestTail = regexp.MustCompile(`(?m)^(=+ )?(\d+ (passed|failed|errors?|skipped|xfailed|xpassed|warnings?|deselected|rerun)(, | )?)+ in [\d.]+s( \([\d:]+\))?( =+)?$`)
	// A quiet run prints "path.py ..F.. [ 40%]"; a verbose run one row per test.
	reQuietRow   = regexp.MustCompile(`^(\S+\.py [.sx]+\s*(\[\s*\d+%\])?|[.sx]+\s*\[\s*\d+%\])$`)
	reVerboseRow = regexp.MustCompile(`^\S+\.py::.* (PASSED|SKIPPED|XFAIL)( \(.*\))?( +\[\s*\d+%\])?$`)

	// PHPUnit prints a progress row per sixty tests: a row of dots and skips with
	// no F or E in it passed. Its version and runtime lines are the banner, which is
	// told by the version line; the random seed stays because it reproduces a
	// failure.
	rePHPProgress = regexp.MustCompile(`^[.SIRW]+\s+\d+ / \d+ \(\s*\d+%\)$`)
	rePHPVersion  = regexp.MustCompile(`(?m)^PHPUnit \S+ by Sebastian Bergmann and contributors\.$`)
	rePHPBanner   = regexp.MustCompile(`^(PHPUnit \S+ by Sebastian Bergmann and contributors\.|Runtime:\s.*|Configuration:\s.*)$`)

	reGoRunNoise = regexp.MustCompile(`^=== (RUN|PAUSE|CONT|NAME)\s`)
	reGoVerdict  = regexp.MustCompile(`^\s*--- (PASS|FAIL|SKIP): `)
	reGoPass     = regexp.MustCompile(`^\s*--- (PASS|SKIP): \S+ \(\d+(\.\d+)?s\)$`)
	reGoNoTest   = regexp.MustCompile(`(?m)^\?\s+\S+\s+\[no test files\]$`)
	reGoVerbose  = regexp.MustCompile(`(?m)^(=== RUN |--- (PASS|FAIL|SKIP): )`)
)

// pytestOutput drops only what the runner prints for a passing test: a progress
// row with no failure in it, and a verbose PASSED, SKIPPED or XFAIL row. The
// header, a test's own output, the failures, the warnings and the summaries
// stay as they came, with the colour removed.
func pytestOutput(in string) string {
	text := in
	if strings.Contains(text, "\x1b") {
		text = reAnsiCSI.ReplaceAllString(text, "")
	}
	text = collapsePassing(text, reVerboseRow.MatchString, "passing or skipped tests")
	return collapsePassing(text, reQuietRow.MatchString, "progress rows")
}

// goTestText reads go test's plain output. A RUN, PAUSE, CONT or NAME line is
// noise only when the next line is another of them or a verdict: with anything
// else after it, it says which test printed that output; the last line of the
// block is kept, since a run that hung ends on the test it was in. Runs of passing and
// skipped verdicts, and of packages with no tests, become counts; every failure
// and every other line stays.
func goTestText(in string) string {
	lines := strings.Split(in, "\n")
	kept := make([]string, 0, len(lines))
	for i, l := range lines {
		if reGoRunNoise.MatchString(l) && i+1 < len(lines) && (reGoRunNoise.MatchString(lines[i+1]) || reGoVerdict.MatchString(lines[i+1])) {
			continue
		}
		kept = append(kept, l)
	}
	out := collapsePassing(strings.Join(kept, "\n"), reGoPass.MatchString, "passing or skipped tests")
	return collapsePassing(out, reGoNoTest.MatchString, "packages without tests")
}

// goTestTextShape reports plain go test output: verbose markers anywhere in the
// two windows, or a run of packages with no tests.
func goTestTextShape(head, tail string) bool {
	return reGoVerbose.MatchString(head) || reGoVerbose.MatchString(tail) || len(reGoNoTest.FindAllString(head, 3)) >= 3
}

// runner is a test runner whose passing rows collapse the way vitest's do. The
// summary it prints last is how it is told apart from its neighbours.
type runner struct {
	tail *regexp.Regexp
	pass func(string) bool
	// progress names rows that count tests without naming them, such as PHPUnit's
	// sixty-dot rows, so their count is not mistaken for a number of tests.
	progress func(string) bool
	// drop names lines that carry nothing the run needs, such as a banner, and only
	// applies to a block that has the banner's anchor line.
	drop   func(string) bool
	anchor *regexp.Regexp
}

var runners = []runner{
	{tail: regexp.MustCompile(`(?m)^Ran \d+ tests? across \d+ files?`), pass: func(l string) bool { return strings.HasPrefix(l, "(pass) ") }},
	{tail: regexp.MustCompile(`(?m)^(ok|FAILED) \| \d+ passed`), pass: regexp.MustCompile(`^\S.* \.\.\. ok \(\d+(\.\d+)?m?s\)$`).MatchString},
	{tail: regexp.MustCompile(`(?m)^\s+Summary \[\s*[\d.]+s\] \d+ tests? run`), pass: regexp.MustCompile(`^\s+PASS \[\s*[\d.]+s\] \S`).MatchString},
	{tail: regexp.MustCompile(`(?m)^\d+% tests passed, \d+ tests failed out of \d+`), pass: regexp.MustCompile(`^\s*\d+/\d+ Test\s+#\d+: .*Passed\s+[\d.]+ sec$`).MatchString},
	{tail: regexp.MustCompile(`(?m)^\s+\d+ passed \(`), pass: regexp.MustCompile(`^\s+[✓✔] +\d+ .*\(\d+(\.\d+)?m?s\)$`).MatchString},
	{tail: regexp.MustCompile(`(?m)^(\s+\d+ passing \(|ℹ tests \d+)`), pass: reJSPass.MatchString},
	{tail: regexp.MustCompile(`(?m)^(\s+Tests:\s+\d+|OK \(\d+ tests?|Tests: \d+, Assertions: \d+)`), pass: reJSPass.MatchString,
		progress: rePHPProgress.MatchString, drop: rePHPBanner.MatchString, anchor: rePHPVersion},
	{tail: regexp.MustCompile(`(?m)^\[info\] (Tests: succeeded \d+|Passed: Total \d+)`), pass: func(l string) bool {
		return strings.HasPrefix(l, "[info] - ") && !strings.Contains(l, "*** FAILED ***") && !strings.Contains(l, "!!!") && !strings.Contains(l, "(pending)")
	}},
}

func runnerFor(tail string) *runner {
	for i := range runners {
		if runners[i].tail.MatchString(tail) {
			return &runners[i]
		}
	}
	return nil
}

// runnerText counts the passing rows of the runner the block's summary names and
// keeps everything else.
func runnerText(in string) string {
	r := runnerFor(tailOf(in, tailWindow))
	if r == nil {
		return in
	}
	if r.drop != nil && r.anchor.MatchString(in) {
		in = dropLines(in, r.drop)
	}
	in = collapsePassing(in, r.pass, "passing tests")
	if r.progress != nil {
		in = collapsePassing(in, r.progress, "progress rows")
	}
	return in
}
