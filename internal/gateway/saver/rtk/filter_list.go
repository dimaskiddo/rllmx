package rtk

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// reGrepRow is one "path:line:content" row. A Windows drive prefix belongs to
// the path.
var reGrepRow = regexp.MustCompile(`^((?:[A-Za-z]:)?[^:]+):(\d+):(.*)$`)

// grepOutput lists each file once with its matches under it, in the order the
// files first appeared. Every match stays with its line number and its content
// as written, indentation included. A block of compiler or linter diagnostics
// also fits: a leading "# package" header and the trailer that totals them are
// kept as written, an indented line under a row (a source line, a caret) stays
// under it, and so does a type checker's "file: note:" line. Any other row that
// is not a match, such as a context line, a separator or an error message,
// comes back as the block was, except for progress rows leading it, which are
// counted whether or not the rest fits.
func grepOutput(in string) string {
	if lead, rest := splitProgressLead(in); lead != "" {
		if strings.TrimSpace(rest) == "" {
			return in
		}
		return buildOutput(lead) + "\n" + grepOutput(rest)
	}
	type match struct {
		line, body string
		more       []string
	}
	var order []string
	byFile := map[string][]match{}
	var lead, trail []string
	var last *match
	total := 0
	add := func(file string, m match) {
		if _, seen := byFile[file]; !seen {
			order = append(order, file)
		}
		rows := append(byFile[file], m)
		byFile[file] = rows
		last = &rows[len(rows)-1]
	}
	for line := range strings.SplitSeq(strings.TrimRight(in, "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if last == nil || len(trail) > 0 {
				return in
			}
			last.more = append(last.more, line)
			continue
		}
		if m := reGrepRow.FindStringSubmatch(line); m != nil {
			if len(trail) > 0 {
				return in
			}
			add(m[1], match{line: m[2], body: m[3]})
			total++
			continue
		}
		if m := reMypyNote.FindStringSubmatch(line); m != nil && len(trail) == 0 {
			add(m[1], match{body: line})
			continue
		}
		if total == 0 && rePkgHeader.MatchString(line) {
			lead = append(lead, line)
			continue
		}
		if total > 0 && reDiagSummary.MatchString(strings.TrimSpace(line)) {
			trail = append(trail, line)
			continue
		}
		return in
	}
	if total == 0 {
		return in
	}
	var b strings.Builder
	b.Grow(len(in))
	for _, l := range lead {
		b.WriteString(l)
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "%d matches in %d files\n", total, len(order))
	for _, f := range order {
		matches := byFile[f]
		fmt.Fprintf(&b, "\n%s (%d)\n", f, len(matches))
		for _, m := range matches {
			if m.line == "" {
				fmt.Fprintf(&b, "%s\n", m.body)
			} else {
				fmt.Fprintf(&b, "%s:%s\n", m.line, m.body)
			}
			for _, l := range m.more {
				b.WriteString(l)
				b.WriteString("\n")
			}
		}
	}
	for _, l := range trail {
		b.WriteString(l)
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// splitProgressLead cuts the progress rows a build prints before its first
// diagnostic (go: downloading) from the rest, so they can be counted apart.
func splitProgressLead(in string) (lead, rest string) {
	seen, off := false, 0
	for off < len(in) {
		end := strings.IndexByte(in[off:], '\n')
		next := len(in)
		line := in[off:]
		if end >= 0 {
			line, next = in[off:off+end], off+end+1
		}
		t := strings.TrimSpace(line)
		if t != "" {
			if progressOf(t) == nil {
				break
			}
			seen = true
		}
		off = next
	}
	if !seen {
		return "", in
	}
	return in[:off], in[off:]
}

// progressThenDiagnostics reports a head that is progress rows and then a
// compiler header or a row of "path:line:body".
func progressThenDiagnostics(head string) bool {
	lead, rest := splitProgressLead(head)
	if lead == "" {
		return false
	}
	lines := nonEmptyLines(rest)
	return len(lines) > 0 && (rePkgHeader.MatchString(lines[0]) || !strings.HasPrefix(lines[0], "[") && grepLine(lines[0]) && namesAFile(lines[0]))
}

// namesAFile reports a "file:line:" row whose file looks like a path, so a clock
// time such as "10:15:22 started" is not taken for one.
func namesAFile(row string) bool {
	return strings.ContainsAny(row[:strings.IndexByte(row, ':')], "./\\")
}

// tscOutput groups a compiler run's errors and warnings by file, in the order
// the files first appeared, with the message untouched. A row that names no file
// leads, an indented line under a row (a message chain) stays under it, and the
// trailer that totals them is kept; any other line means the block is not plain
// compiler output and it comes back as it was.
func tscOutput(in string) string {
	type row struct {
		line, col, body string
		more            []string
		pretty          bool
	}
	var order []string
	byFile := map[string][]row{}
	var lead, trail []string
	var last *row
	for line := range strings.SplitSeq(strings.TrimRight(in, "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if len(trail) > 0 && reTscTable.MatchString(line) {
			trail = append(trail, line)
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if last == nil || len(trail) > 0 || (reCaretOnly.MatchString(line) && !last.pretty) {
				return in
			}
			last.more = append(last.more, line)
			continue
		}
		if last != nil && last.pretty && len(trail) == 0 && reTscFrame.MatchString(line) {
			last.more = append(last.more, line)
			continue
		}
		m := reTscRow.FindStringSubmatch(line)
		pretty := false
		if m == nil {
			m, pretty = reTscPretty.FindStringSubmatch(line), true
		}
		if m != nil {
			if len(trail) > 0 {
				return in
			}
			if _, seen := byFile[m[1]]; !seen {
				order = append(order, m[1])
			}
			rows := append(byFile[m[1]], row{line: m[2], col: m[3], body: m[4] + " " + m[5] + ": " + m[6], pretty: pretty})
			byFile[m[1]] = rows
			last = &rows[len(rows)-1]
			continue
		}
		if len(order) == 0 && reDiagGlobal.MatchString(line) {
			lead = append(lead, line)
			continue
		}
		if len(order) > 0 && reDiagSummary.MatchString(strings.TrimSpace(line)) {
			trail = append(trail, line)
			continue
		}
		return in
	}
	if len(order) == 0 {
		return in
	}
	var b strings.Builder
	b.Grow(len(in))
	for _, l := range lead {
		b.WriteString(l)
		b.WriteString("\n")
	}
	for _, f := range order {
		rows := byFile[f]
		fmt.Fprintf(&b, "%s (%d)\n", f, len(rows))
		for _, r := range rows {
			fmt.Fprintf(&b, "  %s:%s: %s\n", r.line, r.col, r.body)
			for _, l := range r.more {
				b.WriteString(l)
				b.WriteString("\n")
			}
		}
	}
	for _, l := range trail {
		b.WriteString(l)
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// findOutput groups paths by directory and shows every basename under it.
func findOutput(in string) string {
	var paths []string
	for l := range strings.SplitSeq(in, "\n") {
		if strings.TrimSpace(l) != "" {
			paths = append(paths, l)
		}
	}
	if len(paths) == 0 {
		return in
	}
	byDir := map[string][]string{}
	for _, p := range paths {
		dir, name := splitPath(p)
		byDir[dir] = append(byDir[dir], name)
	}
	dirs := make([]string, 0, len(byDir))
	for d := range byDir {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)

	var b strings.Builder
	fmt.Fprintf(&b, "%d files in %d dirs:\n\n", len(paths), len(dirs))
	for _, dir := range dirs {
		names := byDir[dir]
		fmt.Fprintf(&b, "%s  (%d)\n", withSlash(dir), len(names))
		for _, n := range names {
			fmt.Fprintf(&b, "  %s\n", n)
		}
	}
	return b.String()
}

// splitPath gives a path's directory and base name, with "." for a bare name.
func splitPath(p string) (string, string) {
	i := strings.LastIndexAny(p, `/\`)
	if i < 0 {
		return ".", p
	}
	dir := p[:i]
	if dir == "" {
		dir = "/"
	}
	return dir, p[i+1:]
}

// withSlash renders a directory with one trailing separator, also for a
// Windows path.
func withSlash(dir string) string {
	if strings.HasSuffix(dir, "/") || strings.HasSuffix(dir, `\`) {
		return dir
	}
	return dir + "/"
}

// ls shapes.
var (
	reLSDate = regexp.MustCompile(`\s+(Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)\s+\d{1,2}\s+(\d{4}|\d{2}:\d{2})\s+`)
)

// lsNoiseDirs are entries an agent never needs summarized.
var lsNoiseDirs = map[string]bool{
	"node_modules": true, ".git": true, "target": true, "__pycache__": true, ".next": true, "dist": true,
	"build": true, ".cache": true, ".turbo": true, ".vercel": true, ".pytest_cache": true, ".mypy_cache": true,
	".tox": true, ".venv": true, "venv": true, "env": true, "coverage": true, ".nyc_output": true, ".DS_Store": true,
	"Thumbs.db": true, ".idea": true, ".vscode": true, ".vs": true, "*.egg-info": true, ".eggs": true,
}

// lsOutput compacts a long listing into directories, files with sizes, and an
// extension summary. A line it cannot read (an error, a directory header) means
// the block is not one plain listing, so it comes back as it was.
func lsOutput(in string) string {
	var dirs []string
	type entry struct{ name, size string }
	var files []entry
	byExt := map[string]int{}
	for line := range strings.SplitSeq(in, "\n") {
		if line == "" || strings.HasPrefix(line, "total ") {
			continue
		}
		fileType, size, name, ok := parseLS(line)
		if !ok {
			return in
		}
		if name == "." || name == ".." {
			continue
		}
		if lsNoiseDirs[name] {
			dirs = append(dirs, name)
			continue
		}
		switch fileType {
		case 'd':
			dirs = append(dirs, name)
		case '-', 'l':
			if dot := strings.LastIndexByte(name, '.'); dot > 0 {
				byExt[name[dot:]]++
			} else {
				byExt["no ext"]++
			}
			files = append(files, entry{name, humanSize(size)})
		}
	}
	if len(dirs) == 0 && len(files) == 0 {
		return in
	}

	var b strings.Builder
	for _, d := range dirs {
		b.WriteString(d)
		b.WriteString("/\n")
	}
	for _, f := range files {
		fmt.Fprintf(&b, "%s  %s\n", f.name, f.size)
	}
	fmt.Fprintf(&b, "\nSummary: %d files, %d dirs", len(files), len(dirs))
	if len(byExt) > 0 {
		type ext struct {
			name string
			n    int
		}
		all := make([]ext, 0, len(byExt))
		for name, n := range byExt {
			all = append(all, ext{name, n})
		}
		sort.Slice(all, func(i, j int) bool {
			if all[i].n != all[j].n {
				return all[i].n > all[j].n
			}
			return all[i].name < all[j].name
		})
		parts := make([]string, 0, lsExtTop)
		for _, e := range all[:min(len(all), lsExtTop)] {
			parts = append(parts, fmt.Sprintf("%d %s", e.n, e.name))
		}
		fmt.Fprintf(&b, " (%s", strings.Join(parts, ", "))
		if len(all) > lsExtTop {
			fmt.Fprintf(&b, ", +%d more", len(all)-lsExtTop)
		}
		b.WriteString(")")
	}
	return b.String()
}

// parseLS reads one long-listing row: permissions, the rightmost number before
// the date as the size, then the name.
func parseLS(line string) (fileType byte, size int, name string, ok bool) {
	loc := reLSDate.FindStringIndex(line)
	if loc == nil {
		return 0, 0, "", false
	}
	fields := strings.Fields(line[:loc[0]])
	if len(fields) < 4 {
		return 0, 0, "", false
	}
	for i := len(fields) - 1; i >= 0; i-- {
		if n, err := strconv.Atoi(fields[i]); err == nil {
			size = n
			break
		}
	}
	return fields[0][0], size, line[loc[1]:], true
}

func humanSize(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1fM", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1fK", float64(n)/(1<<10))
	}
	return strconv.Itoa(n) + "B"
}

// treeOutput drops a tree's summary line and blank edges. Only the exact summary
// goes: an entry named directory_file.go is a real row.
func treeOutput(in string) string {
	out := make([]string, 0, 64)
	for line := range strings.SplitSeq(in, "\n") {
		if reTreeSummary.MatchString(strings.TrimSpace(line)) {
			continue
		}
		if strings.TrimSpace(line) == "" && len(out) == 0 {
			continue
		}
		out = append(out, line)
	}
	for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
		out = out[:len(out)-1]
	}
	return strings.Join(out, "\n")
}

// searchList compacts a search-result list grouped by directory.
func searchList(in string) string {
	lines := strings.Split(in, "\n")
	header := lines[0]
	var paths []string
	for _, raw := range lines[1:] {
		if p, ok := strings.CutPrefix(strings.TrimSpace(raw), "- "); ok {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		return in
	}
	byDir := map[string][]string{}
	for _, p := range paths {
		dir, name := splitPath(p)
		byDir[dir] = append(byDir[dir], name)
	}
	dirs := make([]string, 0, len(byDir))
	for d := range byDir {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)

	var b strings.Builder
	fmt.Fprintf(&b, "%s\n%d files in %d dirs:\n\n", header, len(paths), len(dirs))
	for _, dir := range dirs {
		names := byDir[dir]
		fmt.Fprintf(&b, "%s/ (%d):\n", dir, len(names))
		for _, n := range names {
			fmt.Fprintf(&b, "  %s\n", n)
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}
