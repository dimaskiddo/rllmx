package rtk

import (
	"regexp"
	"strings"
)

var (
	// reBuildKit is a step header of BuildKit's plain progress, which a build run
	// without a terminal prints.
	reBuildKit = regexp.MustCompile(`(?m)^#\d+ \[(internal\]|[\w.-]+ \d+/\d+\]|\d+/\d+\])`)
	// reDockerLayer is a layer's state line in a pull or a push.
	reDockerLayer = regexp.MustCompile(`(?m)^[0-9a-f]{12}: (Pulling fs layer|Waiting|Download complete|Pull complete|Pushed|Layer already exists|Preparing|Pushing)`)

	reBkDownload = regexp.MustCompile(`^#(\d+) (sha256:[0-9a-f]+) [\d.]+\S*B / [\d.]+\S*B [\d.]+s( done)?$`)
	reBkExtract  = regexp.MustCompile(`^#(\d+) extracting (sha256:[0-9a-f]+)( [\d.]+s done)?$`)
	reBkNoise    = regexp.MustCompile(`^#\d+ (DONE [\d.]+s|transferring (context|dockerfile): .+ done)$`)

	reLayerLine     = regexp.MustCompile(`^([0-9a-f]{12}): (.*)$`)
	reLayerTerminal = regexp.MustCompile(`^(Pull complete|Pushed|Layer already exists|Already exists|Mounted from \S+)`)
	reLayerProgress = regexp.MustCompile(`^(Pulling fs layer|Waiting|Downloading\b.*|Verifying Checksum|Download complete|Extracting\b.*|Preparing|Pushing\b.*)$`)
)

// buildKitOutput drops what BuildKit prints only to show it is moving: a step's
// "DONE" line, the context and Dockerfile transfer lines, and every layer
// download or extract frame but the last one of its layer. A step header, each
// line a command printed, CACHED and the error block stay as they came.
func buildKitOutput(in string) string {
	lines := strings.Split(in, "\n")
	keep := make([]bool, len(lines))
	keys := make([]string, len(lines))
	for i, l := range lines {
		keep[i] = !reBkNoise.MatchString(l)
		keys[i] = bkFrameKey(l)
	}
	for i := 0; i < len(lines); {
		if keys[i] == "" {
			i++
			continue
		}
		end := i
		last := map[string]int{}
		for end < len(lines) && keys[end] != "" {
			last[keys[end]] = end
			end++
		}
		for j := i; j < end; j++ {
			keep[j] = last[keys[j]] == j
		}
		i = end
	}
	return joinKept(in, lines, keep)
}

// bkFrameKey names the layer a download or extract frame belongs to, or is empty
// for any other line.
func bkFrameKey(l string) string {
	if m := reBkDownload.FindStringSubmatch(l); m != nil {
		return m[1] + " " + m[2]
	}
	if m := reBkExtract.FindStringSubmatch(l); m != nil {
		return m[1] + " extract " + m[2]
	}
	return ""
}

// dockerPull drops the states a layer passes through on its way to being pulled
// or pushed. A layer that reached its end keeps that line; one that never did
// keeps its last line, which says where it stopped. A line it does not know
// stays.
func dockerPull(in string) string {
	lines := strings.Split(in, "\n")
	return joinKept(in, lines, supersede(lines, func(l string) (string, rowKind) {
		m := reLayerLine.FindStringSubmatch(l)
		switch {
		case m == nil:
			return "", rowOther
		case reLayerTerminal.MatchString(m[2]):
			return m[1], rowFinal
		case reLayerProgress.MatchString(m[2]):
			return m[1], rowProgress
		}
		return "", rowOther
	}))
}

// rowKind says what a line is to supersede: a step on the way to a result, the
// result itself, or neither.
type rowKind int

const (
	rowOther rowKind = iota
	rowProgress
	rowFinal
)

// supersede marks the lines to keep when each key's in-progress rows lead to a
// final one: none of its progress rows stay once it has a final row, and the last
// one stays when it never got there, since it says where it stopped.
func supersede(lines []string, kind func(string) (string, rowKind)) []bool {
	keys := make([]string, len(lines))
	kinds := make([]rowKind, len(lines))
	final := map[string]bool{}
	last := map[string]int{}
	for i, l := range lines {
		keys[i], kinds[i] = kind(l)
		switch kinds[i] {
		case rowFinal:
			final[keys[i]] = true
		case rowProgress:
			last[keys[i]] = i
		}
	}
	keep := make([]bool, len(lines))
	for i := range lines {
		keep[i] = kinds[i] != rowProgress || (!final[keys[i]] && last[keys[i]] == i)
	}
	return keep
}

// dropLines removes every line drop names, and returns the input itself when
// there was none.
func dropLines(in string, drop func(string) bool) string {
	lines := strings.Split(in, "\n")
	keep := make([]bool, len(lines))
	for i, l := range lines {
		keep[i] = !drop(l)
	}
	return joinKept(in, lines, keep)
}

// joinKept returns the kept lines, or the input itself when none was dropped.
func joinKept(in string, lines []string, keep []bool) string {
	out := make([]string, 0, len(lines))
	for i, l := range lines {
		if keep[i] {
			out = append(out, l)
		}
	}
	if len(out) == len(lines) {
		return in
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n")
}
