package rtk

import (
	"strings"
	"testing"
)

// assertLossless checks the one rule every filter keeps: each input line that is
// not noise comes out as written and in order, and the only other lines out are
// counters. Blank lines are ignored on both sides, and so are trailing blanks,
// which the normalisation removes.
func assertLossless(t *testing.T, in, out string, noise, counter func(string) bool) {
	t.Helper()
	var got []string
	for l := range strings.SplitSeq(out, "\n") {
		if strings.TrimSpace(l) != "" {
			got = append(got, strings.TrimRight(l, " \t"))
		}
	}
	j := 0
	for l := range strings.SplitSeq(in, "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		l = strings.TrimRight(l, " \t")
		for j < len(got) && got[j] != l && counter(got[j]) {
			j++
		}
		if j < len(got) && got[j] == l {
			j++
			continue
		}
		if !noise(strings.TrimSpace(l)) {
			t.Fatalf("lost or moved %q\nout:\n%s", l, out)
		}
	}
	for ; j < len(got); j++ {
		if !counter(got[j]) {
			t.Fatalf("invented line %q\nout:\n%s", got[j], out)
		}
	}
}

func rows(n int, format func(i int) string) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(format(i))
		b.WriteByte('\n')
	}
	return b.String()
}
