package rtk

import (
	"fmt"
	"regexp"
	"strings"
)

// progressKind is a run of lines that only say a build is moving: they are
// collapsed to one count when they come in a row.
type progressKind struct {
	re      *regexp.Regexp
	summary string
}

var progressKinds = []progressKind{
	{regexp.MustCompile(`(?i)^Compiling\s+\S+`), "Compiled %d packages"},
	{regexp.MustCompile(`(?i)^(Checking|Fresh)\s+\S+`), "Checked %d packages"},
	{regexp.MustCompile(`(?i)^(Downloading|Downloaded)\s+\S+|^Fetching\s+`), "Downloaded %d packages"},
	{regexp.MustCompile(`(?i)^(Collecting\s+\S+|Using cached\s+\S+|Requirement already satisfied:)`), "Resolved %d pip requirement lines"},
	{regexp.MustCompile(`(?i)^Progress: resolved`), "Resolved %d pnpm rows"},
	{regexp.MustCompile(`(?i)^Using \S+ \d[\w.]*$`), "Resolved %d gem lines"},
	{regexp.MustCompile(`(?i)^- (Installing|Downloading|Locking) `), "Installed %d composer packages"},
	{regexp.MustCompile(`(?i)^==> (Downloading|Pouring|Fetching) `), "Downloaded %d brew items"},
	{regexp.MustCompile(`(?i)^make(\[\d+\])?: (Entering|Leaving) directory`), "Entered %d make directories"},
	{regexp.MustCompile(`^\S+: Refreshing state\.\.\.`), "Refreshed %d resources"},
}

var (
	reNpmDeprecated = regexp.MustCompile(`(?i)^npm warn deprecated`)
	reNpmWarn       = regexp.MustCompile(`(?i)^(npm|yarn) warn`)
)

func progressOf(trimmed string) *progressKind {
	for i := range progressKinds {
		if progressKinds[i].re.MatchString(trimmed) {
			return &progressKinds[i]
		}
	}
	return nil
}

// buildOutput keeps a build log in order and every line it does not recognise:
// a test failure, a stack trace or an assertion diff is exactly what the model
// needs. Only noise goes, each kept as one counter where it began: a run of
// progress lines of one kind, npm deprecations past the first few, npm and yarn
// warnings past the first few, and repeated blank lines.
func buildOutput(in string) string {
	var out []string
	var run []string
	var runKind *progressKind
	flush := func() {
		switch {
		case runKind == nil:
		case len(run) > 1:
			out = append(out, fmt.Sprintf(runKind.summary, len(run)))
		default:
			out = append(out, run...)
		}
		runKind, run = nil, run[:0]
	}

	deprecations, warnings := 0, 0
	deprecationSlot, warnSlot := -1, -1
	prevBlank := false
	for line := range strings.SplitSeq(in, "\n") {
		trimmed := strings.TrimSpace(line)
		if kind := progressOf(trimmed); trimmed != "" && kind != nil {
			if runKind != kind {
				flush()
			}
			runKind = kind
			run = append(run, line)
			prevBlank = false
			continue
		}
		flush()
		if trimmed == "" {
			if !prevBlank {
				out = append(out, line)
			}
			prevBlank = true
			continue
		}
		prevBlank = false
		switch {
		case reNpmDeprecated.MatchString(trimmed):
			deprecations++
			if deprecations <= keepDeprecation {
				out = append(out, line)
			} else if deprecationSlot < 0 {
				out = append(out, "")
				deprecationSlot = len(out) - 1
			}
		case reNpmWarn.MatchString(trimmed):
			warnings++
			if warnings <= keepWarnings {
				out = append(out, line)
			} else if warnSlot < 0 {
				out = append(out, "")
				warnSlot = len(out) - 1
			}
		default:
			out = append(out, line)
		}
	}
	flush()
	if deprecationSlot >= 0 {
		out[deprecationSlot] = fmt.Sprintf("... +%d more deprecated packages", deprecations-keepDeprecation)
	}
	if warnSlot >= 0 {
		out[warnSlot] = fmt.Sprintf("... +%d more warnings", warnings-keepWarnings)
	}
	res := strings.TrimRight(strings.Join(out, "\n"), "\n")
	if res == "" {
		return in
	}
	return res
}
