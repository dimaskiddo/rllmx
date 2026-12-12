package rtk

import (
	"fmt"
	"strings"
	"testing"
)

const gradleChrome = "Starting a Gradle Daemon (subsequent builds will be faster)\n> Configure project :app\nReusing configuration cache.\n"

func gradleTasks(n int) string {
	suffix := []string{"", " UP-TO-DATE", " NO-SOURCE", " FROM-CACHE"}
	return rows(n, func(i int) string { return fmt.Sprintf("> Task :module%d:compileJava%s", i, suffix[i%4]) })
}

func TestAGradleFailureKeepsTheTaskThatPrintedTheErrorAndTheCause(t *testing.T) {
	in := gradleChrome + gradleTasks(24) +
		"> Task :app:compileJava FAILED\n" +
		"/src/app/A.java:3: error: cannot find symbol\n  Foo x;\n  ^\n  symbol:   class Foo\n\n" +
		"FAILURE: Build failed with an exception.\n\n* What went wrong:\nExecution failed for task ':app:compileJava'.\n> Compilation failed; see the compiler error output for details.\n\n" +
		"* Try:\n> Run with --stacktrace option to get the stack trace.\n> Run with --info or --debug option to get more log output.\n> Run with --scan to get full insights.\n> Get more help at https://help.gradle.org.\n\n" +
		"Deprecated Gradle features were used in this build, making it incompatible with Gradle 9.0.\n\nYou can use '--warning-mode all' to show the individual deprecation warnings and determine if they come from your own scripts or plugins.\n\n" +
		"For more on this, please refer to https://docs.gradle.org/8.5/userguide/command_line_interface.html#sec:command_line_warnings in the Gradle documentation.\n\nBUILD FAILED in 4s\n25 actionable tasks: 24 executed, 1 up-to-date\n"
	out, hit := Compress(in, "bash")
	if hit != "gradle" {
		t.Fatalf("hit %q", hit)
	}
	for _, keep := range []string{"> Task :app:compileJava FAILED", "/src/app/A.java:3: error: cannot find symbol", "  symbol:   class Foo", "* What went wrong:", "Execution failed for task ':app:compileJava'.", "BUILD FAILED in 4s", "25 actionable tasks"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q:\n%s", keep, out)
		}
	}
	for _, gone := range []string{"Starting a Gradle Daemon", "Reusing configuration cache", "Run with --stacktrace", "Get more help at", "Deprecated Gradle features", "--warning-mode all", "command_line_warnings"} {
		if strings.Contains(out, gone) {
			t.Errorf("kept %q:\n%s", gone, out)
		}
	}
	if !strings.Contains(out, "... 24 Gradle tasks dropped") {
		t.Fatalf("tasks not counted:\n%s", out)
	}
}

func TestAGradleTaskThatPrintedSomethingKeepsItsRow(t *testing.T) {
	in := gradleTasks(10) + "> Task :app:processResources\nwarning: [options] bootstrap class path not set in conjunction with -source 8\n" + gradleTasks(10) + "\nBUILD SUCCESSFUL in 9s\n" + strings.Repeat("padding row for the minimum size\n", 12)
	out, _ := Compress(in, "bash")
	if !strings.Contains(out, "> Task :app:processResources\nwarning: [options] bootstrap class path") {
		t.Fatalf("the row naming the task that warned was dropped:\n%s", out)
	}
}

func TestGradleTestRowsCollapseAndAFailedOneStays(t *testing.T) {
	in := gradleChrome + "> Task :app:test\n" +
		rows(20, func(i int) string { return fmt.Sprintf("com.example.AppTest > shouldWork%d() PASSED", i) }) +
		"com.example.AppTest > shouldBreak() FAILED\n    org.opentest4j.AssertionFailedError: expected: <1> but was: <2>\n        at com.example.AppTest.shouldBreak(AppTest.java:12)\n" +
		"com.example.AppTest > skipped() SKIPPED\n\n21 tests completed, 1 failed, 1 skipped\n\n> Task :app:test FAILED\n\nBUILD FAILED in 3s\n"
	out, _ := Compress(in, "bash")
	for _, keep := range []string{"com.example.AppTest > shouldBreak() FAILED", "AssertionFailedError: expected: <1> but was: <2>", "at com.example.AppTest.shouldBreak(AppTest.java:12)", "21 tests completed, 1 failed, 1 skipped", "> Task :app:test FAILED"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q:\n%s", keep, out)
		}
	}
	if !strings.Contains(out, "... 20 passing or skipped tests dropped") {
		t.Fatalf("passing rows not counted:\n%s", out)
	}
}

func mavenTransfers(n int) string {
	return rows(n, func(i int) string {
		return fmt.Sprintf("[INFO] Downloading from central: https://repo.maven.apache.org/maven2/org/x/pkg%d/1.0/pkg%d-1.0.pom\n[INFO] Downloaded from central: https://repo.maven.apache.org/maven2/org/x/pkg%d/1.0/pkg%d-1.0.pom (2.1 kB at 40 kB/s)", i, i, i, i)
	})
}

