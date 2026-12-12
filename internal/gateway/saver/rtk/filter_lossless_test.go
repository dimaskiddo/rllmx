package rtk

import (
	"fmt"
	"strings"
	"testing"
)

func TestTheFiltersThatCannotSayHowToGetTheRestLeaveAMatchingBlockExactlyAsItCame(t *testing.T) {
	var numbered strings.Builder
	for i := 1; i <= 300; i++ {
		fmt.Fprintf(&numbered, "%5d|line %d of the file\n", i, i)
	}
	var prose strings.Builder
	for i := range 400 {
		fmt.Fprintf(&prose, "free text number %d without any known shape\n", i*7919)
	}
	for name, in := range map[string]string{"read-numbered": numbered.String(), "smart-truncate": prose.String()} {
		out, hit := Compress(in, "")
		if out != in || hit != "" {
			t.Errorf("%s: the block was rewritten by %q", name, hit)
		}
	}
}

func TestAGitDiffKeepsEveryBodyLineByteForByteAndReadsHunksByTheirCounts(t *testing.T) {
	in := "diff --git a/a.go b/a.go\nindex 1..2 100644\n--- a/a.go\n+++ b/a.go\n@@ -1,4 +1,4 @@ func x()\n one\n-two\n--- a sql comment\n+three\n+++ new\n four\n\\ No newline at end of file\n" +
		"diff --git a/b.go b/b.go\nnew file mode 100644\nindex 0..3\n--- /dev/null\n+++ b/b.go\n@@ -0,0 +1 @@\n+x\n"
	want := "File: a.go\n@@ -1,4 +1,4 @@ func x()\n one\n-two\n--- a sql comment\n+three\n+++ new\n four\n\\ No newline at end of file\nFile: b.go\n@@ -0,0 +1 @@\n+x\n"
	if got := gitDiff(in); got != want {
		t.Fatalf("\n got %q\nwant %q", got, want)
	}
	// A body that disagrees with its @@ counts, or text that is no diff at all,
	// returns the block untouched.
	for name, bad := range map[string]string{
		"fewer lines than counted":   "diff --git a/a b/a\n--- a/a\n+++ b/a\n@@ -1,3 +1,3 @@\n one\n-two\n",
		"a stray line after a hunk":  "diff --git a/a b/a\n--- a/a\n+++ b/a\n@@ -1,1 +1,1 @@\n-x\n+y\nwhat is this\n",
		"a stray line inside a hunk": "diff --git a/a b/a\n@@ -1,3 +1,3 @@\n one\nwhat is this\n two\n",
		"a bad header":               "diff --git a/a b/a\n@@ nonsense @@\n",
		"more lines than counted":    "diff --git a/a b/a\n@@ -1 +1 @@\n-x\n+y\n-z\n",
	} {
		if got := gitDiff(bad); got != bad {
			t.Errorf("%s: a block that breaks its counts was rewritten: %q", name, got)
		}
	}
}

func TestAWhitespaceOnlyDiffChangeStaysVisible(t *testing.T) {
	var b strings.Builder
	b.WriteString("diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,40 +1,40 @@\n")
	for i := range 38 {
		fmt.Fprintf(&b, " context line number %d\n", i)
	}
	b.WriteString("-trailing   \r\n+trailing\n")
	in := b.String()
	out, hit := Compress(in, "bash")
	if hit != "git-diff" || !strings.Contains(out, "-trailing   \r\n+trailing\n") {
		t.Fatalf("hit %q; the whitespace change was lost:\n%q", hit, out)
	}
}

