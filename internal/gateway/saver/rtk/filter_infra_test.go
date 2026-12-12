package rtk

import (
	"fmt"
	"strings"
	"testing"
)

func TestXcodebuildDropsPhaseBlocksAndKeepsEveryDiagnostic(t *testing.T) {
	phase := func(verb string, i int) string {
		return fmt.Sprintf("%s normal arm64 /Users/dev/App/File%d.swift\n    cd /Users/dev/App\n    export DEVELOPER_DIR=/Applications/Xcode.app/Contents/Developer\n    /Applications/Xcode.app/Contents/Developer/Toolchains/XcodeDefault.xctoolchain/usr/bin/swift-frontend -c File%d.swift\n", verb, i, i)
	}
	in := "note: Using new build system\n" + rows(8, func(i int) string { return strings.TrimRight(phase("CompileSwift", i), "\n") }) +
		"CompileSwift normal arm64 /Users/dev/App/Broken.swift\n    cd /Users/dev/App\n    /Applications/Xcode.app/Contents/Developer/Toolchains/XcodeDefault.xctoolchain/usr/bin/swift-frontend -c Broken.swift\n/Users/dev/App/Broken.swift:42:9: error: use of unresolved identifier 'foo'\n" +
		"Ld /Users/dev/Build/Products/Debug/App normal arm64\n    cd /Users/dev/App\n    /usr/bin/clang -o App\n" +
		"CodeSign /Users/dev/Build/Products/Debug/App.app\n    cd /Users/dev/App\n    builtin-codesign --force --sign -\n\n" +
		"/Users/dev/App/Model.swift:18:5: warning: variable 'x' was never used\n\n** BUILD FAILED **\n\nThe following build commands failed:\n\tCompileSwift normal arm64 /Users/dev/App/Broken.swift\n(1 failure)\n"
	out, hit := Compress(in, "bash")
	if hit != "xcodebuild" {
		t.Fatalf("hit %q", hit)
	}
	for _, keep := range []string{"/Users/dev/App/Broken.swift:42:9: error: use of unresolved identifier 'foo'", "Model.swift:18:5: warning: variable 'x' was never used", "** BUILD FAILED **", "(1 failure)"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q:\n%s", keep, out)
		}
	}
	if !strings.Contains(out, "... 9 build steps dropped") || strings.Contains(out, "File3.swift") || !strings.Contains(out, "... 2 build steps dropped") {
		t.Fatalf("\n%s", out)
	}
}

func TestXcodebuildTestRowsCollapseAndAFailureStaysWithItsStart(t *testing.T) {
	in := "Test Suite 'AppTests' started at 2024-01-01 00:00:00.000\n" +
		rows(15, func(i int) string {
			return fmt.Sprintf("Test Case '-[AppTests testThing%d]' started.\nTest Case '-[AppTests testThing%d]' passed (0.00%d seconds).", i, i, i)
		}) +
		"Test Case '-[AppTests testBreaks]' started.\n/Users/dev/AppTests.swift:30: error: -[AppTests testBreaks] : XCTAssertEqual failed: (\"1\") is not equal to (\"2\")\nTest Case '-[AppTests testBreaks]' failed (0.002 seconds).\n" +
		"Executed 16 tests, with 1 failure (0 unexpected) in 0.05 (0.06) seconds\n** TEST FAILED **\n"
	out, hit := Compress(in, "bash")
	if hit != "xcodebuild" {
		t.Fatalf("hit %q", hit)
	}
	for _, keep := range []string{"Test Case '-[AppTests testBreaks]' started.", "XCTAssertEqual failed", "Test Case '-[AppTests testBreaks]' failed", "Executed 16 tests, with 1 failure", "** TEST FAILED **"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q:\n%s", keep, out)
		}
	}
	if !strings.Contains(out, "... 15 passing tests dropped") || strings.Contains(out, "testThing3]' started") {
		t.Fatalf("\n%s", out)
	}
}

func TestAnsibleCountsOkAndSkippingHostsAndKeepsEveryChangeAndFailure(t *testing.T) {
	hosts := []string{"web01", "web02", "web03", "db01"}
	in := "PLAY [all] " + strings.Repeat("*", 70) + "\n\nTASK [Gathering Facts] " + strings.Repeat("*", 60) + "\n" +
		rows(4, func(i int) string { return "ok: [" + hosts[i] + "]" }) + "\nTASK [Install nginx] " + strings.Repeat("*", 60) + "\n" +
		"changed: [web01]\nskipping: [web02]\nskipping: [web03]\nfatal: [db01]: FAILED! => {\"msg\": \"No package matching 'nginx' is available\"}\n\n" +
		"PLAY RECAP " + strings.Repeat("*", 70) + "\nweb01 : ok=2 changed=1 unreachable=0 failed=0\nweb02 : ok=1 changed=0 unreachable=0 failed=0\ndb01 : ok=1 changed=0 unreachable=0 failed=1\n"
	out, hit := Compress(in, "bash")
	if hit != "ansible" {
		t.Fatalf("hit %q", hit)
	}
	for _, keep := range []string{"ok: [web01, web02, web03, db01]", "changed: [web01]", "skipping: [web02, web03]", "fatal: [db01]: FAILED! => {\"msg\": \"No package matching 'nginx' is available\"}", "PLAY [all]", "TASK [Install nginx]", "PLAY RECAP", "db01 : ok=1 changed=0 unreachable=0 failed=1"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q:\n%s", keep, out)
		}
	}
	if strings.Contains(out, "****") {
		t.Errorf("header padding stayed:\n%s", out)
	}
}

