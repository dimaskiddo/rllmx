package rtk

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// The detector's shapes. Each is compiled once; the detector reads at most the
// first detectWindow bytes of a block.
var (
	reCommitHeader = regexp.MustCompile(`(?m)^[*|/\\ ]*commit [0-9a-f]{7,40}$`)
	reDiffHead     = regexp.MustCompile(`(?m)^diff --git `)
	reDiffHunk     = regexp.MustCompile(`(?m)^@@ `)
	reStatusLine   = regexp.MustCompile(`(?m)^On branch |^nothing to commit|^Changes (not |to be )|^Untracked files:`)
	rePorcelain    = regexp.MustCompile(`(?m)^[ MADRCU?!][ MADRCU?!] \S`)
	reBuildLine    = regexp.MustCompile(`(?im)^(npm (warn|error|ERR!)|yarn (warn|error)|\s*Compiling\s+\S+|\s*Downloading\s+\S+|added \d+ package|\[ERROR\]|BUILD (SUCCESS|SUCCESSFUL|FAILED|FAILURE)|\s*Finished\s+|Successfully (installed|built)|ERROR:|make(\[\d+\])?: Entering directory|\S+: Refreshing state\.\.\.|(\S+ \| )?Progress: resolved|Using cached \S+|Requirement already satisfied: \S+ in |Collecting \S+( \(from |$)|Fetching gem metadata|Loading composer repositories|==> (Fetching|Downloading|Pouring) |go: (downloading|finding|extracting) |\[INFO\] Download(ing|ed) from |\[\s*\d+/\d+\] Compiling |Updating (crates\.io index|git repository)|Locking \d+ packages?|Copying (blob|config) sha256:|\[info\] (welcome to sbt|loading settings for project)|bun install v\S+|\[info\] compiling \d+ (Scala|Java)|\S+ \d+ms \(unchanged\)$|No syntax errors detected in )`)
	// reBuildTail is how a package manager sums up after progress the head may not
	// show.
	reBuildTail    = regexp.MustCompile(`(?m)^(Successfully installed |Bundle complete!|Generating autoload files)`)
	reTreeGlyph    = regexp.MustCompile(`├──|└──|│  `)
	reTreeSummary  = regexp.MustCompile(`^\d+ director(y|ies)(, \d+ files?)?$`)
	reLSRow        = regexp.MustCompile(`(?m)^[-dlbcps][rwx-]{9}`)
	reLSTotal      = regexp.MustCompile(`(?m)^total \d+$`)
	reNumberedLine = regexp.MustCompile(`^\s*\d+\|`)
	reSearchHead   = regexp.MustCompile(`^Result of search in '[^']*' \(total \d+ files?\):`)
	reDigits       = regexp.MustCompile(`^\d+$`)
	// Test runners and compilers, whose summary sits at the end of the output.
	reCargoResult = regexp.MustCompile(`(?m)^test result: (ok|FAILED)\.`)
	reCargoRun    = regexp.MustCompile(`(?m)^running \d+ tests?$`)
	reCargoRow    = regexp.MustCompile(`(?m)^test .+ \.\.\. `)
	reMavenTotals = regexp.MustCompile(`(?m)^\[(?:INFO|ERROR|WARNING)\] Tests run: \d+, Failures: \d+`)
	reJSSummary   = regexp.MustCompile(`(?m)^\s+Test Files\s+\d+|^\s+Tests\s+\d+`)
	reJestSummary = regexp.MustCompile(`(?m)^Tests:\s+\d+`)
	// rePHPSummary is PHPUnit's closing line, which reads like jest's.
	rePHPSummary = regexp.MustCompile(`(?m)^Tests: \d+, Assertions: \d+`)
	reJestRow    = regexp.MustCompile(`(?m)^(PASS|FAIL) \S`)
	reTscRow     = regexp.MustCompile(`(?m)^(\S.*?)\((\d+),(\d+)\): (error|warning) ([A-Z]{2,}\d+): (.*)$`)
	// reDiagGlobal is a compiler row that names no file.
	reDiagGlobal = regexp.MustCompile(`^(error|warning) [A-Z]{2,}\d+: `)
	// reMypyNote is a context line a type checker prints with no line number,
	// under the source file it is about.
	reMypyNote = regexp.MustCompile(`^([^:\s][^:]*\.[A-Za-z0-9]{1,5}): note: `)
	// reTscPretty is the row tsc prints with --pretty, followed by a code frame.
	reTscPretty = regexp.MustCompile(`(?m)^(\S.*?):(\d+):(\d+) - (error|warning) ([A-Z]{2,}\d+): (.*)$`)
	reTscFrame  = regexp.MustCompile(`^\d+\s`)
	reTscTable  = regexp.MustCompile(`^(Errors\s+Files|\s+\d+\s+\S+)$`)
	reCaretOnly = regexp.MustCompile(`^\s*[~^]+\s*$`)
	// reDiagSummary is the trailer a compiler or linter prints after its rows.
	reDiagSummary = regexp.MustCompile(`^(Found \d+ errors?|Success: no issues found|\d+ (warnings?|errors?)( and \d+ (warnings?|errors?))? generated\.?|✖ \d+ problems?|\d+ issues?:$|\* [\w.-]+: \d+$|\[\*\] \d+ fixable|No fixes available)`)
	rePkgHeader   = regexp.MustCompile(`^# \S+$`)
)