func TestADiffBelowALongCommitHeaderIsNeverNormalised(t *testing.T) {
	var b strings.Builder
	b.WriteString("commit 0123456789abcdef0123456789abcdef01234567\nAuthor: A <a@x.test>\n\n")
	for i := range 40 {
		fmt.Fprintf(&b, "    message line %d of a commit message that runs on and on\n", i)
	}
	b.WriteString("\ndiff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,3 +1,3 @@\n context\n-trailing   \n+trailing\n context\n")
	in := b.String()
	if i := strings.Index(in, "diff --git"); i < 1500 {
		t.Fatalf("the diff starts at %d, inside the old detection window", i)
	}
	out, _ := Compress(in, "bash")
	if !strings.Contains(out, "-trailing   \n+trailing\n") {
		t.Fatalf("a whitespace-only change was normalised away:\n%q", out)
	}
}

func TestABinaryChangeKeepsItsLineInADiff(t *testing.T) {
	var b strings.Builder
	b.WriteString("diff --git a/logo.png b/logo.png\nindex 1111111..2222222 100644\nBinary files a/logo.png and b/logo.png differ\n")
	b.WriteString("diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,40 +1,40 @@\n")
	for i := range 39 {
		fmt.Fprintf(&b, " context line number %d\n", i)
	}
	b.WriteString("-old\n+new\n")
	out, hit := Compress(b.String(), "bash")
	if hit != "git-diff" || !strings.Contains(out, "Binary files a/logo.png and b/logo.png differ") {
		t.Fatalf("hit %q; a binary change vanished from the diff:\n%s", hit, out)
	}
}

func TestAGitLogKeepsHeadersCutsBodiesDropsTrailersAndCountsTheCommitsItDoesNotShow(t *testing.T) {
	var b strings.Builder
	for i := range logMaxCommits + 5 {
		fmt.Fprintf(&b, "commit %040x\nAuthor: A <a@b.c>\nDate:   Mon\n\n    subject %d\n\n    Signed-off-by: A <a@b.c>\n\n", i+1, i)
	}
	got := gitLog(b.String())
	if !strings.HasSuffix(got, "[5 more commits not shown; re-run with -n to see them]") {
		t.Fatalf("no count of the hidden commits:\n%.200s ... %s", got, got[max(0, len(got)-120):])
	}
	if strings.Contains(got, "Signed-off-by") || strings.Count(got, "commit ") != logMaxCommits {
		t.Fatalf("a trailer stayed or the cap is wrong: %d commits", strings.Count(got, "commit "))
	}
	for name, in := range map[string]string{
		"a patch inside": "commit 1234567890abcdef1234567890abcdef12345678\nAuthor: A\n\n    s\n\ndiff --git a/x b/x\n",
		"a one-line log": "1234567 first\n89abcde second\n",
	} {
		if got := gitLog(in); got != in {
			t.Errorf("%s: came back changed: %q", name, got)
		}
	}
}

func TestGrepKeepsEveryMatchAsWrittenAndRefusesABlockWithAStrayLine(t *testing.T) {
	in := "src/a.go:3:\tindented()\nsrc/b.go:9:x\nsrc/a.go:7:y\nC:\\w\\c.go:5:z\n"
	want := "4 matches in 3 files\n\nsrc/a.go (2)\n3:\tindented()\n7:y\n\nsrc/b.go (1)\n9:x\n\nC:\\w\\c.go (1)\n5:z"
	if got := grepOutput(in); got != want {
		t.Fatalf("\n got %q\nwant %q", got, want)
	}
	for name, stray := range map[string]string{
		"a permission error": "src/a.go:3:x\ngrep: src/b: Permission denied\n",
		"a context line":     "src/a.go:3:x\nsrc/a.go-4-around\n",
		"a separator":        "src/a.go:3:x\n--\nsrc/a.go:9:y\n",
	} {
		if got := grepOutput(stray); got != stray {
			t.Errorf("%s: a block with a stray line was rewritten: %q", name, got)
		}
	}
}

func TestAPaddedLineNumberGutterIsNotGitStatus(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 12; i++ {
		fmt.Fprintf(&b, "%4d|content of line %d\n", i, i)
	}
	if mostlyPorcelain(b.String()) {
		t.Fatal("numbered lines were read as porcelain")
	}
	if f := detect(b.String()); f != nil && f.name == "git-status" {
		t.Fatal("a short file read was taken for git status")
	}
	if got := gitStatus(b.String()); got != b.String() {
		t.Fatalf("a block that is no status came back changed: %q", got)
	}
	porcelain := " M a.go\n M b.go\n?? c.txt\n"
	if !mostlyPorcelain(porcelain) {
		t.Fatal("real porcelain stopped being porcelain")
	}
}

