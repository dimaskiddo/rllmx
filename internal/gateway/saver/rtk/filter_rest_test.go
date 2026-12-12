package rtk

import (
	"fmt"
	"strings"
	"testing"
)

func TestTscPrettyRowsKeepTheirCodeFrameAndTheErrorsTable(t *testing.T) {
	in := "src/a.ts:3:5 - error TS2322: Type 'string' is not assignable to type 'number'.\n\n3     const x: number = \"a\";\n      ~\n\n" +
		"src/b.ts:9:1 - warning TS6133: 'y' is declared but its value is never read.\n\n9 import y from \"y\";\n  ~~~~~~~~~~~~~~~~~~\n\n" +
		"src/a.ts:7:2 - error TS1005: ';' expected.\n\n7 }\n  ~\n\nFound 3 errors in 2 files.\n\nErrors  Files\n     2  src/a.ts:3\n     1  src/b.ts:9\n"
	want := "src/a.ts (2)\n" +
		"  3:5: error TS2322: Type 'string' is not assignable to type 'number'.\n3     const x: number = \"a\";\n      ~\n" +
		"  7:2: error TS1005: ';' expected.\n7 }\n  ~\n" +
		"src/b.ts (1)\n  9:1: warning TS6133: 'y' is declared but its value is never read.\n9 import y from \"y\";\n  ~~~~~~~~~~~~~~~~~~\n" +
		"Found 3 errors in 2 files.\nErrors  Files\n     2  src/a.ts:3\n     1  src/b.ts:9"
	if got := tscOutput(in); got != want {
		t.Fatalf("\n got %q\nwant %q", got, want)
	}
	if f := detect(in + strings.Repeat(" ", 600)); f == nil || f.name != "tsc" {
		t.Fatalf("a pretty block is not detected: %v", f)
	}
	for _, stray := range []string{
		"src/a.ts:3:5 - error TS2322: x\n\n3 const x\n  ~\nwhat is this\n",
		"src/a.ts:3:5 - error TS2322: x\n\n3 const x\n  ~\nFound 1 error in src/a.ts:3\n\n7 a frame line after the trailer\n",
	} {
		if got := tscOutput(stray); got != stray {
			t.Fatalf("a stray line did not stop it: %q", got)
		}
	}
}

func TestALeadingProgressRunIsCountedBeforeTheGroupedDiagnostics(t *testing.T) {
	var b strings.Builder
	b.WriteString(rows(12, func(i int) string { return fmt.Sprintf("go: downloading example.com/mod%d v1.%d.0", i, i) }))
	b.WriteString("# example.com/app\n")
	for i := range 8 {
		fmt.Fprintf(&b, "./internal/service/handler.go:%d:2: undefined: symbolNumber%d\n", i+10, i)
	}
	b.WriteString("2 errors generated.\n")
	out, hit := Compress(b.String(), "bash")
	if hit != "grep" || !strings.Contains(out, "Fetched 12 Go modules") || !strings.Contains(out, "# example.com/app") || !strings.Contains(out, "internal/service/handler.go (8)") || strings.Contains(out, "go: downloading") {
		t.Fatalf("hit %q:\n%s", hit, out)
	}
	stray := rows(12, func(i int) string { return fmt.Sprintf("go: downloading example.com/mod%d v1.%d.0", i, i) }) + "# example.com/app\n./a.go:1:2: undefined: x\nsomething unexpected here\n"
	if got, want := grepOutput(stray), "Fetched 12 Go modules\n# example.com/app\n./a.go:1:2: undefined: x\nsomething unexpected here\n"; got != want {
		t.Fatalf("a stray line after the lead must leave the rest as it came: %q", got)
	}
}

func TestSpringBootDropsOnlyItsAsciiBanner(t *testing.T) {
	in := "  .   ____          _            __ _ _\n /\\\\ / ___'_ __ _ _(_)_ __  __ _ \\ \\ \\ \\\n( ( )\\___ | '_ | '_| | '_ \\/ _` | \\ \\ \\ \\\n \\\\/  ___)| |_)| | | | | || (_| |  ) ) ) )\n  '  |____| .__|_| |_|_| |_\\__, | / / / /\n =========|_|==============|___/=/_/_/_/\n :: Spring Boot ::                (v3.2.0)\n\n" +
		rows(8, func(i int) string {
			return fmt.Sprintf("2024-01-01T00:00:0%d.000Z  INFO 1 --- [           main] c.example.App                            : Starting component number %d", i, i)
		}) + "2024-01-01T00:00:09.000Z ERROR 1 --- [           main] o.s.boot.SpringApplication               : Application run failed\n"
	out, hit := Compress(in, "bash")
	if hit != "spring-boot" || strings.Contains(out, "____") || !strings.Contains(out, ":: Spring Boot ::                (v3.2.0)") || !strings.Contains(out, "Application run failed") || strings.Count(out, "Starting component") != 8 {
		t.Fatalf("hit %q:\n%s", hit, out)
	}
}

