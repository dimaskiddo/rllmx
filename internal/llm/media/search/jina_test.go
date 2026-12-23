package search

import (
	"strconv"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

func TestJinaLimitIsTheRequestedCountOrFive(t *testing.T) {
	for _, tc := range []struct {
		body string
		want int
	}{
		{`{}`, 5}, {`{"max_results":0}`, 5}, {`{"max_results":-3}`, 5},
		{`{"max_results":1}`, 1}, {`{"max_results":20}`, 20}, {`{"max_results":21}`, 5},
	} {
		if got := jinaLimit(req("jina", tc.body, nil, upstream.Entry{})); got != tc.want {
			t.Errorf("%s: %d, want %d", tc.body, got, tc.want)
		}
	}
}

func TestJinaAsksForTheSameCountItKeeps(t *testing.T) {
	for _, n := range []int{0, 7, 99} {
		r := req("jina", `{"query":"q","max_results":`+strconv.Itoa(n)+`}`, nil, upstream.Entry{})
		call, err := (Jina{}).Build(t.Context(), r, nil)
		if err != nil {
			t.Fatal(err)
		}
		want := "num=" + strconv.Itoa(jinaLimit(r))
		if !containsQuery(call.URL, want) {
			t.Errorf("max_results %d: %s lacks %s", n, call.URL, want)
		}
	}
}

func containsQuery(target, part string) bool {
	for i := 0; i+len(part) <= len(target); i++ {
		if target[i:i+len(part)] == part {
			return true
		}
	}
	return false
}