func TestGitStatusKeepsEveryFileAndLongFormUntrackedPaths(t *testing.T) {
	var b strings.Builder
	b.WriteString("On branch main\nChanges not staged for commit:\n")
	for i := range 25 {
		fmt.Fprintf(&b, "\tmodified:   dir/file%d.go\n", i)
	}
	b.WriteString("\nUntracked files:\n  (use \"git add <file>...\" to include in what will be committed)\n")
	for i := range 15 {
		fmt.Fprintf(&b, "\tnew%d.txt\n", i)
	}
	b.WriteString("\nUnmerged paths:\n\tboth modified:   merge.go\n")
	out := gitStatus(b.String())
	for i := range 25 {
		if !strings.Contains(out, fmt.Sprintf("dir/file%d.go", i)) {
			t.Fatalf("file %d was dropped: %s", i, out)
		}
	}
	for i := range 15 {
		if !strings.Contains(out, fmt.Sprintf("new%d.txt", i)) {
			t.Fatalf("untracked %d was dropped: %s", i, out)
		}
	}
	if !strings.Contains(out, "? Untracked: 15 files") || strings.Contains(out, "use \"git add") {
		t.Fatalf("untracked block: %s", out)
	}
	if !strings.Contains(out, "conflicts: 1 files\n   merge.go") || !strings.Contains(out, "~ Modified: 25 files") {
		t.Fatalf("conflicts or modified: %s", out)
	}
	if got := gitStatus("On branch main\nnothing to commit, working tree clean\n"); !strings.Contains(got, "clean - nothing to commit") {
		t.Fatalf("a clean tree: %q", got)
	}
}

func TestATreeAndADedupedLogKeepTheirWholeBody(t *testing.T) {
	var tree strings.Builder
	tree.WriteString(".\n")
	for i := range 400 {
		fmt.Fprintf(&tree, "├── entry%d\n", i)
	}
	tree.WriteString("400 directories, 0 files\n")
	out := treeOutput(tree.String())
	if strings.Contains(out, "more lines") || !strings.Contains(out, "entry399") || strings.Contains(out, "directories") {
		t.Fatalf("tree: %.60q ... %.60q", out, out[max(0, len(out)-60):])
	}
	var log strings.Builder
	for i := range 3000 {
		fmt.Fprintf(&log, "distinct log line %d\n", i)
	}
	if got := dedupLog(log.String()); strings.Contains(got, "truncated") || !strings.Contains(got, "distinct log line 2999") {
		t.Fatal("the generic collapse dropped the tail")
	}
}

func TestAnLSNoiseDirectoryStaysVisibleByName(t *testing.T) {
	in := "total 8\ndrwxr-xr-x  2 u g 4096 Jan  1 12:00 node_modules\ndrwxr-xr-x  2 u g 4096 Jan  1 12:00 src\n-rw-r--r--  1 u g  123 Jan  1 12:00 a.go\n"
	out := lsOutput(in)
	if !strings.Contains(out, "node_modules/") || !strings.Contains(out, "src/") || !strings.Contains(out, "Summary: 1 files, 2 dirs") {
		t.Fatalf("%s", out)
	}
}