func TestSbtCompileRowsAndBunInstallRowsCountAsProgress(t *testing.T) {
	sbt := "[info] compiling 12 Scala sources to /src/app/target/classes ...\n[info] compiling 4 Java sources to /src/app/target/classes ...\n[error] /src/app/A.scala:3:5: not found: value foo\n"
	if got := buildOutput(sbt); got != "Ran 2 sbt compile rows\n[error] /src/app/A.scala:3:5: not found: value foo" {
		t.Fatalf("%q", got)
	}
	bun := "bun install v1.1.0 (5e6b7f1d)\nResolving dependencies\nResolved, downloaded and extracted [231]\nSaved lockfile\n\n + react@18.2.0\n\n 1 package installed [1.20s]\n"
	if got := buildOutput(bun); got != "Ran 4 bun install rows\n\n + react@18.2.0\n\n 1 package installed [1.20s]" {
		t.Fatalf("%q", got)
	}
}

func TestTerraformDropsTheStateLockLinesAndKeepsTheRest(t *testing.T) {
	in := "Acquiring state lock. This may take a few moments...\n" + rows(10, func(i int) string { return fmt.Sprintf("aws_instance.n%d: Refreshing state... [id=i-%d]", i, i) }) +
		"Releasing state lock. This may take a few moments...\n\nTerraform will perform the following actions:\n\nPlan: 1 to add, 0 to change, 0 to destroy.\n"
	out, hit := Compress(in, "bash")
	if hit != "terraform" || strings.Contains(out, "state lock") || !strings.Contains(out, "Plan: 1 to add") || !strings.Contains(out, "Refreshed 10 resources") {
		t.Fatalf("hit %q:\n%s", hit, out)
	}
}

func TestPulumiDropsTransientRowsOfAFinishedResourceAndTheRunChrome(t *testing.T) {
	in := "Updating (dev)\n\nView Live: https://app.pulumi.com/org/proj/dev/updates/42\n\n     Type                 Name        Status\n" +
		" +   pulumi:pulumi:Stack  proj-dev    creating (0s)\n" +
		" +   ├─ aws:s3:Bucket      assets      creating (0s)\n +   ├─ aws:s3:Bucket      assets      creating (1s)\n +   ├─ aws:s3:Bucket      logs        creating (0s)\n" +
		" +   ├─ aws:s3:Bucket      assets      created (1s)\n +   ├─ aws:s3:Bucket      logs        created (2s)\n" +
		" +   pulumi:pulumi:Stack  proj-dev    created (3s)\n" +
		" +   └─ aws:ec2:Instance   web         creating (0s)\n +   └─ aws:ec2:Instance   web         creating (4s)\n" +
		"error: aws:ec2:Instance (web): InvalidAMIID.NotFound: The image id does not exist\n\nOutputs:\n    bucket: \"assets\"\n\nResources:\n    + 3 created\n\nDuration: 5s\n"
	out, hit := Compress(in, "bash")
	if hit != "pulumi" {
		t.Fatalf("hit %q", hit)
	}
	for _, keep := range []string{"assets      created (1s)", "logs        created (2s)", "proj-dev    created (3s)", "web         creating (4s)", "error: aws:ec2:Instance (web): InvalidAMIID.NotFound", "bucket: \"assets\"", "+ 3 created"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q:\n%s", keep, out)
		}
	}
	for _, gone := range []string{"assets      creating", "logs        creating", "proj-dev    creating", "web         creating (0s)", "View Live:", "Duration: 5s"} {
		if strings.Contains(out, gone) {
			t.Errorf("kept %q:\n%s", gone, out)
		}
	}
}

