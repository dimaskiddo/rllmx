// Package saver shrinks one translated request before it is sent: tool output
// is compacted, bulky context may go through the Headroom sidecar, and a
// configured system prompt is appended. Every step fails open: a request is
// only ever made smaller or left as it was.
package rtk

import (
	"slices"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/platform/text"
)

// Caps bound what one filter may read and emit, so a crafted tool result can
// never cost more memory here than it already did in the body.
const (
	rawCap          = 10 << 20 // a larger block is passed through untouched
	minCompress     = 500      // bytes; tiny results are not worth the rewrite
	detectWindow    = 1024     // how much of the head the detector reads
	tailWindow      = 1024     // how much of the tail it reads, where a run sums up
	repeatMinLen    = 8        // a shorter line is never counted as a repeat
	minPassRun      = 2        // a lone passing row is kept: its count would be longer
	logMaxCommits   = 50       // commits shown; the rest are counted
	logBodyLines    = 3        // body lines kept after a commit's subject
	truncHead       = 120
	truncTail       = 60
	truncMinLines   = 250
	numberedRatio   = 0.7
	lsExtTop        = 5
	keepDeprecation = 3
	keepWarnings    = 5
)

// filter compresses one tool result.
type filter struct {
	name string
	fn   func(string) string
}

// filters is the set the detector may choose from.
var filters = []filter{
	{"git-log", gitLog},
	{"git-diff", gitDiff},
	{"git-status", gitStatus},
	{"cargo-test", cargoTest},
	{"js-test", jsTest},
	{"maven-test", mavenTest},
	{"tsc", tscOutput},
	{"pytest", pytestOutput},
	{"go-test-text", goTestText},
	{"xcodebuild", xcodebuildOutput},
	{"ansible", ansibleOutput},
	{"terraform", terraformOutput},
	{"pre-commit", preCommitOutput},
	{"spring-boot", springBootOutput},
	{"pulumi", pulumiOutput},
	{"monorepo", monorepoOutput},
	{"rubocop", rubocopOutput},
	{"psql", psqlOutput},
	{"rspec", rspecOutput},
	{"dotnet", dotnetOutput},
	{"gradle", gradleOutput},
	{"maven-build", mavenBuild},
	{"docker-build", buildKitOutput},
	{"docker-pull", dockerPull},
	{"test-runner", runnerText},
	{"go-test", goTestOutput},
	{"build-output", buildOutput},
	{"grep", grepOutput},
	{"find", findOutput},
	{"tree", treeOutput},
	{"ls", lsOutput},
	{"search-list", searchList},
	{"read-numbered", readNumbered},
	{"dedup-log", dedupLog},
	{"smart-truncate", smartTruncate},
}

// detect picks the filter for a block of tool output, or nil when nothing fits.
// The order is the reference's: the most specific shape first, the generic
// collapse last.
func detect(body string) *filter {
	head := body
	if len(head) > detectWindow {
		head = text.CutBytes(head, detectWindow)
	}
	tail := tailOf(body, tailWindow)
	switch {
	case reCommitHeader.MatchString(head):
		return byName("git-log")
	case reDiffHead.MatchString(head), reDiffHunk.MatchString(head):
		return byName("git-diff")
	case reStatusLine.MatchString(head):
		return byName("git-status")
	case reCargoResult.MatchString(tail), reCargoRun.MatchString(head) && reCargoRow.MatchString(head):
		return byName("cargo-test")
	case reMavenTotals.MatchString(tail):
		return byName("maven-test")
	case reJSSummary.MatchString(tail), reJestSummary.MatchString(tail) && !rePHPSummary.MatchString(tail), reJestRow.MatchString(head):
		return byName("js-test")
	case reDotnetHead.MatchString(head), reDotnetTail.MatchString(tail):
		return byName("dotnet")
	case reTscRow.MatchString(head), reTscPretty.MatchString(head):
		return byName("tsc")
	case rePytestHead.MatchString(head), rePytestTail.MatchString(tail):
		return byName("pytest")
	case isGoTestJSON(head):
		return byName("go-test")
	case goTestTextShape(head, tail):
		return byName("go-test-text")
	case runnerFor(tail) != nil:
		return byName("test-runner")
	case reXcodeHead.MatchString(head), reXcodeTail.MatchString(tail):
		return byName("xcodebuild")
	case reRspecTail.MatchString(tail):
		return byName("rspec")
	case reSpringHead.MatchString(head):
		return byName("spring-boot")
	case rePulumiHead.MatchString(head):
		return byName("pulumi")
	case reMonorepoHead.MatchString(head):
		return byName("monorepo")
	case reRubocopHead.MatchString(head):
		return byName("rubocop")
	case psqlShape(head):
		return byName("psql")
	case reAnsibleHead.MatchString(head):
		return byName("ansible")
	case reTerraformHead.MatchString(head), reTerraformTail.MatchString(tail):
		return byName("terraform")
	case rePreCommitHead.MatchString(head):
		return byName("pre-commit")
	case reGradleHead.MatchString(head), reGradleTail.MatchString(tail):
		return byName("gradle")
	case reMavenHead.MatchString(head), reMavenTail.MatchString(tail):
		return byName("maven-build")
	case reBuildKit.MatchString(head):
		return byName("docker-build")
	case reDockerLayer.MatchString(head):
		return byName("docker-pull")
	case progressThenDiagnostics(head):
		return byName("grep")
	case reBuildLine.MatchString(head), reBuildTail.MatchString(tail):
		return byName("build-output")
	case mostlyPorcelain(head):
		return byName("git-status")
	}
	lines := nonEmptyLines(head)
	if anyGrepLine(lines[:min(len(lines), 5)]) {
		return byName("grep")
	}
	if len(lines) >= 3 && allPathLike(lines) {
		return byName("find")
	}
	switch {
	case reTreeGlyph.MatchString(head):
		return byName("tree")
	case reLSTotal.MatchString(head), countLSRows(head) >= 3:
		return byName("ls")
	case reSearchHead.MatchString(head):
		return byName("search-list")
	case len(lines) >= truncMinLines && lineNumbered(lines):
		return byName("read-numbered")
	case len(lines) >= 5:
		return byName("dedup-log")
	}
	if strings.Count(body, "\n")+1 >= truncMinLines {
		return byName("smart-truncate")
	}
	return nil
}