func TestABuildLogKeepsEveryLineItDoesNotRecogniseInOrder(t *testing.T) {
	in := "Compiling a v1\nCompiling b v1\nCompiling c v1\n" +
		"--- FAIL: TestX (0.00s)\n    x_test.go:9: want 1 got 2\n\n\n\nFAIL\n" +
		"npm warn deprecated a@1: x\nnpm warn deprecated b@1: x\nnpm warn deprecated c@1: x\nnpm warn deprecated d@1: x\nnpm warn deprecated e@1: x\n" +
		"npm warn one\nnpm warn two\nnpm warn three\nnpm warn four\nnpm warn five\nnpm warn six\nnpm warn seven\n" +
		"Collecting x\nUsing cached x.whl\nRequirement already satisfied: y\nadded 3 packages\n"
	want := "Compiled 3 packages\n--- FAIL: TestX (0.00s)\n    x_test.go:9: want 1 got 2\n\nFAIL\n" +
		"npm warn deprecated a@1: x\nnpm warn deprecated b@1: x\nnpm warn deprecated c@1: x\n... +2 more deprecated packages\n" +
		"npm warn one\nnpm warn two\nnpm warn three\nnpm warn four\nnpm warn five\n... +2 more warnings\n" +
		"Resolved 3 pip requirement lines\nadded 3 packages"
	if got := buildOutput(in); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if got := buildOutput("Compiling only v1\nadded 1 package\n"); got != "Compiling only v1\nadded 1 package" {
		t.Fatalf("a run of one is not a count: %q", got)
	}
}

func TestPytestKeepsTheFailuresVerbatimAndStripsColour(t *testing.T) {
	in := "\x1b[1m=== test session starts ===\x1b[0m\ncollected 3 items\n\ntests/a.py .F.   [100%]\n\n=== FAILURES ===\n___ test_x ___\n\n    def test_x():\n>       assert 1 == 2\nE       assert 1 == 2\n\n=== short test summary info ===\nFAILED tests/a.py::test_x\n=== 1 failed, 2 passed in 0.1s ===\n"
	f := detect(in)
	if f == nil || f.name != "pytest" {
		t.Fatalf("detected %v", f)
	}
	want := "=== test session starts ===\ncollected 3 items\n\ntests/a.py .F.   [100%]\n\n=== FAILURES ===\n___ test_x ___\n\n    def test_x():\n>       assert 1 == 2\nE       assert 1 == 2\n\n=== short test summary info ===\nFAILED tests/a.py::test_x\n=== 1 failed, 2 passed in 0.1s ===\n"
	if got := pytestOutput(in); got != want {
		t.Fatalf("got:\n%s", got)
	}
	pass := "\x1b[32m=== test session starts ===\x1b[0m\ncollected 2 items\n\ntests/a.py ..   [100%]\n=== 2 passed in 0.01s ===\n"
	if got := pytestOutput(pass); strings.Contains(got, "\x1b") || !strings.Contains(got, "2 passed") {
		t.Fatalf("a passing run: %q", got)
	}
}

const goJSONFail = `{"Action":"start","Package":"x/a"}
{"Action":"run","Package":"x/a","Test":"TestOK"}
{"Action":"output","Package":"x/a","Test":"TestOK","Output":"=== RUN   TestOK\n"}
{"Action":"pass","Package":"x/a","Test":"TestOK","Elapsed":0}
{"Action":"run","Package":"x/a","Test":"TestBad"}
{"Action":"output","Package":"x/a","Test":"TestBad","Output":"=== RUN   TestBad\n"}
{"Action":"output","Package":"x/a","Test":"TestBad","Output":"    bad_test.go:12: want 1, got 2\n"}
{"Action":"fail","Package":"x/a","Test":"TestBad","Elapsed":0}
{"Action":"output","Package":"x/a","Output":"FAIL\n"}
{"Action":"fail","Package":"x/a","Elapsed":0}
{"Action":"pass","Package":"x/b","Elapsed":0}
{"Action":"run","Package":"x/b","Test":"TestB"}
{"Action":"pass","Package":"x/b","Test":"TestB","Elapsed":0}
{"Action":"skip","Package":"x/b","Test":"TestS","Elapsed":0}
`

