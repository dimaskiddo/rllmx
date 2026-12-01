package providers

import (
	"os"
	"strings"
	"testing"
)

// The media adapters read the live agent versions from the pipeline's deps, and
// a nil store silently pins them to the build floor, so the deps must name it.
func TestTheMediaPipelineIsWiredWithTheLiveAgentVersions(t *testing.T) {
	src, err := os.ReadFile("media.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "Agents:      h.Agents,") {
		t.Fatal("buildMedia leaves gatewaymedia.Deps.Agents unset")
	}
}
