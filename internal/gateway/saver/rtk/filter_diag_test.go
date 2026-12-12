package rtk

import (
	"fmt"
	"strings"
	"testing"
)

func TestTscAttachesAnIndentedMessageChainToItsRow(t *testing.T) {
	in := "error TS5023: Unknown compiler option 'foo'.\n" +
		"src/a.ts(3,5): error TS2322: Type '{ a: string; }' is not assignable to type 'B'.\n" +
		"  Object literal may only specify known properties, and 'a' does not exist in type 'B'.\n" +
		"src/b.ts(9,1): warning TS6133: 'x' is declared but its value is never read.\n" +
		"src/a.ts(7,2): error TS1005: ';' expected.\n" +
		"Found 3 errors in 2 files.\n"
	want := "error TS5023: Unknown compiler option 'foo'.\n" +
		"src/a.ts (2)\n" +
		"  3:5: error TS2322: Type '{ a: string; }' is not assignable to type 'B'.\n" +
		"  Object literal may only specify known properties, and 'a' does not exist in type 'B'.\n" +
		"  7:2: error TS1005: ';' expected.\n" +
		"src/b.ts (1)\n" +
		"  9:1: warning TS6133: 'x' is declared but its value is never read.\n" +
		"Found 3 errors in 2 files."
	if got := tscOutput(in); got != want {
		t.Fatalf("\n got %q\nwant %q", got, want)
	}
}

func TestTscStillRefusesACaretFrameAndAContinuationWithNoRow(t *testing.T) {
	for name, in := range map[string]string{
		"caret frame":      "src/a.ts(3,5): error TS2322: x\n    ~~~\n",
		"orphan indent":    "  Object literal may only specify\nsrc/a.ts(3,5): error TS2322: x\n",
		"prose after rows": "src/a.ts(3,5): error TS2322: x\nBuild failed because of the above\n",
	} {
		if got := tscOutput(in); got != in {
			t.Errorf("%s: rewritten to %q", name, got)
		}
	}
}

func TestMSBuildRowsAreGroupedByFileWithTheirProjectSuffix(t *testing.T) {
	in := "/src/App/Program.cs(10,5): warning CS8618: Non-nullable property 'X' must contain a non-null value [/src/App/App.csproj]\n" +
		"/src/App/Other.cs(4,1): error CS0103: The name 'y' does not exist in the current context [/src/App/App.csproj]\n" +
		"/src/App/Program.cs(22,9): warning CA1822: Member 'Do' does not access instance data [/src/App/App.csproj]\n" +
		"Found 3 errors.\n"
	got := tscOutput(in)
	if !strings.Contains(got, "/src/App/Program.cs (2)\n  10:5: warning CS8618: Non-nullable property 'X' must contain a non-null value [/src/App/App.csproj]") ||
		!strings.Contains(got, "  22:9: warning CA1822: Member 'Do' does not access instance data [/src/App/App.csproj]") {
		t.Fatalf("not grouped:\n%s", got)
	}
}