func TestGoTestJSONKeepsEveryFailedLineAndDropsWhatPassed(t *testing.T) {
	in := "go: downloading x v1\n" + goJSONFail + "panic: not an event\n"
	f := detect(in)
	if f == nil || f.name != "go-test" {
		t.Fatalf("detected %v", f)
	}
	got := goTestOutput(in)
	for _, want := range []string{
		"Go test: 2 passed, 1 failed, 1 skipped in 2 packages",
		"a (1 passed, 1 failed)",
		"[FAIL] TestBad",
		"bad_test.go:12: want 1, got 2",
		"panic: not an event",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "TestOK") || strings.Contains(got, "[FAIL]\n") {
		t.Errorf("a passing test or the cascaded package failure was listed:\n%s", got)
	}
}

func TestGoTestJSONBuildAndPackageFailuresAreKept(t *testing.T) {
	build := `{"ImportPath":"x/c [x/c.test]","Action":"build-output","Output":"# x/c\n"}
{"ImportPath":"x/c [x/c.test]","Action":"build-output","Output":"c.go:3:2: undefined: foo\n"}
{"Action":"build-fail","Package":"x/c"}
{"Action":"fail","Package":"x/c","FailedBuild":"x/c [x/c.test]"}
`
	got := goTestOutput(build)
	if !strings.Contains(got, "c [build failed]") || !strings.Contains(got, "c.go:3:2: undefined: foo") || strings.Contains(got, "# x/c") {
		t.Fatalf("%s", got)
	}
	pkg := "{\"Action\":\"output\",\"Package\":\"x/d\",\"Output\":\"panic: boom\\n\"}\n{\"Action\":\"fail\",\"Package\":\"x/d\",\"Elapsed\":0}\n"
	if got := goTestOutput(pkg); !strings.Contains(got, "1 failed") || !strings.Contains(got, "d [FAIL]") || !strings.Contains(got, "panic: boom") {
		t.Fatalf("%s", got)
	}
}

func TestGoTestJSONIsOnlyALeadingStreamAndNothingToSummariseComesBack(t *testing.T) {
	quoted := "some text first\n" + goJSONFail
	if isGoTestJSON(quoted) {
		t.Fatal("JSON quoted inside other text was taken for a stream")
	}
	if !isGoTestJSON("\ufeff" + goJSONFail) {
		t.Fatal("a stream led by a byte order mark was refused")
	}
	for _, in := range []string{`{"Action":"nonsense","Package":"x"}`, `{"Action":"run"}`, `{"Action":"start","Package":"x"}` + "\n" + `{"Action":"run","Package":"x","Test":"T"}`} {
		if got := goTestOutput(in); in != "" && got != in && !strings.Contains(got, "Go test") {
			t.Errorf("%q came back as %q", in, got)
		}
	}
	idle := `{"Action":"start","Package":"x"}` + "\n" + `{"Action":"run","Package":"x","Test":"T"}` + "\n"
	if got := goTestOutput(idle); got != idle {
		t.Fatalf("a stream with nothing finished was rewritten: %q", got)
	}
}

func TestNormaliseRemovesColourRedrawsAndTrailingBlanksOnlyWhenShorter(t *testing.T) {
	progress := "Downloading   10%\rDownloading   55%\rDownloading  100%\n"
	in := strings.Repeat("\x1b[31mred text\x1b[0m   \r\n", 25) + strings.Repeat(progress, 8)
	out := normalize(in)
	if strings.Contains(out, "\x1b") || strings.Contains(out, "10%") || strings.Contains(out, "   \n") || !strings.Contains(out, "Downloading  100%") {
		t.Fatalf("%q", out)
	}
	osc := strings.Repeat("a window title \x1b]0;title\x07 stays clean\n", 20)
	if got := normalize(osc); strings.Contains(got, "title\x07") || strings.Contains(got, "\x1b") {
		t.Fatalf("an OSC sequence survived: %q", got)
	}
	short := "x \r\n"
	if got, name := Compress(short, "bash"); got != short || name != "" {
		t.Fatal("a block under the floor was normalised")
	}
	clean := strings.Repeat("already clean\n", 40)
	if normalize(clean) != clean {
		t.Fatal("a clean block was changed")
	}
}

