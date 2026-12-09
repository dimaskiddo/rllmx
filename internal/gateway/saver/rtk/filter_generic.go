package rtk

import (
	"fmt"
	"strings"
)

// collapseRepeats turns three or more identical adjacent lines into one with a
// count, the way the reference's proxy does. A short line is never counted, so
// a run of separators or blank lines stays as it is.
func collapseRepeats(in string) string {
	if !hasRepeat(in) {
		return in
	}
	lines := strings.Split(in, "\n")
	out := make([]string, 0, len(lines))
	for i := 0; i < len(lines); {
		line := lines[i]
		j := i + 1
		if len(strings.TrimSpace(line)) >= repeatMinLen {
			for j < len(lines) && lines[j] == line {
				j++
			}
		}
		if j-i >= 3 {
			out = append(out, fmt.Sprintf("%s [x%d]", line, j-i))
		} else {
			out = append(out, lines[i:j]...)
		}
		i = j
	}
	return strings.Join(out, "\n")
}

// hasRepeat reports a line of repeatMinLen or more that three lines in a row
// share, without splitting the block.
func hasRepeat(in string) bool {
	var prev string
	run := 0
	for line := range strings.SplitSeq(in, "\n") {
		if line == prev && len(strings.TrimSpace(line)) >= repeatMinLen {
			if run++; run >= 3 {
				return true
			}
			continue
		}
		prev, run = line, 1
	}
	return false
}

// readNumbered keeps the head and tail of a line-numbered file dump, the shape
// a file-reading tool returns, with the middle counted.
func readNumbered(in string) string {
	lines := strings.Split(in, "\n")
	if len(lines) < truncMinLines {
		return in
	}
	head := lines[:truncHead]
	tail := lines[len(lines)-truncTail:]
	cut := len(lines) - len(head) - len(tail)
	return strings.Join(head, "\n") + fmt.Sprintf("\n... +%d lines truncated (file continues)\n", cut) + strings.Join(tail, "\n")
}

// smartTruncate is the fallback for an unstructured block: keep the head and
// the tail, count what went.
func smartTruncate(in string) string {
	lines := strings.Split(in, "\n")
	if len(lines) < truncMinLines {
		return in
	}
	head := lines[:truncHead]
	tail := lines[len(lines)-truncTail:]
	cut := len(lines) - len(head) - len(tail)
	return strings.Join(head, "\n") + fmt.Sprintf("\n... +%d lines truncated\n", cut) + strings.Join(tail, "\n")
}

// dedupLog collapses consecutive repeats and keeps one blank line between
// blocks, for a log with more noise than signal.
func dedupLog(in string) string {
	out := make([]string, 0, 64)
	prev := ""
	run := 0
	flush := func() {
		if prev != "" && run > 1 {
			out = append(out, fmt.Sprintf("  ... (%d duplicate lines)", run-1))
		}
	}
	blanks := 0
	for line := range strings.SplitSeq(in, "\n") {
		if strings.TrimSpace(line) == "" {
			if blanks < 1 {
				out = append(out, line)
			}
			blanks++
			flush()
			prev, run = "", 0
			continue
		}
		blanks = 0
		if line == prev {
			run++
			continue
		}
		flush()
		out = append(out, line)
		prev, run = line, 1
	}
	flush()
	return strings.Join(out, "\n")
}
