package providers

import (
	"errors"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// A refresh run counts as failed when the Edge read failed or no product got an
// answer, so the job's status and its failure count say so; one product failing
// among others does not.
func TestAgentVersionRunFailsOnlyWhenNothingWasRefreshed(t *testing.T) {
	boom := errors.New("boom")
	ok := upstream.Change{Name: "a", From: "1.0.0", To: "1.0.0"}
	bad := upstream.Change{Name: "b", Err: boom}
	for name, tc := range map[string]struct {
		edge    error
		changes []upstream.Change
		want    bool
	}{
		"all fine":               {nil, []upstream.Change{ok, ok}, false},
		"one product failed":     {nil, []upstream.Change{ok, bad}, false},
		"every product failed":   {nil, []upstream.Change{bad, bad}, true},
		"edge failed":            {boom, []upstream.Change{ok}, true},
		"edge failed, none else": {boom, nil, true},
		"nothing to refresh":     {nil, nil, false},
	} {
		err := agentRunError(tc.edge, tc.changes)
		if (err != nil) != tc.want {
			t.Errorf("%s: error %v, want failure=%v", name, err, tc.want)
		}
		if tc.edge != nil && !errors.Is(err, boom) {
			t.Errorf("%s: the cause was lost: %v", name, err)
		}
	}
}
