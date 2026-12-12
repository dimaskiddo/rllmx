package rtk

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

var reProgressCount = regexp.MustCompile(`^(Ran|Compiled|Checked|Resolved|Fetched|Transferred|Downloaded|Installed|Entered|Refreshed) \d+ `)

func progressNoise(trimmed string) bool { return progressOf(trimmed) != nil }
func progressCount(l string) bool       { return reProgressCount.MatchString(l) || rowCount(l) }

func TestAPipInstallCollapsesAcrossItsAlternatingRowsAndKeepsTheError(t *testing.T) {
	in := rows(12, func(i int) string {
		return fmt.Sprintf("Collecting package%d>=1.%d\n  Downloading package%d-1.%d-py3-none-any.whl (62 kB)\nRequirement already satisfied: other%d in /usr/lib/python3 (1.%d)", i, i, i, i, i, i)
	})
	in += "ERROR: Could not find a version that satisfies the requirement missing==9\nERROR: No matching distribution found for missing==9\n"
	in += "Successfully installed package0 package1\n"
	out, name := Compress(in, "bash")
	if name != "build-output" {
		t.Fatalf("hit %q", name)
	}
	if !strings.Contains(out, "Resolved 36 pip requirement lines") {
		t.Fatalf("the alternating rows did not form one run:\n%s", out)
	}
	for _, keep := range []string{"ERROR: Could not find a version", "ERROR: No matching distribution", "Successfully installed package0 package1"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q", keep)
		}
	}
	assertLossless(t, in, out, progressNoise, progressCount)
}

func TestAnErrorInTheMiddleOfAPipRunSplitsTheCount(t *testing.T) {
	in := rows(8, func(i int) string {
		return fmt.Sprintf("Collecting pkg%d\nUsing cached pkg%d-1.0-py3-none-any.whl (10 kB)", i, i)
	}) +
		"ERROR: THESE PACKAGES DO NOT MATCH THE HASHES FROM THE REQUIREMENTS FILE.\n" +
		rows(8, func(i int) string {
			return fmt.Sprintf("Collecting later%d\nUsing cached later%d-1.0-py3-none-any.whl (10 kB)", i, i)
		})
	out, _ := Compress(in, "bash")
	first := strings.Index(out, "Resolved 16 pip requirement lines")
	err := strings.Index(out, "ERROR: THESE PACKAGES")
	second := strings.LastIndex(out, "Resolved 16 pip requirement lines")
	if first < 0 || err < first || second < err {
		t.Fatalf("the error is not between two counts:\n%s", out)
	}
}

func TestEachPackageManagerStartsAProgressRunTheDetectorFindsFromTheHead(t *testing.T) {
	long := strings.Repeat("x", 40)
	for name, c := range map[string]struct {
		in, count string
		hit       string
	}{
		"bundler": {rows(40, func(i int) string {
			if i == 0 {
				return "Fetching gem metadata from https://rubygems.org/"
			}
			return fmt.Sprintf("Using gem%d 1.%d.0", i, i)
		}) + "Bundle complete! 40 Gemfile dependencies", "Resolved 40 gem lines", ""},
		"composer": {"Loading composer repositories with package information\n" + rows(40, func(i int) string {
			return fmt.Sprintf("  - Installing vendor/pkg%d (v1.%d.0): Extracting archive %s", i, i, long)
		}) + "Generating autoload files", "Installed 40 composer packages", ""},
		"homebrew": {rows(40, func(i int) string {
			return fmt.Sprintf("==> Downloading https://ghcr.io/v2/homebrew/core/pkg%d/blobs/sha256:%s", i, long)
		}) + "Done", "Downloaded 40 brew items", ""},
		"go": {rows(40, func(i int) string { return fmt.Sprintf("go: downloading example.com/mod%d v1.%d.0", i, i) }) +
			"./main.go:10:2: undefined: foo", "Fetched 40 Go modules", ""},
		"maven": {"[INFO] Scanning for projects...\n" + rows(40, func(i int) string {
			return fmt.Sprintf("[INFO] Downloading from central: https://repo.maven.apache.org/maven2/org/x/pkg%d/1.%d/pkg%d-1.%d.pom", i, i, i, i)
		}) + "[INFO] BUILD SUCCESS", "... 40 Maven transfers dropped", "maven-build"},
		"cargo": {"    Updating crates.io index\n" + rows(40, func(i int) string { return fmt.Sprintf("   Compiling crate%d v0.1.%d", i, i) }) + "    Finished dev profile", "Compiled 40 packages", ""},
	} {
		out, hit := Compress(c.in, "bash")
		if c.hit == "" {
			c.hit = "build-output"
		}
		if hit != c.hit || !strings.Contains(out, c.count) || len(out) >= len(c.in)/2 {
			t.Errorf("%s: hit %q, want %q in:\n%.300s", name, hit, c.count, out)
			continue
		}
		assertLossless(t, c.in, out, progressNoise, progressCount)
	}
}