func TestNxAndTurboDropOnlyTheirCacheChrome(t *testing.T) {
	pad := strings.Repeat("x", 60)
	nx := "\n   > NX   Running target build for project myapp\n\n" + strings.Repeat("—", 80) + "\n" + rows(8, func(i int) string { return fmt.Sprintf("compiled module number %d %s", i, pad) }) +
		"\n   > NX   Nx read the output from the cache instead of running the command for 1 out of 2 tasks.\n\n   Nx (powered by computation caching) was here\nERROR: Cannot find module '@myapp/shared'\n"
	out, hit := Compress(nx, "bash")
	if hit != "monorepo" || !strings.Contains(out, "> NX   Running target build for project myapp") || !strings.Contains(out, "ERROR: Cannot find module '@myapp/shared'") || strings.Contains(out, "———") || strings.Contains(out, "read the output from the cache") {
		t.Fatalf("nx hit %q:\n%s", hit, out)
	}
	turbo := "myapp:build: cache hit, replaying logs abc123\nmyapp:lint: cache miss, executing abc456\n Remote caching disabled\n\n" + rows(8, func(i int) string { return fmt.Sprintf("myapp:build: step number %d %s", i, pad) }) + "myapp:lint: Error: src/index.ts(5,1): error TS2304\n"
	out, hit = Compress(turbo, "bash")
	if hit != "monorepo" || strings.Contains(out, "cache hit") || strings.Contains(out, "Remote caching") || !strings.Contains(out, "myapp:lint: Error: src/index.ts(5,1): error TS2304") || strings.Count(out, "step number") != 8 {
		t.Fatalf("turbo hit %q:\n%s", hit, out)
	}
}

func TestRubocopDropsItsProgressAndGroupsOffensesWithTheirSourceLine(t *testing.T) {
	in := "Inspecting 12 files\n..C.W.......\n\nOffenses:\n\n" +
		"app/models/user.rb:3:5: C: Style/StringLiterals: Prefer single-quoted strings when you don't need string interpolation.\nx = \"a\"\n    ^^^\n" +
		"app/controllers/home.rb:9:1: W: Lint/UselessAssignment: Useless assignment to variable - y.\ny = 1\n^\n" +
		"app/models/user.rb:12:7: C: Style/Semicolon: Do not use semicolons to terminate expressions.\nz = 2;\n     ^\n\n" +
		"12 files inspected, 3 offenses detected\n" + strings.Repeat("", 0)
	in = strings.Replace(in, "Offenses:\n\n", "Offenses:\n\napp/lib/a_long_named_file_for_padding.rb:1:1: C: Style/FrozenStringLiteralComment: Missing frozen string literal comment.\nclass Padding\n^\n", 1)
	out, hit := Compress(in, "bash")
	if hit != "rubocop" {
		t.Fatalf("hit %q", hit)
	}
	for _, keep := range []string{"app/models/user.rb (2)\n  3:5: C: Style/StringLiterals", "x = \"a\"\n    ^^^", "app/controllers/home.rb (1)\n  9:1: W: Lint/UselessAssignment", "  12:7: C: Style/Semicolon: Do not use semicolons to terminate expressions.\nz = 2;\n     ^", "12 files inspected, 3 offenses detected"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q:\n%s", keep, out)
		}
	}
	if strings.Contains(out, "Inspecting 12 files") || strings.Contains(out, "..C.W") {
		t.Fatalf("progress stayed:\n%s", out)
	}
	for _, stray := range []string{
		strings.Replace(in, "z = 2;\n     ^\n", "z = 2;\n     ^\nan unexpected line\n", 1),
		strings.Replace(in, "z = 2;\n     ^\n", "z = 2;\nsecond\nthird\nfourth\n     ^\n", 1),
		"Inspecting 2 files\n..\n\nOffenses:\n\na.rb:1:1: C: Style/A: first offense without a source line\n\nb.rb:2:2: C: Style/B: second offense without a source line\n\n2 files inspected, 2 offenses detected\n",
	} {
		if got := rubocopOutput(stray); got != stray {
			t.Fatalf("a stray line did not stop it: %q", got)
		}
	}
	clean := "Inspecting 600 files\n" + strings.Repeat(".", 600) + "\n\n600 files inspected, no offenses detected\n"
	if out, _ := Compress(clean, "bash"); strings.Contains(out, "Inspecting") || !strings.Contains(out, "no offenses detected") {
		t.Fatalf("%s", out)
	}
}