func TestGolangciLintRowsKeepTheirSourceFrameAndTrailer(t *testing.T) {
	in := "internal/a/a.go:12:2: Error return value of `f.Close` is not checked (errcheck)\n" +
		"\tf.Close()\n" +
		"\t^\n" +
		"internal/b/b.go:7:6: func `unused` is unused (unused)\n" +
		"func unused() {}\n" + // not indented: a stray line, the block must come back whole
		"2 issues:\n* errcheck: 1\n* unused: 1\n"
	if got := grepOutput(in); got != in {
		t.Fatalf("a stray unindented line did not stop the grouping:\n%s", got)
	}
	in = strings.Replace(in, "func unused() {}\n", "\tfunc unused() {}\n", 1)
	got := grepOutput(in)
	for _, want := range []string{"internal/a/a.go (1)\n12:2: Error return value of `f.Close` is not checked (errcheck)\n\tf.Close()\n\t^", "internal/b/b.go (1)\n7:6: func `unused` is unused (unused)\n\tfunc unused() {}", "2 issues:\n* errcheck: 1\n* unused: 1"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

func TestRuffAndMypyTrailersAndNotesStayWithTheirFile(t *testing.T) {
	ruff := "a.py:1:8: F401 [*] `os` imported but unused\na.py:3:1: E402 Module level import not at top of file\nb.py:9:5: F841 Local variable `x` is assigned to but never used\n" +
		"Found 3 errors.\n[*] 1 fixable with the `--fix` option (1 hidden fix can be enabled with the `--unsafe-fixes` option).\n"
	got := grepOutput(ruff)
	if !strings.Contains(got, "a.py (2)") || !strings.Contains(got, "[*] 1 fixable with the `--fix` option") || !strings.Contains(got, "Found 3 errors.") {
		t.Fatalf("ruff:\n%s", got)
	}
	mypy := "pkg/a.py: note: In function \"f\":\npkg/a.py:3: error: Incompatible return value type (got \"str\", expected \"int\")  [return-value]\npkg/b.py:5: error: Name \"x\" is not defined  [name-defined]\nFound 2 errors in 2 files (checked 4 source files)\n"
	got = grepOutput(mypy)
	if !strings.Contains(got, "pkg/a.py (2)\npkg/a.py: note: In function \"f\":\n3: error: Incompatible") {
		t.Fatalf("mypy:\n%s", got)
	}
}

func TestACompilerCaretFrameStaysUnderItsRow(t *testing.T) {
	in := "a.c:3:5: error: unknown type name 'foo'\n    3 |   foo y;\n      |   ^~~\nb.c:9:1: warning: control reaches end of non-void function\n    9 | }\n      | ^\n2 errors generated.\n"
	got := grepOutput(in)
	if !strings.Contains(got, "a.c (1)\n3:5: error: unknown type name 'foo'\n    3 |   foo y;\n      |   ^~~") || !strings.Contains(got, "2 errors generated.") {
		t.Fatalf("\n%s", got)
	}
}

func TestADetectedLinterBlockShrinksThroughCompress(t *testing.T) {
	var b strings.Builder
	for i := range 20 {
		fmt.Fprintf(&b, "internal/service/handlers/long_directory_name/file%d.go:%d:2: Error return value of `f.Close` is not checked (errcheck)\n\tf.Close()\n\t^\n", i%3, i+1)
	}
	b.WriteString("20 issues:\n* errcheck: 20\n")
	out, hit := Compress(b.String(), "bash")
	if hit != "grep" || len(out) >= b.Len() {
		t.Fatalf("hit %q, %d -> %d", hit, b.Len(), len(out))
	}
}

func TestDiagnosticsAfterTheTrailerOrOutOfPlaceComeBackWhole(t *testing.T) {
	for name, c := range map[string]struct {
		f  func(string) string
		in string
	}{
		"grep: indented line after the trailer": {grepOutput, "a.go:1:2: x\n1 issues:\n\tstray frame\n"},
		"tsc: indented line after the trailer":  {tscOutput, "src/a.ts(3,5): error TS2322: x\nFound 1 error in src/a.ts.\n  stray chain\n"},
		"mypy note after the trailer":           {grepOutput, "a.py:3: error: x\nFound 1 error in 1 file\nb.py: note: In function \"g\":\n"},
		"tsc: a row after the trailer":          {tscOutput, "src/a.ts(3,5): error TS2322: x\nFound 1 error in src/a.ts.\nsrc/b.ts(1,1): error TS1005: y\n"},
		"tsc: a global row after a file row":    {tscOutput, "src/a.ts(3,5): error TS2322: x\nerror TS5023: late\n"},
	} {
		if got := c.f(c.in); got != c.in {
			t.Errorf("%s: rewritten to %q", name, got)
		}
	}
}