func TestCompressNormalisesOnlyAKnownNonReadTool(t *testing.T) {
	var b strings.Builder
	for i := range 30 {
		fmt.Fprintf(&b, "output line %d has trailing blanks   \n", i)
	}
	in := b.String()
	if out, name := Compress(in, ""); name != "" || out != in {
		t.Fatalf("an unknown tool's block was rewritten via %q", name)
	}
	if out, name := Compress(in, "Bash"); name != "normalize" || len(out) >= len(in) || strings.Contains(out, "  \n") {
		t.Fatalf("%q %d", name, len(out))
	}
	for _, read := range []string{"Read", "read_file", "VIEW", "view_file", "readfile", "read_file_v2"} {
		if out, name := Compress(in, read); out != in || name != "" {
			t.Errorf("%s output was rewritten via %q", read, name)
		}
	}
}

func TestAFilterThatSavesNothingKeepsTheNormalisation(t *testing.T) {
	// Detected as a build log, but a log of one line each filters to the same
	// length, so only the trailing blanks go.
	var b strings.Builder
	for i := range 40 {
		fmt.Fprintf(&b, "Finished build step %d   \n", i)
	}
	in := b.String()
	out, name := Compress(in, "Bash")
	if name == "" || len(out) >= len(in) || strings.Contains(out, "  \n") {
		t.Fatalf("%q %d >= %d", name, len(out), len(in))
	}
}

func TestDiagnosticsKeepEveryRowAndTheirSummary(t *testing.T) {
	if got := grepOutput(diagFixture); got != diagWant {
		t.Fatalf("\n got %q\nwant %q", got, diagWant)
	}
	// A trailer with no rows is no diagnostic block at all.
	only := "Found 3 errors in 2 files.\n"
	if got := grepOutput(only); got != only {
		t.Fatalf("a trailer alone was rewritten: %q", got)
	}
}

func TestGrepStillRefusesAStrayLineInTheMiddle(t *testing.T) {
	for name, in := range map[string]string{
		"a prose line between rows":  "a.go:1:x\nwhat is this\na.go:2:y\n",
		"a row after the summary":    "a.go:1:x\n2 errors generated.\na.go:2:y\n",
		"a header after a row":       "a.go:1:x\n# example.com/x\n",
		"a summary that is no match": "a.go:1:x\nFinished successfully\n",
	} {
		if got := grepOutput(in); got != in {
			t.Errorf("%s: the block was rewritten: %q", name, got)
		}
	}
}

func TestTscGroupsErrorsByFileWithTheirFullMessage(t *testing.T) {
	if got := tscOutput(tscFixture); got != tscWant {
		t.Fatalf("\n got %q\nwant %q", got, tscWant)
	}
	// A code frame or any other prose means the block is not plain compiler
	// output and it comes back whole.
	in := "src/a.ts(3,5): error TS2322: x\n    ~~~\n"
	if got := tscOutput(in); got != in {
		t.Fatalf("a code frame was rewritten: %q", got)
	}
}

func TestRepeatedLinesCollapseOnlyInRunsOfThreeOrMore(t *testing.T) {
	long := "the same long line of output"
	in := long + "\n" + long + "\n" + long + "\nkept\nshort\nshort\nshort\n\n\n\nend"
	want := long + " [x3]\nkept\nshort\nshort\nshort\n\n\n\nend"
	if got := collapseRepeats(in); got != want {
		t.Fatalf("\n got %q\nwant %q", got, want)
	}
	// A run of two stays as it was, and short or blank lines are never counted.
	two := long + "\n" + long
	if got := collapseRepeats(two); got != two {
		t.Fatalf("a run of two was counted: %q", got)
	}
}

