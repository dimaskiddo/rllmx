package executor

import (
	"net/http"
	"testing"
)

func TestStreamHeaderMarksTheStreamEvenWithNoHeaderAtAll(t *testing.T) {
	for name, in := range map[string]http.Header{"nil": nil, "empty": {}, "typed": {"Content-Type": {"application/json"}}} {
		if got := StreamHeader(in).Get("Content-Type"); got != "text/event-stream" {
			t.Errorf("%s: %q", name, got)
		}
	}
}
