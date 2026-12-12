package rtk

import (
	"fmt"
	"strings"
	"testing"
)

func TestAnApplicationLogLineAboutACacheIsNotTurboChrome(t *testing.T) {
	in := rows(10, func(i int) string {
		return fmt.Sprintf("cache miss for key user:%d while warming the session store, falling back to the database", i)
	}) + "cache hit for key user:3 in 2ms\nERROR connection refused to the primary replica\n"
	if f := detect(in); f != nil && f.name == "monorepo" {
		t.Fatalf("a log block was taken for a monorepo run")
	}
	if got := monorepoOutput(in); got != in {
		t.Fatalf("log lines were dropped:\n%s", got)
	}
}

func TestOnlyATurboTaskRowIsCacheChrome(t *testing.T) {
	pad := strings.Repeat("x", 60)
	in := "myapp:build: cache miss, executing abc456\nmyapp:lint: cache hit, replaying logs def789\nweb:test: cache bypass, force executing 0a1b2c\n" +
		rows(6, func(i int) string { return fmt.Sprintf("myapp:build: step %d %s", i, pad) }) + "myapp:build: cache hit for this key in the app log\n"
	out, hit := Compress(in, "bash")
	if hit != "monorepo" {
		t.Fatalf("hit %q", hit)
	}
	assertLossless(t, in, out, func(l string) bool { return strings.Contains(l, ": cache ") && strings.Contains(l, ", ") }, func(string) bool { return false })
	if !strings.Contains(out, "cache hit for this key in the app log") || strings.Contains(out, "replaying logs") {
		t.Fatalf("\n%s", out)
	}
}

func TestPreCommitKeepsAFailedRowWithItsDotLeader(t *testing.T) {
	dots := strings.Repeat(".", 40)
	in := "[INFO] Installing environment for https://github.com/pycqa/flake8.\n[INFO] Once installed this environment will be reused.\n[INFO] This may take a few minutes...\n" +
		rows(6, func(i int) string { return fmt.Sprintf("Hook number %d", i) + dots + "Passed" }) + "Trim Trailing Whitespace" + dots + "Passed\nflake8" + dots + "Failed\n- hook id: flake8\n- exit code: 1\n\na.py:1:1: F401 'os' imported but unused\n"
	out, hit := Compress(in, "bash")
	if hit != "pre-commit" {
		t.Fatalf("hit %q", hit)
	}
	if !strings.Contains(out, "flake8"+dots+"Failed\n") || !strings.Contains(out, "Trim Trailing Whitespace ... Passed") {
		t.Fatalf("\n%s", out)
	}
}

func TestAPsqlRowWhoseCellHoldsABarComesBackWhole(t *testing.T) {
	var b strings.Builder
	b.WriteString("  id   |    note     \n")
	b.WriteString("-------+-------------\n")
	for i := range 12 {
		fmt.Fprintf(&b, " %-5d | %-11s \n", 1000+i, fmt.Sprintf("plain %d", i))
	}
	b.WriteString(" 2000  | a | b       \n(13 rows)\n")
	in := b.String()
	if got := psqlOutput(in); got != in {
		t.Fatalf("a cell holding a bar was rewritten:\n%s", got)
	}
}

func TestPHPUnitProgressRowsAreNotCountedAsTests(t *testing.T) {
	in := "PHPUnit 10.5.3 by Sebastian Bergmann and contributors.\n\nRuntime:       PHP 8.3.0\nConfiguration: /app/phpunit.xml\n\n" +
		".........................................................  60 / 180 ( 33%)\n.........................................................  120 / 180 ( 66%)\n.........................................................  180 / 180 (100%)\n\nTime: 00:01.234, Memory: 20.00 MB\n\nOK (180 tests, 180 assertions)\n"
	out := runnerText(in)
	if !strings.Contains(out, "... 3 progress rows dropped") || strings.Contains(out, "passing tests") {
		t.Fatalf("\n%s", out)
	}
}

func TestSbtRowsThatWereCanceledIgnoredOrPendingAreNotPassingRows(t *testing.T) {
	in := "[info] FooSpec:\n" + rows(6, func(i int) string { return fmt.Sprintf("[info] - works number %d", i) }) +
		"[info] - flaky !!! CANCELED !!!\n[info] - later (pending)\n[info] - much later (pending)\n[info] - skipped on purpose !!! IGNORED !!!\n[info] - also works\n[info] - and works too\n" +
		"[info] Tests: succeeded 8, failed 0, canceled 1, ignored 1, pending 1\n[info] All tests passed.\n"
	out := runnerText(in)
	for _, keep := range []string{"[info] - flaky !!! CANCELED !!!", "[info] - later (pending)", "[info] - much later (pending)", "[info] - skipped on purpose !!! IGNORED !!!"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q:\n%s", keep, out)
		}
	}
	assertLossless(t, in, out, func(l string) bool {
		return strings.HasPrefix(l, "[info] - works") || strings.HasPrefix(l, "[info] - also") || strings.HasPrefix(l, "[info] - and")
	}, rowCount)
}

