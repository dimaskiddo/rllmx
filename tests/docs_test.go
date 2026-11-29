package tests

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode"
)

var (
	docLink     = regexp.MustCompile(`\]\(([^)\s]+)\)`)
	docFence    = regexp.MustCompile("(?s)```.*?```")
	docCodeSpan = regexp.MustCompile("`[^`\n]*`")
	docHeading  = regexp.MustCompile(`(?m)^#{1,6}\s+(.+)$`)
	docScheme   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)
)

// docSlug is GitHub's heading anchor: lower case, letters, digits, dashes and
// underscores kept, a space becomes a dash, everything else dropped.
func docSlug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), r == '-', r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteRune('-')
		}
	}
	return b.String()
}

// A link a reader follows is part of the documentation. The README sends them
// to the migration guide, the guide sends them back, and a rename either one
// forgets has to fail here rather than in a reader's browser.
func TestEveryDocLinkResolves(t *testing.T) {
	files := []string{"../README.md", "../ROADMAP.md", "../AGENTS.md"}
	for _, glob := range []string{"docs/*.md", "docs/design/*.md"} {
		found, err := filepath.Glob(filepath.Join("..", glob))
		if err != nil || len(found) == 0 {
			t.Fatalf("no files for %s: %v", glob, err)
		}
		files = append(files, found...)
	}
	for _, file := range files {
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		text := docCodeSpan.ReplaceAllString(docFence.ReplaceAllString(string(body), ""), "")
		for _, m := range docLink.FindAllStringSubmatch(text, -1) {
			target := m[1]
			if strings.HasPrefix(target, "#") || docScheme.MatchString(target) {
				continue
			}
			path, fragment, _ := strings.Cut(target, "#")
			resolved := filepath.Join(filepath.Dir(file), path)
			if _, err := os.Stat(resolved); err != nil {
				t.Errorf("%s links to %s, which does not exist", file, target)
				continue
			}
			if fragment == "" || !strings.HasSuffix(path, ".md") {
				continue
			}
			linked, err := os.ReadFile(resolved)
			if err != nil {
				t.Fatal(err)
			}
			ok := false
			for _, h := range docHeading.FindAllStringSubmatch(string(linked), -1) {
				if docSlug(h[1]) == fragment {
					ok = true
					break
				}
			}
			if !ok {
				t.Errorf("%s links to %s, which has no heading with that anchor", file, target)
			}
		}
	}
}

// The index is the first thing a reader opens, so a status there that disagrees
// with the doc's own line sends the reader to the wrong conclusion.
func TestTheDesignIndexMatchesEachDoc(t *testing.T) {
	dir := filepath.Join("..", "docs", "design")
	files, err := filepath.Glob(filepath.Join(dir, "[0-9][0-9]-*.md"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no design docs found: %v", err)
	}
	status := map[string]string{}
	for _, name := range files {
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(`(?m)^\*\*Status:\*\*\s*([\w/]+)`).FindStringSubmatch(string(body))
		if m == nil {
			t.Errorf("%s has no Status line", filepath.Base(name))
			continue
		}
		status[filepath.Base(name)[:2]] = m[1]
	}
	index, err := os.ReadFile(filepath.Join(dir, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	rows := regexp.MustCompile(`(?m)^\| (\d\d) \| \[[^\]]+\]\(([^)]+)\) \| ([\w/]+) \|$`).FindAllStringSubmatch(string(index), -1)
	if len(rows) != len(status) {
		t.Errorf("the index lists %d docs, %d exist", len(rows), len(status))
	}
	for _, row := range rows {
		id, file, want := row[1], row[2], row[3]
		if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
			t.Errorf("the index points at %s, which does not exist", file)
		}
		if got := status[id]; got != want {
			t.Errorf("doc %s is %q in the index and %q in the file", id, want, got)
		}
	}
}

// The module map is how a new contributor finds where code lives. A package
// that is built and missing from it, or named in it and gone, sends them to
// the wrong place, and "planned, not built" prose about a package that exists
// is how two status documents came to disagree.
func TestTheModuleMapNamesEveryPackageAndOnlyThose(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "docs", "ARCHITECTURE.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	start := strings.Index(doc, "## Module Map")
	end := strings.Index(doc, "## Key Design Decisions")
	if start < 0 || end < start {
		t.Fatal("ARCHITECTURE.md has no Module Map before the design decisions")
	}
	section := doc[start:end]

	// Every package with Go source under a domain folder must appear, by its
	// path or, for a domain whose row lists its members, by its name.
	for _, domain := range []string{"access", "gateway", "llm", "platform", "protocol", "store"} {
		entries, err := os.ReadDir(filepath.Join("..", "app", domain))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if !e.IsDir() || !hasGoSource(filepath.Join("..", "app", domain, e.Name())) {
				continue
			}
			full := domain + "/" + e.Name()
			if !strings.Contains(section, "`"+full+"`") && !strings.Contains(section, "`"+e.Name()+"`") && !domainRowLists(section, domain, e.Name()) {
				t.Errorf("app/%s is built and the module map does not name it", full)
			}
		}
	}
	// The old "not built" claim must not come back for a package that exists.
	if m := regexp.MustCompile("(?i)planned, not built:[^.\n]*").FindString(doc); m != "" {
		for _, name := range regexp.MustCompile("`([a-z/]+)`").FindAllStringSubmatch(m, -1) {
			for _, domain := range []string{"access", "gateway", "llm", "platform", "protocol", "store"} {
				if hasGoSource(filepath.Join("..", "app", domain, name[1])) {
					t.Errorf("ARCHITECTURE.md says %q is planned and app/%s/%s exists", name[1], domain, name[1])
				}
			}
		}
	}
}

func hasGoSource(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") && !strings.HasSuffix(e.Name(), "_test.go") {
			return true
		}
	}
	return false
}