func byName(name string) *filter {
	i := slices.IndexFunc(filters, func(f filter) bool { return f.name == name })
	if i < 0 {
		return nil
	}
	return &filters[i]
}

// heldFilters are the filters that would drop what a model needs and have no
// way to say how to get it back: the middle of a file that was read, or the
// middle of an output nobody can fetch again. A block that matches one is left
// exactly as it came, with no fall through to another filter, which could mangle
// it differently.
var heldFilters = map[string]bool{"read-numbered": true, "smart-truncate": true}

// readTools are the tools whose results are file contents: a later Edit has to
// match them byte for byte, so they are never touched.
var readTools = map[string]bool{
	"read": true, "read_file": true, "readfile": true, "read_file_v2": true, "view": true, "view_file": true,
}

// isReadTool reports a tool whose output is file content, whatever its case.
func isReadTool(name string) bool { return readTools[strings.ToLower(name)] }

// Compress runs detection and accepts the result only when it is non-empty
// and strictly smaller than the input. It returns the text and the filter that
// was used, or the input unchanged and "" when nothing applied. tool is the name
// of the tool that produced the text, or "" when it is not known: a Read tool is
// never touched, and an unknown one is not normalised, because it could be a
// reader under another name.
func Compress(text, tool string) (string, string) {
	if len(text) < minCompress || len(text) > rawCap || isReadTool(tool) {
		return text, ""
	}
	base := text
	if tool != "" && !diffText(text) {
		base = normalize(text)
		if collapsed := collapseRepeats(base); len(collapsed) < len(base) {
			base = collapsed
		}
	}
	out, name := base, ""
	if f := detect(base); f != nil && !heldFilters[f.name] {
		if res := f.fn(base); res != "" && res != base {
			out, name = res, f.name
		}
	}
	// A filter that saves nothing must not discard the normalisation.
	if out == "" || len(out) >= len(text) {
		out, name = base, ""
	}
	if out == "" || len(out) >= len(text) {
		return text, ""
	}
	if name == "" {
		name = "normalize"
	}
	return out, name
}

// diffText reports a block that carries a diff anywhere in it: trailing blanks
// and carriage returns are part of its changes, so they are never stripped. A
// `git show` or `git log -p` opens with a header that can run past any window.
func diffText(body string) bool {
	return strings.HasPrefix(body, "diff --git ") || strings.Contains(body, "\ndiff --git ") ||
		strings.HasPrefix(body, "@@ ") || strings.Contains(body, "\n@@ ")
}

// normalize removes bytes that were never displayed: colour codes and window
// titles, the earlier frames of a progress line redrawn with a carriage return,
// and trailing blanks. The result is used only when it is shorter.
func normalize(text string) string {
	if !needsNormalize(text) {
		return text
	}
	out := text
	if strings.Contains(out, "\x1b") {
		out = reAnsiOSC.ReplaceAllString(out, "")
		out = reAnsiCSI.ReplaceAllString(out, "")
	}
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(lastFrame(l), " \t\r\v\f")
	}
	out = strings.Join(lines, "\n")
	if len(out) < len(text) {
		return out
	}
	return text
}

// lastFrame is the last frame of a line redrawn with carriage returns that still
// shows something: a trailing return is a line ending, not an empty frame.
func lastFrame(l string) string {
	for {
		cr := strings.LastIndexByte(l, '\r')
		if cr < 0 {
			return l
		}
		if seg := l[cr+1:]; strings.TrimSpace(seg) != "" {
			return seg
		}
		l = l[:cr]
	}
}

// needsNormalize reports whether normalize would change the text, so a block
// with nothing to strip is returned as the same string with no allocation.
func needsNormalize(s string) bool {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\r', '\x1b', '\v', '\f':
			return true
		case ' ', '\t':
			if i+1 == len(s) || s[i+1] == '\n' {
				return true
			}
		}
	}
	return false
}

func nonEmptyLines(text string) []string {
	var out []string
	for l := range strings.SplitSeq(text, "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}
