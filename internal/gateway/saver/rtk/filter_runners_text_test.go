package rtk

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

var reRowCount = regexp.MustCompile(`^\.\.\. \d+ .* dropped$`)

func rowCount(l string) bool { return reRowCount.MatchString(l) }

func TestPytestKeepsTestOutputAndCollapsesOnlyRunnerRows(t *testing.T) {
	in := "\x1b[1m=== test session starts ===\x1b[0m\nplatform linux -- Python 3.12\ncollected 40 items\n\n" +
		rows(18, func(i int) string { return fmt.Sprintf("tests/test_a.py::test_case_%d PASSED   [%3d%%]", i, i*2) }) +
		"tests/test_a.py::test_print printing from the test with -s\nPASSED  [ 40%]\n" +
		rows(3, func(i int) string {
			return fmt.Sprintf("tests/test_a.py::test_skip_%d SKIPPED (not on linux) [ 50%%]", i)
		}) +
		"\n=== warnings summary ===\ntests/test_a.py:3: DeprecationWarning: old api\n\n=== 40 passed, 1 warning in 0.31s ===\n"
	out, hit := Compress(in, "bash")
	if hit != "pytest" {
		t.Fatalf("hit %q", hit)
	}
	for _, keep := range []string{"collected 40 items", "printing from the test with -s", "DeprecationWarning: old api", "40 passed, 1 warning in 0.31s", "platform linux -- Python 3.12"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q:\n%s", keep, out)
		}
	}
	if strings.Contains(out, "\x1b") || !strings.Contains(out, "... 18 passing or skipped tests dropped") {
		t.Fatalf("a green -v run was not collapsed:\n%s", out)
	}
	assertLossless(t, strings.ReplaceAll(strings.ReplaceAll(in, "\x1b[1m", ""), "\x1b[0m", ""), out,
		func(l string) bool { return strings.Contains(l, " PASSED ") || strings.Contains(l, " SKIPPED ") }, rowCount)
}

func TestAPytestQuietRunIsFoundByItsSummaryAndKeepsAFailingRow(t *testing.T) {
	in := rows(6, func(i int) string { return fmt.Sprintf("tests/test_%d.py ....................  [ %2d%%]", i, i*10) }) +
		"tests/test_x.py ..F..                                                   [ 90%]\n" +
		rows(5, func(i int) string { return fmt.Sprintf("tests/test_y%d.py ..........  [ %3d%%]", i, 90+i*2) }) +
		"\n=== FAILURES ===\n___ test_x ___\n\n    def test_x():\n>       assert 1 == 2\nE       assert 1 == 2\n\n=== short test summary info ===\nFAILED tests/test_x.py::test_x - assert 1 == 2\n1 failed, 200 passed in 1.20s\n"
	if strings.Contains(in[:min(len(in), detectWindow)], "test session starts") {
		t.Fatal("this fixture must have no session header")
	}
	out, hit := Compress(in, "bash")
	if hit != "pytest" {
		t.Fatalf("hit %q", hit)
	}
	for _, keep := range []string{"tests/test_x.py ..F..", "=== FAILURES ===", "E       assert 1 == 2", "FAILED tests/test_x.py::test_x - assert 1 == 2", "1 failed, 200 passed in 1.20s"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q:\n%s", keep, out)
		}
	}
	if !strings.Contains(out, "... 6 progress rows dropped") || !strings.Contains(out, "... 5 progress rows dropped") {
		t.Fatalf("the all-pass rows around the failing one were not collapsed:\n%s", out)
	}
}

func TestGoTestVerboseTextDropsRunNoiseAndCountsPassingRows(t *testing.T) {
	in := "=== RUN   TestA\n=== PAUSE TestA\n=== RUN   TestB\n=== PAUSE TestB\n=== CONT  TestA\n=== CONT  TestB\n" +
		rows(14, func(i int) string { return fmt.Sprintf("=== RUN   TestOK%d\n--- PASS: TestOK%d (0.00s)", i, i) }) +
		"--- PASS: TestA (0.00s)\n--- PASS: TestB (0.00s)\n" +
		"=== RUN   TestPrints\nhello from stdout\n--- PASS: TestPrints (0.00s)\n    prints_test.go:9: a log line\n" +
		"=== RUN   TestBad\n    bad_test.go:12: want 1, got 2\n--- FAIL: TestBad (0.00s)\n" +
		"FAIL\nFAIL\texample.com/x\t0.012s\n" +
		rows(6, func(i int) string { return fmt.Sprintf("?   \texample.com/x/pkg%d\t[no test files]", i) }) +
		"ok  \texample.com/x/other\t0.010s\n"
	out, hit := Compress(in, "bash")
	if hit != "go-test-text" {
		t.Fatalf("hit %q", hit)
	}
	for _, keep := range []string{"hello from stdout", "=== RUN   TestPrints", "prints_test.go:9: a log line", "--- FAIL: TestBad (0.00s)", "bad_test.go:12: want 1, got 2", "FAIL\texample.com/x\t0.012s", "ok  \texample.com/x/other\t0.010s"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q:\n%s", keep, out)
		}
	}
	if strings.Contains(out, "=== PAUSE") || strings.Contains(out, "=== CONT") || strings.Contains(out, "=== RUN   TestA") {
		t.Errorf("run noise stayed:\n%s", out)
	}
	if !strings.Contains(out, "... 16 passing or skipped tests dropped") || !strings.Contains(out, "... 6 packages without tests dropped") {
		t.Fatalf("no counts:\n%s", out)
	}
}

