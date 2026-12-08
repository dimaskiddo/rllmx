package rtk

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/platform/text"
)

// gitDiff drops what a reader of a diff never needs: the extended header lines
// (diff --git, index, mode and rename lines, and the --- and +++ pair), replaced
// by one line naming the file. The @@ line of each hunk and every line of its
// body stay byte for byte, so a changed line, its context and a missing final
// newline marker read as they did. The body is read by the counts in its @@
// line, so a deleted line that starts with "--" is a change, not a header. A
// block that does not follow its own counts comes back as it was.
func gitDiff(diff string) string {
	lines := strings.Split(diff, "\n")
	out := make([]string, 0, len(lines))
	for i := 0; i < len(lines); {
		line := lines[i]
		switch {
		case strings.HasPrefix(line, "diff --git "):
			out = append(out, diffFile(line))
			i++
			for i < len(lines) && diffHeaderLine(lines[i]) {
				i++
			}
		case strings.HasPrefix(line, "Binary files "):
			// The one line that says a file changed without a hunk to show it.
			out = append(out, line)
			i++
		case strings.HasPrefix(line, "@@ "):
			oldN, newN, ok := hunkCounts(line)
			if !ok {
				return diff
			}
			out = append(out, line)
			i++
			for (oldN > 0 || newN > 0) && i < len(lines) {
				body := lines[i]
				switch {
				case strings.HasPrefix(body, "+"):
					newN--
				case strings.HasPrefix(body, "-"):
					oldN--
				case strings.HasPrefix(body, " "), body == "":
					oldN--
					newN--
				default:
					return diff
				}
				out = append(out, body)
				i++
			}
			if oldN > 0 || newN > 0 {
				return diff
			}
			for i < len(lines) && strings.HasPrefix(lines[i], `\`) {
				out = append(out, lines[i])
				i++
			}
		case strings.TrimSpace(line) == "":
			out = append(out, line)
			i++
		default:
			return diff
		}
	}
	return strings.Join(out, "\n")
}

// diffHeaderLine reports a line of a file's header: everything between the
// diff --git line and the first hunk.
func diffHeaderLine(line string) bool {
	for _, p := range []string{"index ", "--- ", "+++ ", "old mode ", "new mode ", "deleted file mode ", "new file mode ",
		"similarity index ", "dissimilarity index ", "rename from ", "rename to ", "copy from ", "copy to "} {
		if strings.HasPrefix(line, p) {
			return true
		}
	}
	return false
}

// reHunk is a hunk header: the counts are optional and read as one.
var reHunk = regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+\d+(?:,(\d+))? @@`)

// hunkCounts reads how many old and new lines a hunk's header says it holds.
func hunkCounts(line string) (oldN, newN int, ok bool) {
	m := reHunk.FindStringSubmatch(line)
	if m == nil {
		return 0, 0, false
	}
	count := func(s string) int {
		if s == "" {
			return 1
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			return -1
		}
		return n
	}
	oldN, newN = count(m[1]), count(m[2])
	return oldN, newN, oldN >= 0 && newN >= 0
}

// diffFile is the target path of a "diff --git a/old b/new" header.
func diffFile(line string) string {
	if _, after, found := strings.Cut(line, " b/"); found {
		return "File: " + after
	}
	return "File: unknown"
}

// gitStatus compacts a status listing into a branch line and one counted block
// per kind, each listing every file. A block that holds no status at all is not
// a status listing and comes back as it was.
func gitStatus(in string) string {
	lines := strings.Split(in, "\n")
	if len(nonEmptyLines(in)) == 0 {
		return "Clean working tree"
	}
	branch := ""
	var staged, modified, untracked, conflicts []string
	inUntracked := false
	for _, raw := range lines {
		line := strings.TrimRight(raw, " \t")
		if strings.TrimSpace(line) == "" {
			inUntracked = false
			continue
		}
		if strings.HasPrefix(line, "Untracked files:") {
			inUntracked = true
			continue
		}
		if inUntracked {
			// The long form lists untracked paths bare, under a hint in parentheses.
			if path := strings.TrimSpace(line); !strings.HasPrefix(path, "(") {
				untracked = append(untracked, path)
			}
			continue
		}
		if name, ok := strings.CutPrefix(line, "On branch "); ok {
			branch = strings.Fields(name + " ")[0]
			continue
		}
		if rest, ok := strings.CutPrefix(line, "##"); ok {
			branch = strings.TrimSpace(rest)
			continue
		}
		if len(line) >= 3 && porcelainStatus(line[:2]) {
			status, path := line[:2], line[3:]
			switch {
			case status == "??":
				untracked = append(untracked, path)
			case status[0] == 'U':
				conflicts = append(conflicts, path)
			default:
				if strings.ContainsAny(string(status[0]), "MADRC") {
					staged = append(staged, path)
				}
				if status[1] == 'M' || status[1] == 'D' {
					modified = append(modified, path)
				}
			}
			continue
		}
		if kind, path, ok := longStatus(line); ok {
			switch kind {
			case "both modified":
				conflicts = append(conflicts, path)
			case "modified", "deleted":
				modified = append(modified, path)
			case "new file", "renamed":
				staged = append(staged, path)
			}
		}
	}

	empty := len(staged)+len(modified)+len(untracked)+len(conflicts) == 0
	if empty && branch == "" && !text.ContainsFold(in, "nothing to commit") {
		return in
	}
	var b strings.Builder
	if branch != "" {
		fmt.Fprintf(&b, "* %s\n", branch)
	}
	block(&b, "+ Staged", staged)
	block(&b, "~ Modified", modified)
	block(&b, "? Untracked", untracked)
	block(&b, "conflicts", conflicts)
	if empty {
		b.WriteString("clean - nothing to commit\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// longStatus reads a "modified:   path" row of the long status form.
func longStatus(line string) (kind, path string, ok bool) {
	t := strings.TrimSpace(line)
	for _, k := range []string{"both modified", "new file", "modified", "deleted", "renamed"} {
		if rest, found := strings.CutPrefix(t, k+":"); found {
			return k, strings.TrimSpace(rest), true
		}
	}
	return "", "", false
}

func block(b *strings.Builder, title string, files []string) {
	if len(files) == 0 {
		return
	}
	fmt.Fprintf(b, "%s: %d files\n", title, len(files))
	for _, f := range files {
		fmt.Fprintf(b, "   %s\n", f)
	}
}

// reLogCommit is the first line of a commit in the default log form.
var reLogCommit = regexp.MustCompile(`(?i)^commit [0-9a-f]{7,40}\b`)

// reTrailer is a trailer line a commit body ends with.
var reTrailer = regexp.MustCompile(`(?i)^\s*(signed-off-by|co-authored-by|reviewed-by|acked-by|tested-by|reported-by|cc):`)

// gitLog shortens a default-format log by commit: the commit, merge, author and
// date lines stay as written, the subject and the first logBodyLines lines of
// the body stay, and the sign-off trailers go. A cut body ends with how many
// lines were left out, and more than logMaxCommits commits end with how many were
// not shown. Anything the shape does not explain, such as an embedded patch or a
// one-line log, comes back as it was.
func gitLog(in string) string {
	lines := strings.Split(strings.TrimRight(in, "\n"), "\n")
	if len(lines) == 0 || !reLogCommit.MatchString(lines[0]) {
		return in
	}
	var commits [][]string
	for _, line := range lines {
		if strings.HasPrefix(line, "diff --git ") || strings.HasPrefix(line, "@@ ") {
			return in
		}
		if reLogCommit.MatchString(line) {
			commits = append(commits, nil)
		}
		commits[len(commits)-1] = append(commits[len(commits)-1], line)
	}
	out := make([]string, 0, len(lines))
	shown := commits
	if len(shown) > logMaxCommits {
		shown = shown[:logMaxCommits]
	}
	for _, c := range shown {
		out = append(out, shortCommit(c)...)
	}
	if more := len(commits) - len(shown); more > 0 {
		out = append(out, fmt.Sprintf("[%d more commits not shown; re-run with -n to see them]", more))
	}
	result := strings.Join(out, "\n")
	if len(result) >= len(in) {
		return in
	}
	return result
}

// shortCommit keeps a commit's header, subject and a few lines of its body.
func shortCommit(c []string) []string {
	var head, body []string
	inBody := false
	for _, line := range c {
		if !inBody && strings.HasPrefix(line, "    ") {
			inBody = true
		}
		if inBody {
			body = append(body, line)
		} else {
			head = append(head, line)
		}
	}
	out := head
	kept, omitted := 0, 0
	for i, line := range body {
		switch {
		case reTrailer.MatchString(line):
		case i == 0:
			out = append(out, line)
		case strings.TrimSpace(line) == "":
			if kept < logBodyLines && out[len(out)-1] != "" {
				out = append(out, line)
			}
		case kept < logBodyLines:
			out = append(out, line)
			kept++
		default:
			omitted++
		}
	}
	for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
		out = out[:len(out)-1]
	}
	if omitted > 0 {
		out = append(out, fmt.Sprintf("    [+%d lines omitted]", omitted))
	}
	return out
}
