package antigravity

import (
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	quotatest "github.com/dimaskiddo/rllmx/tests/quota"
)

func TestTheAntigravitySnapshotBecomesRows(t *testing.T) {
	out := snapshotReading(quota.Snapshot{
		quota.GeminiSession:   {Remaining: 0, ResetAt: quotatest.Now.Add(time.Hour)},
		"gemini-4-argon-high": {Remaining: 50},
	})
	if len(out.Quotas) != 2 {
		t.Fatalf("%+v", out)
	}
	if got := out.Quotas["Gemini session (5h)"]; got.Used != 100 || got.RemainingPercentage != 0 {
		t.Fatalf("spent row %+v", got)
	}
	if got := out.Quotas["Gemini-4-argon-high"]; got.Used != 50 {
		t.Fatalf("model row %+v", got)
	}
}