func TestAGoTestRunWithOnlyNoTestRowsAndOKRowsIsStillRecognised(t *testing.T) {
	in := rows(30, func(i int) string { return fmt.Sprintf("?   \texample.com/x/internal/pkg%02d\t[no test files]", i) }) +
		"ok  \texample.com/x/core\t0.5s\nok  \texample.com/x/api\t0.2s\n"
	out, hit := Compress(in, "bash")
	if hit != "go-test-text" || !strings.Contains(out, "... 30 packages without tests dropped") || !strings.Contains(out, "ok  \texample.com/x/api\t0.2s") {
		t.Fatalf("hit %q:\n%s", hit, out)
	}
}

func TestMoreRunnersCollapseOnlyTheirPassingRows(t *testing.T) {
	pad := strings.Repeat("x", 30)
	for name, c := range map[string]struct {
		in    string
		noise func(string) bool
		want  string
		keep  []string
	}{
		"bun": {
			rows(25, func(i int) string { return fmt.Sprintf("(pass) suite > test %d %s [0.12ms]", i, pad) }) +
				"(fail) suite > broken [1.2ms]\nerror: expect(received).toBe(expected)\n\n 12 pass\n 1 fail\nRan 13 tests across 3 files. [40.00ms]\n",
			func(l string) bool { return strings.HasPrefix(l, "(pass) ") }, "... 25 passing tests dropped",
			[]string{"(fail) suite > broken [1.2ms]", "error: expect(received).toBe(expected)", "Ran 13 tests across 3 files."},
		},
		"deno": {
			rows(25, func(i int) string { return fmt.Sprintf("test number %d %s ... ok (3ms)", i, pad) }) +
				"test broken ... FAILED (1ms)\n\n ERRORS \n\nbroken => ./a_test.ts:3:6\nerror: AssertionError\n\nFAILED | 25 passed | 1 failed (50ms)\nok | 25 passed | 1 failed\n",
			func(l string) bool { return strings.HasSuffix(l, "... ok (3ms)") }, "... 25 passing tests dropped",
			[]string{"test broken ... FAILED (1ms)", "error: AssertionError"},
		},
		"nextest": {
			rows(25, func(i int) string {
				return fmt.Sprintf("        PASS [   0.004s] crate::module::test_number_%d %s", i, pad)
			}) +
				"        FAIL [   0.010s] crate::module::broken\n\n--- STDERR: crate::module::broken ---\nthread panicked at src/lib.rs:9\n\n------------\n     Summary [   0.300s] 26 tests run: 25 passed, 1 failed, 0 skipped\n",
			func(l string) bool { return strings.HasPrefix(l, "PASS [") }, "... 25 passing tests dropped",
			[]string{"FAIL [   0.010s] crate::module::broken", "thread panicked at src/lib.rs:9", "Summary [   0.300s] 26 tests run"},
		},
		"ctest": {
			rows(25, func(i int) string {
				return fmt.Sprintf(" %d/26 Test  #%d: suite_number_%d %s ...   Passed    0.01 sec", i+1, i+1, i, pad)
			}) +
				"26/26 Test #26: broken ...***Failed    0.02 sec\nassertion failed at x.cpp:9\n\n96% tests passed, 1 tests failed out of 26\n\nThe following tests FAILED:\n\t 26 - broken (Failed)\n",
			func(l string) bool { return strings.HasSuffix(l, "Passed    0.01 sec") }, "... 25 passing tests dropped",
			[]string{"26/26 Test #26: broken ...***Failed    0.02 sec", "assertion failed at x.cpp:9", "96% tests passed, 1 tests failed out of 26"},
		},
		"playwright": {
			rows(25, func(i int) string {
				return fmt.Sprintf("  ✓  %d [chromium] › a.spec.ts:%d:1 › does thing number %d %s (1.2s)", i+1, i, i, pad)
			}) +
				"  ✘  26 [chromium] › a.spec.ts:90:1 › broken (2.0s)\n\n  1) [chromium] › a.spec.ts:90:1 › broken\n\n    Error: expect(received).toBe(expected)\n\n  1 failed\n  25 passed (9.9s)\n",
			func(l string) bool { return strings.HasPrefix(l, "✓") }, "... 25 passing tests dropped",
			[]string{"✘  26 [chromium] › a.spec.ts:90:1 › broken (2.0s)", "Error: expect(received).toBe(expected)", "25 passed (9.9s)"},
		},
		"mocha": {
			"  suite\n" + rows(25, func(i int) string { return fmt.Sprintf("    ✔ does thing number %d %s (%dms)", i, pad, i) }) +
				"    1) breaks\n\n  25 passing (80ms)\n  1 failing\n\n  1) suite\n       breaks:\n     AssertionError: expected 1 to equal 2\n",
			func(l string) bool { return strings.HasPrefix(l, "✔ ") }, "... 25 passing tests dropped",
			[]string{"1) breaks", "AssertionError: expected 1 to equal 2", "25 passing (80ms)"},
		},
		"pest": {
			rows(25, func(i int) string { return fmt.Sprintf("  ✓ it does thing number %d %s", i, pad) }) +
				"  ⨯ it breaks\n  Failed asserting that 1 matches expected 2.\n\n  Tests:    1 failed, 25 passed (26 assertions)\n  Duration: 0.30s\n",
			func(l string) bool { return strings.HasPrefix(l, "✓ ") }, "... 25 passing tests dropped",
			[]string{"⨯ it breaks", "Failed asserting that 1 matches expected 2.", "Tests:    1 failed, 25 passed (26 assertions)"},
		},
		"sbt": {
			rows(25, func(i int) string { return fmt.Sprintf("[info] - does thing number %d %s", i, pad) }) +
				"[info] - breaks *** FAILED ***\n[info]   1 did not equal 2 (A.scala:9)\n[info] Tests: succeeded 25, failed 1, canceled 0, ignored 0, pending 0\n[info] *** 1 TEST FAILED ***\n",
			func(l string) bool { return strings.HasPrefix(l, "[info] - ") && !strings.Contains(l, "FAILED") }, "... 25 passing tests dropped",
			[]string{"[info] - breaks *** FAILED ***", "[info]   1 did not equal 2 (A.scala:9)", "Tests: succeeded 25, failed 1"},
		},
	} {
		out, hit := Compress(c.in, "bash")
		if hit != "test-runner" || !strings.Contains(out, c.want) {
			t.Errorf("%s: hit %q, want %q in:\n%s", name, hit, c.want, out)
			continue
		}
		for _, keep := range c.keep {
			if !strings.Contains(out, keep) {
				t.Errorf("%s: lost %q:\n%s", name, keep, out)
			}
		}
		assertLossless(t, c.in, out, c.noise, rowCount)
	}
}