func TestTerraformApplyDropsStillRowsOfFinishedResourcesAndKeepsAnUnfinishedOne(t *testing.T) {
	in := "Terraform will perform the following actions:\n\n  # aws_db_instance.main will be created\n\nPlan: 2 to add, 0 to change, 0 to destroy.\n\n" +
		"aws_db_instance.main: Creating...\naws_vpc.main: Creating...\naws_vpc.main: Creation complete after 2s [id=vpc-1]\n" +
		rows(10, func(i int) string {
			return fmt.Sprintf("aws_db_instance.main: Still creating... [%d0s elapsed]", i+1)
		}) +
		"aws_db_instance.main: Creation complete after 1m50s [id=db-1]\naws_s3_bucket.hang: Creating...\n" +
		rows(5, func(i int) string { return fmt.Sprintf("aws_s3_bucket.hang: Still creating... [%d0s elapsed]", i+1) }) +
		"\nError: timeout while waiting for state to become 'available'\n"
	out, hit := Compress(in, "bash")
	if hit != "terraform" {
		t.Fatalf("hit %q", hit)
	}
	for _, keep := range []string{"aws_db_instance.main: Creation complete after 1m50s [id=db-1]", "aws_vpc.main: Creation complete after 2s", "aws_s3_bucket.hang: Still creating... [50s elapsed]", "Error: timeout while waiting", "Plan: 2 to add"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q:\n%s", keep, out)
		}
	}
	if strings.Contains(out, "aws_db_instance.main: Still creating") || strings.Contains(out, "aws_s3_bucket.hang: Still creating... [40s") {
		t.Fatalf("\n%s", out)
	}
}

func TestPreCommitDropsTheEnvironmentLinesAndShortensDotLeaders(t *testing.T) {
	dots := strings.Repeat(".", 50)
	in := "[INFO] Installing environment for https://github.com/psf/black.\n[INFO] Once installed this environment will be reused.\n[INFO] This may take a few minutes...\n" +
		"Trim Trailing Whitespace" + dots + "Passed\nFix End of Files" + dots + "Passed\nCheck Yaml" + dots + "Failed\n- hook id: check-yaml\n- exit code: 1\n\nbad.yaml: while parsing a block mapping\n" +
		"Check Toml" + dots + "(no files to check)Skipped\n"
	out, hit := Compress(in, "bash")
	if hit != "pre-commit" {
		t.Fatalf("hit %q", hit)
	}
	for _, keep := range []string{"Trim Trailing Whitespace ... Passed", "Check Yaml" + dots + "Failed", "Check Toml ... (no files to check)Skipped", "- hook id: check-yaml", "- exit code: 1", "bad.yaml: while parsing a block mapping"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q:\n%s", keep, out)
		}
	}
	if strings.Contains(out, "Installing environment") || strings.Contains(out, "Whitespace"+dots) || strings.Contains(out, "Files"+dots) {
		t.Fatalf("\n%s", out)
	}
}

func TestPrettierAndPHPLintRowsThatSayNothingChangedBecomeACount(t *testing.T) {
	prettier := "src/changed.ts 45ms\n" + rows(30, func(i int) string { return fmt.Sprintf("src/components/file%d.tsx %dms (unchanged)", i, i+1) }) + "[warn] src/bad.ts\n"
	out, hit := Compress(prettier, "bash")
	if hit != "build-output" || !strings.Contains(out, "Left 30 files unchanged") || !strings.Contains(out, "src/changed.ts 45ms") || !strings.Contains(out, "[warn] src/bad.ts") {
		t.Fatalf("prettier hit %q:\n%s", hit, out)
	}
	php := rows(30, func(i int) string {
		return fmt.Sprintf("No syntax errors detected in app/Http/Controllers/File%d.php", i)
	}) + "PHP Parse error:  syntax error, unexpected '}' in app/Bad.php on line 9\n"
	out, hit = Compress(php, "bash")
	if hit != "build-output" || !strings.Contains(out, "Checked 30 PHP files") || !strings.Contains(out, "PHP Parse error:  syntax error, unexpected '}' in app/Bad.php on line 9") {
		t.Fatalf("php hit %q:\n%s", hit, out)
	}
}

func TestALoneXcodebuildStepComesBackWithItsCommandLines(t *testing.T) {
	in := "CodeSign /Users/dev/Build/Products/Debug/App.app\n    cd /Users/dev/App\n    builtin-codesign --force --sign -\n\n/Users/dev/App/Model.swift:18:5: warning: variable 'x' was never used\n"
	if got := xcodebuildOutput(in); got != strings.TrimRight(strings.Replace(in, "\n\n/Users", "\n/Users", 1), "\n") {
		t.Fatalf("%q", got)
	}
}

func TestAnXcodebuildStepWithADiagnosticInItsBlockAndAnUnmatchedStartStay(t *testing.T) {
	in := "CompileC /obj/a.o /src/a.c normal x86_64 c com.apple.compilers.llvm.clang.1_0.compiler\n    cd /src\n    /usr/bin/clang -c a.c\n    /src/a.c:3:5: error: unknown type name 'foo'\n" +
		"CompileC /obj/b.o /src/b.c normal x86_64 c com.apple.compilers.llvm.clang.1_0.compiler\n    cd /src\n    /usr/bin/clang -c b.c\n" +
		"Test Case '-[T a]' started.\nTest Case '-[T b]' passed (0.001 seconds).\n"
	got := xcodebuildOutput(in)
	if !strings.Contains(got, "CompileC /obj/a.o") || !strings.Contains(got, "/src/a.c:3:5: error: unknown type name 'foo'") || !strings.Contains(got, "Test Case '-[T a]' started.") {
		t.Fatalf("%s", got)
	}
}