func TestNewProgressKindsBecomeOneCount(t *testing.T) {
	for name, c := range map[string]struct{ in, want string }{
		"cargo check":   {"   Checking foo v1\n   Checking bar v1\nBUILD SUCCESSFUL", "Checked 2 packages\nBUILD SUCCESSFUL"},
		"pnpm":          {"Progress: resolved 1\nProgress: resolved 2\nadded 3 packages", "Resolved 2 pnpm rows\nadded 3 packages"},
		"make":          {"make[1]: Entering directory '/a'\nmake[1]: Leaving directory '/a'", "Entered 2 make directories"},
		"terraform":     {"a.x: Refreshing state... [id=1]\nb.y: Refreshing state... [id=2]\nPlan: 1 to add", "Refreshed 2 resources\nPlan: 1 to add"},
		"brew":          {"==> Downloading https://a\n==> Pouring a.bottle\nDone", "Downloaded 2 brew items\nDone"},
		"composer":      {"  - Installing a/b (1.0)\n  - Downloading c/d (2.0)\nDone", "Installed 2 composer packages\nDone"},
		"bundler usage": {"Using rake 13.0\nUsing rails 7.0\nDone", "Resolved 2 gem lines\nDone"},
	} {
		if got := buildOutput(c.in); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, c.want)
		}
	}
	// A single progress line is kept as it is: a count of one is longer than
	// the line.
	one := "   Checking foo v1"
	if got := buildOutput(one); got != one {
		t.Fatalf("a single progress line was rewritten: %q", got)
	}
}

