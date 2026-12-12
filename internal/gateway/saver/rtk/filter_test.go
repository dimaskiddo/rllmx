package rtk

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

const diffFixture = `diff --git a/foo.go b/foo.go
index 1111111..2222222 100644
--- a/foo.go
+++ b/foo.go
@@ -1,3 +1,4 @@
 package foo
-var a = 1
+var a = 2
+var b = 3
`

const diffWant = `File: foo.go
@@ -1,3 +1,4 @@
 package foo
-var a = 1
+var a = 2
+var b = 3
`

const statusFixture = "## main...origin/main\n M a.go\n?? b.txt\n"

const statusWant = "* main...origin/main\n~ Modified: 1 files\n   a.go\n? Untracked: 1 files\n   b.txt"

const logFixture = `commit 1234567890abcdef1234567890abcdef12345678
Author: A <a@b.c>
Date:   Mon Jan 1 00:00:00 2024 +0000

    Fix the thing

    one body line
    two body line
    three body line
    four body line
    five body line

    Signed-off-by: A <a@b.c>
`

const logWant = "commit 1234567890abcdef1234567890abcdef12345678\nAuthor: A <a@b.c>\nDate:   Mon Jan 1 00:00:00 2024 +0000\n\n    Fix the thing\n\n    one body line\n    two body line\n    three body line\n    [+2 lines omitted]"

const grepFixture = "app/a.go:10:func a() {}\napp/a.go:12:func b() {}\napp/b.go:3:   x\n"

const grepWant = "3 matches in 2 files\n\napp/a.go (2)\n10:func a() {}\n12:func b() {}\n\napp/b.go (1)\n3:   x"

const findFixture = "app/a.go\napp/b.go\nlib/c.go\n"

const findWant = "3 files in 2 dirs:\n\napp/  (2)\n  a.go\n  b.go\nlib/  (1)\n  c.go\n"

const lsFixture = "total 8\ndrwxr-xr-x 2 me me 4096 Jan  1 12:00 src\n-rw-r--r-- 1 me me  123 Jan  1 12:00 a.go\n"

const lsWant = "src/\na.go  123B\n\nSummary: 1 files, 1 dirs (1 .go)"

const treeFixture = ".\n├── a\n└── b\n\n2 directories, 0 files\n"

const treeWant = ".\n├── a\n└── b"

const searchFixture = "Result of search in 'src' (total 2 files):\n- src/a.go\n- src/b.go\n"

const searchWant = "Result of search in 'src' (total 2 files):\n2 files in 1 dirs:\n\nsrc/ (2):\n  a.go\n  b.go"

const buildFixture = "npm warn deprecated foo@1.0.0: use bar\nadded 2 packages\n"

const buildWant = "npm warn deprecated foo@1.0.0: use bar\nadded 2 packages"

const cargoFixture = `running 3 tests
test a ... ok
test b ... ok
test c ... FAILED
failures:
    c
test result: FAILED. 2 passed; 1 failed; 0 ignored
`

const cargoWant = `running 3 tests
... 2 passing tests dropped
test c ... FAILED
failures:
    c
test result: FAILED. 2 passed; 1 failed; 0 ignored`

const jsFixture = ` ✓ a.test.ts (2 tests)
 ✓ b.test.ts (1 test)
 ❯ c.test.ts (3 tests | 1 failed)
 × does a thing
 Test Files  2 passed (2)
      Tests  1 failed | 5 passed (6)
`

const jsWant = `... 2 passing tests dropped
 ❯ c.test.ts (3 tests | 1 failed)
 × does a thing
 Test Files  2 passed (2)
      Tests  1 failed | 5 passed (6)`

const mavenFixture = `[INFO] Running com.x.A
[INFO] Tests run: 2, Failures: 0, Errors: 0, Skipped: 0, Time elapsed: 0.1 s - in com.x.A
[INFO] Running com.x.B
[INFO] Tests run: 1, Failures: 1, Errors: 0, Skipped: 0, Time elapsed: 0.2 s - in com.x.B
[ERROR] com.x.B.b -- Time elapsed: 0.2 s <<< FAILURE!
[INFO] Tests run: 3, Failures: 1, Errors: 0, Skipped: 0
[INFO] BUILD FAILURE
`