func TestRuntimeAndConfigurationLinesGoOnlyWithAPHPUnitBanner(t *testing.T) {
	in := "Runtime:       Node 20.1\nConfiguration: /app/ci.yml\n" + rows(8, func(i int) string { return fmt.Sprintf("check number %d finished", i) }) + "OK (8 tests, 8 assertions)\n"
	if got := runnerText(in); got != in {
		t.Fatalf("lines of another tool were dropped:\n%s", got)
	}
}

func TestAGoTestRunLineThatEndsTheOutputNamesTheHungTest(t *testing.T) {
	in := "=== RUN   TestA\n--- PASS: TestA (0.00s)\n=== RUN   TestHung"
	if got := goTestText(in); !strings.HasSuffix(got, "=== RUN   TestHung") {
		t.Fatalf("the last RUN line was dropped:\n%s", got)
	}
}

func TestRowsThatWereSkippedAreCountedAsPassingOrSkipped(t *testing.T) {
	gotest := "=== RUN   TestA\n--- PASS: TestA (0.00s)\n=== RUN   TestB\n--- SKIP: TestB (0.00s)\n=== RUN   TestC\n--- PASS: TestC (0.00s)\nok  \texample.com/a\t0.01s\n"
	if out := goTestText(gotest); !strings.Contains(out, "passing or skipped tests dropped") {
		t.Fatalf("go test:\n%s", out)
	}
	pytest := rows(4, func(i int) string {
		return fmt.Sprintf("tests/test_a.py::test_%d SKIPPED (no network) [ %d%%]", i, i*10)
	})
	if out := pytestOutput(pytest); !strings.Contains(out, "... 4 passing or skipped tests dropped") {
		t.Fatalf("pytest:\n%s", out)
	}
}

func TestAClockTimeIsNotAGrepRowThatStartsDiagnostics(t *testing.T) {
	head := "go: downloading example.com/a v1.0.0\ngo: downloading example.com/b v1.0.0\n10:15:22 started the job\n"
	if progressThenDiagnostics(head) {
		t.Fatal("a log timestamp was taken for a diagnostic row")
	}
}

func TestADiagnosticBlockWithAStrayRowKeepsItsCollapsedProgressLead(t *testing.T) {
	in := rows(12, func(i int) string { return fmt.Sprintf("go: downloading example.com/mod%d v1.%d.0", i, i) }) +
		"# example.com/app\n./a.go:3:2: undefined: x\nFAIL\texample.com/app [build failed]\n"
	out := grepOutput(in)
	if !strings.Contains(out, "Fetched 12 Go modules") || strings.Contains(out, "go: downloading") {
		t.Fatalf("\n%s", out)
	}
	assertLossless(t, in, out, func(l string) bool { return strings.HasPrefix(l, "go: downloading") }, func(l string) bool { return strings.HasPrefix(l, "Fetched ") })
}

func TestARowThatIsNotAFileIsNotATypeCheckerNote(t *testing.T) {
	in := "a.py:3: error: bad\nRetry: note: attempt 2 of 3\nb.py:9: error: worse\n"
	if got := grepOutput(in); got != in {
		t.Fatalf("a line with a word before the colon was regrouped:\n%s", got)
	}
}

func TestAnXcodeErrorLineThatStartsWithAPhaseNameIsNotAStep(t *testing.T) {
	if reXcodePhase.MatchString("Strip error: symbol not found") {
		t.Fatal("an error line was taken for a build step")
	}
	for _, step := range []string{
		"CompileSwift normal arm64 /Users/dev/App/File.swift (in target 'App' from project 'App')",
		"ExtractAppIntentsMetadata (in target 'App' from project 'App')",
		"Touch /Users/dev/Build/Products/Debug/App.app",
		"SwiftDriver Compilation\\ Requirements App normal arm64 com.apple.xcode.tools.swift.compiler (in target 'App' from project 'App')",
	} {
		if !reXcodePhase.MatchString(step) {
			t.Errorf("a build step was not recognised: %q", step)
		}
	}
}

func TestGradleChromeThatContinuesPastItsOpeningWordsIsDropped(t *testing.T) {
	in := gradleChrome + "Calculating task graph as no cached configuration is available for tasks: build\n" +
		"To honour the JVM settings for this build a single-use Daemon process will be forked. For more on this, please refer to https://docs.gradle.org/8.5/userguide/gradle_daemon.html in the Gradle documentation.\n" +
		gradleTasks(12) + "\nBUILD SUCCESSFUL in 2s\n"
	out := gradleOutput(in)
	if strings.Contains(out, "Calculating task graph") || strings.Contains(out, "To honour the JVM") {
		t.Fatalf("\n%s", out)
	}
}

func TestADotnetPassedRowWithASubMillisecondTimeIsCounted(t *testing.T) {
	in := rows(6, func(i int) string { return fmt.Sprintf("  Passed Tests.Case%d [< 1 ms]", i) }) + "Passed!  - Failed:     0, Passed:     6, Skipped:     0, Total:     6\n"
	if out := dotnetOutput(in); !strings.Contains(out, "... 6 passing tests dropped") {
		t.Fatalf("\n%s", out)
	}
}