// domainRowLists reports a map row that covers a whole domain with a list, such
// as "access/*" naming each package inside it.
func domainRowLists(section, domain, name string) bool {
	for _, line := range strings.Split(section, "\n") {
		if strings.HasPrefix(line, "| `"+domain+"/*`") && strings.Contains(line, "`"+name+"`") {
			return true
		}
	}
	return false
}

var docCommand = regexp.MustCompile(`^[a-z]+(:[a-z-]+)?( \{id\})?$`)

// commandName reports whether a table cell is a command, and returns it without
// an argument placeholder.
func commandName(cell string) (string, bool) {
	cell = strings.Trim(cell, "`")
	if !docCommand.MatchString(cell) {
		return "", false
	}
	return strings.TrimSuffix(cell, " {id}"), true
}

// expandCommandCell turns one table cell into the commands it names. A grouped
// cell such as `keys:create\|list\|revoke` shares the first part's prefix.
func expandCommandCell(cell string) []string {
	fields := strings.Fields(cell)
	if len(fields) == 0 {
		return nil
	}
	parts := strings.Split(strings.Trim(fields[0], "`"), `\|`)
	prefix := ""
	if i := strings.Index(parts[0], ":"); i >= 0 {
		prefix = parts[0][:i+1]
	}
	out := make([]string, 0, len(parts))
	for i, p := range parts {
		if i > 0 && !strings.Contains(p, ":") {
			p = prefix + p
		}
		if name, ok := commandName(p); ok {
			out = append(out, name)
		}
	}
	return out
}