func TestACargoDocTestRowWithSpacesIsAPassingRow(t *testing.T) {
	in := "running 30 tests\n" + rows(28, func(i int) string { return fmt.Sprintf("test src/lib.rs - module::item%d (line %d) ... ok", i, i*3) }) +
		"test src/lib.rs - broken (line 9) ... FAILED\n\nfailures:\n\n---- src/lib.rs - broken (line 9) stdout ----\nerror[E0425]: cannot find value `x`\n\ntest result: FAILED. 28 passed; 1 failed; 0 ignored\n"
	out, hit := Compress(in, "bash")
	if hit != "cargo-test" || !strings.Contains(out, "... 28 passing tests dropped") || !strings.Contains(out, "error[E0425]: cannot find value `x`") {
		t.Fatalf("hit %q:\n%s", hit, out)
	}
}

func TestTwoNoTestRowsAmongOtherOutputAreNotAGoTestRun(t *testing.T) {
	in := "?   \texample.com/x/a\t[no test files]\n?   \texample.com/x/b\t[no test files]\n" +
		rows(30, func(i int) string {
			return fmt.Sprintf("an unrelated log line number %d about something else entirely", i*31)
		})
	if _, hit := Compress(in, "bash"); hit == "go-test-text" {
		t.Fatal("two rows are not enough to call the block a go test run")
	}
}
