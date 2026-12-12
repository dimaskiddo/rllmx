package rtk

import (
	"fmt"
	"regexp"
	"strings"
)

// springTop is the first row of Spring Boot's banner, which names it.
const springTop = `  .   ____          _            __ _ _`

var (
	reSpringHead = regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(springTop) + `$`)
	// springArt is the banner's ASCII art; the line with the version stays.
	springArt = map[string]bool{
		springTop: true,
		` /\\ / ___'_ __ _ _(_)_ __  __ _ \ \ \ \`:        true,
		"( ( )\\___ | '_ | '_| | '_ \\/ _` | \\ \\ \\ \\": true,
		` \\/  ___)| |_)| | | | | || (_| |  ) ) ) )`:      true,
		`  '  |____| .__|_| |_|_| |_\__, | / / / /`:       true,
		` =========|_|==============|___/=/_/_/_/`:        true,
	}

	rePulumiHead  = regexp.MustCompile(`(?m)^(Updating|Previewing update|Destroying|Refreshing) \(\S+\)`)
	rePulumiRow   = regexp.MustCompile(`^\s*[+~-]?\s*(?:[│├└─]+\s*)?(\S+:\S+)\s+(\S+)\s+(creating|updating|deleting|refreshing|replacing|reading|created|updated|deleted|refreshed|replaced|read)(?: \(\d+s\))?$`)
	rePulumiChrom = regexp.MustCompile(`^(View Live: |Permalink: |Duration: \d)`)

	// A turbo task row names its task, so a log line that merely starts with
	// "cache miss" is not mistaken for it.
	turboCachePattern = `\S+: cache (hit|miss|bypass), (replaying|executing|force executing) `
	reMonorepoHead    = regexp.MustCompile(`(?m)^(\s*>\s*NX\s|` + turboCachePattern + `|\s*Remote caching (enabled|disabled))`)
	reMonorepoChrome  = regexp.MustCompile(`^(\s*—{5,}\s*|\s*>\s*NX\s+Nx read the output from the cache.*|\s+Nx \(powered by.*|` + turboCachePattern + `.*|\s*Remote caching (enabled|disabled)\s*)$`)

	reRubocopHead     = regexp.MustCompile(`(?m)^Inspecting \d+ files?$`)
	reRubocopRow      = regexp.MustCompile(`^(\S+?):(\d+):(\d+): ([CWEFA]): (.*)$`)
	reRubocopCaret    = regexp.MustCompile(`^\s*\^`)
	reRubocopSummary  = regexp.MustCompile(`^\d+ files? inspected, `)
	reRubocopProgress = regexp.MustCompile(`^[.CWEFA]+$`)

	rePsqlRule  = regexp.MustCompile(`^-+(\+-+)+$`)
	rePsqlCount = regexp.MustCompile(`^\(\d+ rows?\)$`)

	reRspecTail     = regexp.MustCompile(`(?m)^\d+ examples?, \d+ failures?`)
	reRspecProgress = regexp.MustCompile(`^[.F*]{3,}$`)
	reRspecSpring   = regexp.MustCompile(`^Running via Spring preloader in process \d+$`)
)

// springBootOutput drops the ASCII art of Spring Boot's banner. The line that
// names the version, and every log line, stay.
func springBootOutput(in string) string {
	return dropLines(in, func(l string) bool { return springArt[strings.TrimRight(l, " \t")] })
}

// pulumiOutput drops the in-progress row of a resource that went on to a final
// row, and the link and duration lines. A resource that never finished keeps its
// last in-progress row, which says where it stopped.
func pulumiOutput(in string) string {
	lines := strings.Split(in, "\n")
	keep := supersede(lines, func(l string) (string, rowKind) {
		m := rePulumiRow.FindStringSubmatch(l)
		switch {
		case m == nil:
			return "", rowOther
		case strings.HasSuffix(m[3], "ing"):
			return m[1] + " " + m[2], rowProgress
		}
		return m[1] + " " + m[2], rowFinal
	})
	for i, l := range lines {
		keep[i] = keep[i] && !rePulumiChrom.MatchString(l)
	}
	return joinKept(in, lines, keep)
}