// A command added to the binary is a reader-facing feature the moment it
// exists. The Terminal Commands table and README's list are what a maintainer
// reads, and they fell out of step once: `skills:sync` and `upgrade` were built
// and missing from both. Signatures are the source, so the lists are compared
// with them rather than with each other.
func TestTheCommandListsNameEveryCommandAndOnlyThose(t *testing.T) {
	built := map[string]bool{}
	signatures := regexp.MustCompile(`(?s)func \([^)]*\) Signature\(\) string \{\s*return "([^"]+)"`)
	files, err := filepath.Glob(filepath.Join("..", "app", "console", "commands", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range signatures.FindAllStringSubmatch(string(body), -1) {
			if cmd, ok := commandName(m[1]); ok {
				built[cmd] = true
			}
		}
	}
	if len(built) == 0 {
		t.Fatal("no command Signature found")
	}

	architecture, err := os.ReadFile(filepath.Join("..", "docs", "ARCHITECTURE.md"))
	if err != nil {
		t.Fatal(err)
	}
	table := map[string]bool{}
	for _, line := range strings.Split(string(architecture), "\n") {
		if !strings.HasPrefix(line, "| Built |") {
			continue
		}
		for _, m := range docCodeSpan.FindAllStringSubmatch(line, -1) {
			if cmd, ok := commandName(m[0]); ok {
				table[cmd] = true
			}
		}
	}
	if len(table) == 0 {
		t.Fatal("ARCHITECTURE.md has no Built row")
	}

	readme, err := os.ReadFile(filepath.Join("..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	row := regexp.MustCompile("^\\| `rllmx artisan ([^`]+)`")
	listed := map[string]bool{}
	for _, line := range strings.Split(string(readme), "\n") {
		if m := row.FindStringSubmatch(line); m != nil {
			for _, cmd := range expandCommandCell(m[1]) {
				listed[cmd] = true
			}
		}
	}

	for cmd := range built {
		if !table[cmd] {
			t.Errorf("%s is built and ARCHITECTURE.md's Built row does not name it", cmd)
		}
		if !listed[cmd] {
			t.Errorf("%s is built and README.md's command table does not name it", cmd)
		}
	}
	for cmd := range table {
		if !built[cmd] {
			t.Errorf("ARCHITECTURE.md names %s, which no command implements", cmd)
		}
	}
	for cmd := range listed {
		if !built[cmd] {
			t.Errorf("README.md names %s, which no command implements", cmd)
		}
	}
}

// A status word is defined once. ROADMAP.md uses three of them, and every word
// the design index uses is one PARITY.md defines.
func TestEveryStatusWordIsDefinedInParity(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join("..", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	parity := read("docs/PARITY.md")
	defined := map[string]bool{}
	for _, m := range regexp.MustCompile("(?m)^\\| `([a-z/]+)` \\|").FindAllStringSubmatch(parity, -1) {
		defined[m[1]] = true
	}
	for _, want := range []string{"todo", "partial", "done", "unverified", "diverged", "deferred", "out", "experimental", "deprecated", "n/a"} {
		if !defined[want] {
			t.Errorf("PARITY.md does not define %q", want)
		}
	}
	index := read("docs/design/README.md")
	for _, m := range regexp.MustCompile(`(?m)^\| \d\d \| \[[^\]]+\]\([^)]+\) \| ([\w/]+) \|$`).FindAllStringSubmatch(index, -1) {
		if !defined[m[1]] {
			t.Errorf("the design index uses the status %q, which PARITY.md does not define", m[1])
		}
	}
	roadmap := read("ROADMAP.md")
	// A ROADMAP status table is the one whose header names a Status column. Its
	// cells start with one of the three words, then an optional note.
	inStatus := false
	for _, line := range strings.Split(roadmap, "\n") {
		switch {
		case strings.HasPrefix(line, "| Area | Status |"):
			inStatus = true
			continue
		case !strings.HasPrefix(line, "|"):
			inStatus = false
			continue
		case !inStatus || strings.HasPrefix(line, "|---"):
			continue
		}
		cells := strings.Split(strings.TrimSuffix(strings.TrimPrefix(line, "|"), "|"), "|")
		cell := strings.TrimSpace(cells[len(cells)-1])
		word := strings.FieldsFunc(cell, func(r rune) bool { return r == ' ' || r == ':' || r == '(' })
		if len(word) == 0 || (word[0] != "built" && word[0] != "partial" && word[0] != "planned") {
			t.Errorf("ROADMAP.md has a status cell that starts with neither built, partial nor planned: %.70s", cell)
		}
	}
	if !strings.Contains(roadmap, "PARITY.md") {
		t.Error("ROADMAP.md does not say where its status words are defined")
	}
}

// The release checklist is what a maintainer follows, so each command it names
// must exist in the Makefile and each test it points at must exist.
func TestTheReleaseChecklistNamesRealTargets(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join("..", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	workflows, makefile := read("docs/WORKFLOWS.md"), read("Makefile")
	i := strings.Index(workflows, "## Release Checklist")
	if i < 0 {
		t.Fatal("WORKFLOWS.md has no Release Checklist")
	}
	list := workflows[i:]
	for _, target := range regexp.MustCompile("`make ([a-z-]+)`").FindAllStringSubmatch(list, -1) {
		if !regexp.MustCompile("(?m)^" + regexp.QuoteMeta(target[1]) + ":").MatchString(makefile) {
			t.Errorf("the checklist names `make %s`, which the Makefile does not define", target[1])
		}
	}
	for _, file := range regexp.MustCompile("`(tests/[a-z_]+\\.go)`").FindAllStringSubmatch(list, -1) {
		if _, err := os.Stat(filepath.Join("..", file[1])); err != nil {
			t.Errorf("the checklist names %s, which does not exist", file[1])
		}
	}
	// The status gate once read `-run Docs`, which matched one unrelated test
	// and none of the status checks. It runs the whole docs test package.
	status := ""
	for _, line := range strings.Split(list, "\n") {
		if strings.Contains(line, "**Status.**") {
			status = line
		}
	}
	if !strings.Contains(status, "`go test ./tests`") {
		t.Error("the status line of the checklist no longer runs `go test ./tests`")
	}
	// A -run filter that matches no test at all is a gate that runs nothing.
	var names []string
	testFiles, err := filepath.Glob(filepath.Join("..", "tests", "*_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range testFiles {
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`(?m)^func (Test\w+)\(`).FindAllStringSubmatch(string(body), -1) {
			names = append(names, m[1])
		}
	}
	for _, m := range regexp.MustCompile("`go test \\./tests -run '?([^`']+)'?`").FindAllStringSubmatch(list, -1) {
		filter, err := regexp.Compile(strings.Trim(m[1], "' "))
		if err != nil {
			t.Errorf("the checklist runs `-run %s`, which is not a valid pattern: %v", m[1], err)
			continue
		}
		matched := false
		for _, name := range names {
			if filter.MatchString(name) {
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("the checklist runs `-run %s`, which matches no test in tests/", m[1])
		}
	}
	for _, line := range []string{"make test-docker", "make test-pg", "govulncheck", "deadcode", "-race"} {
		if !strings.Contains(list, line) {
			t.Errorf("the checklist no longer mentions %q", line)
		}
	}
}