// mostlyPorcelain is true when most of the first lines are two-column status
// rows, the shape `git status --porcelain` prints.
func mostlyPorcelain(head string) bool {
	lines := nonEmptyLines(head)
	if len(lines) < 3 {
		return false
	}
	// A padded line-number gutter ("  1|x") can mimic the two status columns, so
	// a block that is mostly numbered lines is never porcelain.
	numbered, hits := 0, 0
	for _, l := range lines {
		if reNumberedLine.MatchString(l) {
			numbered++
		}
		if rePorcelain.MatchString(l) {
			hits++
		}
	}
	if float64(numbered)/float64(len(lines)) >= 0.6 {
		return false
	}
	return float64(hits)/float64(len(lines)) >= 0.6
}

// grepLine reports a "file:line:body" row, the shape a recursive grep prints.
func grepLine(line string) bool {
	first := strings.IndexByte(line, ':')
	if first < 0 {
		return false
	}
	second := strings.IndexByte(line[first+1:], ':')
	if second < 0 {
		return false
	}
	return reDigits.MatchString(line[first+1 : first+1+second])
}

func anyGrepLine(lines []string) bool {
	for _, l := range lines {
		if grepLine(l) {
			return true
		}
	}
	return false
}

// tailOf returns the last n bytes of s, starting at a rune boundary, because a
// runner's summary is printed after the detail.
func tailOf(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := len(s) - n
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return s[i:]
}

// pathLike reports a bare path: no colon, and either absolute, relative or
// carrying a separator. A Windows drive prefix counts as a path by itself.
func pathLike(line string) bool {
	t := strings.TrimSpace(line)
	if t == "" {
		return false
	}
	if len(t) > 2 && t[1] == ':' && (t[2] == '\\' || t[2] == '/') && isLetter(t[0]) {
		return true
	}
	if strings.ContainsRune(t, ':') {
		return false
	}
	return strings.HasPrefix(t, ".") || strings.HasPrefix(t, "/") || strings.ContainsRune(t, '/')
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// porcelainStatus reports a two-column git status code.
func porcelainStatus(code string) bool {
	const codes = " MADRCU?!"
	return len(code) == 2 && strings.IndexByte(codes, code[0]) >= 0 && strings.IndexByte(codes, code[1]) >= 0
}

func allPathLike(lines []string) bool {
	for _, l := range lines {
		if !pathLike(l) {
			return false
		}
	}
	return true
}

// lineNumbered is true when most of the first hundred lines carry the
// "  N|content" prefix a file reader prints.
func lineNumbered(lines []string) bool {
	hits, seen := 0, 0
	for _, l := range lines[:min(len(lines), 100)] {
		if l == "" {
			continue
		}
		seen++
		if reNumberedLine.MatchString(l) {
			hits++
		}
	}
	return seen >= 5 && float64(hits)/float64(seen) >= numberedRatio
}

func countLSRows(head string) int {
	return len(reLSRow.FindAllString(head, 4))
}
