package rtk

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	reGradleHead = regexp.MustCompile(`(?m)^(> Task :|Starting a Gradle Daemon|> Configure project )`)
	reGradleTail = regexp.MustCompile(`(?m)^BUILD (SUCCESSFUL|FAILED) in `)
	reMavenHead  = regexp.MustCompile(`(?m)^\[INFO\] Scanning for projects`)
	reMavenTail  = regexp.MustCompile(`(?m)^\[INFO\] BUILD (SUCCESS|FAILURE)`)

	reGradleTask   = regexp.MustCompile(`^> Task :\S+( (UP-TO-DATE|NO-SOURCE|FROM-CACHE|SKIPPED))?$`)
	reGradleAnyRow = regexp.MustCompile(`^> Task :`)
	reGradleEnd    = regexp.MustCompile(`^(BUILD (SUCCESSFUL|FAILED)\b|\d+ actionable tasks?:|Deprecated Gradle features)`)
	reGradleChrome = regexp.MustCompile(`^(Starting a Gradle Daemon.*|Daemon will be stopped at the end of the build|Reusing configuration cache\.|Configuration cache entry (stored|reused)\.|> Configure project \S+|Calculating task graph as .*|To honour the JVM settings .*|Deprecated Gradle features were used in this build, making it incompatible with Gradle \d\S*|You can use '--warning-mode all' to show the individual deprecation warnings and determine if they come from your own scripts or plugins\.|For more on this, please refer to https://docs\.gradle\.org/\S+ in the Gradle documentation\.)$`)
	reGradleTry    = regexp.MustCompile(`^> (Run with --\S+ .*|Get more help at https://help\.gradle\.org\.?)$`)
	reGradleTest   = regexp.MustCompile(`^\S+ > .+ (PASSED|SKIPPED)$`)

	reMavenPlugin = regexp.MustCompile(`^\[INFO\] --- \S+ \(\S+\) @ \S+ ---$`)
	reMavenRule   = regexp.MustCompile(`^\[INFO\] -{10,}$`)
	reMavenBare   = regexp.MustCompile(`^\[(INFO|ERROR|WARNING)\]\s*$`)
	reMavenHelp   = regexp.MustCompile(`^\[ERROR\] (-> \[Help \d+\]|\[Help \d+\] http\S+|Re-run Maven using the -X switch to enable full debug logging\.|To see the full stack trace of the errors, re-run Maven with the -e switch\.|For more information about the errors and possible solutions, please read the following articles:)$`)
	reMavenXfer   = regexp.MustCompile(mavenTransferPattern)
)

// gradleOutput drops what Gradle prints to show it is moving: daemon and
// configuration-cache lines, the deprecation notice, the "Try" help block, and
// the task rows. A task row stays when anything but another task row follows it,
// because it names the task that printed that output, and a failed task keeps
// its row. Passing and skipped test rows become a count; a failed test, a trace
// and every other line stay.
func gradleOutput(in string) string {
	lines := strings.Split(in, "\n")
	drop := make([]bool, len(lines))
	for i := 0; i < len(lines); i++ {
		switch {
		case reGradleChrome.MatchString(lines[i]):
			drop[i] = true
		case lines[i] == "* Try:":
			drop[i] = true
			for j := i + 1; j < len(lines) && reGradleTry.MatchString(lines[j]); j++ {
				drop[j] = true
				i = j
			}
		}
	}
	next := func(i int) string {
		for j := i + 1; j < len(lines); j++ {
			if !drop[j] && strings.TrimSpace(lines[j]) != "" {
				return lines[j]
			}
		}
		return ""
	}
	quiet := make([]bool, len(lines))
	for i, l := range lines {
		if drop[i] || !reGradleTask.MatchString(l) {
			continue
		}
		n := next(i)
		quiet[i] = n == "" || reGradleAnyRow.MatchString(n) || reGradleEnd.MatchString(n)
	}
	out := make([]string, 0, len(lines))
	run, blank := 0, false
	var held string
	flush := func() {
		switch {
		case run == 1:
			out = append(out, held)
		case run > 1:
			out = append(out, fmt.Sprintf("... %d Gradle tasks dropped", run))
		}
		run = 0
	}
	for i, l := range lines {
		switch {
		case drop[i]:
			continue
		case quiet[i]:
			if run == 0 {
				held = l
			}
			run++
			continue
		}
		flush()
		if strings.TrimSpace(l) == "" {
			if blank {
				continue
			}
			blank = true
		} else {
			blank = false
		}
		out = append(out, l)
	}
	flush()
	res := strings.TrimRight(strings.Join(out, "\n"), "\n")
	return collapsePassing(res, reGradleTest.MatchString, "passing or skipped tests")
}

// mavenNoise drops the lines Maven prints around its work: the plugin header
// above each goal, the rules of dashes, empty log rows and the help paragraph
// after a failure, and counts runs of artifact transfers. Errors, the resume
// command, the reactor summary and everything else stay.
func mavenNoise(in string) string {
	lines := strings.Split(in, "\n")
	kept := make([]string, 0, len(lines))
	for _, l := range lines {
		if reMavenPlugin.MatchString(l) || reMavenRule.MatchString(l) || reMavenBare.MatchString(l) || reMavenHelp.MatchString(l) {
			continue
		}
		kept = append(kept, l)
	}
	return collapsePassing(strings.Join(kept, "\n"), reMavenXfer.MatchString, "Maven transfers")
}

// mavenBuild reads a Maven run that has no test summary.
func mavenBuild(in string) string {
	if !reMavenHead.MatchString(in) && !reMavenTail.MatchString(in) {
		return in
	}
	return mavenNoise(in)
}