const mavenWant = `... 3 passing Maven rows dropped
[INFO] Tests run: 1, Failures: 1, Errors: 0, Skipped: 0, Time elapsed: 0.2 s - in com.x.B
[ERROR] com.x.B.b -- Time elapsed: 0.2 s <<< FAILURE!
[INFO] Tests run: 3, Failures: 1, Errors: 0, Skipped: 0
[INFO] BUILD FAILURE`

const tscFixture = `src/a.ts(3,5): error TS2322: Type 'string' is not assignable to type 'number'.
src/b.ts(9,1): warning TS6133: 'x' is declared but its value is never read.
src/a.ts(7,2): error TS1005: ';' expected.
Found 2 errors in 2 files.
`

const tscWant = `src/a.ts (2)
  3:5: error TS2322: Type 'string' is not assignable to type 'number'.
  7:2: error TS1005: ';' expected.
src/b.ts (1)
  9:1: warning TS6133: 'x' is declared but its value is never read.
Found 2 errors in 2 files.`

const diagFixture = `# example.com/x
./main.go:10:2: undefined: foo
./main.go:12:4: too many arguments in call to bar
2 errors generated.
`

const diagWant = `# example.com/x
2 matches in 1 files

./main.go (2)
10:2: undefined: foo
12:4: too many arguments in call to bar
2 errors generated.`

func TestEachFilterKeepsTheShapeOfItsTool(t *testing.T) {
	for name, c := range map[string]struct{ in, want string }{
		"git-diff":     {diffFixture, diffWant},
		"git-status":   {statusFixture, statusWant},
		"git-log":      {logFixture, logWant},
		"grep":         {grepFixture, grepWant},
		"find":         {findFixture, findWant},
		"ls":           {lsFixture, lsWant},
		"tree":         {treeFixture, treeWant},
		"search-list":  {searchFixture, searchWant},
		"build-output": {buildFixture, buildWant},
		"cargo-test":   {cargoFixture, cargoWant},
		"js-test":      {jsFixture, jsWant},
		"maven-test":   {mavenFixture, mavenWant},
		"tsc":          {tscFixture, tscWant},
	} {
		f := byName(name)
		if f == nil {
			t.Fatalf("%s: no such filter", name)
		}
		if got := f.fn(c.in); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, c.want)
		}
	}
}

func TestTheDetectorPicksTheMostSpecificShape(t *testing.T) {
	cases := map[string]string{
		diffFixture: "git-diff",
		"commit 1234567890abcdef1234567890abcdef12345678\nAuthor: A <a@b.c>\n": "git-log",
		statusFixture:                     "git-status",
		buildFixture:                      "build-output",
		cargoFixture:                      "cargo-test",
		jsFixture:                         "js-test",
		mavenFixture:                      "maven-test",
		tscFixture:                        "tsc",
		diagFixture:                       "grep",
		grepFixture:                       "grep",
		findFixture:                       "find",
		treeFixture:                       "tree",
		lsFixture:                         "ls",
		searchFixture:                     "search-list",
		strings.Repeat("noise line\n", 8): "dedup-log",
	}
	for in, want := range cases {
		f := detect(in)
		if f == nil || f.name != want {
			got := "<none>"
			if f != nil {
				got = f.name
			}
			t.Errorf("%.24q: %s, want %s", in, got, want)
		}
	}
}

func TestPlainProseIsNotCompressed(t *testing.T) {
	for _, in := range []string{
		"Could you write a short summary of this proposal?",
		"line one\nline two\nline three",
		strings.Repeat("a", 400),
	} {
		if f := detect(in); f != nil {
			t.Errorf("%.24q: detected %s", in, f.name)
		}
		if out, name := Compress(in, ""); out != in || name != "" {
			t.Errorf("%.24q: compress changed it via %q", in, name)
		}
	}
}

