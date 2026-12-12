package rtk

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	reXcodeHead  = regexp.MustCompile(`(?m)^(CompileSwift|CompileC|Ld|CodeSign|ProcessInfoPlistFile|CreateBuildDirectory|SwiftDriver|SwiftCompile|Libtool)(Sources)? \S`)
	reXcodeTail  = regexp.MustCompile(`(?m)^(\*\* (BUILD|TEST) (SUCCEEDED|FAILED) \*\*|Executed \d+ tests?, with \d+ failures?)`)
	reXcodePhase = regexp.MustCompile(`^(CompileSwiftSources|CompileSwift|SwiftCompile|SwiftDriver|CompileC|Ld|Libtool|CreateBuildDirectory|MkDir|ProcessInfoPlistFile|CopySwiftLibs|CodeSign|RegisterWithLaunchServices|Validate|ProcessProductPackaging|Touch|LinkStoryboards|CompileStoryboard|CompileXIB|CompileAssetCatalog|GenerateDSYMFile|PhaseScriptExecution|PBXCp|SetMode|SetOwnerAndGroup|Ditto|CpResource|CpHeader|CopyPNGFile|CopyStringsFile|WriteAuxiliaryFile|SwiftEmitModule|SwiftMergeGeneratedHeaders|SwiftGeneratePch|ExtractAppIntentsMetadata|ClangStatCache|PrecompileModule|ScanDependencies|GenerateAssetSymbols|Strip|ProcessXCFramework)\b( /\S.*| normal .*| .*\(in target .*)$`)
	reXcodeChat  = regexp.MustCompile(`^note: Using new build system$`)
	reXcodeCase  = regexp.MustCompile(`^Test Case '(.*)' (started\.|passed \([\d.]+ seconds\)\.)$`)
	reXcodePass  = regexp.MustCompile(`^Test Case '.*' passed \([\d.]+ seconds\)\.$`)

	reAnsibleHead   = regexp.MustCompile(`(?m)^PLAY \[`)
	reAnsibleHeader = regexp.MustCompile(`^(PLAY|TASK|RUNNING HANDLER|PLAY RECAP)\b.* \*{3,}$`)
	reAnsibleHost   = regexp.MustCompile(`^(ok|skipping): \[([^\]]+)\]$`)

	reTerraformHead  = regexp.MustCompile(`(?m)^((Terraform|OpenTofu) will perform the following actions:|\S+: (Creating|Modifying|Destroying)\.\.\.$)`)
	reTerraformTail  = regexp.MustCompile(`(?m)^Apply complete! Resources:`)
	reTerraformStill = regexp.MustCompile(`^(\S+): Still (creating|modifying|destroying|reading)\.\.\. \[[\w.]+ elapsed\]$`)
	reTerraformLock  = regexp.MustCompile(`^(Acquiring|Releasing) state lock\.`)
	reTerraformDone  = regexp.MustCompile(`^(\S+): (Creation|Modifications|Destruction|Read) complete after `)

	rePreCommitHead   = regexp.MustCompile(`(?m)^(\[INFO\] Installing environment|[^\n]{3,}\.{6,}(\(no files to check\))?(Passed|Failed|Skipped)$)`)
	rePreCommitEnv    = regexp.MustCompile(`^\[INFO\] (Installing environment|Once installed this environment will be reused|This may take a few minutes)`)
	rePreCommitResult = regexp.MustCompile(`^(.+?)\.{4,}((?:\(no files to check\))?(?:Passed|Failed|Skipped))$`)
)

// xcodebuildOutput drops the build phases xcodebuild echoes, each one a header
// line and the indented command lines under it, and counts a run of them. A
// phase that carries an error or warning stays. Passed test cases become a
// count, a case's start line is dropped only when its pass line follows at once,
// and every compiler diagnostic, failure and summary stays.
func xcodebuildOutput(in string) string {
	lines := strings.Split(in, "\n")
	out := make([]string, 0, len(lines))
	run := 0
	var held []string
	flush := func() {
		switch {
		case run == 1:
			// A lone step is shorter than its count, so it goes back as it was.
			out = append(out, held...)
		case run > 1:
			out = append(out, fmt.Sprintf("... %d build steps dropped", run))
		}
		run = 0
	}
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if reXcodeChat.MatchString(l) {
			continue
		}
		if strings.TrimSpace(l) == "" && run > 0 {
			continue
		}
		if reXcodePhase.MatchString(l) {
			j, noisy := i+1, false
			for j < len(lines) && len(lines[j]) > 0 && (lines[j][0] == ' ' || lines[j][0] == '\t') {
				noisy = noisy || strings.Contains(lines[j], "error:") || strings.Contains(lines[j], "warning:")
				j++
			}
			if !noisy {
				if run == 0 {
					held = lines[i:j]
				}
				run++
				i = j - 1
				continue
			}
		}
		flush()
		if m := reXcodeCase.FindStringSubmatch(l); m != nil && m[2] == "started." && i+1 < len(lines) {
			if next := reXcodeCase.FindStringSubmatch(lines[i+1]); next != nil && next[1] == m[1] && next[2] != "started." {
				continue
			}
		}
		out = append(out, l)
	}
	flush()
	return collapsePassing(strings.TrimRight(strings.Join(out, "\n"), "\n"), reXcodePass.MatchString, "passing tests")
}

// ansibleOutput trims the star padding of the PLAY and TASK headers and merges a
// run of ok rows, or of skipping rows, into one row that lists the hosts.
// changed, failed, fatal and unreachable rows, and every payload, stay.
func ansibleOutput(in string) string {
	lines := strings.Split(in, "\n")
	out := make([]string, 0, len(lines))
	var kind string
	var hosts []string
	flush := func() {
		if len(hosts) > 0 {
			out = append(out, kind+": ["+strings.Join(hosts, ", ")+"]")
		}
		kind, hosts = "", nil
	}
	for _, l := range lines {
		if m := reAnsibleHost.FindStringSubmatch(l); m != nil {
			if kind != m[1] {
				flush()
				kind = m[1]
			}
			hosts = append(hosts, m[2])
			continue
		}
		flush()
		if reAnsibleHeader.MatchString(l) {
			l = strings.TrimRight(strings.TrimRight(l, "*"), " ")
		}
		out = append(out, l)
	}
	flush()
	return strings.Join(out, "\n")
}

// terraformOutput drops the "Still creating" rows of a resource that went on to
// finish, since its completion row says how long it took. A resource that never
// finished keeps its last row, which says how long it waited. Refresh rows are
// counted as a build log does.
func terraformOutput(in string) string {
	lines := strings.Split(in, "\n")
	keep := supersede(lines, func(l string) (string, rowKind) {
		if m := reTerraformDone.FindStringSubmatch(l); m != nil {
			return m[1], rowFinal
		}
		if m := reTerraformStill.FindStringSubmatch(l); m != nil {
			return m[1], rowProgress
		}
		return "", rowOther
	})
	for i, l := range lines {
		keep[i] = keep[i] && !reTerraformLock.MatchString(l)
	}
	return buildOutput(joinKept(in, lines, keep))
}

// preCommitOutput drops the three lines pre-commit prints while it sets up a hook
// environment, and replaces the dot leader of each passed or skipped row with
// " ... ". A failed row stays as printed.
func preCommitOutput(in string) string {
	lines := strings.Split(in, "\n")
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		if rePreCommitEnv.MatchString(l) {
			continue
		}
		if m := rePreCommitResult.FindStringSubmatch(l); m != nil && !strings.HasSuffix(m[2], "Failed") {
			l = m[1] + " ... " + m[2]
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}
