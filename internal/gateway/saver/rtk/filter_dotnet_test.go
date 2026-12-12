package rtk

import (
	"fmt"
	"strings"
	"testing"
)

func dotnetWarnings(n int, repeat string) string {
	return rows(n, func(i int) string {
		return fmt.Sprintf("%s/src/App/File%d.cs(%d,5): warning CS8618: Non-nullable property 'P%d' must contain a non-null value when exiting constructor [/src/App/App.csproj]", repeat, i, i+10, i)
	})
}

func TestADotnetBuildDropsTheBannerAndTheSecondCopyOfEachDiagnostic(t *testing.T) {
	in := "MSBuild version 17.8.3+195e7f5a3 for .NET\n  Determining projects to restore...\n  All projects are up-to-date for restore.\n" +
		dotnetWarnings(10, "") +
		"/src/App/Bad.cs(3,1): error CS0103: The name 'y' does not exist in the current context [/src/App/App.csproj]\n" +
		"\nBuild FAILED.\n\n" +
		dotnetWarnings(10, "") +
		"/src/App/Bad.cs(3,1): error CS0103: The name 'y' does not exist in the current context [/src/App/App.csproj]\n" +
		"/src/App/New.cs(9,9): error CS1002: ; expected [/src/App/App.csproj]\n" +
		"    10 Warning(s)\n    2 Error(s)\n\nTime Elapsed 00:00:02.34\n"
	out, hit := Compress(in, "bash")
	if hit != "dotnet" {
		t.Fatalf("hit %q", hit)
	}
	if strings.Contains(out, "MSBuild version") || strings.Contains(out, "Determining projects") || strings.Count(out, "File3.cs(13,5): warning CS8618") != 1 || strings.Count(out, "Bad.cs(3,1)") != 1 {
		t.Fatalf("banner or repeat stayed:\n%s", out)
	}
	for _, keep := range []string{"Build FAILED.", "(11 diagnostics repeated above)", "/src/App/New.cs(9,9): error CS1002: ; expected [/src/App/App.csproj]", "    10 Warning(s)", "    2 Error(s)", "Time Elapsed 00:00:02.34"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q:\n%s", keep, out)
		}
	}
}

func TestADotnetBuildWithNothingRepeatedKeepsEveryDiagnostic(t *testing.T) {
	in := "MSBuild version 17.8.3 for .NET\n  Determining projects to restore...\n" + dotnetWarnings(12, "") + "\nBuild succeeded.\n    12 Warning(s)\n    0 Error(s)\n\nTime Elapsed 00:00:02.34\n"
	out, _ := Compress(in, "bash")
	if strings.Count(out, "warning CS8618") != 12 || strings.Contains(out, "repeated above") {
		t.Fatalf("\n%s", out)
	}
}

func TestADotnetTestRunCollapsesPassedRowsAndKeepsAFailedBlockWhole(t *testing.T) {
	in := "Test run for /src/App.Tests/bin/Debug/net8.0/App.Tests.dll (.NETCoreApp,Version=v8.0)\nVSTest version 17.8.0 (x64)\n\nStarting test execution, please wait...\nA total of 1 test files matched the specified pattern.\n" +
		rows(25, func(i int) string {
			return fmt.Sprintf("  Passed App.Tests.ThingTests.Does_thing_number_%d [%d ms]", i, i+1)
		}) +
		"  Failed App.Tests.ThingTests.Breaks [12 ms]\n  Error Message:\n   Assert.Equal() Failure\n   Expected: 1\n   Actual:   2\n  Stack Trace:\n     at App.Tests.ThingTests.Breaks() in /src/App.Tests/ThingTests.cs:line 30\n\n" +
		"Failed!  - Failed:     1, Passed:    25, Skipped:     0, Total:    26, Duration: 41 ms - App.Tests.dll (net8.0)\n"
	out, hit := Compress(in, "bash")
	if hit != "dotnet" {
		t.Fatalf("hit %q", hit)
	}
	for _, keep := range []string{"  Failed App.Tests.ThingTests.Breaks [12 ms]", "  Error Message:", "   Expected: 1", "   Actual:   2", "  Stack Trace:", "ThingTests.cs:line 30", "Failed!  - Failed:     1, Passed:    25", "Test run for /src/App.Tests"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q:\n%s", keep, out)
		}
	}
	if strings.Contains(out, "VSTest version") || strings.Contains(out, "Starting test execution") || strings.Contains(out, "A total of 1 test files") || !strings.Contains(out, "... 25 passing tests dropped") {
		t.Fatalf("\n%s", out)
	}
}

func TestAnMSBuildRowStillReachesTheDotnetFilterBeforeTheCompilerOne(t *testing.T) {
	in := "MSBuild version 17.8.3 for .NET\n" + dotnetWarnings(12, "") + "\nBuild succeeded.\n    12 Warning(s)\nTime Elapsed 00:00:02.34\n"
	if f := detect(in); f == nil || f.name != "dotnet" {
		t.Fatalf("detected %v", f)
	}
}

func TestADotnetSummaryRowIndentedDifferentlyIsStillARepeatAndTwoLiveCopiesStay(t *testing.T) {
	live := "/src/App/Twice.cs(1,1): warning CS0105: The using directive appeared previously [/src/App/App.csproj]\n"
	in := "MSBuild version 17.8.3 for .NET\n  Determining projects to restore...\n" + dotnetWarnings(8, "") + live + live +
		"\nBuild succeeded.\n\n" + dotnetWarnings(8, "    ") + "    " + live + "    10 Warning(s)\n    0 Error(s)\n\nTime Elapsed 00:00:02.34\n"
	out, _ := Compress(in, "bash")
	if strings.Count(out, "Twice.cs(1,1)") != 2 || strings.Count(out, "File0.cs(10,5)") != 1 || !strings.Contains(out, "(9 diagnostics repeated above)") {
		t.Fatalf("\n%s", out)
	}
}