func TestTheGenericFiltersKeepHeadAndTail(t *testing.T) {
	var numbered strings.Builder
	for i := 1; i <= 300; i++ {
		if i > 1 {
			numbered.WriteString("\n")
		}
		fmt.Fprintf(&numbered, "  %d|line %d", i, i)
	}
	out := readNumbered(numbered.String())
	if !strings.HasPrefix(out, "  1|line 1\n") || !strings.HasSuffix(out, "  300|line 300") {
		t.Fatalf("edges lost: %.40q ... %.40q", out, out)
	}
	if !strings.Contains(out, "... +120 lines truncated (file continues)") {
		t.Fatalf("no cut notice: %q", out)
	}

	var plain strings.Builder
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&plain, "line %d\n", i)
	}
	if out := smartTruncate(strings.TrimSuffix(plain.String(), "\n")); !strings.Contains(out, "... +120 lines truncated") {
		t.Fatalf("no cut notice: %.40q", out)
	}

	if out := dedupLog("a\na\na\nb\n\n\n\nc\n"); out != "a\n  ... (2 duplicate lines)\nb\n\nc\n" {
		t.Fatalf("dedup %q", out)
	}
}

func TestATinyBlockIsLeftAlone(t *testing.T) {
	small := "diff --git a/a b/a\n@@ -1 +1 @@\n-old\n+new\n"
	if len(small) >= minCompress {
		t.Fatalf("the fixture is %d bytes", len(small))
	}
	if f := detect(small); f == nil {
		t.Fatal("the detector no longer sees a diff")
	}
	if out, name := Compress(small, ""); out != small || name != "" {
		t.Fatalf("a %d-byte block was rewritten by %q", len(small), name)
	}
}

func TestACompressionMustBeShorterAndNonEmpty(t *testing.T) {
	var big strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&big, "Compiling crate%d v1.0.%d\n", i, i)
	}
	big.WriteString("Finished dev profile in 3s\n")
	out, name := Compress(big.String(), "")
	if name != "build-output" {
		t.Fatalf("filter %q", name)
	}
	if out == "" || len(out) >= big.Len() {
		t.Fatalf("accepted a %d-byte answer for %d bytes", len(out), big.Len())
	}
	if out2, name2 := Compress("x", ""); out2 != "x" || name2 != "" {
		t.Fatal("a tiny block was rewritten")
	}
}