func TestPsqlTableLosesItsPaddingButNotACell(t *testing.T) {
	var b strings.Builder
	b.WriteString("                id                |       name        |          email          |  n\n")
	b.WriteString("----------------------------------+-------------------+-------------------------+-----\n")
	for i := range 20 {
		fmt.Fprintf(&b, " %-32d | %-17s | %-23s | %3d\n", 100000+i, fmt.Sprintf("user number %d", i), fmt.Sprintf("u%d@example.com", i), i)
	}
	b.WriteString("(20 rows)\n")
	in := b.String()
	out, hit := Compress(in, "bash")
	if hit != "psql" || len(out) >= len(in)*3/4 {
		t.Fatalf("hit %q, %d -> %d", hit, len(in), len(out))
	}
	for _, keep := range []string{"id | name | email | n", "100007 | user number 7 | u7@example.com | 7", "(20 rows)"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q:\n%s", keep, out)
		}
	}
	for _, in := range []string{
		strings.Replace(in, "(20 rows)\n", "(20 rows)\nUPDATE 3\n", 1),
		strings.Replace(in, " 100003", " 100003 +\n", 1),
		strings.Replace(in, "|   3\n", "|   3 +\n", 1),
		strings.Replace(in, "(20 rows)\n", "", 1),
	} {
		if got := psqlOutput(in); got != in {
			t.Errorf("a block that is not one plain table was rewritten")
		}
	}
}

func TestRspecAndPHPUnitLoseTheirProgressAndBannerButKeepSeedAndFailures(t *testing.T) {
	rspec := "Running via Spring preloader in process 4242\nRandomized with seed 1234\n" + strings.Repeat(".", 90) + "F.....\n\nFailures:\n\n  1) Thing does stuff\n     Failure/Error: expect(1).to eq(2)\n\n       expected: 2\n            got: 1\n\n       (compared using ==)\n     # ./spec/thing_spec.rb:9:in `block'\n     # ./spec/spec_helper.rb:40:in `run_example'\n     # /gems/rspec-core/lib/rspec/core/example.rb:263:in `instance_exec'\n\nFinished in 0.5 seconds (files took 1.2 seconds to load)\n96 examples, 1 failure\n\nFailed examples:\n\nrspec ./spec/thing_spec.rb:8 # Thing does stuff\n"
	out, hit := Compress(rspec, "bash")
	if hit != "rspec" || strings.Contains(out, "Spring preloader") || strings.Contains(out, "....") || !strings.Contains(out, "Randomized with seed 1234") || !strings.Contains(out, "Failure/Error: expect(1).to eq(2)") || !strings.Contains(out, "rspec ./spec/thing_spec.rb:8 # Thing does stuff") {
		t.Fatalf("rspec hit %q:\n%s", hit, out)
	}
	php := "PHPUnit 10.5.3 by Sebastian Bergmann and contributors.\n\nRuntime:       PHP 8.3.0\nConfiguration: /app/phpunit.xml\nRandom Seed:   1704067200\n\n" +
		".........................................................  40 / 120 ( 33%)\n.........................................................  80 / 120 ( 66%)\n.......F..............................                    120 / 120 (100%)\n\nTime: 00:01.234, Memory: 20.00 MB\n\nThere was 1 failure:\n\n1) App\\Tests\\ThingTest::testBreaks\nFailed asserting that 1 matches expected 2.\n\nFAILURES!\nTests: 120, Assertions: 120, Failures: 1.\n"
	out, hit = Compress(php, "bash")
	if hit != "test-runner" || strings.Contains(out, "Runtime:") || strings.Contains(out, "Configuration:") || strings.Contains(out, "40 / 120") || strings.Contains(out, "80 / 120") || !strings.Contains(out, ".......F....") || !strings.Contains(out, "Random Seed:   1704067200") || !strings.Contains(out, "Failed asserting that 1 matches expected 2.") {
		t.Fatalf("php hit %q:\n%s", hit, out)
	}
}

func TestIgnoredCargoRowsBecomeACount(t *testing.T) {
	in := "running 30 tests\n" + rows(12, func(i int) string { return fmt.Sprintf("test slow::case_%d ... ignored", i) }) + rows(16, func(i int) string { return fmt.Sprintf("test fast::case_%d ... ok", i) }) +
		"test fast::broken ... FAILED\n\nfailures:\n    fast::broken\n\ntest result: FAILED. 16 passed; 1 failed; 12 ignored\n"
	out, hit := Compress(in, "bash")
	if hit != "cargo-test" || !strings.Contains(out, "... 12 ignored tests dropped") || !strings.Contains(out, "... 16 passing tests dropped") || !strings.Contains(out, "test fast::broken ... FAILED") {
		t.Fatalf("hit %q:\n%s", hit, out)
	}
}
