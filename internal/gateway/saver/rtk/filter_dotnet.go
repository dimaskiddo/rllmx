package rtk

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	reDotnetHead = regexp.MustCompile(`(?m)^(MSBuild version \S+ for \.NET|Microsoft \(R\) Build Engine|\s+Determining projects to restore\.\.\.|Test run for \S+ \()`)
	reDotnetTail = regexp.MustCompile(`(?m)^(Build (succeeded|FAILED)\.|Time Elapsed \d\d:\d\d:\d\d|\s+\d+ (Warning|Error)\(s\)|(Passed|Failed)!\s+- Failed:|Test summary: total:)`)

	reDotnetBanner = regexp.MustCompile(`^(MSBuild version \S+ for \.NET|Microsoft \(R\) Build Engine version \S+.*|Copyright \(C\) Microsoft Corporation.*|\s+Determining projects to restore\.\.\.|\s+All projects are up-to-date for restore\.|\s+Restored \S+ \(in [\d.]+ ?(ms|sec|s)\)\.?|VSTest version \S+.*|Starting test execution, please wait\.\.\.|A total of \d+ test files? matched the specified pattern\.)$`)
	reDotnetBuilt  = regexp.MustCompile(`^Build (succeeded|FAILED)\.$`)
	reDotnetDiag   = regexp.MustCompile(`: (error|warning) [A-Z]{2,}\d+: `)
	reDotnetPass   = regexp.MustCompile(`^\s+Passed \S.* \[<? ?[\d.]+ ?(ms|s|m)\]$`)
)

// dotnetOutput reads a dotnet build or test run. MSBuild prints each diagnostic
// as it finds it and again under the final verdict, so a row below the verdict
// that already appeared above it is replaced by one count. The version banner,
// the restore progress and the test host's start-up lines go, and passed test
// rows become a count; a failed test keeps its message and trace, and every
// other line stays.
func dotnetOutput(in string) string {
	lines := strings.Split(in, "\n")
	out := make([]string, 0, len(lines))
	seen := map[string]bool{}
	verdict, repeated, slot := false, 0, -1
	for _, l := range lines {
		if reDotnetBanner.MatchString(l) {
			continue
		}
		t := strings.TrimSpace(l)
		if reDotnetBuilt.MatchString(t) {
			verdict = true
		}
		if reDotnetDiag.MatchString(l) {
			if verdict && seen[t] {
				repeated++
				if slot < 0 {
					out = append(out, "")
					slot = len(out) - 1
				}
				continue
			}
			seen[t] = true
		}
		out = append(out, l)
	}
	if slot >= 0 {
		out[slot] = fmt.Sprintf("(%d diagnostics repeated above)", repeated)
	}
	return collapsePassing(strings.TrimRight(strings.Join(out, "\n"), "\n"), reDotnetPass.MatchString, "passing tests")
}