func FuzzCompressKeepsTheContract(f *testing.F) {
	f.Add(diffFixture)
	f.Add(statusFixture)
	f.Add(grepFixture)
	f.Add(findFixture)
	f.Add(diagFixture)
	f.Add(cargoFixture)
	f.Add(jsFixture)
	f.Add(mavenFixture)
	f.Add(tscFixture)
	f.Add(strings.Repeat("x", 600))
	pad := strings.Repeat("p", 40)
	f.Add(rows(20, func(i int) string { return fmt.Sprintf("> Task :m%d:compileJava UP-TO-DATE %s", i, pad) }) + "BUILD SUCCESSFUL in 2s\n")
	f.Add("[INFO] Scanning for projects...\n" + rows(20, func(i int) string { return fmt.Sprintf("[INFO] Downloading from central: https://r/%d/%s", i, pad) }) + "[INFO] BUILD SUCCESS\n")
	f.Add("MSBuild version 17.8 for .NET\n" + dotnetWarnings(6, "") + "\nBuild succeeded.\n\n" + dotnetWarnings(6, "") + "    6 Warning(s)\nTime Elapsed 00:00:02.34\n")
	f.Add(buildKitHead + buildKitFrames(3, "aaa111", 8) + "#3 DONE 1.0s\n" + pad + pad + "\n")
	f.Add(rows(20, func(i int) string { return fmt.Sprintf("=== RUN   TestX%d\n--- PASS: TestX%d (0.00s)", i, i) }) + "ok  \texample.com/x\t0.1s\n")
	f.Add(rows(20, func(i int) string { return fmt.Sprintf("tests/test_%d.py ........ [%3d%%]", i, i*5) }) + "20 passed in 0.31s\n")
	f.Add("PLAY [all] ****\n" + rows(10, func(i int) string { return fmt.Sprintf("ok: [web%d]", i) }) + "PLAY RECAP ****\n" + pad + pad + "\n")
	f.Add("Terraform will perform the following actions:\n" + rows(10, func(i int) string { return fmt.Sprintf("aws_x.y: Still creating... [%d0s elapsed]", i+1) }) + "aws_x.y: Creation complete after 2m [id=1]\n" + pad + "\n")
	f.Add("src/a.ts:3:5 - error TS2322: " + pad + "\n\n3     const x = 1;\n      ~\n\nFound 1 error in src/a.ts:3\n\nErrors  Files\n     1  src/a.ts:3\n" + pad + pad + pad + pad + "\n")
	f.Add("Inspecting 3 files\n..C\n\nOffenses:\n\napp/a.rb:3:5: C: Style/A: " + pad + "\nx = 1\n    ^\n\n3 files inspected, 1 offenses detected\n" + pad + pad + pad + pad + "\n")
	f.Add(" id | name | " + pad + "\n----+------+------\n" + rows(8, func(i int) string { return fmt.Sprintf("  %d | n%d   | %s", i, i, pad) }) + "(8 rows)\n")
	f.Add("Updating (dev)\n +   aws:s3:Bucket  b  creating (0s)\n +   aws:s3:Bucket  b  created (1s)\n" + pad + pad + pad + pad + pad + "\nDuration: 2s\n")
	f.Fuzz(func(t *testing.T, in string) {
		out, name := Compress(in, "")
		if out == "" && in != "" {
			t.Fatalf("emptied %q", in)
		}
		if len(out) > len(in) {
			t.Fatalf("%s grew %d to %d", name, len(in), len(out))
		}
		// A block is only ever passed through or rewritten at ASCII boundaries, so
		// valid text stays valid. Invalid bytes are the caller's, not ours.
		if utf8.ValidString(in) && !utf8.ValidString(out) {
			t.Fatalf("%s made valid text invalid", name)
		}
		if name != "" && len(out) >= len(in) {
			t.Fatalf("%s was accepted but did not shrink", name)
		}
	})
}

func TestTheDetectWindowIsCutOnARuneBoundary(t *testing.T) {
	// A block whose detect window ends inside a multi-byte character must still
	// be classified from valid text, not from half a rune.
	block := strings.Repeat("é", detectWindow)
	if out, _ := Compress(block, ""); !utf8.ValidString(out) {
		t.Fatal("the compressed block is not valid UTF-8")
	}
}

func TestALonePassingRowKeepsItsNameBesideACollapsedRun(t *testing.T) {
	in := "running 6 tests\ntest a ... ok\ntest b ... ok\ntest c ... ok\ntest d ... FAILED\ntest e ... ok\ntest f ... FAILED\n\nfailures:\n    d\n    f\ntest result: FAILED. 4 passed; 2 failed; 0 ignored"
	got := cargoTest(in)
	if !strings.Contains(got, "... 3 passing tests dropped") || !strings.Contains(got, "test e ... ok") {
		t.Errorf("the run was not counted or the lone row lost its name:\n%s", got)
	}
}

func TestAFailingMavenRunWithModernRowsIsDetectedAndCollapsed(t *testing.T) {
	// Long enough that the per-class rows have left the tail window, so only
	// the failing aggregate is there to be found.
	in := "[INFO] Running com.x.A\n[INFO] Tests run: 2, Failures: 0, Errors: 0, Skipped: 0, Time elapsed: 0.1 s -- in com.x.A\n" +
		strings.Repeat("[ERROR] com.x.A.t -- Time elapsed: 0.2 s <<< FAILURE!\n", 30) +
		"[ERROR] Tests run: 3, Failures: 1, Errors: 0, Skipped: 0\n[INFO] BUILD FAILURE\n"
	if f := detect(in); f == nil || f.name != "maven-test" {
		t.Fatalf("detected %v", f)
	}
	if got := mavenTest(in); strings.Contains(got, "-- in com.x.A") {
		t.Errorf("modern pass rows stayed:\n%s", got)
	}
}