func TestACompilerErrorAmongBuildStepsIsNeverCounted(t *testing.T) {
	in := rows(30, func(i int) string { return fmt.Sprintf("[%d/60] Building CXX object src/file%d.cpp.o", i+1, i) }) +
		"FAILED: src/bad.cpp.o\n/usr/bin/c++ -c src/bad.cpp\nsrc/bad.cpp:3:5: error: 'x' was not declared in this scope\n" +
		rows(30, func(i int) string { return fmt.Sprintf("[%d/60] Linking CXX executable bin%d", i+31, i) }) + "ninja: build stopped: subcommand failed.\n"
	out := buildOutput(in)
	for _, keep := range []string{"FAILED: src/bad.cpp.o", "src/bad.cpp:3:5: error: 'x' was not declared", "ninja: build stopped"} {
		if !strings.Contains(out, keep) {
			t.Fatalf("lost %q:\n%s", keep, out)
		}
	}
	if !strings.Contains(out, "Ran 30 build steps") {
		t.Fatalf("no count:\n%s", out)
	}
}

func TestAProseParagraphThatOpensLikeAPackageManagerIsLeftAlone(t *testing.T) {
	in := rows(30, func(i int) string {
		return fmt.Sprintf("Using the second approach in section %d, the team measured a different result across the cluster nodes.", i)
	})
	if out, hit := Compress(in, "bash"); hit == "build-output" || strings.Contains(out, "Resolved") {
		t.Fatalf("prose was treated as a build log via %q:\n%.200s", hit, out)
	}
}

func TestAPackageManagerSummaryAtTheTailFindsTheBuildFilterWhenTheHeadShowsNothing(t *testing.T) {
	in := rows(25, func(i int) string {
		return fmt.Sprintf("  Building wheel for pkg%d (pyproject.toml) ... done\n  Created wheel for pkg%d: filename=pkg%d-1.0-py3-none-any.whl size=1234\n  Stored in directory: /root/.cache/pip/wheels/ab/cd", i, i, i)
	}) + "Successfully installed pkg0 pkg1 pkg2\n"
	if reBuildLine.MatchString(in[:detectWindow]) {
		t.Fatal("the head already shows a build line, so this does not test the tail")
	}
	out, hit := Compress(in, "bash")
	if hit != "build-output" || !strings.Contains(out, "Successfully installed pkg0 pkg1 pkg2") || !strings.Contains(out, "Resolved 75 pip requirement lines") {
		t.Fatalf("hit %q:\n%.300s", hit, out)
	}
}

func TestCMakeProgressRowsCountAsBuildSteps(t *testing.T) {
	in := "Scanning dependencies of target core\n[ 10%] Building CXX object core/a.o\n[ 20%] Linking CXX static library libcore.a\n[ 20%] Built target core\nsrc/x.cpp:1:1: error: boom\n"
	want := "Ran 4 build steps\nsrc/x.cpp:1:1: error: boom"
	if got := buildOutput(in); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}
