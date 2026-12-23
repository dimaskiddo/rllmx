package executor

import (
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

func TestHopLimitLowersOnlyAnAnswerReadAsOneJSONBody(t *testing.T) {
	for name, tc := range map[string]struct {
		req  Request
		want int
	}{
		"streaming ignores the lower limit":  {Request{Stream: true, NonStreamingHopTokens: 4000}, hopOutput},
		"whole answer takes the lower limit": {Request{NonStreamingHopTokens: 4000}, 4000},
		"no lower limit set":                 {Request{}, hopOutput},
		"a negative limit is ignored":        {Request{NonStreamingHopTokens: -1}, hopOutput},
	} {
		if got := HopLimit(tc.req); got != tc.want {
			t.Errorf("%s: %d, want %d", name, got, tc.want)
		}
	}
}

func TestMaxHopsForCoversTheCeilingAndNeverFallsBelowTheDefault(t *testing.T) {
	for _, hop := range []int{1, 1000, 4096, hopOutput, 1 << 20} {
		n := MaxHopsFor(hop)
		if n < MaxHops {
			t.Errorf("hop %d: %d is below %d", hop, n, MaxHops)
		}
		if int64(n)*int64(hop) < upstream.LongDecodeCeiling {
			t.Errorf("hop %d: %d hops stop short of the ceiling", hop, n)
		}
	}
	for _, hop := range []int{0, -5} {
		if got := MaxHopsFor(hop); got != MaxHops {
			t.Errorf("hop %d: %d, want %d", hop, got, MaxHops)
		}
	}
	if got := MaxHopsFor(1000); got != 1049 {
		t.Errorf("a 1000-token hop needs 1049 calls, got %d", got)
	}
}