// monorepoOutput drops the cache-status and rule lines nx and turbo print
// around the output of the tasks they ran. The line that names the target stays.
func monorepoOutput(in string) string {
	return dropLines(in, reMonorepoChrome.MatchString)
}

// rubocopOutput drops the file count and the progress row, and groups each
// offense under its file with its source line and caret as printed. A line that
// is not part of that shape returns the block as it came.
func rubocopOutput(in string) string {
	type offense struct {
		head string
		more []string
	}
	lines := strings.Split(strings.TrimRight(in, "\n"), "\n")
	var order []string
	byFile := map[string][]offense{}
	var lead, trail []string
	total := 0
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		t := strings.TrimSpace(l)
		switch {
		case t == "" || reRubocopHead.MatchString(l):
			continue
		case reRubocopProgress.MatchString(l) && total == 0:
			continue
		case t == "Offenses:" && total == 0:
			lead = append(lead, l)
			continue
		case reRubocopSummary.MatchString(l):
			trail = append(trail, l)
			continue
		}
		m := reRubocopRow.FindStringSubmatch(l)
		if m == nil || len(trail) > 0 {
			return in
		}
		o := offense{head: fmt.Sprintf("  %s:%s: %s: %s", m[2], m[3], m[4], m[5])}
		found := false
		for j := i + 1; j < len(lines) && j <= i+3; j++ {
			o.more = append(o.more, lines[j])
			if reRubocopCaret.MatchString(lines[j]) {
				i, found = j, true
				break
			}
		}
		if !found {
			return in
		}
		if _, seen := byFile[m[1]]; !seen {
			order = append(order, m[1])
		}
		byFile[m[1]] = append(byFile[m[1]], o)
		total++
	}
	var b strings.Builder
	b.Grow(len(in))
	for _, l := range lead {
		b.WriteString(l)
		b.WriteByte('\n')
	}
	for _, f := range order {
		fmt.Fprintf(&b, "%s (%d)\n", f, len(byFile[f]))
		for _, o := range byFile[f] {
			b.WriteString(o.head)
			b.WriteByte('\n')
			for _, m := range o.more {
				b.WriteString(m)
				b.WriteByte('\n')
			}
		}
	}
	for _, l := range trail {
		b.WriteString(l)
		b.WriteByte('\n')
	}
	if len(trail) == 0 && total == 0 {
		return in
	}
	return strings.TrimRight(b.String(), "\n")
}

// psqlShape reports an aligned table: a header with columns, then the rule.
func psqlShape(head string) bool {
	lines := nonEmptyLines(head)
	return len(lines) >= 3 && psqlHeader(lines[0], lines[1])
}

func psqlHeader(first, second string) bool {
	return strings.Contains(first, "|") && rePsqlRule.MatchString(strings.TrimSpace(second))
}

// psqlOutput removes the padding psql adds to align a table: each cell loses the
// blanks around it, the rule shrinks to a short marker and the row count stays.
// A block with anything but one table in it, a row that wraps a cell or one whose
// cells do not add up to the header's, such as a value holding a bar, comes back
// as it was.
func psqlOutput(in string) string {
	lines := strings.Split(strings.TrimRight(in, "\n"), "\n")
	if len(lines) < 4 || !psqlHeader(lines[0], lines[1]) || !rePsqlCount.MatchString(lines[len(lines)-1]) {
		return in
	}
	width := strings.Count(lines[0], "|") + 1
	out := make([]string, 0, len(lines))
	for i, l := range lines[:len(lines)-1] {
		switch {
		case i == 1:
			out = append(out, "---")
		case !strings.Contains(l, "|") || strings.HasSuffix(l, "+"):
			return in
		default:
			cells := strings.Split(l, "|")
			if len(cells) != width {
				return in
			}
			for k := range cells {
				cells[k] = strings.TrimSpace(cells[k])
			}
			out = append(out, strings.Join(cells, " | "))
		}
	}
	return strings.Join(append(out, lines[len(lines)-1]), "\n")
}

// rspecOutput drops the preloader line and the row of progress marks. The
// failures, the seed and the list of failed examples stay.
func rspecOutput(in string) string {
	if !reRspecTail.MatchString(tailOf(in, tailWindow)) {
		return in
	}
	return dropLines(in, func(l string) bool { return reRspecProgress.MatchString(l) || reRspecSpring.MatchString(l) })
}