// A runner's summary comes last, after a build preamble the head alone would
// classify as a build log.
func TestARunnerSummaryAtTheEndFindsItsFilter(t *testing.T) {
	var b strings.Builder
	for i := range 60 {
		fmt.Fprintf(&b, "   Compiling crate%d v0.1.%d\n", i, i)
	}
	b.WriteString("running 4 tests\ntest a ... ok\ntest b ... ok\ntest c ... ok\ntest d ... FAILED\n")
	b.WriteString("failures:\n    d\n\nthread 'd' panicked at 'boom'\ntest result: FAILED. 3 passed; 1 failed\n")
	out, name := Compress(b.String(), "bash")
	if name != "cargo-test" {
		t.Fatalf("hit %q", name)
	}
	for _, want := range []string{"... 3 passing tests dropped", "test d ... FAILED", "panicked at 'boom'", "test result: FAILED. 3 passed; 1 failed"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func FuzzGoTestOutput(f *testing.F) {
	f.Add(goJSONFail)
	f.Add("")
	f.Add(`{"Action":"fail"}`)
	f.Fuzz(func(t *testing.T, in string) {
		if out := goTestOutput(in); out == "" && in != "" {
			t.Fatalf("emptied %q", in)
		}
	})
}

func FuzzPytestOutput(f *testing.F) {
	f.Add("=== FAILURES ===\nx\n")
	f.Add("\x1b[1m=== test session starts ===")
	f.Fuzz(func(t *testing.T, in string) {
		if out := pytestOutput(in); len(out) > len(in) {
			t.Fatalf("grew %d to %d", len(in), len(out))
		}
	})
}

func FuzzBuildOutputKeepsEveryUnrecognisedLine(f *testing.F) {
	f.Add("Compiling a\nkeep me\n")
	f.Add("npm warn deprecated x\n\n\nlast")
	f.Fuzz(func(t *testing.T, in string) {
		out := buildOutput(in)
		if out == "" && in != "" {
			t.Fatalf("emptied %q", in)
		}
		for line := range strings.SplitSeq(in, "\n") {
			tr := strings.TrimSpace(line)
			if tr == "" || progressOf(tr) != nil || reNpmWarn.MatchString(tr) {
				continue
			}
			if !strings.Contains(out, line) && out != in {
				t.Fatalf("dropped %q from %q", line, in)
			}
		}
	})
}

func TestAFailedTestKeepsItsOutputWhenTheStreamNamesNoPackage(t *testing.T) {
	in := `{"Action":"run","Test":"TestBad"}
{"Action":"output","Test":"TestBad","Output":"    bad_test.go:12: want 1, got 2\n"}
{"Action":"fail","Test":"TestBad","Elapsed":0}
{"Action":"run","Test":"TestOK"}
{"Action":"pass","Test":"TestOK","Elapsed":0}
`
	got := goTestOutput(in)
	for _, want := range []string{"[FAIL] TestBad", "bad_test.go:12: want 1, got 2"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

func BenchmarkNormalizeCleanText(b *testing.B) {
	line := strings.Repeat("a normal line of tool output with no control bytes", 8)
	text := strings.Repeat(line+"\n", 8000)
	b.SetBytes(int64(len(text)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if got := normalize(text); len(got) != len(text) {
			b.Fatal("a clean text was changed")
		}
	}
}

func TestFindAndASearchListNameEveryPathWithNoCap(t *testing.T) {
	var find, search strings.Builder
	var all []string
	search.WriteString("Result of search in 'src' (total 360 files):\n")
	for d := range 30 {
		for n := range 12 {
			p := fmt.Sprintf("internal/service/package%02d/file%02d.go", d, n)
			all = append(all, p)
			find.WriteString(p + "\n")
			search.WriteString("- " + p + "\n")
		}
	}
	for name, out := range map[string]string{"find": findOutput(find.String()), "search": searchList(search.String())} {
		if strings.Contains(out, "more dirs") {
			t.Errorf("%s capped the directories:\n%.200s", name, out)
		}
		for _, p := range all {
			dir, base := splitPath(p)
			if !strings.Contains(out, dir+"/") || !strings.Contains(out, base) {
				t.Fatalf("%s lost %s", name, p)
			}
		}
		if got := strings.Count(out, "file11.go"); got != 30 {
			t.Errorf("%s lists the last name of each directory %d times, want 30", name, got)
		}
	}
}

func TestAnLSBlockWithALineItCannotParseComesBackWhole(t *testing.T) {
	good := "drwxr-xr-x 2 me me 4096 Jan  1 12:00 src\n-rw-r--r-- 1 me me  123 Jan  1 12:00 a.go\n-rw-r--r-- 1 me me  456 Jan  1 12:00 b.go\n"
	for name, in := range map[string]string{
		"error row":     "ls: cannot access 'gone': No such file or directory\ntotal 8\n" + good,
		"second header": "total 8\n" + good + "\nsub:\ntotal 4\n" + good,
	} {
		if got := lsOutput(in); got != in {
			t.Errorf("%s: a line the filter cannot read was dropped:\n%s", name, got)
		}
	}
	if got := lsOutput("total 8\n" + good); !strings.Contains(got, "Summary: 2 files, 1 dirs") {
		t.Fatalf("a plain listing is no longer compacted: %q", got)
	}
}

func TestATreeEntryThatLooksLikeASummaryIsKept(t *testing.T) {
	in := ".\n├── directory_file.go\n├── files_in_directory\n└── b\n\n1 directory, 2 files\n"
	got := treeOutput(in)
	if !strings.Contains(got, "directory_file.go") || !strings.Contains(got, "files_in_directory") {
		t.Fatalf("a real entry was dropped: %q", got)
	}
	if strings.Contains(got, "1 directory, 2 files") {
		t.Fatalf("the summary stayed: %q", got)
	}
	if got := treeOutput(".\n└── a\n\n3 directories\n"); strings.Contains(got, "directories") {
		t.Fatalf("a directories-only summary stayed: %q", got)
	}
}

func TestACarriageReturnTailKeepsTheLastNonEmptyFrame(t *testing.T) {
	in := strings.Repeat("filler row of ordinary output\n", 20) +
		"Downloading 10%\rDownloading 90%\r\r\n" +
		"Building 1\rBuilding 2\r \r\n"
	out := normalize(in)
	if !strings.Contains(out, "\nDownloading 90%\n") || !strings.Contains(out, "\nBuilding 2\n") {
		t.Fatalf("a trailing carriage return blanked the frame: %q", out[len(out)-60:])
	}
}
