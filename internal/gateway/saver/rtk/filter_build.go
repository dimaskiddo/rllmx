package rtk

import (
	"fmt"
	"regexp"
	"strings"
)

// progressKind is a family of lines that only say a build is moving. Rows of
// one family that come in a row, whichever pattern each matches, collapse to one
// count: pip alternates Collecting and Downloading, so a single pattern per run
// would never see two in a row.
type progressKind struct {
	res     []*regexp.Regexp
	summary string
}

func family(summary string, patterns ...string) progressKind {
	k := progressKind{summary: summary}
	for _, p := range patterns {
		k.res = append(k.res, regexp.MustCompile(p))
	}
	return k
}

// mavenTransferPattern is a Maven artifact transfer row, which the build log and
// the Maven filters both count.
const mavenTransferPattern = `^\[INFO\] Download(ing|ed) from \S+`

// The order is the match order: a family with a narrower shape comes before a
// broader one that would otherwise take its rows.
var progressKinds = []progressKind{
	family("Ran %d build steps",
		`^\[\s*\d+(/\d+|%)\]\s+(Building|Linking|Generating|Compiling|Emitting|Write|Planning)\b`,
		`^Scanning dependencies of target `, `^\[\s*\d+%\]\s+Built target `),
	family("Compiled %d packages", `(?i)^Compiling\s+\S+`),
	family("Checked %d packages", `(?i)^(Checking|Fresh)\s+\S+`),
	family("Resolved %d pip requirement lines",
		`(?i)^(Collecting\s+\S+|Using cached\s+\S+|Requirement already satisfied:)`,
		`^Downloading\s+\S+\.(whl|tar\.gz|zip)\b`,
		`^Preparing metadata\b`, `^Building wheel for\s+\S+`, `^Created wheel for\s+\S+`, `^Stored in directory:`,
		`^(Installing build dependencies|Getting requirements to build wheel|Getting requirements to build editable)\b`,
		`^Attempting uninstall:`, `^Found existing installation:`, `^Uninstalling\s+\S+-\S+:`, `^Successfully uninstalled\s+\S+`),
	family("Resolved %d gem lines",
		`^Fetching gem metadata\b`, `^Fetching\s+\S+\s+\d[\w.]*$`, `^Installing\s+\S+\s+\d[\w.]*$`, `(?i)^Using \S+ \d[\w.]*$`),
	family("Resolved %d cargo rows",
		`^Updating (crates\.io index|git repository)`, `^Locking \d+ packages?`, `^Adding \S+ v\d`,
		`^Blocking waiting for file lock`, `^Installing\s+\S+\s+v\d[\w.+-]*( \(.*\))?$`),
	family("Copied %d image blobs", `^Copying (blob|config) sha256:`),
	family("Loaded %d sbt startup rows",
		`^\[info\] (welcome to sbt|loading (global plugins|settings for project|project definition)|resolving key references|set current project to)\b`),
	family("Left %d files unchanged", `^\S+ \d+ms \(unchanged\)$`),
	family("Checked %d PHP files", `^No syntax errors detected in \S+$`),
	family("Ran %d sbt compile rows", `^\[info\] compiling \d+ (Scala|Java)`),
	family("Ran %d bun install rows", `^bun install v\S+`, `^Resolving dependencies$`, `^Resolved, downloaded and extracted \[\d+\]$`, `^Saved lockfile$`),
	family("Fetched %d Go modules", `^go: (downloading|finding|extracting|found)\s+\S+`),
	family("Transferred %d Maven artifacts", mavenTransferPattern),
	family("Downloaded %d deno modules", `^Download https?://\S+`),
	family("Downloaded %d packages", `(?i)^(Downloading|Downloaded)\s+\S+|^Fetching\s+`),
	family("Resolved %d pnpm rows", `(?i)^(\S+ \| )?Progress: resolved`, `^\+{3,}-*$`),
	family("Resolved %d terraform provider rows",
		`^- (Finding|Installed|Using previously-installed|Reusing previous version)\b`, `^- Installing\s+\S+\s+v\d`),
	family("Installed %d composer packages", `(?i)^[-•] (Installing|Downloading|Locking|Updating|Removing) `),
	family("Downloaded %d brew items", `(?i)^==> (Downloading|Pouring|Fetching) `, `^Already downloaded:`, `^#{2,}\s*[\d.]+%$`),
	family("Entered %d make directories", `(?i)^make(\[\d+\])?: (Entering|Leaving) directory`),
	family("Refreshed %d resources", `^\S+: Refreshing state\.\.\.`),
}

var (
	reNpmDeprecated = regexp.MustCompile(`(?i)^npm warn deprecated`)
	reNpmWarn       = regexp.MustCompile(`(?i)^(npm|yarn) warn`)
)

func progressOf(trimmed string) *progressKind {
	for i := range progressKinds {
		for _, re := range progressKinds[i].res {
			if re.MatchString(trimmed) {
				return &progressKinds[i]
			}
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