func TestAMavenFailureKeepsErrorsTheResumeHintAndTheReactor(t *testing.T) {
	in := "[INFO] Scanning for projects...\n[INFO] \n[INFO] -----------------------< com.example:app >------------------------\n[INFO] Building app 1.0\n[INFO] --------------------------------[ jar ]---------------------------------\n" +
		mavenTransfers(15) +
		"[INFO] \n[INFO] --- maven-compiler-plugin:3.11.0:compile (default-compile) @ app ---\n[INFO] Changes detected - recompiling the module!\n" +
		"[ERROR] /src/app/A.java:[3,5] cannot find symbol\n[ERROR]   symbol:   class Foo\n[ERROR]   location: class com.example.A\n" +
		"[INFO] ------------------------------------------------------------------------\n[INFO] BUILD FAILURE\n[INFO] ------------------------------------------------------------------------\n[INFO] Total time:  3.2 s\n" +
		"[ERROR] Failed to execute goal org.apache.maven.plugins:maven-compiler-plugin:3.11.0:compile (default-compile) on project app: Compilation failure\n" +
		"[ERROR] \n[ERROR] -> [Help 1]\n[ERROR] \n[ERROR] To see the full stack trace of the errors, re-run Maven with the -e switch.\n[ERROR] Re-run Maven using the -X switch to enable full debug logging.\n[ERROR] \n" +
		"[ERROR] For more information about the errors and possible solutions, please read the following articles:\n[ERROR] [Help 1] http://cwiki.apache.org/confluence/display/MAVEN/MojoFailureException\n" +
		"[ERROR] After correcting the problems, you can resume the build with the command\n[ERROR]   mvn <args> -rf :app\n"
	out, hit := Compress(in, "bash")
	if hit != "maven-build" {
		t.Fatalf("hit %q", hit)
	}
	for _, keep := range []string{"[INFO] Building app 1.0", "< com.example:app >", "[ERROR] /src/app/A.java:[3,5] cannot find symbol", "[ERROR]   symbol:   class Foo", "[ERROR]   location: class com.example.A", "[INFO] BUILD FAILURE", "[ERROR] Failed to execute goal", "[ERROR] After correcting the problems", "[ERROR]   mvn <args> -rf :app", "[INFO] Changes detected - recompiling the module!", "[INFO] Total time:  3.2 s"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q:\n%s", keep, out)
		}
	}
	for _, gone := range []string{"-> [Help 1]", "Re-run Maven using the -X", "full stack trace", "possible solutions", "[Help 1] http", "--- maven-compiler-plugin", "Downloading from central"} {
		if strings.Contains(out, gone) {
			t.Errorf("kept %q:\n%s", gone, out)
		}
	}
	if !strings.Contains(out, "... 30 Maven transfers dropped") {
		t.Fatalf("transfers not counted:\n%s", out)
	}
}

func TestAMavenTestRunAlsoLosesTheTransferAndPluginNoise(t *testing.T) {
	in := "[INFO] Scanning for projects...\n" + mavenTransfers(10) + "[INFO] --- maven-surefire-plugin:3.0.0:test (default-test) @ app ---\n" +
		"[INFO] Running com.x.A\n[INFO] Tests run: 2, Failures: 0, Errors: 0, Skipped: 0, Time elapsed: 0.1 s - in com.x.A\n" +
		"[INFO] Running com.x.B\n[ERROR] Tests run: 1, Failures: 1, Errors: 0, Skipped: 0, Time elapsed: 0.2 s <<< FAILURE! - in com.x.B\n[ERROR] com.x.B.b -- Time elapsed: 0.2 s <<< FAILURE!\n" +
		"[INFO] Tests run: 3, Failures: 1, Errors: 0, Skipped: 0\n[INFO] BUILD FAILURE\n"
	out, hit := Compress(in, "bash")
	if hit != "maven-test" || strings.Contains(out, "Downloading from") || strings.Contains(out, "--- maven-surefire-plugin") || !strings.Contains(out, "<<< FAILURE! - in com.x.B") || !strings.Contains(out, "[INFO] Tests run: 3, Failures: 1") {
		t.Fatalf("hit %q:\n%s", hit, out)
	}
}

func TestAnSbtStartupRunIsCountedAndACompileErrorStays(t *testing.T) {
	in := "[info] welcome to sbt 1.9.7 (Eclipse Adoptium Java 17)\n[info] loading global plugins from /home/u/.sbt/1.0/plugins\n[info] loading settings for project app-build from plugins.sbt ...\n[info] loading project definition from /src/app/project\n[info] loading settings for project app from build.sbt ...\n[info] set current project to app (in build file:/src/app/)\n" +
		"[info] compiling 12 Scala sources to /src/app/target/classes ...\n[error] /src/app/A.scala:3:5: not found: value foo\n[error] one error found\n[error] (Compile / compileIncremental) Compilation failed\n" + strings.Repeat("[info] padding row to clear the minimum size\n", 4)
	out, hit := Compress(in, "bash")
	if hit != "build-output" || !strings.Contains(out, "Loaded 6 sbt startup rows") || !strings.Contains(out, "[error] /src/app/A.scala:3:5: not found: value foo") || !strings.Contains(out, "[info] compiling 12 Scala sources") {
		t.Fatalf("hit %q:\n%s", hit, out)
	}
}

func TestAdjacentFailedGradleTasksKeepBothRows(t *testing.T) {
	in := gradleChrome + gradleTasks(12) + "> Task :lib:compileJava FAILED\n> Task :app:compileJava FAILED\n\nFAILURE: Build completed with 2 failures.\n\nBUILD FAILED in 2s\n" + strings.Repeat("padding row to clear the minimum size\n", 6)
	out, _ := Compress(in, "bash")
	if !strings.Contains(out, "> Task :lib:compileJava FAILED") || !strings.Contains(out, "> Task :app:compileJava FAILED") || !strings.Contains(out, "... 12 Gradle tasks dropped") {
		t.Fatalf("\n%s", out)
	}
}
